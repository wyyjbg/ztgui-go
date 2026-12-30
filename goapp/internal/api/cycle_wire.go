package api

// cycle_wire.go —— 把 engine / blocks / tdx 适配到 internal/cycle 的五个小接口，
// 让 CycleSnapshot 与 Python 的 cycle_data() 走完全相同的取数口径：
//
//	交易日历 = 上证指数 000001 日K（engine.TradeCalendar）
//	涨停池   = 全市场日线自算池（engine.PoolBars，读 zt_pool_bars_cache.json）
//	板块指数 = 7709 0x052d（88 开头，带涨跌家数 up/down；本机 vipdoc 没有 .day，
//	           Python 的 block_kline 在这台机器上也是走在线 7709 这条路）
//	概念表   = 通达信板块文件 GN（269 个，顺序=文件顺序）
//	实时行   = 引擎当前输出行（辨识度 rank-1 模型用）
//	平均股价 = 880003 日K

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/cycle"
	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// cycleWiring 一次快照的取数依赖（五个接口一个实现）。
type cycleWiring struct {
	s         *EngineSource
	live      []map[string]any
	klineTTL  map[string][]cycle.Bar
	conceptOf map[string][]string
	st        cycleStat
}

// cycleStat 一次快照的**取数账**：每类数据调了几次、几次真打到站点、各花多久。
//
// 为什么要有它：周期相位/辨识度/情绪温度三页过去只有「要点几秒才出来」这个体感，
// 到底慢在哪一段（板块日K？涨停池？平均股价？）日志里一个字都没有，改好了也没法交代。
// 现在每轮快照收尾打一行，改前改后直接对数。计数用互斥锁保护：板块日K 已经允许并发取。
type cycleStat struct {
	mu        sync.Mutex
	klineCall int   // BlockKline 调用次数（含快照内 TTL 命中）
	klineNet  int   // 其中真打到 7709 的次数
	klineMs   int64 // 花在板块日K 上的总时间（含等锁）
	poolMs    int64 // 涨停池（含等全市场扫描）
	poolWait  bool  // 这次快照有没有同步等池扫描（wait=true 才会）
	poolReal  bool  // 而且**真的扫了**（不是从缓存 0.0 秒取回）——日志那句后缀只看这个
	avgCall   int
	avgNet    int // 其中真打到 7709 的次数（命中进程内 memo 时是 0）
	avgMs     int64
	calMs     int64
}

func (c *cycleStat) addKlineCall(nets int, ms int64) {
	c.mu.Lock()
	c.klineCall++
	c.klineNet += nets
	c.klineMs += ms
	c.mu.Unlock()
}

func (c *cycleStat) addPool(ms int64, wait bool) {
	c.mu.Lock()
	c.poolMs += ms
	c.poolWait = c.poolWait || wait
	// 「同步等扫描」这句后缀要说的是**真等了**：全市场 5,593 只一遍要几十秒到 240 秒墙钟，
	// 而命中缓存时 `Wait=true` 也会 0.0 秒返回。以前无条件挂这句，日志就成了误导
	// （2026-12-01 审计：现场每行都写「含同步等全市场扫描」，实际 0 请求）。
	c.poolReal = c.poolReal || (wait && ms >= 500)
	c.mu.Unlock()
}

func (c *cycleStat) addAvg(ms int64, net bool) {
	c.mu.Lock()
	c.avgCall++
	if net {
		c.avgNet++
	}
	c.avgMs += ms
	c.mu.Unlock()
}

func (c *cycleStat) addCal(ms int64) {
	c.mu.Lock()
	c.calMs += ms
	c.mu.Unlock()
}

// ---------------- PoolSource ----------------

func (w *cycleWiring) Calendar(count int) []string {
	t0 := time.Now()
	defer func() { w.st.addCal(time.Since(t0).Milliseconds()) }()
	// 交易日历用上证指数 000001。**必须按指数解包**：000001 每根也有 4 字节涨跌家数，
	// 而 tdx.Client.Bars 只在代码以 88 开头时自动按指数解；漏了就会解出 94045021 这种垃圾日期。
	// （走 TDXSource 时由 engine.IsIndexBarCode 判：market=1 的 000xxx 算指数 ✓）
	//
	// 复盘 §7-B6：以前每次快照都先自己打一条 0x052d 拿日历，失败了才回退到引擎那份
	// —— 而引擎那份 `m.Cal` 是**永久缓存**的，等于每快照白送一个请求。现在反过来：
	// 先吃引擎日历，只有它为空才真去取（取到后引擎也会缓存下来）。
	w.s.mu.Lock()
	eng := w.s.eng
	w.s.mu.Unlock()
	if eng != nil {
		if cal := eng.TradeCalendar(false, count); len(cal) > 0 {
			out := make([]string, 0, len(cal))
			for _, d := range cal {
				out = append(out, strconv.Itoa(d))
			}
			return out
		}
	}
	if count <= 0 {
		count = 60
	}
	raw, err := w.s.srcBars(1, "000001", 9, 0, count)
	if err == nil && len(raw) > 0 {
		out := make([]string, 0, len(raw))
		for _, b := range raw {
			if len(b.D) < 8 || !allDigits(b.D[:8]) {
				continue
			}
			out = append(out, b.D[:8])
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (w *cycleWiring) PoolBars(dates []string, count int, wait bool) (cycle.PoolByDate, bool) {
	t0 := time.Now()
	defer func() { w.st.addPool(time.Since(t0).Milliseconds(), wait) }()
	eng := w.s.engine()
	if eng == nil {
		return cycle.NewStrMap(), false
	}
	pm := eng.PoolBars(engine.PoolQuery{Dates: dates, Count: count, Wait: wait})
	out := cycle.NewStrMap()
	any := false
	for _, d := range dates { // 插入序 = dates 顺序（Python 里也是先按日期建键）
		one := cycle.NewStrMap()
		pool := pm[d]
		codes := make([]string, 0, len(pool))
		for c := range pool {
			codes = append(codes, c)
		}
		sort.Strings(codes) // attach_pool 的龙头 tie-break 按名字排，这里只要可复现
		for _, c := range codes {
			info := pool[c]
			if info == nil {
				continue
			}
			one.Set(c, cycle.PoolInfo{
				"lianban":       info.Lianban,
				"name":          info.Name,
				"n_day_n_board": info.NDayNBoard,
			})
		}
		if len(one.Keys) > 0 {
			any = true
		}
		out.Set(d, one)
	}
	return out, any
}

// ---------------- KlineSource ----------------

// cycleKlineRec 跨快照复用的概念日K（复盘 §7-B5）。
// 每 5 分钟一轮快照、前端还有个 30 秒的「8 分钟没更新就点一下」兜底，以前每次都要把
// 269 个概念各发一个 0x052d（≈271 请求/快照、估算 700 KB），而且**完全不落盘/不跨快照复用**。
// 现在：历史日/收盘后 → 永久复用（那部分数据不可变）；盘中 → 300 秒。
type cycleKlineRec struct {
	bars []cycle.Bar
	at   time.Time
}

func cycleKlineKey(concept string, days int) string { return concept + "|" + strconv.Itoa(days) }

// cycleKlineFreshFor 判断这份缓存能不能直接用：缓存末根已经是目标日，且目标日不是「今天」
// （或已经收盘）→ 永久；否则按 300 秒 TTL。
func (s *EngineSource) cycleKlineGet(key string, targetDay string) ([]cycle.Bar, bool) {
	s.cycleKMu.Lock()
	defer s.cycleKMu.Unlock()
	rec, ok := s.cycleKline[key]
	if !ok || len(rec.bars) == 0 {
		return nil, false
	}
	last := rec.bars[len(rec.bars)-1].D.String()
	immutable := targetDay != "" && last >= targetDay &&
		(targetDay != time.Now().Format("20060102") || time.Now().Format("15:04") >= "15:00")
	if immutable || time.Since(rec.at) < 300*time.Second {
		return rec.bars, true
	}
	return rec.bars, false
}

func (s *EngineSource) cycleKlinePut(key string, bars []cycle.Bar) {
	if len(bars) == 0 {
		return
	}
	s.cycleKMu.Lock()
	if s.cycleKline == nil {
		s.cycleKline = map[string]cycleKlineRec{}
	}
	s.cycleKline[key] = cycleKlineRec{bars: bars, at: time.Now()}
	s.cycleKMu.Unlock()
}

// markCycleKDirty 记一笔「这轮真的取到了新数据」，saveCycleKline 只在这种时候才写盘。
func (s *EngineSource) markCycleKDirty() {
	s.cycleKMu.Lock()
	s.cycleKDirty = true
	s.cycleKMu.Unlock()
}

// ResetCycleKline 清空概念日K 缓存（跨日/重连时调）。
func (s *EngineSource) ResetCycleKline() {
	s.cycleKMu.Lock()
	s.cycleKline = map[string]cycleKlineRec{}
	s.cycleKLoaded = false
	s.cycleKDirty = false
	s.cycleKMu.Unlock()
}

// ---------------- 板块指数日K 的**跨进程**缓存（cycle_bars_cache.json）----------------
//
// 为什么必须落盘：三页（相位/辨识度/温度）每轮快照要 269 个概念的 0x052d。进程内那层
// `cycleKline` 一重启就没了 ⇒ 每次启动都重新 269 发（2026-12-01 实测 8.1 s、约 700 KB），
// 而且它跟盯盘**共用同一条会话同一把锁**，这 8 秒里五档扫描全排在后面。
// 落盘之后：历史那部分不可变、一次都不用来；只有当日那根要追，改成「只取尾部 1~12 根」
// 再按日期拼回去 ⇒ 冷启动只追当日（≈269 个 count=1 的短包），收盘后干脆 0 个请求
// （`cycleKlineGet` 的 immutable 那条）。
const cycleBarsCacheFile = "cycle_bars_cache.json"

type cycleBarsFile struct {
	Saved string                 `json:"saved"`
	Bars  map[string][]cycle.Bar `json:"bars"`
}

func (s *EngineSource) cycleBarsPath() string {
	return filepath.Join(s.opts.CacheDir, cycleBarsCacheFile)
}

// loadCycleKlineOnce 第一次用到板块日K 时把落盘那份读回来（读 1 MB  JSON 是 10 ms 量级，
// 不值得为它开 goroutine；失败就当作没有缓存，行为退回改之前）。
func (s *EngineSource) loadCycleKlineOnce() {
	s.cycleKMu.Lock()
	defer s.cycleKMu.Unlock()
	if s.cycleKLoaded {
		return
	}
	s.cycleKLoaded = true
	raw, err := os.ReadFile(s.cycleBarsPath())
	if err != nil || len(raw) == 0 {
		return
	}
	var f cycleBarsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		s.logf("板块日K 缓存读不回（%s）：%v —— 这一轮按老办法全量取", cycleBarsCacheFile, err)
		return
	}
	at := time.Now()
	if t, terr := time.Parse(time.RFC3339, f.Saved); terr == nil {
		at = t
	}
	if s.cycleKline == nil {
		s.cycleKline = map[string]cycleKlineRec{}
	}
	n := 0
	for k, bars := range f.Bars {
		if len(bars) == 0 {
			continue
		}
		if _, ok := s.cycleKline[k]; ok {
			continue // 内存里那份更新（可能已经追过当日），不要被盘上的旧的顶掉
		}
		s.cycleKline[k] = cycleKlineRec{bars: bars, at: at}
		n++
	}
	s.logf("板块日K 缓存：读回 %d 个概念（盘上存于 %s）——当日那根只追尾部", n, f.Saved)
}

// saveCycleKline 落盘。只在真的取过新数据时才写（每 5 分钟白写 1 MB 没必要）。
func (s *EngineSource) saveCycleKline() {
	s.cycleKMu.Lock()
	if !s.cycleKDirty || len(s.cycleKline) == 0 {
		s.cycleKMu.Unlock()
		return
	}
	f := cycleBarsFile{Saved: time.Now().Format(time.RFC3339), Bars: map[string][]cycle.Bar{}}
	for k, rec := range s.cycleKline {
		f.Bars[k] = rec.bars
	}
	s.cycleKDirty = false
	body, err := json.MarshalIndent(&f, "", " ")
	s.cycleKMu.Unlock()
	if err != nil {
		s.logf("板块日K 缓存序列化失败：%v", err)
		return
	}
	// **先写 .tmp 再改名**（复盘 §10.5 纪律①：所有落盘都走 tmp→rename）。
	// 这份文件实测 3.8 MB：裸 WriteFile 被杀在中间 ⇒ 下次读不回 ⇒ 日志「按老办法全量取」⇒
	// 白打 269 个板块日K 请求（2026-12-01 审计点出来的）。
	path := s.cycleBarsPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		s.logf("板块日K 缓存落盘失败（写 %s）：%v", cycleBarsCacheFile, err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		s.logf("板块日K 缓存换名失败（%s → %s）：%v —— 上一份还在，没用坏文件覆盖", tmp, cycleBarsCacheFile, err)
		os.Remove(tmp)
	}
}

// cycleTailPlan 有旧缓存时该追几根。count=0 = 不用追（旧序列已覆盖到 target 之后）。
//
// 当日那根用 count=1 顶掉（0x052d 的 start=0 就是最后一根）；跨了几天就追 12 根
// （≈8 个交易日，够覆盖一个长假），追回来按日期拼，多余的旧根自然留在前面。
func cycleTailPlan(cached []cycle.Bar, target string, days int) int {
	if len(cached) == 0 || target == "" {
		return 0
	}
	last := cached[len(cached)-1].D.String()
	switch {
	case last == target:
		return 1
	case last < target:
		if days > 0 && days < 12 {
			return days
		}
		return 12
	default:
		return 0
	}
}

// mergeCycleBars 按日期合并（后来的覆盖先来的），结果按日期升序。
func mergeCycleBars(cached, fetched []cycle.Bar) []cycle.Bar {
	byDate := make(map[string]cycle.Bar, len(cached)+len(fetched))
	for _, b := range cached {
		byDate[b.D.String()] = b
	}
	for _, b := range fetched {
		byDate[b.D.String()] = b
	}
	keys := make([]string, 0, len(byDate))
	for d := range byDate {
		keys = append(keys, d)
	}
	sort.Strings(keys)
	out := make([]cycle.Bar, 0, len(keys))
	for _, d := range keys {
		out = append(out, byDate[d])
	}
	return out
}

// toCycleBars 把站点的 0x052d 记录转成 cycle.Bar（指数解包那 4 个涨跌家数字节已在里面）。
func toCycleBars(raw []tdx.Bar) []cycle.Bar {
	out := make([]cycle.Bar, 0, len(raw))
	for _, b := range raw {
		up, down := float64(b.Up), float64(b.Down)
		out = append(out, cycle.Bar{
			D: jsonNum(b.D), O: jsonNum(b.O), H: b.H, L: jsonNum(b.L), C: b.C,
			V: jsonNum(b.Vol), A: b.Amount, Up: &up, Down: &down,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].D.String() < out[j].D.String() })
	return out
}

func (w *cycleWiring) BlockKline(concept string, days int) []cycle.Bar {
	if v, ok := w.klineTTL[concept]; ok {
		return v
	}
	t0 := time.Now()
	nets := 0
	defer func() { w.st.addKlineCall(nets, time.Since(t0).Milliseconds()) }()
	w.s.mu.Lock()
	cli := w.s.cli
	s := w.s
	eng := w.s.eng
	w.s.mu.Unlock()
	key := cycleKlineKey(concept, days)
	target := ""
	if eng != nil {
		target = eng.Opts.Date
	}
	s.loadCycleKlineOnce() // 进程第一次用到板块日K：先把盘上那份读回来
	cached, freshHit := s.cycleKlineGet(key, target)
	if freshHit {
		w.klineTTL[concept] = cached
		return cached
	}
	code := s.indexOfConcept(concept)
	if cli == nil || code == "" {
		return nil
	}
	if days <= 0 {
		days = 60
	}
	// 有旧序列 → **只追缺的那几根**：当日那根顶掉，跨了几天就追 12 根。
	// 一轮快照 269 个概念 × 85 根 = 8.1 秒 + 约 700 KB，而这些根里只有今天那根会变。
	if count := cycleTailPlan(cached, target, days); count > 0 {
		nets = 1
		raw, err := s.srcBars(1, code, 9, 0, count)
		if err == nil && len(raw) > 0 {
			merged := mergeCycleBars(cached, toCycleBars(raw))
			w.klineTTL[concept] = merged
			s.cycleKlinePut(key, merged)
			s.markCycleKDirty()
			return merged
		}
		// 追不动（站点没给/超时）就用旧的那份：宁可当日那一格旧一点，别让整行空掉。
		w.klineTTL[concept] = cached
		return cached
	}
	if len(cached) > 0 {
		// 复盘一个过去的日期：旧序列已覆盖到它之后，一个请求都不用发。
		w.klineTTL[concept] = cached
		return cached
	}
	nets = 1
	raw, err := s.srcBars(1, code, 9, 0, days)
	if err != nil || len(raw) == 0 {
		if cached, _ := s.cycleKlineGet(key, target); len(cached) > 0 {
			// 站点这会儿没给：宁可用稍旧的缓存，也别让这一行整段空掉
			w.klineTTL[concept] = cached
			return cached
		}
		return nil
	}
	out := toCycleBars(raw)
	w.klineTTL[concept] = out
	s.cycleKlinePut(key, out)
	s.markCycleKDirty()
	return out
}

// ---------------- ConceptSource ----------------

func (w *cycleWiring) Names() []string {
	w.s.mu.Lock()
	data := w.s.universe()
	w.s.mu.Unlock()
	if data == nil {
		return nil
	}
	if lst := data.Order["GN"]; len(lst) > 0 {
		return lst
	}
	names := make([]string, 0, len(data.Blocks["GN"]))
	for k := range data.Blocks["GN"] {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

func (w *cycleWiring) Members(name string) any {
	w.s.mu.Lock()
	data := w.s.universe()
	w.s.mu.Unlock()
	if data == nil {
		return 0
	}
	if m, ok := data.Blocks["GN"][name]; ok && m.Count != "" {
		return m.Count // Python 里就是字符串，attach_pool 会 int()
	}
	return len(data.ConceptMembers[name])
}

func (w *cycleWiring) IndexOf(name string) string {
	w.s.mu.Lock()
	data := w.s.universe()
	w.s.mu.Unlock()
	if data == nil {
		return ""
	}
	return data.Blocks["GN"][name].Index
}

func (w *cycleWiring) ConceptsOf(code string) []string {
	if w.conceptOf == nil {
		w.s.mu.Lock()
		data := w.s.universe()
		w.s.mu.Unlock()
		m := map[string][]string{}
		if data != nil {
			for k, v := range data.Map["GN"] {
				m[k] = v
			}
		}
		w.conceptOf = m
	}
	return w.conceptOf[code]
}

// ---------------- LiveSource / AvgSource ----------------

func (w *cycleWiring) LiveRows() []map[string]any {
	// 冷缓存算周期可能跨过首轮扫描，算辨识度时再看一次已发布的行。
	if len(w.live) == 0 {
		w.live = w.s.Rows()
	}
	return w.live
}

func (w *cycleWiring) StockName(code string) string {
	eng := w.s.engine()
	if eng == nil {
		return ""
	}
	mkt := engine.MarketOf(code)
	if v, ok := eng.CodeTable[code]; ok {
		mkt = v
	}
	return eng.Names.Get(mkt, code)
}

func (w *cycleWiring) AvgBars(count int) []map[string]any {
	t0 := time.Now()
	if count <= 0 {
		count = 65
	}
	s := w.s
	date := s.effectiveDate()
	key := "1|880003|" + strconv.Itoa(count) + "|" + date
	// **880003 平均股价以前一趟都不省**（2026-12-01 审计：12-01 全天 32 趟快照 = 32 个站点请求，
	// 收盘后每趟内容完全相同）。板块日K 那套闸门搬到这里：当日 && 未收盘 → 300 秒；
	// 收盘后 / 复盘日期 → 永久（与 `cycleKline`、`poolImmutable` 同一个「当日已定盘」判据）。
	// 口径不动：仍是 `srcBars(1,"880003",9,0,count)`，count 由调用方（len(dates)+5）决定，
	// 键里带 count ⇒ 换天数一定会重取。
	s.mu.Lock()
	memo, at, memoKey := s.avgMemo, s.avgMemoAt, s.avgMemoKey
	s.mu.Unlock()
	imm := cycleDayImmutable(date)
	if len(memo) > 0 && memoKey == key && (imm || time.Since(at) < 300*time.Second) {
		w.st.addAvg(time.Since(t0).Milliseconds(), false)
		return memo
	}
	// 走 TDXSource 的同一把锁（复盘 §7-C2）：以前这里裸用 s.cli，会和扫描循环的五档串包。
	raw, err := w.s.srcBars(1, "880003", 9, 0, count)
	w.st.addAvg(time.Since(t0).Milliseconds(), err == nil && len(raw) > 0)
	if err != nil || len(raw) == 0 {
		// 同一目标日允许保留已读到的指数，不把空结果写成盘后终值。
		if memoKey == key {
			return memo
		}
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, b := range raw {
		d := 0
		fmt.Sscanf(b.D, "%d", &d)
		out = append(out, map[string]any{"d": d, "o": b.O, "h": b.H, "l": b.L, "c": b.C,
			"a": b.Amount, "v": b.Vol})
	}
	s.mu.Lock()
	s.avgMemo, s.avgMemoAt, s.avgMemoKey = out, time.Now(), key
	s.mu.Unlock()
	return out
}

// effectiveDate 后端「当日」的**真实**来源：`--date` 钉住时用 opts.Date；没钉时 opts.Date
// 一直是空串（只在"今天不是交易日"时才回退填一次），真正每轮被 roll 的是 `eng.Opts.Date`。
// 2026-12-01 审计：快照 memo 的比对写的是 `s.opts.Date` ⇒ 生产里恒为空 ⇒ **32 趟快照一次都没复用**
// （每趟白重算 269 个概念的查表 + 打一次 880003）。
func (s *EngineSource) effectiveDate() string {
	s.mu.Lock()
	date := s.opts.Date
	s.mu.Unlock()
	if date != "" {
		return date
	}
	if eng := s.engine(); eng != nil && eng.Opts.Date != "" {
		return eng.Opts.Date
	}
	return time.Now().Format("20060102")
}

// cycleDayImmutable 这一天的日线/池数据是否已定盘：不是今天（复盘或跨日）或者钟点过了收盘
// （15:05，与 `engine.poolImmutable` 同一条线）就算定盘。交易时段内的竞价/尾盘仍按 TTL 重取。
func cycleDayImmutable(date string) bool {
	return cycleDayImmutableAt(time.Now(), date)
}

// cycleDayImmutableAt 同一个判据、钟点由调用方给（用例要能钉两侧；界面侧传 s.nowT()）。
// 写成一条函数的理由：这条"当日已定盘"的线现在至少四处要用（板块日K、880003、88 指数日K、
// 东财定时），散成四个 if 迟早分叉（现场已经出现过 15:00/15:05 两套线打架）。
func cycleDayImmutableAt(now time.Time, date string) bool {
	if date != "" && date != now.Format("20060102") {
		return true
	}
	hm := now.Format("15:04")
	return hm >= "15:05" || hm < "09:15"
}

// ---------------- 对外入口 ----------------

// engine 取引擎（可能为 nil，调用方要判空）。
func (s *EngineSource) engine() *engine.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eng
}

// indexOfConcept 概念名 → 板块指数代码（880xxx）。
func (s *EngineSource) indexOfConcept(name string) string {
	s.mu.Lock()
	data := s.universe()
	s.mu.Unlock()
	if data == nil {
		return ""
	}
	return data.Blocks["GN"][name].Index
}

func (s *EngineSource) newWiring() *cycleWiring {
	return &cycleWiring{s: s, live: s.Rows(), klineTTL: map[string][]cycle.Bar{}}
}

func (s *EngineSource) progressNow() float64 {
	if engine.IsTradingTime(time.Now()) {
		return cycle.SessionProgress(time.Now())
	}
	return 1.0
}

// CycleSnapshot 板块情绪周期快照（API.md §3 的完整返回）。
func (s *EngineSource) CycleSnapshot(days int, minStrength float64) map[string]any {
	return s.cycleSnapshot(days, minStrength, false)
}

// cycleSnapshotMemoTTL 同一份快照在这么短的时间窗内直接复用。
//
// 为什么要它：界面是**按页签**取周期快照的（相位/辨识度/温度各自点开才算一次），
// 三个页签来回切就是连着三次同样的取数；后端自己那趟泵也算过一遍。
// 有了这层 memo，切页签基本 0 请求。60 秒这个窗比界面的闸门(cycleTTL)短一个量级，
// 不会让三页看到比「5 分钟一算」的常规节奏更旧的数据。
const cycleSnapshotMemoTTL = 60 * time.Second

// NativeAverage 让情绪温度页先拿到平均股价，不必等待涨停池全市场扫描。
func NativeAverage(a *App) []map[string]any {
	if s, ok := a.src.(*EngineSource); ok {
		return (&cycleWiring{s: s}).AvgBars(65)
	}
	return nil
}

// NativeCycle 只消费已发布的行情。扫描尚在启动时同样禁止预跑。
func NativeCycle(a *App, days int) map[string]any {
	if s, ok := a.src.(*EngineSource); ok {
		return s.cycleSnapshot(days, 0, true)
	}
	return a.CycleSnapshot(days, 0)
}

// cycleSnapshot 真正的实现。`skipPreheat=true` 用于**开屏那一趟**：不为了辨识度去预跑
// 一轮全市场五档（那是十几秒），这一趟只出 相位/温度/平均股价，辨识度留空，
// 等第一轮行情到手后照常补上。CLI 的 `--cycle` 走的是上面那个入口，行为不变。
func (s *EngineSource) cycleSnapshot(days int, minStrength float64, skipPreheat bool) map[string]any {
	if days <= 0 {
		days = 20
	}
	// 主循环和界面可同时请求同一份周期数据，只让一方触发全市场扫描。
	s.cycleComputeMu.Lock()
	defer s.cycleComputeMu.Unlock()
	t0 := time.Now()
	// memo：只有在「同一交易日」「那份里辨识度算过（不是开屏那趟的空壳）」时才复用。
	// 交易日比对用 effectiveDate()，不是 opts.Date（没传 --date 时它是空串 ⇒ 生产里从来没命中过）。
	s.mu.Lock()
	memo, memoAt, memoOK := s.lastCycleOut, s.lastCycleOutAt, s.lastCycleIdent && s.lastCycleDays == days && s.lastCycleStrength == minStrength
	s.mu.Unlock()
	if memoOK && memo != nil && time.Since(memoAt) < cycleSnapshotMemoTTL &&
		strOf(memo["date"]) == s.effectiveDate() {
		s.logf("周期快照：复用 %s 前那一份（相位/辨识度/温度同一份数据，不再重取）",
			time.Since(memoAt).Round(time.Second))
		return memo
	}
	eng := s.engine()
	empty := map[string]any{"rows": []any{}, "obs": []any{},
		"identity": map[string]any{}, "temp": []any{}, "avg": []any{}}
	if eng == nil {
		empty["error"] = "引擎未启动"
		return empty
	}
	w := s.newWiring()
	if len(w.live) == 0 {
		if skipPreheat || s.scanLoopRunning() {
			s.logf("还没跑过行情：这一趟只算相位/温度（辨识度的候选池要行情行，第一轮跑完自动补）")
		} else {
			// 与 Python cycle_report 的行为一致：先跑一轮行情，否则辨识度的候选池是空的
			s.logf("还没跑过行情：先扫一轮再算辨识度")
			if err := s.doRound("full"); err != nil {
				s.logf("预热一轮失败（相位表仍会算）：%v", err)
			}
			w.live = s.Rows()
		}
	}
	prog := s.progressNow()
	res := cycle.CycleData(&cycle.Deps{Pool: w, Kline: w, Concepts: w, Live: w, Avg: w},
		cycle.Options{Days: days, AllConcepts: true, TempDays: 60, MinStrength: minStrength,
			Today: eng.Opts.Date, Progress: &prog})
	if res == nil {
		empty["error"] = "周期计算没有产出"
		return empty
	}
	out := map[string]any{
		"date": res.Date, "days": res.Days, "rows": res.Rows, "obs": res.Obs,
		"identity": res.Identity, "temp": res.Temp, "avg": res.Avg,
	}
	if res.Err != "" {
		out["error"] = res.Err
		s.logf("周期计算：%s", res.Err)
	}
	// 每轮快照打一行**取数账**：三页（相位/辨识度/温度）过去只有「几秒才出来」的体感，
	// 慢在哪一段没有任何凭据。这行把 板块日K / 涨停池 / 平均股价 / 日历 四段的
	// 次数与耗时摊开，改前改后能直接对数（板块日K 的「真打站点」那条尤其关键：
	// 命中缓存时它应该是 0）。每 5 分钟一行，日志页顶得住，值这个钱。
	{
		w.st.mu.Lock()
		acct := fmt.Sprintf("板块日K 调 %d 次（打站点 %d）%.1f s｜涨停池 %.1f s%s｜平均股价 调 %d 次（打站点 %d）%d ms｜日历 %d ms",
			w.st.klineCall, w.st.klineNet, float64(w.st.klineMs)/1000,
			float64(w.st.poolMs)/1000,
			map[bool]string{true: "（含同步等全市场扫描）", false: ""}[w.st.poolReal],
			w.st.avgCall, w.st.avgNet, w.st.avgMs, w.st.calMs)
		w.st.mu.Unlock()
		s.logf("周期快照完成 %s：%d 个概念、观察名单 %d 个、辨识度 %d 个，用时 %.1f s｜%s",
			res.Date, len(res.Rows), len(res.Obs), len(res.Identity),
			time.Since(t0).Seconds(), acct)
	}
	if s.cfg.Debug {
		nMatch := 0
		for _, r := range w.live {
			code, _ := r["code"].(string)
			if code != "" && len(w.ConceptsOf(code)) > 0 {
				nMatch++
			}
		}
		s.logf("辨识度输入：live_rows=%d 其中带概念=%d；obs=%d；identity=%d",
			len(w.live), nMatch, len(res.Obs), len(res.Identity))
		for code := range w.conceptOf {
			s.logf("概念表样本：%s → %v", code, w.conceptOf[code])
			break
		}
	breakIt:
		for _, r := range w.live {
			s.logf("实时行样本：%v keys=%d", r["code"], len(r))
			break breakIt
		}
	}
	// （以前这里另走一条 s.App.Log 的「周期快照完成」短句，和上面那行重复，删掉：
	//   logf 本来就同时进日志页与 ztgui.log。）
	if s.cfg.Emit != nil {
		s.cfg.Emit("cycle:snapshot", out)
	}
	s.saveCycleKline() // 这轮真取过板块日K 才写盘（下一进程启动就不用再发那 269 个包）
	// memo 只存**算过辨识度**的那份（有行情行）；开屏那趟是空壳，复用它会让辨识度页一直空着。
	if len(w.live) > 0 && len(res.Avg) > 0 && res.Err == "" {
		s.mu.Lock()
		s.lastCycleOut, s.lastCycleOutAt, s.lastCycleIdent = out, time.Now(), true
		s.lastCycleDays, s.lastCycleStrength = days, minStrength
		s.mu.Unlock()
	}
	return out
}

// CycleExplain 单个概念的逐日相位与证据（调阈值用，对应 --cycle-explain）。
func (s *EngineSource) CycleExplain(concept string, days int) map[string]any {
	eng := s.engine()
	if eng == nil || concept == "" {
		return map[string]any{"error": "引擎未启动或概念名为空"}
	}
	if days <= 0 {
		days = 20
	}
	w := s.newWiring()
	prog := s.progressNow()
	bars := w.BlockKline(concept, days+40)
	if len(bars) == 0 {
		return map[string]any{"error": "取不到板块指数日K：" + concept}
	}
	cal := w.Calendar(days + 10)
	dates := cal
	if len(dates) > days {
		dates = dates[len(dates)-days:]
	}
	byDate := map[string]int{}
	for i, b := range bars {
		byDate[b.D.String()] = i
	}
	series := make([]*cycle.Row, 0, len(dates))
	today := eng.Opts.Date
	for _, d := range dates {
		row := cycle.NewRow()
		n, _ := strconv.ParseInt(d, 10, 64)
		row.Set("date", n)
		if i, ok := byDate[d]; ok {
			row.Set("idx", cycle.IndexMetrics(bars, i, 20, prog))
		} else {
			row.Set("idx", cycle.NewIdx())
		}
		row.Set("provisional", d == today && prog < 0.99)
		series = append(series, row)
	}
	pool, _ := w.PoolBars(dates, cycle.PoolCount, false)
	cycle.AttachPool(series, pool, concept, w.conceptOfMap(), nil, w.Members(concept))
	cfg := cycle.ResolveCfg(nil)
	phases := cycle.Classify(series, cfg)
	return map[string]any{
		"concept": concept, "index": s.indexOfConcept(concept),
		"members": w.Members(concept), "series": series, "phases": phases,
		"table": cycle.PhaseTable(series, phases),
	}
}

// conceptOfMap 代码 → 概念名列表（AttachPool 要 map，不是接口）。
func (w *cycleWiring) conceptOfMap() map[string][]string {
	if w.conceptOf != nil {
		return w.conceptOf
	}
	w.s.mu.Lock()
	data := w.s.universe()
	w.s.mu.Unlock()
	m := map[string][]string{}
	if data != nil {
		for k, v := range data.Map["GN"] {
			m[k] = v
		}
	}
	w.conceptOf = m
	return m
}

// CalendarFor 暴露交易日历（--cycle -v 排查用）。
func (s *EngineSource) CalendarFor(count int) []string {
	w := s.newWiring()
	return w.Calendar(count)
}

// CycleSummary 算一次周期并只回计数（CLI 自检 / 与 Python 对齐口径用）。
func (s *EngineSource) CycleSummary(days int) map[string]any {
	res := s.CycleSnapshot(days, 0)
	out := map[string]any{"date": res["date"], "days": res["days"], "error": res["error"]}
	phases := map[string]int{}
	if rows, ok := res["rows"].([]*cycle.Row); ok {
		out["n_rows"] = len(rows)
		for _, r := range rows {
			p, _ := r.Get("phase").(string)
			if p == "" {
				p = "S0"
			}
			phases[p]++
		}
		div := 0
		for _, r := range rows {
			if v, _ := r.Get("divergent").(bool); v {
				div++
			}
		}
		out["divergent"] = div
	}
	if obs, ok := res["obs"].([]*cycle.Row); ok {
		out["n_obs"] = len(obs)
	}
	if idn, ok := res["identity"].(map[string]map[string][]*cycle.Identity); ok {
		out["n_identity"] = len(idn)
	}
	if tmp, ok := res["temp"].([]*cycle.Row); ok {
		out["n_temp"] = len(tmp)
		if len(tmp) > 0 {
			last := tmp[len(tmp)-1]
			out["temp_last"] = last.Get("temp")
			out["temp_label"] = last.Get("label")
		}
	}
	if avg, ok := res["avg"].([]map[string]any); ok {
		out["n_avg"] = len(avg)
	}
	out["phases"] = phases
	return out
}

// CycleThresholds 当前周期参数（前端阈值面板直接读）。
func (s *EngineSource) CycleThresholds() map[string]any {
	out := map[string]any{}
	for k, v := range cycle.Defaults {
		out[k] = v
	}
	return out
}

// SetCycleThreshold 改一个参数（进程级，下一轮生效）。
func (s *EngineSource) SetCycleThreshold(key string, value float64) {
	if _, ok := cycle.Defaults[key]; !ok {
		return
	}
	cycle.Defaults[key] = value
	if s.App != nil {
		s.App.Log("warn", fmt.Sprintf("周期参数 %s 改为 %v", key, value))
	}
}

// jsonNum 把标量转成 json.Number（cycle.Bar 用它保留 Python 那样的十进制写法）。
func jsonNum(v any) json.Number {
	switch x := v.(type) {
	case string:
		return json.Number(x)
	case float64:
		return json.Number(strconv.FormatFloat(x, 'g', -1, 64))
	case int:
		return json.Number(strconv.Itoa(x))
	case int64:
		return json.Number(strconv.FormatInt(x, 10))
	case json.Number:
		return x
	}
	return json.Number("0")
}

var _ = blocks.BlockFile // 保持 blocks 引用（占位说明用）
