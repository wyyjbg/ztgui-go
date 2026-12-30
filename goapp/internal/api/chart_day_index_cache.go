package api

// ---------------------------------------------------------------------------
// chart_day_index_cache.go —— `ChartDay` 里 **88 前缀（板块/指数日K）** 那条取数路的
// 进程内缓存（docs/扫尾清单.md §1.3-4「ChartDay 的 88 分支完全不查缓存」）。
//
// 现场：走势页每 >30 秒点一次日K（`present.KlineTTL=30s`，界面侧 `uiapp/state.go:500-511`），
// 而 `engine_source.go` 的 88 分支每次都直接 `srcBars(market, code, 9, 0, count)` 打站点
// —— 收盘之后照打，一份 100 根的 `0x052d` 排在盯盘那**同一把会话锁**上（`locked_net.go`）。
// 挂那页一小时 ≈120 个包，换来的数据一字不变。
//
// 这一层只管 88 前缀（个股/ETF 走 `eng.BarsFor`，那条本来就有 `bars_cache_<date>.json` +
// 引擎自己的 TTL）。判据与另外两处日线缓存同族：
//
//	当日未定盘        → 300 秒（与 trend.netBarsTTLToday、cycleKlineGet、AvgBars 同一档）
//	当日已定盘        → 永久命中（钟点线 15:05 / 09:15，见 chartIndexImmutable 的注释）
//	换 count         → 换键，一定重取
//	取失败 / 回空      → **不写缓存**，返回 ok=false，让调用点照旧回落 `eng.BarsFor`
//
// 只进内存、**不落盘**：落盘要回答「是否与 Python 共用」这个问题，本次不答（扫尾清单 §5 的纪律：
// `bars_cache_<date>.json` 那个键故意不带市场号、要与 Python 互读，88 指数绝不能混进去）。
// 真要落盘得另开一个 Go 专用的文件，且先把键形态定死（带 market + count）。
//
// **接法**（由 lead 在 engine_source.go 的 ChartDay 里接，本文件不动那个文件）：
//
//	if strings.HasPrefix(code, "88") {
//		if out, ok := s.chartDayIndexBars(market, code, count); ok {   // ← 接这一行
//			res["bars"] = out
//			return res
//		}
//		// 拿不到（未连接 / 站点没给）就照旧往下走 eng.BarsFor 那条回落
//	}
//
// 失效：`ResetChartDayIndexCache()` 与 `trend.ResetNetBars()` / `EngineSource.ResetCycleKline()`
// 同一节奏（boot / 换会话 / 换日期时清），见 engine_source.go:473-475 那三行。
// ---------------------------------------------------------------------------

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// chartIndexTTLIntraday 当日**未定盘**时的重取窗。
// 日K 这一族（`trend.netBarsTTLToday`、`cycle_wire.cycleKlineGet`、`AvgBars`）都是 300 秒；
// 不是分时的 `engine.MinuteTTL=5s` 那一族。界面前置闸门是 30 秒 ⇒ 盘中最多每 300 秒打一个包。
const chartIndexTTLIntraday = 300 * time.Second

// chartIndexMaxEntries 只是兜底上限：键是「代码|市场|根数」，界面上同时只有**被选中的那一行**
// 会走这条路（走势页一张图），实际驻留几条到几十条；269 个概念各点一遍 × 4 个回看档才是上限，
// 到线就丢最旧的一条，别让人把界面点一遍就把内存吃出几十 MB。
const chartIndexMaxEntries = 512

// chartIndexRec 一条缓存：存**站点原始 0x052d 记录**（不是 map），解包只在返回时做一次，
// 这样调用点那 9 个字段的写法只有一份代码，不会哪天一改就漏一处。
type chartIndexRec struct {
	bars []tdx.Bar
	at   time.Time
}

var (
	chartIdxGeneration uint64
	chartIdxMu         sync.Mutex
	chartIdxMap        = map[string]chartIndexRec{}
)

// chartIndexKey 键里必须有 market 与 count：
//   - market：`bars_cache_<date>.json` 那种「故意不带市场号」的键是**与 Python 互读**用的，
//     这条路不落盘，所以按 (code, market) 分清（88 在沪/深两侧含义不同）；
//   - count：界面「回看」那个下拉会换根数（100/120/180/250），换根数必须重取。
func chartIndexKey(market int, code string, count int) string {
	return code + "|" + strconv.Itoa(market) + "|" + strconv.Itoa(count)
}

// ResetChartDayIndexCache 清空这层缓存（boot / 换会话 / 换日期；用例之间也用它隔离）。
// 语义与 `trend.ResetNetBars()` 一致：只清进程内那层，不碰任何盘上文件。
func ResetChartDayIndexCache() {
	chartIdxMu.Lock()
	chartIdxMap = map[string]chartIndexRec{}
	chartIdxGeneration++
	chartIdxMu.Unlock()
}

// chartDayIndexBars 取 88 前缀（板块/指数）日K，带缓存。
//
// 返回 `(bars, true)` 时 `bars` 就是 `ChartDay` 的 `res["bars"]`，**字段与解包口径与
// engine_source.go 现有 88 分支逐个相同**（不复权、按 index 解、带 up/down 涨跌家数；
// `d` 是站点原样的 `YYYYMMDD` **字符串**，不是 `eng.BarsFor` 那支的整数）。
// 返回 `ok=false` 表示「这条路没有可用结果」（不是 88 前缀 / 没连上站 / 站点报错 / 回空），
// 调用点保持原有形状：往下走 `eng.BarsFor(code, market, BarsOpts{Count: count})`。
//
// count<=0 时按调用点原来的做法取 `opts.PoolCount`（再兜一层 `engine.PoolCount`）。
func (s *EngineSource) chartDayIndexBars(market int, code string, count int) ([]map[string]any, bool) {
	if !strings.HasPrefix(code, "88") {
		return nil, false // 个股/ETF：那是 engine 那条带缓存的路，别在这儿掺一脚
	}
	if count <= 0 {
		count = s.opts.PoolCount
		if count <= 0 {
			count = engine.PoolCount
		}
	}
	now := s.nowT()
	key := chartIndexKey(market, code, count)

	chartIdxMu.Lock()
	generation := chartIdxGeneration
	rec, have := chartIdxMap[key]
	chartIdxMu.Unlock()
	if have && len(rec.bars) > 0 {
		// 已定盘 → 永久；否则按 300 秒。判据只看**注入过的钟**（s.nowT），用例才能钉两侧。
		if s.chartIndexImmutable(now, rec.bars) || now.Sub(rec.at) < chartIndexTTLIntraday {
			return indexChartBars(rec.bars), true
		}
	}

	raw, err := s.srcBars(market, code, 9, 0, count)
	if err != nil || len(raw) == 0 {
		// 失败与回空都不写缓存，也**不退回旧的那份**：改前这里就是直接落到 `eng.BarsFor`
		// （那条自己有 bars_cache + 引擎 TTL），把「这会儿没给」缓存成结论会白白难看很久。
		return nil, false
	}
	chartIdxMu.Lock()
	if generation != chartIdxGeneration {
		chartIdxMu.Unlock()
		return indexChartBars(raw), true
	}
	if len(chartIdxMap) >= chartIndexMaxEntries {
		dropOldestChartIndexLocked(now)
	}
	chartIdxMap[key] = chartIndexRec{bars: raw, at: now}
	chartIdxMu.Unlock()
	return indexChartBars(raw), true
}

// chartIndexImmutable 「这根序列再问站点也不会变」判定。
//
// **钟点线与判据同源**：走 `cycleDayImmutableAt`（= `engine.poolImmutable` 的 15:05 / 09:15，
// 不是 `minuteTTLSec` 的 15:00；理由见 poolImmutable 的注释——当日那根要过收盘竞价才落到终值，
// 而这里一判「定盘」就是**永久**、没有 TTL 兜底，错一次会难看一整天）。
// 抄一份 if 就是第四处分叉，12-01 审计点名的正是这种"同一条线各写各的"。
//
// 尾部闸门（照 `cycleKlineGet` 的 `last >= targetDay &&` 那个形状）：**当日**那一边才要
// 末根追平，否则「定盘」会把一份缺当日根的序列钉到换天。复盘/跨日（`--date`）整段都是历史，
// 直接算定盘 —— 早先漏了这一条，`--date 20261120` 时每 300 秒还去打一个 100 根的包。
// 休市日（周末/节假日）当日那根天然不存在，所以那一档不冻结、照 TTL 重取：
// 判「今天不是交易日」要读 `Engine.Cal`，而 Engine 非并发安全（扫描循环可能在补日历），
// 绑定 goroutine 不该去碰（省 90%，剩下的那一刀不敢省）。
func (s *EngineSource) chartIndexImmutable(now time.Time, bars []tdx.Bar) bool {
	if !cycleDayImmutableAt(now, s.effectiveDate()) {
		return false
	}
	date := s.effectiveDate()
	if date != "" && date != now.Format("20060102") {
		return true // 复盘/跨日：那一天早就定盘了
	}
	last := chartIndexLastDay(bars)
	return last != "" && last == now.Format("20060102")
}

// chartIndexLastDay 末根的日期（站点 category=9 给的是 8 位 `YYYYMMDD`；
// 万一哪根带了时间尾巴就取前 8 位，与 `cycle_wire.Calendar` 那处同一处理）。
func chartIndexLastDay(bars []tdx.Bar) string {
	if len(bars) == 0 {
		return ""
	}
	d := bars[len(bars)-1].D
	if len(d) > 8 {
		d = d[:8]
	}
	if !allDigits(d) {
		return ""
	}
	return d
}

// dropOldestChartIndexLocked 丢一笔最旧的（调用方已持锁）。
func dropOldestChartIndexLocked(now time.Time) {
	oldestKey, oldest := "", chartIndexRec{at: now}
	for k, r := range chartIdxMap {
		if r.at.Before(oldest.at) {
			oldestKey, oldest = k, r
		}
	}
	if oldestKey != "" {
		delete(chartIdxMap, oldestKey)
	}
}

// indexChartBars 0x052d 原始记录 → `ChartDay` 的 bars 数组。
// **逐字段照搬 engine_source.go 现有 88 分支**：d 原样字符串、o/h/l/c 价、v=Vol、a=Amount、
// up/down=涨跌家数（指数解包那 4 个字节），共 9 个键，一个不多一个不少。
// 用例 TestChartDayIndexUnpackSameAsLegacyBranch 钉着这个键集合与类型。
func indexChartBars(raw []tdx.Bar) []map[string]any {
	out := make([]map[string]any, 0, len(raw))
	for _, b := range raw {
		out = append(out, map[string]any{"d": b.D, "o": b.O, "h": b.H, "l": b.L, "c": b.C,
			"v": b.Vol, "a": b.Amount, "up": b.Up, "down": b.Down})
	}
	return out
}
