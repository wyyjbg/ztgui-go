package present

// 文案与读数：逐字抄 app.js 的 renderStatus / renderCyclePanels / renderIdentity /
// promoSummaryText / promoNoteText / curveNoteText / trendRows / trendNoteText /
// trendHotKey / showSideInfo / drawTrend / boot 里那几段。
//
// 为什么在 Go 里再写一遍中文文案：这些句子是**口径说明**（分母是什么、哪来的降级、
// 为什么末点和列表晋级率一致），不是装饰。散在前端时换 UI 就要重敲一遍，
// 敲错一个字对拍就白对。前端只留模板（<b>/<span class>），句子从这儿出。

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 固定文案（改这里，别在模板里写死）。
const (
	PromoInitial      = "晋级率：计算中…"
	FootLeftReady     = "窗口就绪"
	ChannelPull       = "通道 Pull"
	ChannelEvents     = "通道 Events"
	IdentSub          = "二阶段龙头 / 新卡位（rank-1 计数模型）"
	IdentEmptyCopy    = "还没有辨识度候选：周期快照里的 obs（S2/S3）为空，或还没刷新过周期。点「刷新周期」。"
	IdentNoCand       = "无候选"
	TrendBusy         = "板块日K取数中…"
	TrendBusyAgain    = "取数中…"
	BlockMinBusyText  = "正在取板块分时（7709，每板块 1 个请求）…"
	TrendNoHotCopy    = "板块日K：还没有热度榜数据（等一轮行情或切到复盘）"
	TrendNoBarsCopy   = "还没有该板块的日K（点「重新取数」）"
	MinuteNoDataCopy  = "该日无分时数据"
	MinuteConceptCopy = "板块指数没有分时，看下面的日K"
	MinutePickCopy    = "选中一行看分时"
	ChartPickCopy     = "选中一行看分时 / 日K"
	TopMoversCopy     = "当前非交易时段/尚未扫到涨停，显示本轮涨幅前 30（点“启动”开始盯盘）"
	CycleAskCopy      = "[周期] 正在重算板块情绪周期（%d 日，可能要几十秒）…"
	RenderSentinel    = "[渲染] 模型里有 %d 行但表格 0 行：前端渲染出错（日志页 / ztgui.log 有细节）"
	RowsEmptyWarn     = "[数据] 连续 8 次 Rows() 为空：看“日志”页有没有扫描相关的报错"
	ChannelSwitchCopy = "[通道] 事件通道 3s 无动静 → 改用 Pull 长轮询兜底"
	BindingWaitCopy   = "[绑定] window.go.api.App 未就绪：界面会先空着，每 2s 重试（若长期这样说明绑定没注入）"
	BindingReadyCopy  = "[绑定] 绑定已就绪"
)

// orStr = JS `a || b`（空串/缺失都算 falsy）。
func orStr(v any, def string) string {
	if s := Str(v); s != "" {
		return s
	}
	return def
}

// orNum = JS `(a || 0)` 这类「取不到就当 0」的写法。
func orNum(v any, def float64) float64 {
	if n, ok := Num(v); ok {
		return n
	}
	return def
}

// fnum = JS `num(v, 0)` 在**算术**里的效果：不可数就当 0（null - null = 0）。
func fnum(v any) float64 { return orNum(v, 0) }

// orRow：JS 里 `var s = r.s || {}` 那种「可能整个字段缺失」的写法。
func orRow(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// Bit 状态条上的一段：文本 + 可选的样式 token（err 那段）。
// JS 里是 '站点 <b>…</b>'，这里只给纯文本，加粗/着色归前端。
type Bit struct {
	Text  string `json:"text"`
	Class string `json:"class,omitempty"`
}

// StatusBits = app.js `renderStatus` 的 bits（10 段，出现条件也照搬）。
//
//	rowCount 用表格的 count()（不是 Rows() 的长度）—— 状态条上那个「行」是**渲染出来的行数**，
//	这正是哨兵能发现「模型有行但表格 0 行」的原因，别拿模型行数糊过去。
//
// 引擎的 `tdx_dead` **故意不在这十段里**（2026-11-30 定调）：它一轮里就可能翻来翻去，
// 挂在状态条上等于给界面加噪音；要看就看日志页那一行或 `Status()` 的字段。
func StatusBits(s Row, rowCount int, cycleDate string, lastCycleAt time.Time, usePull bool) []Bit {
	var b []Bit
	add := func(text, class string) { b = append(b, Bit{Text: text, Class: class}) }

	add("站点 "+orStr(s["site"], "-"), "")
	if d := Str(s["date"]); d != "" {
		add("日期 "+d, "")
	}
	// '轮 ' + (s.round || s.round_no || 0)：0 也算 falsy，所以 round=0 会去看 round_no
	rnd := s["round"]
	if fnum(rnd) == 0 && fnum(s["round_no"]) != 0 {
		rnd = s["round_no"]
	}
	add("轮 "+JSNumber(orNum(rnd, 0)), "")
	if _, ok := s["scan_ms"]; ok {
		add("扫描 "+JSNumber(fnum(s["scan_ms"]))+"ms", "")
	}
	add("行 "+strconv.Itoa(rowCount), "")
	if _, ok := s["tracked"]; ok {
		add("跟踪 "+JSNumber(fnum(s["tracked"])), "")
	}
	if p := Str(s["phase"]); p != "" {
		add("时段 "+p, "")
	}
	if cycleDate != "" {
		at := ""
		if !lastCycleAt.IsZero() {
			at = " @" + lastCycleAt.Format("15:04:05") // toLocaleTimeString('zh-CN',{hour12:false})
		}
		add("周期 "+cycleDate+at, "")
	}
	if e := Str(s["err"]); e != "" {
		add("错误 "+e, "err")
	}
	if usePull {
		add(ChannelPull, "")
	} else {
		add(ChannelEvents, "")
	}
	return b
}

// StatusLine = bits.join(' · ')（状态条整行的文本形态）。
func StatusLine(bits []Bit) string {
	parts := make([]string, 0, len(bits))
	for _, b := range bits {
		parts = append(parts, b.Text)
	}
	return strings.Join(parts, " · ")
}

// RowsMeta = `tblRows.count() + ' 只'`。
func RowsMeta(n int) string { return strconv.Itoa(n) + " 只" }

// FootRight = '行 X / 相位 Y / 事件 Z / 日志 W'。
func FootRight(rows, phase, events, logs int) string {
	return fmt.Sprintf("行 %d / 相位 %d / 事件 %d / 日志 %d", rows, phase, events, logs)
}

// PhaseMeta = '周期 {date}（{days} 个交易日）· N 个概念'。
func PhaseMeta(date string, days, n int) string {
	return fmt.Sprintf("周期 %s（%d 个交易日）· %d 个概念", date, days, n)
}

// ---------------- 晋级率（render_promo / render_curve） ----------------

// PromoSummaryText = app.js `promoSummaryText`：顶部那条「N进M x/y=z%」摘要。
// 逐字符照 Python 的 '%d进%d %d/%d=%.0f%%'（GUI 自算，不用后端 lines）。
//
// 取数条件照 JS：`!p || !p.prev_date || !num(p.total, 0)` —— 注意这里 total 走的是
// **严格** num()，所以 total 是字符串 "30" 也算取不到（与下面 CurveNoteText 的
// truthy(p.total) 不同；两处本来就写得不一样，这里不替它们统一）。
func PromoSummaryText(p Row) string {
	if p == nil || Str(p["prev_date"]) == "" {
		return "晋级率：取不到上一交易日涨停池"
	}
	if n, ok := Num(p["total"]); !ok || n == 0 {
		return "晋级率：取不到上一交易日涨停池"
	}
	groups, _ := p["groups"].(map[string]any)

	// 档位升序；保留原始键名去取组（JS 是 groups[Number(k)]，键名就是 JSON 里那个）
	type gk struct {
		key string
		n   float64
	}
	var gs []gk
	for k := range groups {
		f, err := strconv.ParseFloat(strings.TrimSpace(k), 64)
		if err != nil || f != f {
			continue // isFinite
		}
		gs = append(gs, gk{k, f})
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].n < gs[j].n })

	parts := make([]string, 0, len(gs))
	for _, g := range gs {
		gm, _ := groups[g.key].(map[string]any)
		gm = orRow(gm)
		tot, okv := fnum(gm["total"]), fnum(gm["ok"])
		parts = append(parts, fmt.Sprintf("%s进%s %s/%s=%s%%",
			PyInt(g.n), PyInt(g.n+1), PyInt(okv), PyInt(tot), PyFix(ratio100(okv, tot), 0)))
	}
	out := "晋级率（昨日 " + Str(Get(p, "prev_date")) + " 涨停 " + PyInt(Get(p, "y_total")) + " 只）：" +
		strings.Join(parts, "  ") + // 两个空格（Python '  '.join）
		" ｜ 连板总晋级 " + PyInt(Get(p, "ok")) + "/" + PyInt(Get(p, "total")) +
		"=" + PyFix(Get(p, "rate"), 1) + "%" +
		" ｜ 今日连板 " + PyInt(Get(p, "ladder_now")) + " 只"
	// 分母来源不是主口径时必须说出来（Go 口 2026-12-01 新加的退路）：
	// 7709 自算那份（全市场 5,500+ 只日线）还在扫，先拿东财涨停池顶上 ——
	// 同一串数字，口径不一样。旧口不会带这个标记，所以旧口那几条逐字符对照不受影响。
	if note := promoDenomNote(p); note != "" {
		out += "（" + note + "）"
	}
	return out
}

// promoDenomNote 分母是「顶上」的那份时给一句话，否则空串。
func promoDenomNote(p Row) string {
	if strings.Contains(Str(p["src"]), "未扫出") {
		return "分母是东财涨停池顶上：7709 自算那份还在扫，一到就换回"
	}
	return ""
}

// ratio100 = JS `tot ? 100.0*okv/tot : 0.0`。
func ratio100(okv, tot float64) float64 {
	if tot == 0 {
		return 0
	}
	return 100.0 * okv / tot
}

// PromoNoteText = app.js `promoNoteText`：今日连板但昨日池里没有的个股（口径差异）。
func PromoNoteText(p Row) string {
	if p == nil {
		return ""
	}
	orph, _ := p["orphans"].([]any)
	if len(orph) == 0 {
		return ""
	}
	bits := make([]string, 0, len(orph))
	for _, raw := range orph {
		o, _ := raw.([]any)
		var code, name string
		var ban any = Undef // JS: o[2] 不存在 → Number(undefined) → '-'
		if len(o) > 0 {
			code = Str(o[0])
		}
		if len(o) > 1 && o[1] != nil {
			name = Str(o[1])
		}
		if len(o) > 2 {
			ban = o[2]
		}
		bits = append(bits, code+" "+name+"("+PyInt(ban)+"板)")
	}
	return "口径差异：" + strings.Join(bits, "、") + " 不在昨日池"
}

// CurvePoint 是 PromoCurve 的一个点（t=时间，ok=连板晋级数，zt=涨停家数）。
type CurvePoint = Row

// CurveNoteText = app.js `curveNoteText`：曲线页下面那行读数（峰值/末点/全天升降/涨停家数）。
// 里面全是 PYFIX/PYINT 口径，和画图共用同一份规则，所以必须在 Go 里也保持一致。
func CurveNoteText(p Row, pts []CurvePoint) string {
	if p == nil || !truthy(p["total"]) || len(pts) == 0 {
		return "晋级率曲线：需要上一交易日涨停池做分母（引擎每轮自动取）"
	}
	pk, zpk := pts[0], pts[0]
	var nz0 Row
	for _, q := range pts {
		if fnum(q["ok"]) > fnum(pk["ok"]) {
			pk = q
		}
		if fnum(q["zt"]) > fnum(zpk["zt"]) {
			zpk = q
		}
		if nz0 == nil && fnum(q["zt"]) > 0 {
			nz0 = q
		}
	}
	first := nz0
	if first == nil {
		first = pts[0]
	}
	last := pts[len(pts)-1]
	tr := fnum(last["ok"]) - fnum(first["ok"])
	fade := ""
	if fnum(pk["ok"])-fnum(last["ok"]) >= 2 { // render_curve:1877-1879
		fade = "  ‖  尾盘回落：" + Str(Get(pk, "t")) + " 的 " + PyInt(Get(pk, "ok")) +
			" 只到收盘只剩 " + PyInt(Get(last, "ok")) + " 只（高位股开始松）"
	}
	trend := "持平"
	switch {
	case tr < 0:
		trend = "退潮"
	case tr > 0:
		trend = "升温"
	}
	tot := fnum(p["total"])
	return "读数：连板晋级 峰值 " + Str(Get(pk, "t")) + " " + PyInt(Get(pk, "ok")) + "/" + PyInt(tot) +
		"=" + PyFix(ratio100(fnum(pk["ok"]), tot), 1) + "%" +
		" ｜ 末点 " + Str(Get(last, "t")) + " " + PyInt(Get(last, "ok")) + "/" + PyInt(tot) +
		"=" + PyFix(ratio100(fnum(last["ok"]), tot), 1) + "%" +
		" ｜ 全天" + trend + "（" + PyInt(Get(first, "ok")) + "→" + PyInt(Get(last, "ok")) + "）" + fade +
		"  ‖  涨停家数 峰值 " + PyInt(Get(zpk, "zt")) + " 只 @ " + Str(Get(zpk, "t")) +
		"，末点 " + PyInt(Get(last, "zt")) + " 只" +
		"  ‖  午后仍上行＝情绪未退潮；拐头向下＝高位股开始出货" +
		"  ‖  分子按逐笔「价格在涨停价上」统计，炸板未回封的个股段尾截到 14:56（避开收盘集合竞价），故末点与列表晋级率一致"
}

// ---------------- 板块热度（concept / style / industry 三档） ----------------

// HotKindNote 热度页页内口径小字（按当前档给）。三档放同一张表里最容易犯的错是
// 拿行业的只数去和概念的只数比：行业是**一对一**（每股只挂一个行业，各组相加=当日封板只数），
// 概念/风格是**多对多**（一只票会算进多个板块，相加会远超封板只数）。
// Wails 口 app.js 里有同一份文案的副本，由 frontend_check.mjs 对账（两边必须逐字一致）。
func HotKindNote(kind string) string {
	switch kind {
	case "industry":
		return "行业互斥：同一只股票只归一个行业，各组相加=当日封板只数；与概念/风格榜不可横比"
	case "concept", "style":
		return "板块可重叠：一只涨停股会同时算进多个板块，各组相加会超过当日封板只数"
	}
	return ""
}

// ---------------- 板块走势 ----------------

// TrendRows = app.js `trendRows`：BlockTrend 的原始行 → 走势表 14 列。
// （注意：这是显示层映射，不是后端字段改名；BlockTrend 的 wire 结构不动。）
func TrendRows(list []Row) []Row {
	out := make([]Row, 0, len(list))
	for _, r := range list {
		s, _ := r["s"].(map[string]any)
		s = orRow(s)
		br := "-"
		if Has(s, "up_today") {
			br = PyInt(Get(s, "up_today")) + "/" + PyInt(Get(s, "down_today"))
		}
		bw := "-"
		if Has(s, "breadth20") {
			bw = PyFix(Get(s, "breadth20"), 0) + "%"
		}
		ma := "-"
		if Has(s, "above_ma20") {
			if truthy(Get(s, "above_ma20")) {
				ma = "上"
			} else {
				ma = "下"
			}
		}
		rng := "-"
		if Has(s, "range") {
			rng = Str(Get(s, "range"))
		}
		// 身份键：合并三档后 name 可能不唯一（三级口径下现场同名：聚氨酯/跨境电商/燃料电池；
		// 行业改二级后实测同名 0 个（269/161/128 三份名单求交），但键照旧带 kind——名字来自外部文件）。
		// 后端每行都带 key（api.TrendRowKey）；这里兜一层是为了旧夹具/手工喂进来的行也能落地，
		// 缺 kind 就按概念档算（与 trend.BlockKline 的默认一致）。
		kind := Str(Get(r, "kind"))
		if kind == "" {
			kind = "concept"
		}
		key := Str(Get(r, "key"))
		if key == "" {
			key = kind + "|" + Str(Get(r, "name"))
		}
		out = append(out, Row{
			"key":  key,
			"kind": kind,
			"name": Str(Get(r, "name")),
			"cnt":  r["cnt"],
			"src":  r["src"],
			"code": r["code"],
			"rng":  rng,
			"chg":  PySigned(Get(s, "chg"), 2),
			"c20":  PySigned(Get(s, "chg20"), 2),
			"c5":   PySigned(Get(s, "chg5"), 2),
			"td":   PySigned(Get(s, "today"), 2),
			"hi":   PySigned(Get(s, "from_hi"), 2),
			"ma":   ma,
			"br":   br,
			"bw":   bw,
		})
	}
	return out
}

// TrendNoteText = app.js `trendNoteText`：板块走势页的口径说明（含降级/近似那几档）。
// 2026-12-02：这一页不再只有概念，指数码从「880xxx 一种」变成「概念/风格 880xxx + 行业 881xxx」，
// 而东财那条退路只对概念有效 —— 说明文案必须说实话，否则风格/行业行缺失会让人以为坏了。
func TrendNoteText(list []Row) string {
	var n709, ntdx int
	var stale []string
	for _, r := range list {
		if Str(r["via"]) == "7709" {
			n709++
		}
		if strings.HasPrefix(Str(r["src"]), "通达信") {
			ntdx++
		}
		if truthy(r["note"]) {
			stale = append(stale, Str(r["name"]))
		}
	}
	nem := len(list) - ntdx
	// 2026-11-28 取数清理：只有在线两档（7709 / 东财），不再有「本机 vipdoc」这一档
	base := fmt.Sprintf("口径：通达信板块指数 880xxx（概念/风格）+ 881xxx（行业）共 %d 个（7709 在线K线 %d 个：含当天那根、每根带板块涨/跌家数）；东财 BKxxxx（联网，只对概念档有效，是东财自己的概念口径）%d 个。同名板块两家的成分股并不完全一致，表里的来源列就是当前用的那家。", ntdx, n709, nem)
	if len(stale) > 0 {
		more := ""
		if len(stale) > 8 {
			more = "…"
		}
		base += fmt.Sprintf("  另有 %d 个板块走了降级/近似（7709 当日无数据或东财近似名）：%s%s。",
			len(stale), strings.Join(stale[:min(8, len(stale))], "、"), more)
	}
	return base
}

// TrendHotKey = app.js `trendHotKey`：热度榜指纹（'名:家数' 逗号连接），60 秒闸门比它。
// 不可数的 cnt 打成 "null"（与 JS `num(x.cnt,0)` → null 的字符串化一致）。
func TrendHotKey(list []Row) string {
	parts := make([]string, 0, len(list))
	for _, x := range list {
		n, ok := Num(x["cnt"])
		s := "null"
		if ok {
			s = JSNumber(n)
		}
		parts = append(parts, Str(x["name"])+":"+s)
	}
	return strings.Join(parts, ",")
}

// ---------------- 右侧详情区（showSideInfo / drawTrend 的标题） ----------------

// SideInfoConcept 相位/热度行选中时的一行详情。
func SideInfoConcept(r Row) string {
	if r == nil {
		return ""
	}
	strength := "-"
	if v := Get(r, "strength"); !isUndef(v) { // JS: r.strength === undefined ? '-' : Math.round(r.strength)
		n, _ := Coerce(v)
		strength = JSNumber(JSRound(n))
	}
	div := ""
	if truthy(r["divergent"]) {
		div = " · 背离!"
	}
	return "相位 " + orStr(r["phase"], "") + " · 强度 " + strength +
		" · 涨停 " + JSNumber(orNum(r["zt_n"], 0)) + "/" + JSNumber(orNum(r["members"], 0)) + " 成分" +
		" · 最高 " + JSNumber(orNum(r["lb_max"], 0)) + " 板" + div +
		" · 理由: " + orStr(r["reason"], "")
}

// SideInfoStock 个股行选中时的一行详情（承接表格里被省略的长文本）。
//
// **2026-12-01 按用户要求去掉「概念 / 风格」两段**（页面重点突出）。这两样的完整清单
// 本来就在表格里：「最热概念」列给短版、鼠标 tooltip 给全量（`title_of=concept_blocks_full`），
// 「所属风格板块」同理 —— 所以这里去掉不丢信息，只是不再把一行几十个字塞到分时图上面。
// 剩下的都是「这一行数字怎么来的」：涨停价/昨收/首封(+来源)/逐笔首封/开板(+来源)/封板分钟。
func SideInfoStock(r Row) string {
	if r == nil {
		return ""
	}
	return "涨停价 " + F2(r["limit_up"]) + " · 昨收 " + F2(r["prev_close"]) +
		" · 首封 " + orStr(r["first_seal"], "-") + "（" + orStr(r["first_seal_src"], "-") + "）" +
		" · 逐笔首封 " + orStr(r["tick_first_seal"], "-") + " · " + opensSideText(r) +
		" · 封板 " + JSNumber(orNum(r["seal_minutes"], 0)) + " 分钟"
}

// opensSideText 详情句里的「开板」那一段：数字 + 它是谁数出来的。
//
// 为什么要带来源（2026-12-01）：本站点盘中 0x0fb5 对**当天**返回 0 笔（昨天同时刻 1,8xx~4,1xx 笔），
// 所以盘中这个数其实是当日 1 分钟数出来的**下限**（一分钟之内开了又回封的看不见），
// 收盘后逐笔一到才换成秒级那份。写成「开板(逐笔) 0」就是把"没数据"报成"没开过板"。
// 负数/缺失 = 今天没数过 → 「开板 -」。
func opensSideText(r Row) string {
	n, ok := Num(r["tick_opens"])
	if !ok || n < 0 {
		return "开板 -"
	}
	lbl := opensSrcLabel(Str(r["_opens_src"]))
	if lbl == "" {
		return "开板 " + JSNumber(n)
	}
	return "开板 " + JSNumber(n) + "（" + lbl + "）"
}

// opensSrcLabel `open_times_src` → 中文来源标签（与 engine 写的值一一对应）。
func opensSrcLabel(src string) string {
	switch src {
	case "tick":
		return "逐笔"
	case "minute":
		return "当日分时，下限"
	case "poll":
		return "盯盘轮询"
	case "pool":
		return "涨停池"
	}
	return ""
}

// ChartTitleStock 个股页图表标题：'002613 名 · 分时 2026-11-30'（日期由后端给出，不能自己猜）。
func ChartTitleStock(code, name, minuteDate string) string {
	who := strings.TrimSpace(code + " " + name)
	if ds := ymdDash(minuteDate); ds != "" {
		return who + " · 分时 " + ds
	}
	return who
}

// ChartTitleTrend 板块走势页标题：'板块指数 880552 板块名'。
// 2026-12-02 这一页三类板块共用，指数码可能是 880xxx（概念/风格）或 881xxx（行业），
// 「概念指数」这个说法不再对。
func ChartTitleTrend(index, sel string) string {
	return "板块指数 " + orStr(anyStr(index), "") + " " + orStr(anyStr(sel), "")
}

func anyStr(s string) any { return s }

// ymdDash '20261130' → '2026-11-30'（不是 8 位就原样不显示）。
func ymdDash(ds string) string {
	if len(ds) != 8 {
		return ""
	}
	return ds[0:4] + "-" + ds[4:6] + "-" + ds[6:8]
}

// ChartMeta = `(bd.src || ”) + (' 日K ' + n + ' 根')`。
func ChartMeta(src string, bars int) string {
	if bars <= 0 {
		return src
	}
	return src + " 日K " + strconv.Itoa(bars) + " 根"
}

// MinuteEmptyText 分时空态文案：后端给了 err 就用它（err 里说明是哪一天、为什么没有）。
func MinuteEmptyText(err string) string {
	if err != "" {
		return err
	}
	return MinuteNoDataCopy
}

// ---------------- 辨识度（renderIdentity） ----------------

// IdentItem 一个候选（score 原样显示：缺失给 '-'）。
type IdentItem struct {
	Score string `json:"score"`
	Code  string `json:"code"`
	Name  string `json:"name"`
	Text  string `json:"text"` // text || dims.join('、')
}

// IdentGroup 一组候选：leader2=二阶段龙头 / newlead=新卡位。
type IdentGroup struct {
	Key   string      `json:"key"`
	Label string      `json:"label"`
	Items []IdentItem `json:"items"`
}

// IdentCard 一个概念的辨识度卡片。
type IdentCard struct {
	Concept string       `json:"concept"`
	Sub     string       `json:"sub"`
	Groups  []IdentGroup `json:"groups"`
}

// IdentGroups 卡片里两组的顺序与中文名（抄 app.js 的 [['leader2','二阶段龙头'],['newlead','新卡位']]）。
var IdentGroups = [][2]string{{"leader2", "二阶段龙头"}, {"newlead", "新卡位"}}

// IdentCards = app.js `renderIdentity` 的数据部分（DOM 交给前端）。
//
// 顺序：JS 走 Object.keys(ident)，而 ident 是 Go map JSON 化的 —— 键本来就是字典序，
// 所以这里排序后输出，与浏览器今天看到的顺序一致。
// identList 卡片里一组的候选列表。JSON 化之后是 `[]any`，但进程内直传（MyGo 口）可能是
// `[]map[string]any` 或强类型切片 —— 早先这里只认 `[]any`，断言一失败就静默变成
// 「8 张卡片、每组 0 个候选」，界面上就是「辨识度这一页没数据」，日志里卡片数却还是 8。
// 所以这里按 kind 兜住任意切片，别再让类型差异伪装成"没数据"。
func identList(v any) []any {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		return x
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	out := make([]any, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		out = append(out, rv.Index(i).Interface())
	}
	return out
}

func IdentCards(ident Row) []IdentCard {
	if len(ident) == 0 {
		return nil
	}
	names := make([]string, 0, len(ident))
	for k := range ident {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]IdentCard, 0, len(names))
	for _, name := range names {
		e, _ := ident[name].(map[string]any)
		e = orRow(e)
		card := IdentCard{Concept: name, Sub: IdentSub}
		for _, pair := range IdentGroups {
			g := IdentGroup{Key: pair[0], Label: pair[1]}
			list := identList(e[pair[0]])
			for _, raw := range list {
				x, _ := raw.(map[string]any)
				x = orRow(x)
				it := IdentItem{
					Code: Str(x["code"]),
					Name: Str(x["name"]),
				}
				// JS: x.score === undefined ? '-' : x.score。引擎从不写 null（只会省略键），
				// 所以这里把 null 也归到 '-'，而不是 JS 那种打成 "null" 的样子。
				if v := Get(x, "score"); isUndef(v) || v == nil {
					it.Score = "-"
				} else {
					it.Score = Str(v)
				}
				it.Text = Str(Get(x, "text"))
				if it.Text == "" {
					dims := identList(x["dims"])
					ps := make([]string, 0, len(dims))
					for _, d := range dims {
						ps = append(ps, Str(d))
					}
					it.Text = strings.Join(ps, "、")
				}
				g.Items = append(g.Items, it)
			}
			card.Groups = append(card.Groups, g)
		}
		out = append(out, card)
	}
	return out
}

// ---------------- 事件流 / 日志 / 占位行 ----------------

// EventRows = app.js `renderEvents`：尾部 800 条 + 现造复合主键 __k。
// （__k 必须带下标：同一秒同一只票同一事件可能出现两次，不能合并成一行。）
func EventRows(events []Row) []Row {
	start := len(events) - EventTail
	if start < 0 {
		start = 0
	}
	out := make([]Row, 0, len(events)-start)
	for i := start; i < len(events); i++ {
		e := events[i]
		r := Row{}
		for k, v := range e {
			r[k] = v
		}
		r["__k"] = fmt.Sprintf("%s|%s|%s|%d", orStr(e["time"], ""), orStr(e["code"], ""), orStr(e["event"], ""),
			len(events)-EventTail+(i-start)) // JS 的下标算法照搬：短表时是负数，但一样唯一
		out = append(out, r)
	}
	return out
}

// TailStrings = JS `arr.slice(-n)`（日志框取尾部 1500 行）。
func TailStrings(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// LogBoxText = `M.logs.slice(-1500).join('\n')`。
func LogBoxText(logs []string) string {
	return strings.Join(TailStrings(logs, LogTail), "\n")
}

// PlaceholderRows = app.js boot 里 TopMovers → 占位行（非交易时段先给涨幅前 30 顶着）。
// 字段名与默认值必须照抄：这些行会进表格、也会进「导出 CSV」。
func PlaceholderRows(list []Row) []Row {
	out := make([]Row, 0, len(list))
	for _, x := range list {
		out = append(out, Row{
			"code":           x["code"],
			"name":           x["name"],
			"status":         "touch",
			"price":          x["price"],
			"chg_pct":        x["chg_pct"],
			"prev_close":     x["prev_close"],
			"limit_up":       x["limit_up"],
			"seal_amount":    0,
			"first_seal":     "-",
			"last_seal":      "-",
			"open_times":     0,
			"board_type":     "-",
			"lianban":        "",
			"style_blocks":   "-",
			"concept_blocks": "-",
			"first_seal_src": "涨幅榜占位",
			"obs_time":       x["obs_time"],
		})
	}
	return out
}

// TrendDoneLog / BlockMinuteLog：取数完成后的两条日志（文案与 Python 侧对齐）。
func TrendDoneLog(n, days int, src string, online bool) string {
	return fmt.Sprintf("板块日K完成：%d 个板块（%d 日，源=%s，联网补=%s）", n, days, src, boolJS(online))
}

func BlockMinuteLog(ok, total int, date int) string {
	return fmt.Sprintf("板块分时完成：%d/%d（7709 0x0fb4，date=%s）", ok, total, JSNumber(float64(date)))
}

func boolJS(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
