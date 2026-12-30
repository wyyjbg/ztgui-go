package uiapp

// state.go —— Model 的改法全在这一个文件里：状态条文案、页签切换、搜索/排序/选中、
// 图表按需取数（TTL 闸门用 present.ChartGate，与 Wails 口同一处实现）。
//
// 这里所有方法的调用方都在 **UI 线程**（win.Update 的回调里，或 view 里只读的方法）。

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"dingpan/internal/api"
	"dingpan/internal/present"
)

// klineBars 日K 取多少根（与 Wails 口一致：45 根够画 MA20）。
const klineBars = 45

// presentBits 状态条十段。口径全在 present.StatusBits（与 Wails 口共用），
// 这里只负责把它要的四个入参凑齐：status、**表格实际显示的行数**、周期日期、上次周期的时刻。
func (u *uiRuntime) presentBits(status map[string]any, rowCount int) []present.Bit {
	cycleDate := ""
	if m := u.m; m.cycle != nil {
		if d, ok := m.cycle["date"].(string); ok {
			cycleDate = d
		}
	}
	// usePull=false：MyGo 口不靠 Pull 长轮询拿事件（直接订阅 push.Hub），
	// 所以状态条「通道」那段应当显示「事件」而不是「拉取」。
	return present.StatusBits(status, rowCount, cycleDate, u.m.cycleAt, false)
}

// presentPromoText 顶部晋级率摘要 + 口径差异 + 曲线读数（present 出句子，界面只排版）。
func (u *uiRuntime) presentPromoText(promo map[string]any, curve []map[string]any) map[string]any {
	return map[string]any{
		"summary":    present.PromoSummaryText(promo),
		"note":       present.PromoNoteText(promo),
		"curve_note": present.CurveNoteText(promo, curve) + u.curveNowTail(curve),
	}
}

// curveNowTail 盘中在曲线读数后面补一句「现在几点、线画到哪儿」。
//
// 为什么要补：旧口那句「末点 15:00 …」读的是**整份 242 点栅格**（仍封着的股票段尾一路填到收盘，
// 所以收盘那一格是「照现在这样封到收盘」的推算值）。而 MyGo 这边 2026-12-01 起按用户要求
// **当前时刻之后不画线**（见 promo_paint.go 的 curveCutIdx）——图和读数不一起说清楚，
// 看上去就像读数在讲一条图上根本不存在的线。
//
// 只在 MyGo 这边补：Wails 回滚口没裁线，也就没有这个矛盾；`present.CurveNoteText` 的原文
// 一个字没改，跨语言/对前端的对拍照旧。
func (u *uiRuntime) curveNowTail(curve []map[string]any) string {
	if len(curve) == 0 {
		return ""
	}
	now := u.nowTime()
	cur := now.Format("15:04")
	// 盯别的日子（--date 历史日期）：整条都在图上，不用补。
	if d := present.Str(u.m.status["date"]); d != "" && d != now.Format("20060102") {
		return ""
	}
	last := ""
	for _, pt := range curve {
		t := present.Str(pt["t"])
		if t == "" {
			continue
		}
		if t > cur {
			break // 栅格升序：后面的是还没到的时间
		}
		last = t
	}
	if last == "" {
		return "  ‖  现在 " + cur + "：还没开盘，图上还没有线"
	}
	if end := present.Str(curve[len(curve)-1]["t"]); end != "" && cur >= end {
		return "" // 收盘之后：图和读数本来就对得上
	}
	return "  ‖  现在 " + cur + "：线画到 " + last + "，之后还没走到（末点那格是收盘位的推算）"
}

// setTab 切页签。返回是否真的变了（worker 靠这个决定要不要立刻补取页签数据）。
func (m *Model) setTab(i int) bool {
	if i < 0 || i >= len(m.tabsOn) || i == m.tab {
		return false
	}
	// 页签一翻，「这一拍该取哪些页签专属数据」就全变了（周期/热度/走势都是按页取的）。
	// 换 UI 期间最常见的一类「明明切了页怎么还是空」就是这里翻错了，所以每次翻都记一行。
	log.Printf("界面：页签 %s → %s（下标 %d）", orDash(m.tabsOn[m.tab]), m.tabsOn[i], i)
	m.tab = i
	m.syncChartTarget()
	m.active.Set(i)
	m.changed.footer.Notify()
	// 周期/热度/走势这三块是「页签专属 + TTL」，切页时把闸门踢一脚，别等下一拍。
	return true
}

// setTabByName 按页签**标签**切页（tabsOn 就是标签表，下标 = MyGo ui.Tabs 的 index）。
// 跳转这类「我要去某一页」的调用方不该记住下标，只认标签，改页序也不会跳错页。
func (m *Model) setTabByName(label string) bool {
	for i, s := range m.tabsOn {
		if s == label {
			return m.setTab(i)
		}
	}
	log.Printf("界面：要切的页签 %q 不在页签表里（tabsOn=%v）", label, m.tabsOn)
	return false
}

// setFilter 搜索框（口径与 Wails 口同一处：present.RowFilter —— 代码或名称**包含**匹配、
// 不区分大小写；空串 = 不过滤）。过滤只改显示顺序，排序/CSV 仍按原始字段。
func (m *Model) setFilter(s string) {
	m.filterText = s
	if s == "" {
		m.grid.Filter = nil
	} else {
		// 字段清单原本与旧口一致（app.js:429-436：code / name / concept_blocks / style_blocks）。
		// 2026-12-01 多加两个**全量列** concept_blocks_full / style_blocks_full：显示列只留前
		// 5 个板块名、其余进 `…(+27)`，所以在列表里搜「信息安全」会搜不到明明属它的行——
		// 与热度榜「有热度、代表个股空」是同一个根（把截断过的显示串当数据用）。
		// 搜索框问的是「属不属于」，就该看全量列；表里显示的还是短列，不受影响。
		m.grid.Filter = present.RowFilter(s, "code", "name", "concept_blocks", "style_blocks",
			"concept_blocks_full", "style_blocks_full")
	}
	m.rebuildRows()
}

func (m *Model) rebuildRows() {
	m.grid.SetAll(m.raw)
	if m.grid.Selected() == nil {
		m.grid.Select("")
		m.sideInfo = ""
		m.autoSelectFirst()
	}
	m.syncList("row")
	m.syncChartTarget()
}

// 选择绑定业务主键。重排或过滤不依赖旧的行号。
func (m *Model) syncList(table string) {
	st, g := m.listOf(table), m.gridOf(table)
	st.selected.Set(g.SelKey())
	st.rows.Notify()
	m.changed.detail.Notify()
}

// setSort 把 MyGo 表头点击的排序意图落到 Grid。
//
// 必须记住的历史差异（spike 实测）：MyGo **第一次点列头是升序**，而我们的口径
// （table.js / present.Grid.Sort）是「换列默认降序、同列再点翻转」。这里在「换了列」时
// 把方向翻回来，两边排出来的结果才一致；口径本身仍然只有 present 一份。
func (m *Model) setSort(table, colKey string, descending bool) {
	g := m.gridOf(table)
	if g == nil || colKey == "" {
		return
	}
	if g.SortKey != colKey && !descending {
		descending = true // 新列默认降序
	}
	g.SortKey, g.SortAsc = colKey, !descending
	g.Resort()
	m.syncList(table)
	m.changed.footer.Notify()
}

// autoSelectFirst 首轮数据一到就自动选中第一行（旧口 app.js:521-526 的 maybeAutoSelect：
// 「没选中任何行时分时/日K 面板是空的（Python 版会默认看第一只）」）。
// A/B 时旧口一上来右侧就有详情句与两张图，这边要等用户点一下——缺的就是这一步。
//
// 两条限制照旧口：① **已经有选中就一个字都不改**（别抢用户的选择）；
// ② 只在涨停表上做（旧口只对 tblRows 做；走势表那条在 app.js:1272，另在 applyTrend 里接）。
// 这里的「第一行」= **过滤+排序后的显示首行**（旧口是 M.rows[0]，即推送顺序首行；
// 差别只在用户改过排序/过滤之后——那时他早就自己点过行了，两边都不会再自动选）。
func (m *Model) autoSelectFirst() {
	if m.grid.SelKey() != "" {
		return
	}
	rows := m.grid.Rows()
	if len(rows) == 0 {
		return
	}
	row := rows[0]
	key := m.grid.KeyOf(row)
	if m.selectPref != "" {
		// --select 指定了要看哪一行：找到就选它，**找不到就空着**（不擅自换一行，
		// 不然排障时看到的曲线根本不是我要看的那只，还会误以为「这只读得到」）。
		found := false
		for _, r := range rows {
			k := m.grid.KeyOf(r)
			if k == m.selectPref || present.Str(r["code"]) == m.selectPref {
				row, key, found = r, k, true
				break
			}
		}
		if !found {
			// 单独一个「提示过」开关：第一轮表里常常还没有这只（首轮扫描要几十秒），
			// 不能因为提示过一次就把后面真选中的那条也吞掉。
			if !m.selectMissingWarned {
				m.selectMissingWarned = true
				log.Printf("界面：--select=%s 暂时不在表里（%d 行）；宁可空着也不选别的行，等它出现", m.selectPref, len(rows))
			}
			return
		}
		if !m.selectAnnounced {
			m.selectAnnounced = true
			log.Printf("界面：已选中 %s（--select；当前表 %d 行）—— 右侧两张图就是它的", key, len(rows))
		}
	}
	if key == "" {
		return
	}
	m.grid.Select(key)
	m.selectPref = ""
	m.sideInfo = present.SideInfoStock(row)
	m.syncChartTarget()
}

// selectRow 选中当前页那张表的一行（点表行 / 键盘上下 / 热度表双击跳转都会走到这）。
//
// **必须按当前页取 Grid**：五张表各有各的 Grid 与主键（row=code、hot/trend=name、
// event=__k），早先版本写死 m.grid，于是热度/走势页选中会把「个股」的选中改掉，
// 右侧图表也跟着串台。详情句的种类也走 api.ViewSideKind（与 Wails 口同一处定义：
// 只有 row/phase 两张表驱动 #sideInfo，热度/走势/事件三张给空串）。
func (m *Model) selectRow(key string) {
	table := m.currentTable()
	g := m.gridOf(table)
	if g == nil || key == "" || key == g.SelKey() {
		return
	}
	g.Select(key)
	if table == "row" {
		m.selectPref = ""
	}
	m.listOf(table).selected.Set(key)
	defer m.changed.detail.Notify()
	defer m.changed.footer.Notify()
	m.sideInfo = ""
	// 选中变了 → 两张图必须重取（不然切了行还看着上一只的曲线，gate 也拦着不让取）。
	m.syncChartTarget()
	if row := g.Selected(); row != nil {
		switch api.ViewSideKind(table) {
		case "stock":
			m.sideInfo = present.SideInfoStock(row)
		case "concept":
			m.sideInfo = present.SideInfoConcept(row)
		}
	}
}

// sideInfoNow 详情句**按这一行此刻的数据**现算，而不是选中那一刻缓存下来的旧串。
//
// 为什么要现算：`selectRow` 只在「选中变了」那一帧算一次，可这一行的数据每轮还在补
// （首封/开板/涨停价/状态都是越补越全）。2026-12-01 排查 ST 档位时就被它骗过一回：
// 引擎里已经是 涨停价 3.58 / sealed / 首封 09:31:00，界面那句还停在 3.41 / 触板 / 首封 -，
// 看上去像"修了没用"。Wails 口没这个毛病——`side_info` 是跟着每行从 ViewCells 一起回来的
// （`API.md` §2 第 1 条），重绘就是新值。这里等价：读的时候现算，一次纯字符串拼装，
// 不碰引擎、不联网（口径仍旧只有 `present` 那一份）。
func (m *Model) sideInfoNow() string {
	table := m.currentTable()
	kind := api.ViewSideKind(table)
	g := m.gridOf(table)
	if kind == "" || g == nil {
		return m.sideInfo
	}
	row := g.Selected()
	if row == nil {
		return ""
	}
	switch kind {
	case "stock":
		return present.SideInfoStock(row)
	case "concept":
		return present.SideInfoConcept(row)
	}
	return m.sideInfo
}

// chartMarket 选中行的**通达信市场号**（0=深 1=沪 2=北交所）。
//
// 这里曾写过 `intOf(row["market"])` —— 而 41 列契约里 `market` 是**字符串** "SH"/"SZ"/"BJ"
// （现场 dump：108 行 = SZ 61 / SH 46 / BJ 1）。`intOf` 对字符串一律给 0，于是**每一行都按深市去取**：
// 深市碰巧对，沪市那 46 行的分时与日K 全部取不到（用户报的 603306 就是这一类），
// 而且空结果会被引擎当「这天没有分时」的结论缓存住（见 engine.minKey 的注释）。
// 旧 JS 口不读这个字段，它按代码前缀推（app.js:839 `marketOf`），所以旧口没露这个馅。
//
// 口径本身在契约包里（present.RowMarket），因为离线核实（main.go `--probe-minute rows`）也要用同一份。
func chartMarket(row map[string]any) int { return present.RowMarket(row) }

// rowByKey 在涨停表当前快照里按代码找一行（找不到 → nil）。
// 为什么线性找：行数量级是「今天有多少只涨停」（几百），而这里只在**取到图表那一拍**调一次。
func (m *Model) rowByKey(code string) map[string]any {
	if code == "" {
		return nil
	}
	for _, r := range m.raw {
		if present.Str(r["code"]) == code {
			return r
		}
	}
	return nil
}

// minuteWithPrev 给分时**补昨收**。这一步是这次两条要求的开关：
// 没有昨收就没有 0 轴，「以昨收为基准、上下均衡」当场落空。
//
// 现场实拍（2026-12-01 盘中，真站点）：7709 的 0x0fb4 分时**不带 prev**，图上只有一句
// 「昨收未知」，而左边表里同一行的「昨收 14.86」明明有。旧口那里 prevClose 本来就是
// **从选中行给的**（app.js:866-868 `ZTChart.minute(cv, d, {prevClose: r ? r.prev_close : 0})`）——
// 换 UI 时这条也漏了，现在补回。
//
// 两条讲究：① **不原地改** App.* 返回的那张 map（夹具路径会把同一张 map 反复交出来，改了就是改数据源）；
// ② 补上的来源写进 `prev_src`，图上会写「昨收取自选中行」，不假装是站点给的。
func (m *Model) minuteWithPrev(res map[string]any, code string) map[string]any {
	if res == nil || code == "" {
		return res
	}
	if p, ok := anyNum(res["prev"]); ok && p > 0 {
		return res // 站点自己给了，就不越俎代庖
	}
	row := m.rowByKey(code)
	if row == nil {
		return res
	}
	p, ok := anyNum(row["prev_close"])
	if !ok || p <= 0 {
		return res
	}
	out := make(map[string]any, len(res)+2)
	for k, v := range res {
		out[k] = v
	}
	out["prev"] = p
	out["prev_src"] = "选中行"
	return out
}

// jumpToTrend 板块热度表双击 → 切到「板块走势」并选中同一个板块。
// 逐条对齐旧口 app.js:1374-1378（jump_trend）：① 切页；② 走势表是空的就强推一次取数；
// ③ 选中同一行。2026-12-02 起三档都能跳（走势页的名单就是三档各前 25，行业/风格行也取得到日K），
// 而走势表的行主键换成 `类型|板块名`：热度页按 name 拿到的是热度行的键，要按**当前档**
// 拼成走势行的身份（三级口径下聚氨酯/跨境电商/燃料电池 同名；改二级后实测不同名，但只按 name 选随时会选到另一档）。
// 先切页再选行：selectRow 认的是**当前页**的表。
func (m *Model) jumpToTrend(name string) {
	if name == "" {
		return
	}
	m.setTabByName(tabTrend)
	if g := m.gridOf("trend"); g == nil || g.Count() == 0 {
		m.trendForce = true
	}
	m.selectRow(api.TrendRowKey(m.hotKind, name))
}

// currentTable 当前页签对应哪张表（"" = 这个页没有主表）。
func (m *Model) currentTable() string {
	switch m.tabsOn[m.tab] {
	case tabRow:
		return "row"
	case tabPhase:
		return "phase"
	case tabHot:
		return "hot"
	case tabTrend:
		return "trend"
	case tabEvents:
		return "event"
	}
	return ""
}

// csvTable 导出 CSV 的文件名里用的表名。
// 热度页三档共用一张 hot 表：不带档名会导出三个都叫 zt_hot.csv 的文件，
// 现场拿两份根本分不出谁是谁（2026-12-02 加行业档时一并改掉）。其它页照旧。
func (m *Model) csvTable() string {
	table := m.currentTable()
	if table == "hot" {
		return "hot_" + m.hotKind // hot_concept / hot_style / hot_industry
	}
	return table
}

// gridOf 表名 → Grid（界面渲染时统一走这一个入口，列定义与状态都在 present 里）。
func (m *Model) gridOf(table string) *present.Grid {
	switch table {
	case "row":
		return m.grid
	case "phase":
		return m.phaseGrid
	case "hot":
		return m.hotGrid
	case "trend":
		return m.trendGrid
	case "event":
		return m.eventsGrid
	}
	return nil
}

// roundPlan 是「这一拍要取什么」的**值快照**：在 UI 线程算好，worker 只照着取数，
// 取回的结果再回 UI 线程落地。三段各司其职，Model 只在 UI 线程被读被写。
//
// 为什么要绕这一圈（换 UI 时最容易偷工的一处）：
//  1. worker 直接读 m.tab / m.hotKind / m.trendForce，而 UI 线程同时在点按钮写它们 —— 数据竞争；
//  2. `present.TrendGate.Due` 与 `ChartGate` 不只读，**会改**闸门状态；在工作线程调它们
//     等于在工作线程改 Model（上面那条规矩①的破口）；
//  3. 旧口（app.js）的取数全在 JS 事件循环里异步发，界面不会被取数卡住；
//     把 `App.ChartMinute/ChartDay` 放进 win.Update 里调，就是拿 UI 线程等网络 —— 帧会卡。
//
// 所以：**算计划（UI 线程）→ 取数（worker）→ 落地（UI 线程）**。
type roundPlan struct {
	previewAvg         bool
	chartSeq, trendSeq uint64
	promo              bool // 晋级率摘要 + 曲线（promoTTL=2 秒一档；只读引擎发布好的快照，不联网）

	tab       string
	cycle     bool
	cycleDays int

	hotKinds []string // 这一拍要取哪几档热度（热度页取当前档；走势页取全部三档，指纹要用合并名单）

	trend       bool
	trendDays   int
	trendSrc    string
	trendOnline bool

	// 右侧两张图：只给「取不取 + 取什么」，取本身在 worker。
	chartKind  string // "" | stock | block
	chartMkt   int
	chartCode  string
	chartBars  int
	chartBlock string
	// chartBlockKind 板块分时按哪一档找指数码（concept/style/industry）。
	// 合并三档后 name 可能不唯一（三级口径下聚氨酯/跨境电商/燃料电池 同名；二级下实测不同名），
	// 只按名字取分会时被另一档顶包。
	chartBlockKind string
	chartIdx       string
	chartMin       bool
	chartDay       bool
	// chartDayClear：选中换了、但这一行**没有**可取日K 的代码（走势页上来源是东财 BKxxxx
	// 的那几行就没有 880xxx）。不请求，但必须把上一行留下的日K 清掉 —— 否则界面拿着
	// 别的概念的蜡烛图冒充当前这一行（「K线没和品种联通」的另一半）。
	chartDayClear bool
}

// buildPlan 只读 Model、只改 Model 自己的闸门/计数（必须在 UI 线程调）。
// 不做任何取数：那是 worker 的事（规矩②）。
func (m *Model) buildPlan(now time.Time) roundPlan {
	m.syncChartTarget()
	p := roundPlan{previewAvg: m.cycle == nil, trendSeq: m.trendSeq, chartSeq: m.chartSeq}
	// 晋级率摘要+曲线：绑定只读引擎每轮发布好的快照（不联网、不打站点），所以这档闸门
	// 只管界面多久看一眼。**必须比 m.promoAt，不能比 m.lastFetch**：lastFetch 每一拍都会
	// 被行/状态落地刷新一遍（shell.go 落地段末尾），取数泵默认 1 秒一拍 ⇒ `now-lastFetch`
	// 永远到不了 2 秒 ⇒ 除了第一拍（那时 promo 还是 nil）就再也不取，曲线页冻在开机那一刻
	// （2026-12-01 现场：13:11 取到过分母，13:19 界面还是 13:11 那份；另一窗从始至终空态）。
	p.promo = m.promo == nil || now.Sub(m.promoAt) >= promoTTL
	if p.promo {
		m.promoAt = now // 「试过就记」，与 cycleTriedAt 同一套：取不到也不每拍重试
	}
	if m.tab >= 0 && m.tab < len(m.tabsOn) {
		p.tab = m.tabsOn[m.tab]
	}

	// 页签专属：只在「这个页要显示」且「快照过期」时取（周期那 271 个请求绝不能每拍跑）。
	switch p.tab {
	case tabPhase, tabIdent, tabTemp:
		// 闸门看的是「上次**尝试**取」的时刻，不是「上次取成功」的时刻：
		// 失败也占一个 TTL 窗口，否则站点出问题就是每拍 271 个请求。
		last := m.cycleAt
		if m.cycleTriedAt.After(last) {
			last = m.cycleTriedAt
		}
		if now.Sub(last) >= cycleTTL {
			// 天数不再有界面上的下拉（2026-12-01 顶栏精简）：吃 shell.go 的 cycleDays=20，
			// 与旧口 index.html:22-27 的默认档一致；要换 40/60 走命令行/复盘，不给界面入口。
			p.cycle, p.cycleDays = true, cycleDays
		}
	case tabHot:
		// 档位（concept/style/industry）切换要**立刻**重取，不能等 TTL。
		// 只取当前这一档：三档都是读后端每轮快照，没有网络成本，但界面上一屏也只用一档。
		if now.Sub(m.hotAt) >= hotTTL || m.hotKind != m.hotKindFetched {
			p.hotKinds = []string{m.hotKind}
		}
	case tabTrend:
		// 旧口每轮都取 HOT.concept，走势页 60 秒闸门比的是**热度榜指纹**（present.TrendHotKey，
		// 与旧口同一处实现）。我们按页取数，所以在走势页也顺手取热度榜：
		// 不然指纹永远是旧的，闸门就退化成纯 60 秒定时（比 Python 多一倍请求）。
		// 2026-12-02：走势页的名单变成「三档各前 25 合并」，指纹必须覆盖**三档**——
		// 只喂 concept 的话，行业/风格榜换了走势页永远不重取（反过来，用户在热度页切档
		// 会把 hotGrid 换成另一档，喂它算指纹就会出现虚假变化、白取一轮 75 个板块）。
		p.hotKinds = hotKinds
		hk := present.TrendHotKey(m.hotKeyRows())
		// Due 会推进 CheckAt，所以只能在 UI 线程调（这里就是）。
		if m.trendGate.Due(now, hk) || m.trendForce {
			p.trend, p.trendDays, p.trendSrc, p.trendOnline = true, m.trendDays, m.trendSrc, m.trendOnline
		}
	default:
		// **开屏预取一次周期快照**（2026-12-01）：这三页按页取数是对的，但「点开才取」意味着
		// 第一次点进去总要空等一趟取数；后端现在有落盘缓存 + 60 秒 memo，预取一份基本 0 请求
		// （热缓存 0.5 秒），换来三个页签点开就有内容。只预取这一次，往后照旧按页取。
		if m.cycleAt.IsZero() && m.cycleTriedAt.IsZero() {
			p.cycle, p.cycleDays = true, cycleDays
		}
	}

	// 右侧两张图（只有 sideVisible 的那两页有）：**选中变了必须 force**，
	// 否则切到别的票还看着上一只的曲线。TTL 用 present.ChartGate（与旧口同一处）。
	if m.chartPending && !m.needCharts {
		return p
	}
	force := m.needCharts
	m.needCharts = false // 一拍内有效：不消费就会一直 force，变成每拍全量重取
	// 「为什么没有日K」这句话每拍重算：只有下面走势页那一种「这行压根没有指数代码」会填回去。

	switch p.tab {
	case tabRow:
		row := m.grid.Selected()
		if row == nil {
			break
		}
		code := present.Str(row["code"])
		if code == "" {
			break
		}
		changed := force || m.selKey != "s:"+code
		if changed {
			m.selKey = "s:" + code
		}
		p.chartMin = changed || m.chartGate.NeedMinute(now, false)
		p.chartDay = changed || m.chartGate.NeedDay(now, false)
		if p.chartMin || p.chartDay {
			p.chartKind, p.chartMkt, p.chartCode, p.chartBars = "stock", chartMarket(row), code, klineBars
			m.chartsReq++
		}
	case tabTrend:
		row := m.gridOf("trend").Selected()
		if row == nil {
			break
		}
		// 指数字段的键是 **`code`**（present.TrendColumns 那 14 列里 Title=指数 的那一列，
		// 键就叫 code；行上**没有** `index` 这个键）。这里以前写的是 row["index"]，
		// 于是每一行都算出空代码 → `p.chartDay` 恒假 → 下面那张日K 一次都没请求过，
		// 界面只能显示上一张留下的或空的 —— 现场就是「板块走势的K线没和品种联通」。
		// 注意别和涨停页混：涨停页行上的 `code` 是**个股代码**，走势页行上的 `code` 是
		// **通达信板块指数**（概念/风格 880xxx、行业 881xxx；两个 grid 各自的行，
		// 键同名不同义，契约见 present）。
		name, idx := present.Str(row["name"]), present.Str(row["code"])
		kind := present.Str(row["kind"])
		// 选中身份用 `key`（`类型|板块名`）而不是 name：合并三档后「聚氨酯」这类名字
		// 同时是概念行和行业行，用 name 记会让第二行看起来「没换选中」，两张图都不重取。
		ident := present.Str(row["key"])
		if ident == "" {
			ident = name
		}
		if name == "" && idx == "" {
			break
		}
		changed := force || m.selKey != "b:"+ident
		if changed {
			m.selKey = "b:" + ident
		}
		p.chartMin = changed || m.chartGate.NeedMinute(now, false)
		p.chartDay = (changed || m.chartGate.NeedDay(now, false)) && idx != ""
		if changed && idx == "" {
			// 来源是东财（BKxxxx）的那些行没有通达信指数代码 → 不请求，但要清图 + 说清楚。
			p.chartDayClear = true
			m.chartSkip = "这一行的来源没有板块指数代码（只有通达信 880xxx/881xxx 才有日K）"
		}
		if p.chartMin || p.chartDay {
			// 走势页下面那张是**指数日K**（旧口用页内 trend 数据，这里按指数代码直接取），
			// 根数跟着页上「回看」那个下拉走（100/120…），不是涨停页那个固定 45。
			p.chartKind, p.chartBlock, p.chartBlockKind, p.chartIdx, p.chartBars = "block", name, kind, idx, m.trendDays
			m.chartsReq++
		}
	}
	return p
}

// markChartFetched 在**落地那一步**（UI 线程）记下「这一拍真的取过图了」，
// 闸门的时间戳由取数结果推进 —— 与 present.ChartGate 的注释一致（调用方自己记时间）。
func (m *Model) markChartFetched(p roundPlan, now time.Time) {
	if p.chartMin {
		m.chartGate.MinuteAt = now
	}
	if p.chartDay {
		m.chartGate.DayAt = now
	}
}

// exportCSV 把当前表按**显示顺序**导成 CSV（口径：present.Grid.CSV()，与 table.js 的导出同源）。
func (m *Model) exportCSV() string {
	g := m.gridOf(m.currentTable())
	if g == nil {
		return ""
	}
	return g.CSV()
}

func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case nil:
		return 0
	}
	return 0
}

func floatOf(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

// anyNum 把「可能是字符串的数」拧成 float64。行里的字段类型不统一
// （表头排序那里也得自己 ParseFloat，grid.go:165），所以跨字段取值不能只认 float64。
func anyNum(v any) (float64, bool) {
	if f, ok := floatOf(v); ok {
		return f, true
	}
	s, ok := v.(string)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// diagLine 界面上那行小字诊断（换 UI 期间必须能看到「现在取到没有、几行、多久一取」，
// 否则「界面空白」到底是没数据还是没画，根本分不开）。
func (u *uiRuntime) diagLine() string {
	m := u.m
	// **数字必须跟着当前页那张表走**：早先这里写死 m.grid（涨停表），于是在相位页会打出
	// 「表=phase 行=44/44」而相位表其实是空的 —— 这行小字是排障用的，指错表就等于帮倒忙。
	table := m.currentTable()
	g := m.gridOf(table)
	label := table
	if table == "hot" {
		// 热度页三档共用一张 hot 表：不写档名就看不出屏上是概念、风格还是行业，
		// 而这行小字正是用来判「取到的是不是这一档」的。
		label = "hot/" + present.KindLabel(m.hotKind)
	}
	if g == nil {
		label, g = "无主表", m.grid
	}
	// 第三种「表里没几只」：当日候选扫描那一拍没取全（2026-12-02 现场——开屏那 4 分钟里主会话
	// 被站点掐了，回来第一拍五档 0 回包）。以前这只能从 ztgui.log 里看出来，界面上
	// 「行 8/8」看着就像"今天只有 8 只涨停"。`status.cand_ok=false` 就是那个信号。
	unswept := ""
	if v, ok := m.status["cand_ok"]; ok && v == false {
		unswept = " 行情未扫全(下一轮重试)"
	}
	return fmt.Sprintf("表=%s 行=%d/%d 过滤=%q 排序=%s ↑=%v 选中=%s 图表请求=%d 上次取数=%s%s",
		label, g.Visible(), g.Count(), m.filterText,
		orDash(g.SortKey), g.SortAsc, orDash(g.SelKey()),
		m.chartsReq, m.lastFetch.Format("15:04:05"), unswept)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
