package engine

// ---------------------------------------------------------------------------
// 连板晋级率（摘要 + 分钟级曲线）—— 逐行照搬 zt_monitor.py，不另立口径：
//
//	Monitor.yesterday_pool()    zt_monitor.py:2580  → Engine.YesterdayPool
//	Monitor.promotion_stats()   zt_monitor.py:2632  → Engine.PromotionStats
//	Monitor.hm2min / _hm        zt_monitor.py:2686  → hm2MinStrict / engine.HM(time.go:151)
//	Monitor.grid_minutes()      zt_monitor.py:2697  → Engine.gridMinutes（GridMinutes 见 time.go:159）
//	Monitor.sealed_intervals()  zt_monitor.py:2706  → Engine.SealedIntervals
//	Monitor.promo_curve_points()zt_monitor.py:2734  → Engine.PromoCurvePoints
//
// 分母来源（方案 B 默认口径）：pool_src != 'em' 时**完全用 7709 自己算**——
// prev_trade_day() + pool_bars([prev])（后台线程在算就返回空，这一轮不算晋级率）；
// 只有 7709 不可用或 --pool-src em 才退回东财池，并保留「连续 3 次取不到 → 900 秒熔断」那道防线。
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PromoCooldownSec 昨日池连续取不到之后的冷却时长（Python: self._ypool_until = time.time() + 900.0）。
const PromoCooldownSec = 900.0

// PromoFailLimit 每一档最多记多少条「没晋级」（Python: elif len(g['fails']) < 8）。
const PromoFailLimit = 8

// YPoolDaysBack 东财池逐日回找的最大天数（Python yesterday_pool(days_back=12) 的默认值）。
const YPoolDaysBack = 12

// YPoolItem 昨日涨停池的一条。Python 把两个来源统一成 [{'c','n','lbc'}] 这个形状，
// promotion_stats 不管来源只认这三个键，所以 Go 也照这个形状建（c=代码 n=名称 lbc=昨日板数）。
type YPoolItem struct {
	C   string `json:"c"`
	N   string `json:"n"`
	Lbc int    `json:"lbc"`
}

// EMPoolSource 东财涨停池钩子，对应 em_pool('ZT', d, timeout=6.0, tries=2)（zt_monitor.py:804）。
//
// Go 版默认不联网（与 internal/engine 里 HTTPMinute 同一方针）：钩子为 nil 时按「取不到」处理，
// 语义与 Python 那边 em_pool 抛异常那一路完全同构 —— 计一次失败、把这天记成空池、
// 连续 3 次进 900 秒熔断。钩子返回 (空切片, nil) 则对应「东财回了空 pool」：
// Python 不记失败、只跳到前一天（`if self._ypool_cache[d]:` 为假）。
type EMPoolSource interface {
	EMZTPool(date string) ([]YPoolItem, error)
}

// errNoEMPool 没接东财钩子时的失败原因（只为日志可读，不参与判定）。
var errNoEMPool = errors.New("未接入东财涨停池")

// errEmptyEMPool 东财回了一趟「成功但 0 条」的空壳：不是「那天没有涨停」，是取数没成。
// 与上面那条分开写，日志里才分得清是没接入、还是被限流（见 yesterdayPool 里的 softEmpty）。
var errEmptyEMPool = errors.New("东财涨停池回来 0 条（不报错的空壳）")

// PromoState 晋级率的跨轮状态，逐条对应 Python Monitor 实例上的属性：
//
//	_ypool_cache  → ypoolCache  日期 -> 东财池条目（取到过/取失败都记，失败记空列表）
//	_ypool_date   → ypoolDate   上次成功取到的日期（熔断期间要回吐这份旧池）
//	_ypool_last   → ypoolLast   上次成功取到的池
//	_ypool_src    → ypoolSrc    '7709日线' / '东财涨停池'
//	_ypool_fail   → ypoolFail   连续失败次数（成功清零）
//	_ypool_until  → ypoolUntil  熔断截止时刻（秒，走 Engine 的可注入时钟）
//	_last_promo   → lastPromo   最近一次 promotion_stats 的结果（曲线靠它，没有就返回空）
//	_grid         → grid        242 点分钟栅格（Python 也是懒算一次存下来）
//	live_seal     → liveSeal    实时 L1 观测到的封板分钟（见下）
//
// liveSeal 就是 Python 的 self.live_seal（zt_monitor.py:976 建、:2761-2762 在曲线里累积）：
// Python 是 {code: set(当日分钟数)}，Go 用 map[string]map[int]struct{} —— 键是 hm2min('HH:MM')
// 得到的当日第几分钟，集合只增不减；算曲线时把它并进该行的 mins，所以「某一轮 L1 看到封板」
// 即使逐笔段/近似区间没覆盖到那一分钟，也算那一分钟封住（实时 L1 比逐笔缓存新）。
type PromoState struct {
	// Log 引擎侧日志出口（对应 Python 的 log(...)）。nil = 丢弃。
	Log func(string)

	ypoolCache map[string][]YPoolItem
	ypoolDate  string
	ypoolLast  []YPoolItem
	ypoolSrc   string
	ypoolFail  int
	ypoolUntil float64
	// ypoolFallback / ypoolFallbackLogged：Go 侧新增（Python 没有这两个字段）。
	// 「pool_src=tdx，但 7709 那份全市场日线池还没扫出来」时顶上用东财池，
	// 前者记当前分母是不是退过来的，后者让那条说明只打一次。见 yesterdayPool。
	ypoolFallback       bool
	ypoolFallbackLogged bool

	lastPromo *PromoResult

	grid []int

	liveSeal map[string]map[int]struct{}

	emPool EMPoolSource
}

// promo 惰性拿到跨轮状态（不改 New()，别的文件也不用动）。
func (m *Engine) promo() *PromoState {
	if m.promoSt == nil {
		m.promoSt = &PromoState{ypoolCache: map[string][]YPoolItem{},
			liveSeal: map[string]map[int]struct{}{}}
	}
	p := m.promoSt
	if p.ypoolCache == nil {
		p.ypoolCache = map[string][]YPoolItem{}
	}
	if p.liveSeal == nil {
		p.liveSeal = map[string]map[int]struct{}{}
	}
	return p
}

// SetEMPoolSource 接上东财涨停池（--pool-src em 与「7709 不可用退回东财」两条路都要它）。
func (m *Engine) SetEMPoolSource(s EMPoolSource) { m.promo().emPool = s }

// SetPromoLog 接上日志出口（对应 Python 的 log('昨日涨停池连续 N 次取不到…')）。
func (m *Engine) SetPromoLog(f func(string)) { m.promo().Log = f }

// PromoStatus 晋级率 internals（诊断/前端标「晋级率暂停计算」用；不改任何判定口径）。
func (m *Engine) PromoStatus() map[string]any {
	p := m.promo()
	until := 0.0
	if p.ypoolUntil > m.now() {
		until = p.ypoolUntil - m.now()
	}
	return map[string]any{
		"prev_date":  p.ypoolDate,
		"src":        p.ypoolSrc,
		"fails":      p.ypoolFail,
		"paused_sec": until,
		"live_codes": len(p.liveSeal),
		"has_promo":  p.lastPromo != nil,
	}
}

func (p *PromoState) logf(format string, a ...any) {
	if p.Log == nil {
		return
	}
	p.Log(fmt.Sprintf(format, a...))
}

// ---------------- 昨日涨停池（分母来源） ----------------

// YesterdayPool 上一交易日的涨停池（n 进 n+1 晋级率的分母）。对应 Monitor.yesterday_pool()。
//
// 返回 (prev, items)：prev 为空串就等价于 Python 那边的「空日期 + 空列表」——
// yesterday_pool 有两条这种返回（日期空串配空列表、None 配空列表），语义相同。
// 调用方（PromotionStats）据此返回 nil。
//
// 顺序说明（唯一的跨语言差异，报给 lead）：Python 在 7709 这一支按 pool dict 的**插入序**
// 生成 items，而那个插入序 = all_codes() 的顺序 = 本机代码表文件的解析顺序
// （market_zt_pool 用 ThreadPoolExecutor.map，结果按输入顺序 _absorb）；Go 的池是
// map[string]*LianbanInfo，没有顺序，所以这里按**代码升序**定序，保证同一份数据每轮结果稳定。
// 它只影响 groups[n].fails 截断到 8 条时「留下哪 8 条」，不影响 total/ok/lines/rate/tier_of；
// Python GUI 也不显示 fails（只有命令行 --promo-detail 才打印）。
// 对拍脚本按集合比较（顺序不同只记 note），见 tools\go_panels_parity.py。
func (m *Engine) YesterdayPool() (string, []YPoolItem) {
	return m.yesterdayPool(YPoolDaysBack)
}

func (m *Engine) yesterdayPool(daysBack int) (string, []YPoolItem) {
	p := m.promo()
	fallbackFromTDX := false
	if m.Opts.PoolSrc != "em" {
		prev := m.PrevTradeDay("")
		if prev != "" {
			pools := m.PoolBars(PoolQuery{Dates: []string{prev}}) // 默认不阻塞，正在算就返回空
			if pool, ok := pools[prev]; ok {
				codes := make([]string, 0, len(pool))
				for c := range pool {
					codes = append(codes, c)
				}
				sort.Strings(codes)
				items := make([]YPoolItem, 0, len(codes))
				for _, c := range codes {
					v := pool[c]
					nm := ""
					lbc := 0
					if v != nil {
						nm = v.Name
						lbc = v.Lianban
					}
					if nm == "" { // Python: (self.state.get(c) or {}).get('name') or ''
						if r, ok2 := m.State[c]; ok2 && r != nil {
							nm = r.Name
						}
					}
					items = append(items, YPoolItem{C: c, N: nm, Lbc: lbc})
				}
				p.ypoolDate, p.ypoolLast = prev, items
				p.ypoolSrc = "7709日线"
				if p.ypoolFallback {
					// 之前顶着的是东财那份：换回主口径要说一声（分母来源变了，数字会跟着变）。
					p.logf("昨日涨停池换回 7709 日线自算：%s 共 %d 只（之前用东财顶上）", prev, len(items))
				}
				p.ypoolFallback = false
				if m.PoolSrc == "" {
					m.PoolSrc = "7709日线"
				}
				return prev, items
			}
			// 7709 那份还没扫出来（后台在扫全市场 5,500+ 只日线；站点慢的时候要好几分钟）。
			// 以前这里直接 `return "", nil` —— 于是界面整天空着，只写一句「取不到上一交易日涨停池」，
			// 而 SetEMPoolSource 的注释里那条「7709 不可用退回东财」的退路**从来没接上**。
			// 现在：先让下面那条东财路径顶上（一次请求就有分母），7709 一到，下一轮上面那条就赢回去。
			fallbackFromTDX = true
			if !p.ypoolFallbackLogged {
				p.ypoolFallbackLogged = true
				p.logf("昨日涨停池（7709 日线自算，%s）还没扫出来：先用东财涨停池顶上；7709 那份一到就换回去", prev)
			}
		}
	}
	if m.now() < p.ypoolUntil {
		// 熔断期内：Python 回吐上次成功的那份池（可能非空），不重新逐日回找
		return p.ypoolDate, p.ypoolLast
	}
	// Python: dt.datetime.strptime(self.date, '%Y%m%d')（日期畸形 Python 会抛 ValueError；
	// Go 侧退回到当前时钟，不让取池子把盯盘循环带崩）
	base, err := time.ParseInLocation("20060102", m.Opts.Date, time.Local)
	if err != nil {
		base = m.nowT()
	}
	for back := 1; back <= daysBack; back++ {
		d := base.AddDate(0, 0, -back).Format("20060102")
		items, cached := p.ypoolCache[d]
		if !cached {
			var got []YPoolItem
			var ferr error
			if p.emPool != nil {
				got, ferr = p.emPool.EMZTPool(d)
			} else {
				ferr = errNoEMPool
			}
			softEmpty := false
			if ferr == nil && len(got) == 0 {
				// 东财会回「成功但 0 条」的空壳（2026-12-01 现场：界面进程 12:57 那天 0 条，
				// 同一台机器命令行 `--probe-minute promo` 12:55 同一天 226 条）。
				// 这种「空」不是结论，是没取到：按失败计一次（连续 3 次进 900 秒熔断），
				// 并且**不缓存** —— 缓存住空就等于把这一天的分母永久关掉。
				// Python 那边把空列表缓存下来不再重取（`_ypool_cache[d] = []`），那是它
				// pool_src=em 时的主口径；Go 这条是 7709 没扫完时的**顶位**，语义不一样。
				ferr, softEmpty = errEmptyEMPool, true
			}
			if ferr != nil {
				p.ypoolFail++
				p.logf("取 %s 涨停池失败（第 %d 次）：%v", d, p.ypoolFail, ferr)
				if !softEmpty {
					p.ypoolCache[d] = nil // Python: self._ypool_cache[d] = []
				}
				if p.ypoolFail >= 3 { // 连续失败：15 分钟内不再逐日回找
					p.ypoolUntil = m.now() + PromoCooldownSec
					p.logf("昨日涨停池连续 %d 次取不到：15 分钟内暂停晋级率计算（不影响盯盘与涨停列表）",
						p.ypoolFail)
					return p.ypoolDate, p.ypoolLast
				}
				continue
			}
			p.ypoolCache[d] = got
			items = got
		}
		if len(items) > 0 {
			p.ypoolDate, p.ypoolLast = d, items
			p.ypoolSrc = "东财涨停池"
			p.ypoolFallback = fallbackFromTDX
			if fallbackFromTDX {
				// 分母是顶上的，不是主口径：payload 里就把它写清楚（界面/对拍看得见）。
				p.ypoolSrc = "东财涨停池(7709池未扫出)"
			}
			p.ypoolFail = 0
			if m.PoolSrc == "" {
				m.PoolSrc = "东财涨停池"
			}
			return d, items
		}
	}
	return "", nil
}

// ---------------- 晋级率摘要 ----------------

// PromoFail 一档里「没晋级」的一条：Python 的 (名称或代码, 今日板数)，JSON 里就是二元数组。
type PromoFail struct {
	Name string
	Lb   int
}

// MarshalJSON 输出 [名称, 今日板数]，与 Python 落进夹具的形态一致。
func (f PromoFail) MarshalJSON() ([]byte, error) { return json.Marshal([]any{f.Name, f.Lb}) }

// PromoOrphan 今日 ≥2 板、但昨日池里查不到的那只（上游数据缺口，单独列出不影响晋级率）。
// Python 的 (code, name, lb) 三元组。
type PromoOrphan struct {
	Code string
	Name string
	Lb   int
}

func (o PromoOrphan) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{o.Code, o.Name, o.Lb})
}

// PromoGroup groups[n] = {total, ok, fails}。
type PromoGroup struct {
	Total int         `json:"total"`
	Ok    int         `json:"ok"`
	Fails []PromoFail `json:"fails"`
}

// MarshalJSON 输出 {total, ok, fails}；fails 为 nil 时写空数组（Python 那边永远是 list，
// 前端可以直接 .length，不用判 null）。
func (g PromoGroup) MarshalJSON() ([]byte, error) {
	fails := g.Fails
	if fails == nil {
		fails = []PromoFail{}
	}
	return json.Marshal(map[string]any{"total": g.Total, "ok": g.Ok, "fails": fails})
}

// PromoResult 对应 promotion_stats 的返回（Python 返回 None 时这里返回 nil）。
type PromoResult struct {
	PrevDate  string
	YTotal    int
	Lines     []string
	Groups    map[int]*PromoGroup
	Ok        int
	Total     int
	Rate      float64
	LadderNow int
	Orphans   []PromoOrphan
	TierOf    map[string]int
	Src       string
}

// MarshalJSON 按 API.md §4.1 的键名/形态输出（groups 的 int 键转成字符串，与 Python
// json.dump 把 int 键写成字符串一致；orphans/fails 都是数组，不是对象）。
func (p *PromoResult) MarshalJSON() ([]byte, error) {
	groups := make(map[string]*PromoGroup, len(p.Groups))
	for n, g := range p.Groups {
		groups[itoa(n)] = g
	}
	lines := p.Lines
	if lines == nil {
		lines = []string{}
	}
	orphans := p.Orphans
	if orphans == nil {
		orphans = []PromoOrphan{}
	}
	tierOf := p.TierOf
	if tierOf == nil {
		tierOf = map[string]int{}
	}
	return json.Marshal(map[string]any{
		"prev_date":  p.PrevDate,
		"y_total":    p.YTotal,
		"lines":      lines,
		"groups":     groups,
		"ok":         p.Ok,
		"total":      p.Total,
		"rate":       p.Rate,
		"ladder_now": p.LadderNow,
		"orphans":    orphans,
		"tier_of":    tierOf,
		"src":        p.Src,
	})
}

// sortedTierKeys 「n 进 n+1」各档的升序键（lines 的顺序就是它）。
func sortedTierKeys(g map[int]*PromoGroup) []int {
	out := make([]int, 0, len(g))
	for n := range g {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// lianbanOr0 对应 Python 的
//
//	try: int(r.get('lianban') or 0)
//	except (TypeError, ValueError): 0
//
// （没拿到日线时 lianban 是空串，按 0 计、不计入晋级分子）。
func lianbanOr0(v any) int {
	switch x := v.(type) {
	case nil:
		return 0
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0 // Python 走 except 分支
		}
		return n
	}
	return 0
}

// promoRows 就是 Python 的 `for r in self.state.values()`。
//
// 顺序：先按 stateOrder（= Python dict 的插入序，orphans 的列出顺序跟着它走），
// 再把没进 stateOrder 的行按代码升序补上 —— Go 里万一有别的入口只写 State 不记顺序，
// 晋级率也不能因此漏行（聚合与顺序无关，只有 orphans 的先后与顺序有关）。
func (m *Engine) promoRows() []*Row {
	out := make([]*Row, 0, len(m.State))
	used := make(map[string]bool, len(m.State))
	for _, code := range m.stateOrder {
		r, ok := m.State[code]
		if !ok || r == nil || used[code] {
			continue
		}
		used[code] = true
		out = append(out, r)
	}
	if len(out) != len(m.State) {
		left := make([]string, 0, len(m.State))
		for c := range m.State {
			if !used[c] {
				left = append(left, c)
			}
		}
		sort.Strings(left)
		for _, c := range left {
			if r := m.State[c]; r != nil {
				out = append(out, r)
			}
		}
	}
	return out
}

// PromotionStats 连板晋级率：昨日涨停股今天有没有再进一步。对应 Monitor.promotion_stats()。
// 返回 nil = 昨日池还没算出来（前端显示「取不到上一交易日涨停池」）。
func (m *Engine) PromotionStats() *PromoResult {
	p := m.promo()
	prev, ypool := m.YesterdayPool()
	if prev == "" {
		return nil
	}
	// today：只统计 status=='sealed' 的行的 lianban（Python 遍历 self.state.values()）
	today := map[string]int{}
	todayOrder := make([]string, 0, len(m.State))
	for _, r := range m.promoRows() {
		if r == nil || r.Status != "sealed" {
			continue
		}
		today[r.Code] = lianbanOr0(r.Lianban)
		todayOrder = append(todayOrder, r.Code)
	}
	groups := map[int]*PromoGroup{}
	tierOf := map[string]int{} // 代码 -> 昨日板数（曲线按档归类的依据）
	for _, it := range ypool {
		n := it.Lbc
		if n == 0 {
			n = 1 // Python: int(it.get('lbc') or 1)
		}
		code := it.C
		tierOf[code] = n
		g := groups[n]
		if g == nil {
			g = &PromoGroup{}
			groups[n] = g
		}
		g.Total++
		if today[code] >= n+1 {
			g.Ok++
		} else if len(g.Fails) < PromoFailLimit {
			nm := it.N
			if nm == "" {
				nm = code // Python: it.get('n') or code
			}
			g.Fails = append(g.Fails, PromoFail{Name: nm, Lb: today[code]})
		}
	}
	lines := []string{}
	for _, n := range sortedTierKeys(groups) {
		g := groups[n]
		rate := 0.0
		if g.Total != 0 {
			rate = 100.0 * float64(g.Ok) / float64(g.Total)
		}
		lines = append(lines, fmt.Sprintf("%d进%d %d/%d=%.1f%%", n, n+1, g.Ok, g.Total, rate))
	}
	total, ok := 0, 0
	for _, g := range groups {
		total += g.Total
		ok += g.Ok
	}
	ladderNow := 0
	for _, lb := range today {
		if lb >= 2 {
			ladderNow++
		}
	}
	yset := make(map[string]bool, len(ypool))
	for _, it := range ypool {
		yset[it.C] = true
	}
	orphans := []PromoOrphan{}
	for _, c := range todayOrder { // 今日连板但在昨日池里查不到
		if lb := today[c]; lb >= 2 && !yset[c] {
			nm := ""
			if r, ok2 := m.State[c]; ok2 && r != nil {
				nm = r.Name
			}
			orphans = append(orphans, PromoOrphan{Code: c, Name: nm, Lb: lb})
		}
	}
	src := p.ypoolSrc
	if src == "" {
		src = m.PoolSrc // Python: getattr(self,'_ypool_src','') or self.pool_src or ''
	}
	res := &PromoResult{
		PrevDate: prev, YTotal: len(ypool), Lines: lines, Groups: groups,
		Ok: ok, Total: total, Rate: rateOf(ok, total), LadderNow: ladderNow,
		Orphans: orphans, TierOf: tierOf, Src: src,
	}
	p.lastPromo = res
	return res
}

// rateOf 对应 Python `100.0 * ok / total if total else 0.0`。
func rateOf(ok, total int) float64 {
	if total == 0 {
		return 0.0
	}
	return 100.0 * float64(ok) / float64(total)
}

// ---------------- 分钟栅格上的封板区间 ----------------

// PromoInterval 一段「封在涨停价上」的时间 [起, 止]（HH:MM）。Python 里就是 (a, b) 元组。
type PromoInterval struct {
	A string
	B string
}

func (iv PromoInterval) MarshalJSON() ([]byte, error) { return json.Marshal([]any{iv.A, iv.B}) }

// hm2MinStrict 复刻 Monitor.hm2min（int(s[:2])*60 + int(s[3:5])）再加上 promo_curve_points
// 外面那层 try/except (TypeError, ValueError)：Python 对非纯数字切片会抛异常并**跳过这一区间**，
// 所以这里必须返回 ok=false，不能用 atoiQuick 那种「遇非数字就断」的宽松语义。
func hm2MinStrict(s string) (int, bool) {
	a, b := slice(s, 0, 2), slice(s, 3, 5)
	if !isDigits(a) || !isDigits(b) {
		return 0, false
	}
	return atoiQuick(a)*60 + atoiQuick(b), true
}

// gridMinutes 连续竞价分钟栅格（09:30-11:30、13:00-15:00，242 点）。
// Python 把结果缓存在 self._grid 里（只算一次），这里同样缓存在 PromoState.grid。
func (m *Engine) gridMinutes() []int {
	p := m.promo()
	if len(p.grid) == 0 {
		p.grid = GridMinutes()
	}
	return p.grid
}

// SealedIntervals 个股当天封在涨停价上的区间：逐笔段优先，缺失时用近似区间。
// 对应 Monitor.sealed_intervals。
//
// 注意：收盘集合竞价(14:57-15:00)会以涨停价成交，逐笔看不出「买一被吃掉」；
// 所以 L1 判定未封住(status != sealed)的个股，段尾统一截到 14:56，与收盘口径对齐。
func (m *Engine) SealedIntervals(r *Row) []PromoInterval {
	if r == nil {
		return nil
	}
	var ivs []PromoInterval
	if len(r.Segs) > 0 { // 逐笔段（行上的 _segs，apply_precise/夹具都写这个）
		ivs = make([]PromoInterval, 0, len(r.Segs))
		for _, s := range r.Segs {
			ivs = append(ivs, PromoInterval{A: HM(s.A), B: HM(s.B)})
		}
	} else {
		// seal_segments 文本：Python 是 `txt.replace('…', ' ').split()` —— **只按空白切**
		// （segs_text 也是 ' '.join，zt_monitor.py:2511），'…' 先换成空格；
		// 每一段必须正好是 HH:MM-HH:MM（partition('-') 后两侧都是 5 个字符）才收。
		txt := strings.ReplaceAll(r.SealSegments, "…", " ")
		for _, piece := range strings.Fields(txt) {
			a, b, sep := strings.Cut(piece, "-")
			if sep && len(a) == 5 && len(b) == 5 {
				ivs = append(ivs, PromoInterval{A: a, B: b})
			}
		}
		if len(ivs) == 0 {
			fs := r.FirstSeal // Python: r.get('first_seal') or '-'
			if fs == "" {
				fs = "-"
			}
			ft := r.FirstTouch
			if ft == "" {
				ft = "-"
			}
			switch {
			case r.Status == "sealed" && fs != "-" && fs != "":
				ivs = []PromoInterval{{A: HM(fs), B: "15:00"}} // 收盘仍封住 -> 近似封到收盘
			case r.Status == "touch" && ft != "-" && ft != "":
				// 炸板未回封 -> 只算触板到最近开板
				lo := HM(r.LastOpen)
				if lo == "" { // Python: self._hm(last_open) or self._hm(ft)（'-' 是真值，照搬）
					lo = HM(ft)
				}
				ivs = []PromoInterval{{A: HM(ft), B: lo}}
			}
		}
	}
	if r.Status != "sealed" {
		out := make([]PromoInterval, 0, len(ivs))
		for _, iv := range ivs {
			if iv.A <= "14:56" {
				b := iv.B
				if b > "14:56" {
					b = "14:56"
				}
				out = append(out, PromoInterval{A: iv.A, B: b})
			}
		}
		ivs = out
	}
	return ivs
}

// PromoPoint 曲线上的一个分钟点：{"t","zt","ok","tiers"}。
type PromoPoint struct {
	T     string
	ZT    int
	Ok    int
	Tiers map[string]int
}

func (pt PromoPoint) MarshalJSON() ([]byte, error) {
	tiers := pt.Tiers
	if tiers == nil {
		tiers = map[string]int{}
	}
	return json.Marshal(map[string]any{
		"t": pt.T, "zt": pt.ZT, "ok": pt.Ok, "tiers": tiers,
	})
}

// PromoLiveNow 曲线参数 live_now：Python 在 GUI 里传
// `None if mode == 'replay' else dt.datetime.now().strftime('%H:%M')`（zt_gui.py:310-312）。
//
// Go 版在引擎侧取自己的可注入时钟：replay/once（复盘、--once 单次快照）传空串（= Python 的 None）；
// 休市（MarketPhase ∉ auction/open/closed_auction）也传空 —— 这是**唯一一处刻意收紧**：
// Python 在盘后仍会把「现在」那个分钟塞进 live_seal，而那个分钟落在 242 点栅格之外，
// promo_curve_points 里 `idx.get(mm) is None` 就跳掉，242 个点一个都不会变，只是白脏了 live_seal。
func (m *Engine) PromoLiveNow() string {
	if m.Mode == "replay" || m.Mode == "once" {
		return ""
	}
	t := m.nowT()
	switch MarketPhase(t) {
	case "weekend", "pre", "break", "after":
		return ""
	}
	return t.Format("15:04")
}

// PromoCurvePoints 分钟级晋级率曲线：分母=昨日该档只数(固定)，分子=该分钟仍封住的只数。
// 对应 Monitor.promo_curve_points(live_now)。liveNow 传空串 = Python 的 None。
// 没算出昨日池（lastPromo 为 nil）时返回空切片（Python 返回 []）。
func (m *Engine) PromoCurvePoints(liveNow string) []PromoPoint {
	p := m.promo()
	res := p.lastPromo
	if res == nil {
		return []PromoPoint{}
	}
	grid := m.gridMinutes()
	idx := make(map[int]int, len(grid))
	for i, mm := range grid {
		idx[mm] = i
	}
	tiers := sortedTierKeys(res.Groups)
	tcnt := make(map[int][]int, len(tiers))
	for _, n := range tiers {
		tcnt[n] = make([]int, len(grid))
	}
	zt := make([]int, len(grid))
	nowM := -1
	if liveNow != "" {
		if v, ok := hm2MinStrict(liveNow); ok {
			nowM = v
		}
	}
	for _, r := range m.promoRows() {
		if r == nil {
			continue
		}
		mins := map[int]struct{}{}
		for _, iv := range m.SealedIntervals(r) {
			m0, ok0 := hm2MinStrict(iv.A)
			m1, ok1 := hm2MinStrict(iv.B)
			if !ok0 || !ok1 {
				continue // Python: except (TypeError, ValueError): continue
			}
			if m1 < m0 {
				m0, m1 = m1, m0
			}
			lo, hi := m0, m1
			if grid[0] > lo {
				lo = grid[0]
			}
			if grid[len(grid)-1] < hi {
				hi = grid[len(grid)-1]
			}
			for mm := lo; mm <= hi; mm++ {
				mins[mm] = struct{}{}
			}
		}
		if nowM >= 0 && r.Status == "sealed" {
			mins[nowM] = struct{}{}
			// live_seal.setdefault(r['code'], set()).add(now_m)
			s := p.liveSeal[r.Code]
			if s == nil {
				s = map[int]struct{}{}
				p.liveSeal[r.Code] = s
			}
			s[nowM] = struct{}{}
		}
		for mm := range p.liveSeal[r.Code] { // 实时观测过的分钟也算封住
			mins[mm] = struct{}{}
		}
		if len(mins) == 0 {
			continue
		}
		n, hasTier := res.TierOf[r.Code]
		for mm := range mins {
			i, ok := idx[mm]
			if !ok {
				continue
			}
			zt[i]++
			if hasTier {
				if arr, ok2 := tcnt[n]; ok2 {
					arr[i]++
				}
			}
		}
	}
	pts := make([]PromoPoint, 0, len(grid))
	for i, mm := range grid {
		tiersMap := make(map[string]int, len(tiers))
		sum := 0
		for _, n := range tiers {
			c := tcnt[n][i]
			sum += c
			tiersMap[itoa(n)] = c
		}
		pts = append(pts, PromoPoint{
			T:  fmt.Sprintf("%02d:%02d", mm/60, mm%60),
			ZT: zt[i], Ok: sum, Tiers: tiersMap,
		})
	}
	return pts
}
