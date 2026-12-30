// Package uiapp 是 MyGo 原生界面（默认界面）。它与 Wails 回滚口（-tags wailsui，
// 前端在 goapp\frontend\）共用同一批后端：internal/api 的绑定 + internal/present 的显示口径，
// 本包只负责「把快照画出来」，**不碰引擎内部结构**。
//
// 视图只在挂载时构建。行情扫描、图表和周期计算在后台完成，
// 通过窗口上下文提交数据，并通知受影响的绑定。Grid 和图表缓存只在 UI 线程更改。
package uiapp

import (
	"fmt"
	"log"
	"time"

	"github.com/egoist/mygo/ui"

	"dingpan/internal/api"
	"dingpan/internal/present"
	"dingpan/internal/push"
)

// Model：界面全部的可见状态。只在 UI 线程写（见包注释规矩 2/3）。
type Model struct {
	app *api.App
	hub *push.Hub

	// ---- 页签 ----
	// 业务数据由 UI 线程提交。只有对应区域订阅其变更，后台线程不接触信号。
	changed struct {
		header, footer, promo, cycle, trend, hot, logs, chart, detail ui.Signal[struct{}]
	}
	active *ui.Signal[int]
	tab    int
	tabsOn []string // 页签名（顺序固定，见 tabs()）

	// ---- 涨停列表（主表）----
	grid *present.Grid // 列定义 + 顺序 + 排序 + 过滤 + 选中
	// raw 是本轮取回来的原始行快照（已按 grid 的顺序排好；CSV/详情区都从这里取）
	raw []map[string]any
	// 过滤：搜索框文本 + 状态勾选（口径与 table.js 一致：包含匹配、代码或名称任一命中）
	filterText string

	// 顶栏精简后（2026-12-01）这里只剩图表重取的触发位。取数模式/整行着色/周期天数
	// 三样随控件一起删了：模式走 --mode，着色一律不着色，周期天数用 cycleDaysDefault。
	marketVersion         uint64
	chartSeq              uint64
	chartPending          bool
	minuteStale, dayStale bool
	target                chartTarget
	minutePlot            *minutePlot
	dayPlot               *dayPlot
	trendSeq              uint64
	trendParams           trendQuery
	needCharts            bool // 选中一行（或 F5）置位，下一拍 force 重取右侧两张图
	// selectPref：--select 给的代码，第一轮行到手就选中它（生效点在 autoSelectFirst）。
	// 空 = 照旧口自动选第一行。为什么要有：右侧两张图跟着选中行走，
	// 而排障要看的往往是某一**只**（603306 那种「只有沪市读不到」的现场）。
	selectPref string
	// selectMissingWarned / selectAnnounced：--select 的两条日志各只打一次
	// （取数泵每拍都调 autoSelectFirst，不打折就是刷屏）。两条分开：
	// 第一轮这只常常还没进表（扫描要几十秒），先打「暂时不在」，等它真出现还要打「已选中」。
	selectMissingWarned bool
	selectAnnounced     bool

	// 页签内的控件（旧口都有，缺一个现场就会问「控件呢」）
	hotKind        string // 板块热度：concept | style | industry 单选（三个子页按钮，index.html:78-81）
	hotKindFetched string // 已经取过的是哪一档（切换档位要立刻重取，不能等 TTL）
	promoShowSmall bool   // 晋级率：显示小样本档位（昨日<3 只），默认不勾
	promoRightAxis bool   // 晋级率：右轴「当日涨停家数」，默认勾
	trendDays      int    // 板块走势：回看 60/100/180/250（默认 100）
	trendDaysLabel string // 下拉绑的是字符串，改回天数要过一遍（见 trendDaysOf）
	trendSrc       string // auto / tdx7709 / em
	trendOnline    bool   // 联网复选（默认勾）
	trendForce     bool   // 「重新取数」按钮：下一拍无视闸门

	// ---- 状态条 / 顶部摘要 ----
	status  map[string]any
	bits    []present.Bit
	promo   map[string]any
	promoTx map[string]any // present.PromoText 的三条句子
	curve   []map[string]any
	// promoAt：上一次**试着**取晋级率的时刻。以前这条闸门比的是 `m.lastFetch`——而 lastFetch
	// 每一拍（取数泵默认 1 秒）都会被行/状态落地刷新一遍，于是 `now-lastFetch` 永远不到 2 秒：
	// 除了第一拍（promo 还是 nil 那一次），晋级率**再也取不到**，曲线页就冻在开机那一刻
	// （现场：13:11 取到过分母，13:19 界面还是 13:11 那份；13:35 那份干脆一直是空态）。
	// 见 state.go::buildPlan 的 p.promo。
	promoAt time.Time

	// ---- 周期相位 / 辨识度 / 情绪温度（cycle:snapshot 一份快照喂三个页签）----
	cycle   map[string]any
	cycleAt time.Time
	// cycleTriedAt / trendTriedAt：上一次**试着**取的时刻（成没成都记）。
	// 只记成功时刻的话，一次失败就让取数泵每拍重试 —— 而周期一次是 ~271 个请求、
	// 走势回看 100 日也不轻，那就变成把站点打穿。重取节奏按「较晚的那个」算。
	cycleTriedAt time.Time
	trendTriedAt time.Time

	phaseGrid *present.Grid
	ident     []map[string]any
	tempRows  []map[string]any

	// ---- 板块热度 / 板块走势 ----
	hotGrid *present.Grid
	hotAt   time.Time
	// hotByKind：三档热度榜各自最新的一份（concept/style/industry）。
	// 为什么不能只留 hotGrid：hotGrid 装的是**当前显示那一档**，而板块走势页的 60 秒闸门
	// 比的是「三档合并的热度指纹」——用 hotGrid 算指纹会出现两种错：
	//   ① 用户在热度页点了行业档，指纹就跟着档位变（虚假变化，白取一轮 75 个板块）；
	//   ② 行业/风格榜自己变了但当前档是概念，指纹不动（走势页永不重取）。
	hotByKind map[string][]map[string]any
	trendGrid *present.Grid
	trendAt   time.Time
	trendGate present.TrendGate
	trendNote string

	// ---- 事件流 / 日志 ----
	eventsGrid *present.Grid
	events     []map[string]any // 累计的事件（alert:seal / status 里的变化 / 引擎推的事件），EventRows 要吃整个数组
	logs       []logLine
	// 每个窗口独立保留日志页的位置。
	logScroll *ui.ScrollState
	logList   *ui.ListElement[int, int]
	logOffset int
	// exportBusy「另存为」对话框是否已经开着（0/1，走 atomic 不走布尔）：对话框是模态的，
	// 开着期间主循环仍会 drain 排在后面的闭包（vendor mygo/loop.go:34-37 的注释就写了「a modal dialog」），
	// 用户再点一次就该排第二个框 —— 所以这一位必须原子。
	exportBusy int32

	// ---- 右侧详情 + 图表（选中行驱动）----
	sideInfo  string
	sideKind  string // stock | concept
	minute    map[string]any
	minuteAt  time.Time
	kline     map[string]any
	klineAt   time.Time
	chartsReq int // 请求过多少次图表（诊断用，界面上打出来）
	chartGate present.ChartGate
	selKey    string // 上一次图表是为谁取的（选中变了必须重取）
	// chartSkip：这一拍**明知取不到**就不去请求的原因（走势页上来源是东财 BKxxxx 的行
	// 没有 880xxx 指数代码）。由 buildPlan 在 UI 线程每拍重算，只有画空态的那句话读它 ——
	// 界面拿着别的概念的蜡烛图、或者干写一句「站点不给日K」，都是骗人。
	chartSkip string

	// ---- 可拖的分栏（**只归界面**：只在 UI 线程读写，取数泵一律不许碰）----
	// sidePct：左（表）在「主体 + 右侧图表」这一排里占的百分比，0..100。
	// chartPct：分时在右侧那一列的两张图里占的百分比，0..100，默认 50 = 1:1。
	// 这两个值由 ui.SplitPercent 自己写（拖分隔线/按方向键时，vendor ui/split.go:133-146），
	// 由分栏信号同步；不存进 Settings 也不参与取数口径 —— 旧口那侧是 CSS 写死的百分比
	// （`#side{flex:0 0 34%}` style.css:117、`.chartbox{flex:1 1 50%}` style.css:121），**没有可拖这回事**，
	// 所以「能拖」是有意比旧口多出来的能力：默认值照旧口，改完只在本次运行里有效（重启回默认）。
	sidePct  float32
	chartPct float32

	// ---- 诊断 ----
	roundsSeen int
	lastFetch  time.Time
	bootAt     time.Time
	firstPaint time.Duration

	// lists 每张表一份 MyGo 列表状态（滚动位置/选中主键/排序回传），**按表名分开**：
	// 切页签回来时滚动位置不该被另一张表覆盖。
	lists map[string]*listState
}

// listState 一张表的界面侧状态。Grid 是口径（顺序/排序规则），这份是「用户滚到哪、点了哪行」。
type listState struct {
	ls       *ui.ListElement[present.Row, string]
	scroll   *ui.ScrollState
	rows     ui.Signal[struct{}]
	selected *ui.Signal[string]
	order    *ui.Signal[ui.SortOrder]
}

func newListState() *listState {
	return &listState{scroll: ui.NewScrollState(), selected: ui.NewSignal(""), order: ui.NewSignal(ui.SortOrder{})}
}

type logLine struct {
	TS    string
	Level string
	Text  string
}

// 分栏默认占比，都是**照旧口算出来的**，不是拍的：
// sidePct=66 ← `#side{flex:0 0 34%;min-width:330px}`（style.css:117），旧口右侧那块就是 34%，
//
//	左边（表）自然就是 66%。区别只在于：旧口这个比例是 CSS 写死的，这边能拖。
//
// chartPct=50 ← `.chartbox{flex:1 1 50%}`（style.css:121），旧口两张图**本来就是各 50%**。
//
//	MyGo 先前写成 `Height(230)` + 剩余，其实偏离了旧口；这次顺手改回 1:1（并且能拖）。
const (
	sideSplitDefault  = float32(66)
	chartSplitDefault = float32(50)
)

// newModel 建快照。表注册表**只有一份**：api.ViewGrid（与 Wails 前端走的是同一处），
// 换界面不许再抄一份列定义，否则「Go 改了列、界面没跟上」这类漂移会回来。
func newModel(app *api.App, hub *push.Hub) *Model {
	m := &Model{
		app:    app,
		hub:    hub,
		tabsOn: tabs(),
		// 页签控件的默认值照旧口（index.html:69-70、91-105）
		hotKind:        "concept",
		promoRightAxis: true,
		trendDays:      trendDays,
		trendDaysLabel: "100",
		trendSrc:       "auto",
		trendOnline:    true,
		sidePct:        sideSplitDefault,
		chartPct:       chartSplitDefault,
		bootAt:         time.Now(),
		hotByKind:      map[string][]map[string]any{},
	}
	m.grid = api.ViewGrid("row")
	m.phaseGrid = api.ViewGrid("phase")
	m.hotGrid = api.ViewGrid("hot")
	m.trendGrid = api.ViewGrid("trend")
	m.eventsGrid = api.ViewGrid("event")
	m.grid.Select("")
	m.trendParams = m.trendQuery()
	m.logScroll = ui.NewScrollState()
	m.active = ui.NewSignal(m.tab)
	m.lists = map[string]*listState{}
	for _, name := range []string{"row", "phase", "hot", "trend", "event"} {

		m.lists[name] = newListState()
	}
	return m
}

// hotKinds 热度榜三档的固定顺序（字符串与 api.KindConcept/Style/Industry 同一组）。
// 界面所有「按档处理」的地方都走这个切片，不要拿 map 的遍历序（那样每拍顺序可能不同，
// 指纹和 hotKindFetched 都会跟着抖）。
var hotKinds = []string{api.KindConcept, api.KindStyle, api.KindIndustry}

// hotKeyRows 三档热度榜拼成一份（板块走势页 60 秒闸门的指纹就吃它，见 state.go::tabTrend）。
// 少一档就少一段字符串 —— 那是「指纹变了、多取一轮」，比「指纹没变、永远不重取」安全。
func (m *Model) hotKeyRows() []map[string]any {
	var out []map[string]any
	for _, kind := range hotKinds {
		out = append(out, m.hotByKind[kind]...)
	}
	return out
}

// listOf 表名 → 界面侧列表状态。
func (m *Model) listOf(table string) *listState {
	if ls, ok := m.lists[table]; ok {
		return ls
	}

	ls := newListState()
	m.lists[table] = ls
	return ls
}

// tabIndexOf 页签名 → 下标（worker 要按页签决定取不取某块数据）。
func (m *Model) tabIndexOf(name string) int {
	for i, t := range m.tabsOn {
		if t == name {
			return i
		}
	}
	return -1
}

// applyCycle 一份周期快照落到三个页签（相位表 / 辨识度卡片 / 情绪温度）。
// 只在 UI 线程调（fetchRound 的 Update 里，或「重算」按钮的 Update 回调里）。
func (m *Model) applyCycle(cyc map[string]any, at time.Time) {
	if cyc == nil {
		return
	}
	defer m.changed.cycle.Notify()
	m.cycle, m.cycleAt = cyc, at
	// **一律走 anyMaps/identityMaps**：CycleData 的 Go 返回是 []*cycle.Row 与
	// map[string]map[string][]*cycle.Identity（cycle/data.go:113-116），
	// 直接断言 []map[string]any 必然失败 —— 相位表/温度/辨识度三页会一起变空且不报错。
	if ph := anyMaps(cyc["rows"]); ph != nil {
		m.phaseGrid.SetAll(ph)
		m.syncList("phase")
	}
	if idt := identityMaps(cyc["identity"]); idt != nil {
		m.ident = m.app.IdentCards(idt)
	}
	if tp := anyMaps(cyc["temp"]); tp != nil {
		m.tempRows = tp
	}
	// 落地自证：**取到 269 行**与**界面上有 269 行**是两件事——2026-12-01 那次
	// 「周期相位还是空」就是前者成立、后者不成立（适配器把 `cycle.Row` 按反射展开成
	// {"F","f"}，列名全对不上，格子照样画但每格是空的）。这一行把三个页签的落地条数
	// 一次说清，现场不用再靠截图猜。辨识度要连**组与候选**一起数：卡片 8 张但候选 0 条
	// 是同一种伪装的另一种形状（identityMaps 的叶子给成 `[]map[string]any`，
	// 而 present.IdentCards 按 JSON 的形状要 `[]any`）。
	ig, ii := identCounts(m.ident)
	log.Printf("周期快照落地界面：相位表 %d 行（非空列 %d/%d）、温度 %d 点、平均股价 %d 根、辨识度卡片 %d 张（组 %d、候选 %d）",
		m.phaseGrid.Visible(), phaseFilled(m), len(m.phaseGrid.Cols),
		len(m.tempRows), len(anyMaps(cyc["avg"])),
		len(m.ident), ig, ii)
}

// identCounts 辨识度卡片里的组数与候选条数。分开数是故意的：
// 「卡片 8 张、组 16、候选 0」就是适配器把叶子给错类型时的形状。
func identCounts(cards []map[string]any) (groups, items int) {
	for _, card := range cards {
		gs, _ := card["groups"].([]map[string]any)
		groups += len(gs)
		for _, g := range gs {
			list, _ := g["items"].([]map[string]any)
			items += len(list)
		}
	}
	return groups, items
}

// phaseFilled 相位表第一行里**有文本**的列数（0 就意味着这一页看着是空的）。
func phaseFilled(m *Model) int {
	rows := m.phaseGrid.Rows()
	if len(rows) == 0 {
		return 0
	}
	n := 0
	for _, col := range m.phaseGrid.Cols {
		if fmtSprint(rows[0][col.Key]) != "" {
			n++
		}
	}
	return n
}

// fmtSprint 把 map 里的 any 打成界面文本（nil / 缺键都给空串，不写 "<nil>"）。
func fmtSprint(v any) string {
	if v == nil {
		return ""
	}
	s := ""
	switch x := v.(type) {
	case string:
		s = x
	default:
		s = fmt.Sprint(x)
	}
	if s == "<nil>" {
		return ""
	}
	return s
}

// presentFootRight 页脚右段：行 / 相位 / 事件 / 日志 四个计数（口径在 present.FootRight）。
func presentFootRight(m *Model) string {
	return present.FootRight(m.grid.Visible(), m.phaseGrid.Visible(), len(m.events), len(m.logs))
}
