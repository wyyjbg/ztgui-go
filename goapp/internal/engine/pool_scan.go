package engine

// ---------------------------------------------------------------------------
// pool_scan.go —— 全市场日线涨停池：**能并行、能续扫**（2026-12-01）
//
// 现场：界面长期写「晋级率：取不到上一交易日涨停池」，晋级率曲线整页空白。
// 拆到取数这一层才看清（`--probe-minute promo`，见 api/promo_probe.go）：
// 昨日涨停池要拿**全市场 5,593 只**各问一次 0x052d 日线（bars.go:505 MarketZTPool），
// 而这条路径上有两处叠在一起的死结：
//
//  1. **只有一条会话**：`MarketZTPool` 串行 threads=1（bars.go:511 的说明），
//     `Options.PoolThreads`（默认 4）存下了却没人用；这条串行扫描还和盯盘扫描抢
//     `TDXSource` 的同一把锁 ⇒ 每只票的实际间隔远大于空闲时的十几毫秒。
//  2. **一遍扫不完就整份丢掉**：墙钟 `--pool-wall`（默认 240 秒）到点标 `partial`，
//     而 runPool 只在 `!meta.Partial` 时才写 poolCache（monitor.go:1878）
//     ⇒ 部分结果连内存都不留，下一遍从第一只重新开始，**永远到不了终点**；
//     又因为池子空 ⇒ `any` 为假 ⇒ 连 `zt_pool_bars_cache.json` 都不会写（monitor.go:1890）。
//     本机今天根本没有这个缓存文件，就是这个死循环的证据。
//
// 这一层把两条都解开，且**不改任何判定口径**（`MarketZTPool`/`absorbPool`/
// `LianbanFromBars` 一个字没动，对拍仍然走它们）：
//   - 并行：`PoolDial` 给每个分片各拨一条独立会话（Python 的 workers>1 就是这个形状）；
//   - 续扫：每只**问过就算问过**（`poolProg.scanned`），部分结果留在内存里，
//     下一遍只扫剩下的；**只有扫完整市场那一天才算数**（照旧不发布半份分母 ——
//     半份分母算出来的晋级率是错数，比空白更坏）。
//   - 续扫的账**也落盘**（`zt_pool_scan_state.json`，Go 侧自己的一份，见 cache.go）：
//     2026-12-01 现场六次启动就从零重扫六遍 5,593 只日线（每遍 240 秒站点时间），
//     而且这 240 秒正好压在开盘最忙的时候，把第一轮盯盘从 ~70 秒顶到 112 秒。
// ---------------------------------------------------------------------------

import (
	"strconv"
	"strings"
	"sync"
)

// poolProgRec 一组日期（通常就是「上一交易日」那一天）的续扫进度。
type poolProgRec struct {
	dates   []string
	scanned map[string]struct{}                // 已经取过日线的代码（不再重问）
	got     map[string]map[string]*LianbanInfo // 日期 -> 代码 -> 条目（累计的部分池）
	passes  int                                // 这是第几遍
	started float64                            // 第一遍开始的秒表
	resumed bool                               // 这份进度是从 zt_pool_scan_state.json 读回来的（只报一次日志）
}

// poolShardOut 一个分片（一条会话）这一遍的结果。
type poolShardOut struct {
	got   map[string]map[string]*LianbanInfo
	done  []string // 这一遍**答上了**的代码（没日线的也算答上：重问多半还是没有）
	retry []string // 请求**失败**的代码（会话/站点问题）：下一遍要重问
	meta  PoolMeta
}

// poolShard 在**自己那条会话**上扫一串代码。判定逻辑与 MarketZTPool 的循环体一致
// （同样的 wall 判断、同样的 absorbPool/LianbanFromBars），差别只有两处：
//   - 会话是分片自己的（不抢主会话那把锁）；
//   - 把「答上了哪些」和「哪些是请求失败」分开交回去 —— 续扫只该记住答上的那些，
//     失败的那些如果也标成「问过」，池子就会永远缺这几只（少几只 = 分母错，比空白更坏）。
func (m *Engine) poolShard(sh []CodeMkt, dates []string, src Source,
	count, gap, window int, wall float64) poolShardOut {
	out := make(map[string]map[string]*LianbanInfo, len(dates))
	for _, d := range dates {
		out[d] = map[string]*LianbanInfo{}
	}
	res := poolShardOut{got: out, meta: PoolMeta{Codes: len(sh), Threads: 1}}
	if src == nil {
		res.meta.Err = "no-source"
		for _, p := range sh {
			res.retry = append(res.retry, p.Code)
		}
		return res
	}
	if count <= 0 {
		count = PoolCount
	}
	t0 := nowSec()
	for _, p := range sh {
		if m.poolStop.Load() || nowSec()-t0 > wall {
			res.meta.Partial = true
			break
		}
		// 与 FetchBars 同一发请求（category=9、不翻页），只是把错误留下来。
		raw, ferr := src.Bars(p.Mkt, p.Code, 9, 0, count)
		var bars []Bar
		if ferr == nil {
			bars = NormBars(raw)
		}
		absorbPool(p.Code, p.Mkt, bars, dates, out, m.Names, gap, window, &res.meta)
		if ferr != nil {
			res.retry = append(res.retry, p.Code)
			if res.meta.Err == "" {
				res.meta.Err = ferr.Error()
			}
			continue
		}
		res.done = append(res.done, p.Code)
	}
	res.meta.Seconds = tdxRound(nowSec() - t0)
	return res
}

// tdxRound 单独抽出来，避免这个文件为了一个取整去引 tdx 包（bars.go 那边已经引了）。
func tdxRound(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

// poolInflightRec **正在跑**的那一遍全市场池扫描的覆盖范围。
// 另一条请求（典型就是晋级率要的 `[prev]`）在起第二遍 5,593 只之前要先问它：
// 这一遍会不会把我要的那些天一起带出来？会，就别再扫一遍（见 monitor.go::poolCoveredElsewhere）。
type poolInflightRec struct {
	dates map[string]struct{}
	last  string // 覆盖集里最靠后的一天（算"回看窗装不装得下"的锚）
	count int    // 这一遍每只票取多少根日线
}

// regPoolInflight / unregPoolInflight 登记与销账（都在 poolMu 里，别碰 poolProg：
// 那张 map 由 poolScanMu 护着，跨 goroutine 读它就是 concurrent map writes）。
func (m *Engine) regPoolInflight(rec poolInflightRec) {
	m.poolMu.Lock()
	m.poolInflight = append(m.poolInflight, rec)
	m.poolMu.Unlock()
}

func (m *Engine) unregPoolInflight(rec poolInflightRec) {
	m.poolMu.Lock()
	for i, r := range m.poolInflight {
		if r.last == rec.last && r.count == rec.count && len(r.dates) == len(rec.dates) {
			m.poolInflight = append(m.poolInflight[:i], m.poolInflight[i+1:]...)
			break
		}
	}
	m.poolMu.Unlock()
}

// newPoolInflight 从日期串造一份登记（日期是 YYYYMMDD，字典序=时间序）。
func newPoolInflight(dates []string, count int) poolInflightRec {
	rec := poolInflightRec{dates: make(map[string]struct{}, len(dates)), count: count}
	for i, d := range dates {
		rec.dates[d] = struct{}{}
		if i == 0 || d > rec.last {
			rec.last = d
		}
	}
	return rec
}

// poolCoveredElsewhere 「这些日期已经有另一遍更大的扫描会一起带出来」⇒ 不用再起第二遍。
//
// 判据（**口径安全**是第一位，不是"看起来重复就不扫"）：
//  1. 那一遍的日期集覆盖本次要扫的每一天；
//  2. 两边根数都够把那一天的 `N天M板` 回看窗完整装下：
//     `min(那遍.count, 本次.count) >= 交易日间隔 + PoolWindow + 1`。
//     这条不是摆设：cycle 用 `max(POOL_COUNT, len(dates)+14)`=74、promo 用 `POOL_COUNT`=45，
//     **两个数都是 Python 口径**（time.go:15、cycle/data.go:164-168）。只有回看窗已经装满的那些天，
//     两份结果才**必然相同**（`prev` 那天：45 根与 74 根都够 30 个交易日的窗 ⇒ 一样）；
//     而 55 个交易日之前那天，45 根根本回看不满 ⇒ 拿 74 根的结果顶替就是改口径 ⇒ 不省。
//  3. 日历取不到（`m.Cal` 空或日期不在日历里）⇒ **不省**：宁可多扫一遍，
//     也绝不给半份或错口径的分母（半份分母算出来的晋级率是错数，比空白更坏）。
func (m *Engine) poolCoveredElsewhere(dates []string, want int) bool {
	if want <= 0 {
		want = m.Opts.PoolCount
		if want <= 0 {
			want = PoolCount
		}
	}
	m.poolMu.Lock()
	inflight := make([]poolInflightRec, len(m.poolInflight))
	copy(inflight, m.poolInflight)
	m.poolMu.Unlock()
	for _, rec := range inflight {
		ok := true
		for _, d := range dates {
			if _, has := rec.dates[d]; !has {
				ok = false
				break
			}
			dist := m.calDist(d, rec.last)
			if dist < 0 || rec.count < dist+PoolWindow+1 || want < dist+PoolWindow+1 {
				ok = false // 回看窗没装满：这两份结果不保证一样，不能顶替
				break
			}
		}
		if ok {
			if m.poolShareNoted == nil {
				m.poolShareNoted = map[string]bool{}
			}
			key := strings.Join(dates, ",")
			if !m.poolShareNoted[key] {
				m.poolShareNoted[key] = true
				m.note("涨停池：%d 天（最靠后 %s）已经在另一遍扫描里（那遍每只 %d 根、回看窗够），"+
					"不再起第二遍 5,593 只；这一轮先用已缓存的，扫完自然就有了",
					len(dates), rec.last, rec.count)
			}
			return true
		}
	}
	return false
}

// calDist 两个日期之间差几个交易日（日历里没有就返回 -1，调用方按"不省"处理）。
func (m *Engine) calDist(a, b string) int {
	cal := m.CachedCalendar()
	if len(cal) == 0 {
		return -1
	}
	ia, ib := -1, -1
	for i, d := range cal {
		s := strconv.Itoa(d)
		if s == a {
			ia = i
		}
		if s == b {
			ib = i
		}
	}
	if ia < 0 || ib < 0 {
		return -1
	}
	if ia > ib {
		ia, ib = ib, ia
	}
	return ib - ia
}

// scanPool 扫一遍全市场日线池，并把进度记在引擎里（见文件头）。
//
// 并发：整遍由 `poolScanMu` 排他（两遍同时写续扫账本就是 concurrent map writes）；
// 读侧（`PoolBars` 的 fresh/取缓存、`savePoolCache`）由 `poolMu` 护着那几张 map。
// 与 Engine 其余字段同一个规矩（非并发安全，见 monitor.go:128）。
//
// 返回的 meta 与 MarketZTPool 同形（codes/got/no_bar/lu/partial/secs/threads/err）；
// `res` 是**累计**的部分池：调用方只在 `!meta.Partial` 时才该采纳它（runPool 里就是这个判断）。
func (m *Engine) scanPool(codes []CodeMkt, dates []string, count, gap, window, threads int, wall float64) (map[string]map[string]*LianbanInfo, PoolMeta) {
	// 一把锁护住整遍：续扫进度（poolProg）是这遍的账本，两遍同时写就是 concurrent map writes。
	// 见 monitor.go 里 poolScanMu 的注释。
	m.poolScanMu.Lock()
	defer m.poolScanMu.Unlock()
	if count <= 0 {
		count = PoolCount // 与 poolShard 里的兜底一致：登记覆盖范围时要知道真实根数
	}
	// 登记"这一遍会带出哪些天"，好让别条请求（promo 的 `[prev]`）不再起第二遍 5,593 只。
	rec := newPoolInflight(dates, count)
	m.regPoolInflight(rec)
	defer m.unregPoolInflight(rec)
	key := strings.Join(dates, ",")
	if m.poolProg == nil {
		m.poolProg = map[string]*poolProgRec{}
	}
	prog := m.poolProg[key]
	if prog == nil {
		prog = &poolProgRec{dates: dates, scanned: map[string]struct{}{}, got: map[string]map[string]*LianbanInfo{}}
		for _, d := range dates {
			prog.got[d] = map[string]*LianbanInfo{}
		}
		m.poolProg[key] = prog
		prog.started = nowSec()
	}
	prog.passes++
	if prog.resumed {
		// 跨进程续上的账：现场证据就是这条（不然「为什么这次只扫 2,800 只」说不清）。
		m.note("涨停池扫描：接着上次（已问过 %d 只、累计 %.0f 秒、已 %d 遍），这一遍只扫剩下的",
			len(prog.scanned), nowSec()-prog.started, prog.passes-1)
		prog.resumed = false
	}

	todo := make([]CodeMkt, 0, len(codes))
	for _, p := range codes {
		if _, done := prog.scanned[p.Code]; !done {
			todo = append(todo, p)
		}
	}
	if threads < 1 {
		threads = 1
	}
	if threads > len(todo) {
		threads = len(todo)
	}

	shards := make([][]CodeMkt, threads)
	for i, p := range todo {
		shards[i%threads] = append(shards[i%threads], p) // 轮转分片：站点慢时各片耗时接近
	}

	results := make([]poolShardOut, len(shards))
	if threads > 1 && m.PoolDial != nil {
		// 每片一条**独立会话**并行跑（Python 的形状）。每片自己那条连接自己那把锁，
		// 所以这里既不串行，也不再拖住盯盘扫描用的那条会话。
		var wg sync.WaitGroup
		for i := range shards {
			if len(shards[i]) == 0 {
				continue
			}
			if m.poolStop.Load() {
				break
			}
			src := m.PoolDial()
			if src == nil { // 拨站失败：这片退回用主会话（宁可串行，别整片不扫）
				src = m.Src
			} else {
				defer closeSource(src)
			}
			wg.Add(1)
			go func(i int, src Source) {
				defer wg.Done()
				results[i] = m.poolShard(shards[i], dates, src, count, gap, window, wall)
			}(i, src)
		}
		wg.Wait()
	} else {
		for i := range shards {
			results[i] = m.poolShard(shards[i], dates, m.Src, count, gap, window, wall)
		}
	}

	meta := PoolMeta{Codes: len(codes), Threads: threads}
	partial := false
	retry := 0
	for i := range results {
		r := results[i]
		meta.Got += r.meta.Got
		meta.NoBar += r.meta.NoBar
		meta.Lu += r.meta.Lu
		if r.meta.Err != "" && meta.Err == "" {
			meta.Err = r.meta.Err
		}
		if r.meta.Partial {
			partial = true
		}
		for _, d := range dates {
			for code, info := range r.got[d] {
				prog.got[d][code] = info
			}
		}
		for _, code := range r.done {
			prog.scanned[code] = struct{}{}
		}
		retry += len(r.retry)
	}
	// **算不算扫完**：墙钟没到点还不够，还得每一只都「答上过」。
	// 请求失败的没进 scanned，所以这里自然还是不完整 —— 下一遍只重问它们。
	if len(prog.scanned) < len(codes) {
		partial = true
	}
	meta.Partial = partial
	meta.Seconds = tdxRound(nowSec() - prog.started)

	if partial {
		m.note("涨停池扫描：第 %d 遍答上 %d/%d 只（有日线 %d、无日线 %d），请求失败 %d 只（下一遍重问），墙钟 %.0f 秒；还没扫完，问过的不再重问（进度已落盘 zt_pool_scan_state.json）",
			prog.passes, len(prog.scanned), len(codes), meta.Got, meta.NoBar, retry, wall)
		m.savePoolScanStateLocked() // 每遍结束记一次账：进程被硬杀最多丢这一遍
		return prog.got, meta
	}

	m.note("涨停池扫描：全市场 %d 只问完（第 %d 遍，累计 %.1f 秒），%s 池 %d 只",
		len(codes), prog.passes, meta.Seconds, poolDatesLabel(dates), len(prog.got[dates[0]]))
	delete(m.poolProg, key) // 扫完了：进度不再需要
	m.savePoolScanStateLocked()
	return prog.got, meta
}

// poolDatesLabel 日志里把日期串压短一点。
func poolDatesLabel(dates []string) string {
	if len(dates) == 1 {
		return dates[0]
	}
	return strings.Join(dates, "/")
}

// closeSource 关掉这条会话（只有 *TDXSource 有关闭实现，别的实现没有就不强求）。
func closeSource(src Source) {
	if c, ok := src.(interface{ Close() error }); ok {
		_ = c.Close()
	}
}
