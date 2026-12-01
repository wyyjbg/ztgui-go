package present

// 刷新节奏：app.js 里那些 setTimeout/setInterval 闸门全在 boot() 与各 fetch* 的头几行，
// 散着看没问题，凑一起看才发现它们彼此是有依赖的（事件通道哑了 → 转 Pull；
// 轮次变了 → 才提前重取晋级率/热度）。换 UI 时这套节奏必须整套搬走，所以在这里建模。
//
// 这里只有**判定**，没有定时器：谁去 tick、用什么定时器，归前端（Wails 的 setInterval、
// MyGo 的 ticker 都一样），可单测的是「这一刻该不该发请求」。

import "time"

// 节奏常量（数值抄 app.js 顶部与各处硬编码）。
const (
	RenderTick        = time.Second      // RENDER_TICK_MS：脏了才重画
	MinuteTTL         = 5 * time.Second  // MINUTE_TTL：个股分时
	KlineTTL          = 30 * time.Second // KLINE_TTL：个股/指数日K
	CycleEvery        = 5 * time.Minute  // CYCLE_EVERY：后端自动推 cycle:snapshot 的周期
	StatsEvery        = 20 * time.Second // STATS_EVERY：晋级率/热度跟着盯盘轮询走
	PaneMinGap        = 3 * time.Second  // 轮次变了也要离上次 ≥3s，别一轮刷两次
	TrendHotInterval  = time.Minute      // 走势页：60s 比一次热度榜指纹
	PullAfter         = 3 * time.Second  // 事件通道 3s 无动静 → 转 Pull 兜底
	CycleStaleAfter   = 8 * time.Minute  // 有快照但 8 分钟没再更新 → 自己点一次「刷新周期」
	CycleWatchEvery   = 30 * time.Second // 上面那个判断的检查频率
	MaxLog            = 5000             // MAX_LOG：日志环形上限（前端 M.logs）
	LogTail           = 1500             // 日志框一次只画尾部 1500 行
	EventTail         = 800              // 事件表只画尾部 800 条
	RowsRetryTries    = 8                // 启动时 Rows() 空 → 重试 8 次
	RowsRetryEvery    = 1500 * time.Millisecond
	BindingRetryEvery = 2 * time.Second // 绑定没注入 → 每 2s 再看一次
)

// PaneGate 晋级率/热度两条 panes 共用的闸门（promoSync 与 fetchHot 是同一个条件）。
//
//	force || 从没取过 || now-at >= 20s || (轮次已知 && 轮次变了 && now-at >= 3s)
//
// 决定要取就顺手记下 at/round（JS 也是这么写的），所以这是**有状态**的；
// 状态放在值里，方便调用方按 pane 各存一份（PROMO / HOT 本来就是两个对象）。
type PaneGate struct {
	Every    time.Duration // StatsEvery
	MinGap   time.Duration // PaneMinGap
	At       time.Time     // 上次发请求的时刻（零值=从没取过）
	Round    float64
	HasRound bool
}

// Due 回答「这一刻要不要重取」，并在要取时更新内部状态。
// round/hasRound 来自 Status 的 round（或 round_no）：未知就只走时间闸门。
func (g *PaneGate) Due(force bool, now time.Time, round float64, hasRound bool) bool {
	if g.Every == 0 {
		g.Every = StatsEvery
	}
	if g.MinGap == 0 {
		g.MinGap = PaneMinGap
	}
	gap := time.Duration(-1)
	if !g.At.IsZero() {
		gap = now.Sub(g.At)
	}
	switch {
	case force:
	case g.At.IsZero():
	case gap >= g.Every:
	case hasRound && (!g.HasRound || round != g.Round) && gap >= g.MinGap:
	default:
		return false
	}
	if hasRound {
		g.Round, g.HasRound = round, true
	}
	g.At = now
	return true
}

// RoundOf 从 Status 的 map 里取轮次（round 优先，退到 round_no），照 JS 的写法。
func RoundOf(s Row) (float64, bool) {
	if n, ok := Num(s["round"]); ok {
		return n, true
	}
	if n, ok := Num(s["round_no"]); ok {
		return n, true
	}
	return 0, false
}

// ChartGate 右侧两张图的 TTL 闸门（分时 5s / 日K 30s），外加「点一下必须重取」的 force。
type ChartGate struct {
	MinuteAt time.Time
	DayAt    time.Time
}

// NeedMinute / NeedDay 只做「该不该发请求」的判断，取到数据后调用方自己记下时间。
func (c *ChartGate) NeedMinute(now time.Time, force bool) bool {
	return force || now.Sub(c.MinuteAt) > MinuteTTL
}

func (c *ChartGate) NeedDay(now time.Time, force bool) bool {
	return force || now.Sub(c.DayAt) > KlineTTL
}

// TrendGate 走势页的 60 秒指纹闸门：到点才比 hotKey，变了才重取板块日K。
//
// hotKey 为 "" 且从没比过（JS 初始 null）也算「变了」—— 首轮热度榜为空时也要去取一次，
// 这是 JS 的行为，别在这里顺手改掉。
type TrendGate struct {
	CheckAt time.Time
	HotKey  string
	Set     bool
}

// Due 到 60 秒闸门时更新 CheckAt，并返回指纹是否变化（没到点一律 false）。
func (t *TrendGate) Due(now time.Time, hotKey string) bool {
	if now.Sub(t.CheckAt) < TrendHotInterval {
		return false
	}
	t.CheckAt = now
	changed := !t.Set || hotKey != t.HotKey
	t.HotKey, t.Set = hotKey, true
	return changed
}

// CycleFallback 「有快照但 8 分钟没再更新」的兜底判断（每 30s 检查一次）。
func CycleFallback(lastCycleAt, now time.Time) bool {
	if lastCycleAt.IsZero() {
		return false // 还没有过快照：不该自己点「刷新周期」（Python 也不点）
	}
	return now.Sub(lastCycleAt) > CycleStaleAfter
}

// PullFallback 事件通道 3 秒没动静就转 Pull（usePull 一旦转过去就不再转回来，照 JS）。
func PullFallback(lastEventAt, now time.Time, alreadyPull bool) bool {
	if alreadyPull {
		return true
	}
	if lastEventAt.IsZero() {
		return false
	}
	return now.Sub(lastEventAt) >= PullAfter
}

// RowsRetry 启动时 Rows() 空的重试：第 tries 次（0 起）还值不值得再拉一次。
func RowsRetry(tries int) bool { return tries < RowsRetryTries }
