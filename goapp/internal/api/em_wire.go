package api

import (
	"fmt"
	"time"

	"dingpan/internal/em"
	"dingpan/internal/engine"
)

// emSource 把 internal/em（东财 clist）适配成 engine.EMSource。
//
// 这条钩子**只喂显示列**：换手率(f8)、流通市值(f21)、东财行业(f100)——
// 顺带让「封成比」(封单/流通市值) 能算出来。涨停判定、涨/跌停价一律不看它。
// 想彻底断外网：`--no-em-static`（那三列回到「只有 static_cache 时才有值」的老行为）。
type emSource struct {
	f       em.Fetcher
	maxRows int
}

func (s emSource) EMCList(minChg float64, maxRows int) ([]engine.EMQuote, error) {
	f := s.f
	if minChg > 0 {
		f.MinChg = minChg
	}
	if maxRows > 0 {
		f.MaxRows = maxRows
	} else if f.MaxRows <= 0 {
		f.MaxRows = s.maxRows
	}
	rows, err := f.Fetch()
	if err != nil {
		return nil, err
	}
	out := make([]engine.EMQuote, 0, len(rows))
	for _, r := range rows {
		out = append(out, engine.EMQuote{
			Code: r.Code, Turnover: r.Turnover, FloatMv: r.FloatMv, Industry: r.Industry,
		})
	}
	return out, nil
}

// emEverySec 东财快照的刷新间隔（秒）。显示列一日内基本不变，90 秒足够新，
// 也不会把人家接口打急（Python 那边是每轮候选刷新才拉）。
const emEverySec = 90

// emPoolEverySec 东财**涨停池**（行业短名 hybk）的刷新间隔（秒）。
// 池子比涨幅榜慢变（它就是当日涨停名单），300 秒一轮足够，也不会多打接口。
const emPoolEverySec = 300

// emMaxGapSec 连续失败后的最长退避（秒）：外网被限流时，越失败越要拉开间隔，
// 否则会自己把 502 越打越死（20261115 现场：失败后每 2~3 秒重试一轮，两分钟累计 40 多次）。
const emMaxGapSec = 600

// emClosedEverySec **当日已定盘**时两路东财刷新的间隔（秒）。
// 判据用日线那族的 15:05（`cycleDayImmutableAt`，与 `poolImmutable` 同一条线）：
// 换手率/流通市值/东财行业这几列自收盘起就不再变，涨停池短名更是当日名单。
// 2026-12-01 现场的账：收盘后仍按 90 秒 + 300 秒打 → 每小时 40 + 12 次，
// 而当天外网不通 ⇒ 全天 83 次尝试里 **77 次失败**（日志页一半噪音是它）。
// 只在"从没失败过"时降频：一旦失败过就退回原来的节奏/退避，让网络恢复后这一列能补回来。
const emClosedEverySec = 600

// emBackoff 第 fails 次失败之后该隔多久再试：90 → 180 → 360 → 600（封顶）。
func emBackoff(fails int) time.Duration {
	sec := emEverySec
	for i := 0; i < fails && sec < emMaxGapSec; i++ {
		sec *= 2
	}
	if sec > emMaxGapSec {
		sec = emMaxGapSec
	}
	return time.Duration(sec) * time.Second
}

// emGapFor 这一路东财刷新该隔多久再打一次（clist 涨幅榜与涨停池短名两路共用一条判据）：
//   - 当日已定盘 **且这一路从没失败过** ⇒ 放慢到 `emClosedEverySec`（这些列自 15:05 起不再变）；
//   - 失败过 ⇒ 退回原节奏/阶梯退避：网络恢复时这几列要能补回来，不能因为"定盘"再也不去问。
func emGapFor(immutable bool, fails int, base, backoff time.Duration) time.Duration {
	gap := base
	if backoff > gap {
		gap = backoff // 退避比节奏长时按退避（限流期间拉开间隔）
	}
	if immutable && fails == 0 && gap < emClosedEverySec*time.Second {
		gap = emClosedEverySec * time.Second
	}
	return gap
}

// setupEM 装载钩子 + 首次抓取。在 boot() 里调用（引擎已经连好、日期已经对齐）。
func (s *EngineSource) setupEM(eng *engine.Engine) {
	if s.cfg.NoEMStatic || eng == nil {
		return
	}
	minChg := s.cfg.EMMinChg
	if minChg <= 0 {
		minChg = 2.0
	}
	eng.EM = emSource{f: em.Fetcher{MinChg: minChg, Timeout: 6 * time.Second}, maxRows: 800}
	// 顺带接上涨级率分母的东财兜底（`--pool-src em`，或 7709 日线池不可用时才用）。
	// 只喂晋级率分母：涨/跌停价与涨停判定照旧只用 7709（见 promo_wire.go / engine/promo.go）。
	// 同一个抓取器还负责拉**当日涨停池**喂 em_industry 的短名（下面 refreshEMIndustries）。
	s.emPool = SetupEMPool(eng)
	s.logf("东财快照钩子已开（min_chg=%.1f，只喂 换手率/流通市值/东财行业→封成比，判定仍只走 7709；关掉用 --no-em-static）", minChg)
	s.refreshEM(eng, "启动")
	s.refreshEMIndustries(eng, "启动")
}

// maybeEM 循环里的定时刷新。
func (s *EngineSource) maybeEM() {
	if s.cfg.NoEMStatic {
		return
	}
	s.mu.Lock()
	eng := s.eng
	s.mu.Unlock()
	if eng == nil || eng.EM == nil {
		return
	}
	s.emMu.Lock()
	gap := emGapFor(cycleDayImmutableAt(s.nowT(), s.effectiveDate()), s.emFails,
		emEverySec*time.Second, s.emGap)
	stale := s.emTS.IsZero() || time.Since(s.emTS) >= gap
	busy := s.emBusy
	s.emMu.Unlock()
	if busy || !stale {
		s.maybeEMPool(eng)
		return
	}
	s.refreshEM(eng, "定时")
	s.maybeEMPool(eng)
}

// maybeEMPool 涨停池行业短名（em_industry 的正源）的定时刷新，独立节流 + 独立退避。
func (s *EngineSource) maybeEMPool(eng *engine.Engine) {
	if eng == nil || s.emPool == nil {
		return
	}
	s.emMu.Lock()
	gap := emGapFor(cycleDayImmutableAt(s.nowT(), s.effectiveDate()), s.emPoolFails,
		emPoolEverySec*time.Second, s.emPoolGap)
	stale := s.emPoolTS.IsZero() || time.Since(s.emPoolTS) >= gap
	busy := s.emPoolBusy
	s.emMu.Unlock()
	if busy || !stale {
		return
	}
	s.refreshEMIndustries(eng, "定时")
}

// refreshEMIndustries 拉当日东财涨停池，把每只的 `hybk` 行业短名灌进引擎。
//
// 为什么必须这一路：Python 的 em_industry 就是涨停池的 hybk；clist 的 f100 是全称且只覆盖
// 涨幅榜前 800 只（2026-11-28 实测 476 行里 124 行没覆盖到 → Go 是 '-'、Python 有短名）。
// 灌进去之后仍然**只在行内缺值时**才被写进 em_industry（engine.RoundQuote 那一层保证）。
// 这一路失败只影响显示列：记一行日志、按阶梯退避，判定列一概不受影响。
func (s *EngineSource) refreshEMIndustries(eng *engine.Engine, why string) {
	if eng == nil || s.emPool == nil {
		return
	}
	s.emMu.Lock()
	if s.emPoolBusy {
		s.emMu.Unlock()
		return
	}
	s.emPoolBusy = true
	s.emMu.Unlock()
	defer func() {
		s.emMu.Lock()
		s.emPoolBusy = false
		s.emMu.Unlock()
	}()

	date := eng.Opts.Date
	if date == "" {
		date = time.Now().Format("20060102")
	}
	t0 := time.Now()
	rows, err := s.emPool.ZTPool(date)
	if err != nil {
		s.emMu.Lock()
		s.emPoolFails++
		fails := s.emPoolFails
		s.emPoolGap = emBackoff(fails)
		s.emPoolTS = time.Now()
		gap := s.emPoolGap
		s.emMu.Unlock()
		s.logf("东财涨停池行业短名失败(%s %s，累计第 %d 次)：%v —— em_industry 退回 clist 全称兜底，判定不受影响；%.0fs 内不再重试",
			why, date, fails, err, gap.Seconds())
		return
	}
	ntot := len(rows)
	// 炸板池也拉：Python 的 merge_pool 就是 ('ZT', zt), ('ZB', zb) 两路都喂 hybk
	// （zt_monitor.py:1555-1577）。涨停票超过一页 300 只时，多出来的那部分只有 ZB 里带短名。
	// 顺序照 Python：ZT 先、ZB 后（同一 code 时 ZB 覆盖 ZT）。ZB 失败只记一笔，不影响 ZT。
	zbNote := ""
	zb, zerr := s.emPool.ZBPool(date)
	if zerr != nil {
		zbNote = fmt.Sprintf("；炸板池取不到（退回涨停池）：%v", zerr)
	} else {
		rows = append(rows, zb...)
		zbNote = fmt.Sprintf("；炸板池 %d 条", len(zb))
	}
	byCode := make(map[string]string, len(rows))
	for _, r := range rows {
		if r.Code != "" && r.Industry != "" {
			byCode[r.Code] = r.Industry
		}
	}
	n := eng.SetEMIndustries(byCode)
	s.emMu.Lock()
	s.emPoolTS = time.Now()
	s.emPoolGap = emPoolEverySec * time.Second
	s.emMu.Unlock()
	have, miss := eng.EMIndustryCoverage(s.trackedCodes())
	tail := fmt.Sprintf("盯盘中 %d 只有 em_industry / %d 只没有（只影响显示）", have, miss)
	if have == 0 && miss == 0 {
		// boot 阶段状态机还是空的，这个数没意义 —— 别让人误以为列坏了；每轮判定时会按池填。
		tail = "状态机还没喂行，覆盖率等第一轮盯盘后再看（只影响显示）"
	}
	s.logf("东财涨停池行业短名(%s %s)：池 %d 条（涨停 %d%s）/ 写入 %d 条，耗时 %.2fs；%s",
		why, date, len(rows), ntot, zbNote, n, time.Since(t0).Seconds(), tail)
}

// refreshEM 抓一次快照灌进引擎。失败就保持上次值并记一笔——外网抖动绝不能影响主链路。
func (s *EngineSource) refreshEM(eng *engine.Engine, why string) {
	s.emMu.Lock()
	if s.emBusy {
		s.emMu.Unlock()
		return
	}
	s.emBusy = true
	s.emMu.Unlock()
	defer func() {
		s.emMu.Lock()
		s.emBusy = false
		s.emMu.Unlock()
	}()

	minChg := s.cfg.EMMinChg
	if minChg <= 0 {
		minChg = 2.0
	}
	t0 := time.Now()
	rows, err := eng.EM.EMCList(minChg, 800)
	if err != nil {
		s.emMu.Lock()
		s.emFails++
		fails := s.emFails
		s.emGap = emBackoff(fails)
		s.emTS = time.Now() // 失败也要记时刻：否则下一轮（2~3 秒后）又去打，越打越限流
		gap := s.emGap
		s.emMu.Unlock()
		s.logf("东财静态快照失败(%s，累计第 %d 次)：%v —— 换手/市值/行业保持上次值，判定不受影响；%.0fs 内不再重试",
			why, fails, err, gap.Seconds())
		return
	}
	n := eng.SetEMRows(rows)
	s.emMu.Lock()
	s.emTS = time.Now()
	s.emGap = emEverySec * time.Second
	s.emMu.Unlock()
	have, miss := eng.EMCoverage(s.trackedCodes())
	tail := ""
	if have == 0 && miss == 0 {
		tail = "（启动阶段状态机还空，稍后每轮自动补）"
	}
	s.logf("东财静态快照(%s)：更新 %d 只，耗时 %.2fs；盯盘中 %d 只有值 / %d 只没有（这几列只影响显示）%s",
		why, n, time.Since(t0).Seconds(), have, miss, tail)
}

// trackedCodes 当前状态机里的代码（只为打「覆盖率」这行日志用）。
func (s *EngineSource) trackedCodes() []string {
	s.mu.Lock()
	eng := s.eng
	s.mu.Unlock()
	if eng == nil {
		return nil
	}
	out := make([]string, 0, len(eng.State))
	for c := range eng.State {
		out = append(out, c)
	}
	return out
}
