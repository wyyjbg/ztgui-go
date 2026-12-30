package uiapp

// promo_paint.go —— 「晋级率曲线」页：纯计算 + 绘制。
//
// 口径全部照旧界面，逐条对着两处出处核：
//   - 几何/画法：charts.js:1017-1127 `curveInner`（= zt_gui.py:1891 `draw_curve` 的 1:1 移植版）
//     绘图区 (56,46)-(W-58,H-44)；左轴 ymax=max(20,min(100,ceil(max/10)*10))、5 格 '%d%%'；
//     右轴 ztop=max(10,ceil(max zt/10)*10)、刻度按 %d 截断；X 按**数组下标**等分（242 点栅格）；
//     每 30 分钟一条竖网格 + HH:MM 标签；右轴「当日涨停家数」虚线(1.2, dash 5/3)；各档 1.6；
//     主线 2.4；峰值点 r=4 + '峰值 HH:MM x.x%'；图例单行，放不下补 '…'。
//   - 数据：`PromoCurve().points`（t/zt/ok/tiers，engine/promo.go:606-622）
//     + `Promotion()`（groups[n].total 是分母、total 是连板总分母，promo.go:303-333）。
//   - 两个勾选真的改画法（app.js:1397-1398 → drawCurve 只重画不重取）：
//     `promoShowSmall` = 旧口 curveSmall → 档位可见性 `groups[n].total>=3` 这条闸门（charts.js:1043）；
//     `promoRightAxis` = 旧口 curveZt → 右轴刻度 + 那条虚线 + 图例那一段。
//
// **色值不新增**：旧口 CURVE_MAIN #ffd166 == theme 的 ColPromo、CURVE_COLORS[0] #4fc3f7 == ColInfo；
// 其余 CURVE_COLORS（#8ee06a/#e05fd0/#ff8a5c/#9aa7ff/#c8b46a）和 CURVE_ZT #7d8896 不在色板里，
// 按「只能用 theme.go 的常量」的要求换成主题色（换到哪几个写在下面的 curveTierCols 注释里）。
//
// 纯计算（解析、量程、刻度、档位可见性、峰值、格式化、图例文本）全在这里且能单测；
// paintCurve 只按算好的坐标画。取数不在这里（见 model.go 的三条线程规矩）。

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"dingpan/internal/present"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ---------- 旧界面的绘图区边距（charts.js:1046 draw_curve 的字面值）----------

const (
	curvePadL = float32(56)
	curvePadR = float32(58)
	curvePadT = float32(46) // 顶上那 46 DIP 放图例(y=18)与轴标题(y=y0-14)
	curvePadB = float32(44) // 底下 44 DIP 放时间刻度
	// draw_curve:1024 `if (W < 160 || H < 130) return;` —— 旧口太小就**什么都不画**。
	// 这里改成写一句「窗口太小」：空盒子在现场等于 bug 报告没人信（其余几张图也这么写）。
	curveMinW     = float32(160)
	curveMinH     = float32(130)
	curveGridRows = 4 // 横向网格 5 条（i=0..4），旧口就是硬分四格而不是 niceTicks
)

// curveKeys 曲线一行的短键名（与 wire 上完全一致：engine.PromoPoint 的 t/zt/ok/tiers）。
var curveKeys = []string{"t", "zt", "ok", "tiers"}

// ---------- 颜色（只取 theme.go 已有的 token；见文件头）----------

var (
	curveMainCol   = ColPromo // CURVE_MAIN #ffd166：与 ColPromo 同一个色值，原样
	curveZtCol     = ColDim   // CURVE_ZT #7d8896：色板里没有，退到最接近的 ColDim #8b95a5
	curveGridCol   = ColLine  // PY.grid #2b2e33 → ColLine #2b3240（本仓库既有的网格色）
	curveFrameCol  = ColLine  // PY.frame #3a3f46 不在色板里 → 网格色（比旧口略暗，纯显示差异）
	curveAxisCol   = ColDim   // PY.axis #8a8f98 / C.muted → ColDim
	curveLegendCol = ColFG    // PY.txt #c9d0d8 → 正文色
	// curveNowCol：「现在」这条竖线。**旧口没有这条**（旧口把线一路画到 15:00），
	// 而 2026-12-01 用户要求「当前时间轴之后不要画线」——右边空白必须能说清是「还没到」，
	// 所以补这条；色板不新增颜色，取既有的 ColNote。
	curveNowCol = ColNote
	// curveTierCols 各档线的颜色。**替换**：旧口 CURVE_COLORS 六色里只有 #4fc3f7 在色板里
	// （= ColInfo），其余五种没有对应 token，按「不新增色值」换成主题色，顺序第 0 条保持不变。
	curveTierCols = []style.Color{ColInfo, ColAcc, ColDown, ColWarn, ColNote, ColDim}
)

// curveTierColor 第 i 条档线的颜色（档位按升序排，所以 i 稳定：同一档每次刷新同色）。
func curveTierColor(i int) style.Color {
	if i < 0 {
		i = 0
	}
	return curveTierCols[i%len(curveTierCols)]
}

// ---------- 取数适配（三种真实形状，全走 chart_paint.go 那套反射工具）----------

var mapAnyType = reflect.TypeOf(map[string]any{})

// rowAsMap 一行 → 底层 map。认三种形状：
//  1. map[string]any（夹具、JSON 回放、present 的 CurvePoint）；
//  2. 带 `Map() map[string]any` 的类型化行（cycle.Row 这类包着 map 的 struct；**不 import 它**，鸭子类型认）；
//  3. 有导出 map[string]any 字段的 struct（同上的兜底）。
//
// 为什么需要这一层：App.CycleSnapshot 回的 temp 是 **[]*cycle.Row**，不是 []map[string]any
// （cycle_wire.go:373 → cycle.Result.Temp []*Row），而 chart_paint.go 的 rowFields 只认
// 「字段名==键名」的结构体（Row 只有一个字段 F），不兜这一层就一个值都取不到。
func rowAsMap(row any) map[string]any {
	switch r := row.(type) {
	case nil:
		return nil
	case map[string]any:
		return r
	}
	if m, ok := row.(interface{ Map() map[string]any }); ok {
		if v := m.Map(); v != nil {
			return v
		}
	}
	rv := reflect.ValueOf(row)
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil
	}
	t := rv.Type()
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).PkgPath != "" || t.Field(i).Type != mapAnyType {
			continue // 非导出字段反射读不到，登记了也是坑
		}
		if v := rv.Field(i); !v.IsNil() {
			return v.Interface().(map[string]any)
		}
	}
	return nil
}

// cellOf 一行里取一个键：map/类型化行走 Map，纯结构体（engine.PromoPoint 这类）走 rowFields。
func cellOf(row any, key string) any {
	if m := rowAsMap(row); m != nil {
		return m[key]
	}
	return rowFields(row, []string{key})[0]
}

// submap 嵌套的 map（tiers 是 map[string]int、groups 是 map[string]*PromoGroup 过完 JSON 的
// map[string]any…）统一成 map[string]any。非 map → nil。
func submap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String {
		return nil
	}
	out := make(map[string]any, rv.Len())
	for _, k := range rv.MapKeys() {
		out[k.String()] = rv.MapIndex(k).Interface()
	}
	return out
}

// ---------- 序列 ----------

// curvePoint 曲线上的一个分钟点。**数值取不到按 0**（旧口 normCurvePoints 就是 num(p.ok, 0)，
// 不是丢点）：这条线是「只数」，0 是真的 0（那一分钟没人封着），拿 NaN 断线才是编数。
type curvePoint struct {
	T     string
	ZT    float64
	Ok    float64
	Tiers map[string]float64
}

// tier 档位 n 的分子（tiers 的键是十进制字符串，与 promo.go:306 itoa(n) 一致）。
func (p curvePoint) tier(n int) float64 {
	if p.Tiers == nil {
		return 0
	}
	return p.Tiers[strconv.Itoa(n)]
}

// promoCurveSeries 解析好的曲线：点列 + 档位分母（Promotion().groups[n].total）。
type promoCurveSeries struct {
	Pts        []promoCurveSeriesPoint // 见下（别名保持调用处简短）
	Tiers      []int                   // groups 的档位，升序
	Denom      map[int]float64         // 档位分母（昨日 n 板只数，固定）
	TotalAll   float64                 // promotion.total（连板总分母）
	PrevDate   string
	HasPromo   bool // promotion.total>0（旧口 `p = promo && num(promo.total,0) ? promo : null`）
	Rows       int  // 取回来的行数（解析前）
	NotNumeric int  // 有多少行的 zt/ok 不是数（按 0 画，但要能说出来）
}

// promoCurveSeriesPoint 就是 curvePoint（起个带前缀的名字避免与别的文件撞名）。
type promoCurveSeriesPoint = curvePoint

// parseCurveSeries 解析曲线点列与分母。points 认 []map[string]any / []engine.PromoPoint /
// []any（JSON 形态）三种，靠 chart_paint.go 的 rowsOf + 这里的 cellOf。
func parseCurveSeries(points any, promo map[string]any) promoCurveSeries {
	s := promoCurveSeries{Denom: map[int]float64{}}
	if promo != nil {
		s.TotalAll, _ = numVal(promo["total"])
		s.PrevDate, _ = promo["prev_date"].(string)
		for k, v := range submap(promo["groups"]) {
			n, err := strconv.Atoi(strings.TrimSpace(k))
			if err != nil {
				continue // 不是档位数字的键（旧口也一样：Number(k) 不是有限数就不进 tiers）
			}
			gm := submap(v)
			if gm == nil {
				continue
			}
			s.Denom[n], _ = numVal(gm["total"])
		}
	}
	s.HasPromo = s.TotalAll > 0
	for n := range s.Denom {
		s.Tiers = append(s.Tiers, n)
	}
	sort.Ints(s.Tiers)

	rows := rowsOf(points)
	s.Rows = len(rows)
	s.Pts = make([]promoCurveSeriesPoint, 0, len(rows))
	for _, row := range rows {
		t, _ := cellOf(row, "t").(string)
		zt, okZT := numVal(cellOf(row, "zt"))
		ok, okOK := numVal(cellOf(row, "ok"))
		if !okZT || !okOK {
			s.NotNumeric++
		}
		pt := curvePoint{T: strings.TrimSpace(t)}
		if okZT {
			pt.ZT = zt
		}
		if okOK {
			pt.Ok = ok
		}
		if tm := submap(cellOf(row, "tiers")); tm != nil {
			pt.Tiers = make(map[string]float64, len(tm))
			for k, v := range tm {
				f, okV := numVal(v)
				if okV {
					pt.Tiers[strings.TrimSpace(k)] = f
				}
			}
		}
		s.Pts = append(s.Pts, pt)
	}
	return s
}

// ---------- 纯计算：量程 / 刻度 / 档位 / 峰值 ----------

// curveVisibleTiers 哪些档位画出来。旧口 charts.js:1043：`opt.small || groups[n].total>=3`
// —— 昨日只有 1~2 只的档，晋级率要么 0% 要么 100%，画出来只会把纵轴撑歪，所以默认不画。
func curveVisibleTiers(tiers []int, denom map[int]float64, showSmall bool) []int {
	out := make([]int, 0, len(tiers))
	for _, n := range tiers {
		if showSmall || denom[n] >= 3 {
			out = append(out, n)
		}
	}
	return out
}

// curvePct 一条「率」：100*分子/分母，分母<=0 → 0（旧口 tierAt 与主线都是这么兜的）。
func curvePct(num, den float64) float64 {
	if den <= 0 {
		return 0
	}
	return 100.0 * num / den
}

// curveYMax 左轴上限：max(20, min(100, ceil(max/10)*10))（draw_curve:1918）。
func curveYMax(vals []float64) float64 {
	mx := 0.0
	for _, v := range vals {
		if v > mx {
			mx = v
		}
	}
	q := math.Ceil(mx/10.0) * 10.0
	if q > 100 {
		q = 100
	}
	if q < 20 {
		q = 20
	}
	return q
}

// curveZTop 右轴上限：max(10, ceil(max/10)*10)（draw_curve:1921）。**没有 100 的封顶**：
// 涨停家数能到两三百，封在 100 那条虚线就出屏了。
func curveZTop(maxZt float64) float64 {
	q := math.Ceil(maxZt/10.0) * 10.0
	if q < 10 {
		q = 10
	}
	return q
}

// hm2Min 'HH:MM' / 'HH:MM:SS' → 当天分钟数（charts.js:967 zt_monitor.hm2min：只取 [0:2] 与 [3:5]）。
func hm2Min(s string) (int, bool) {
	x := strings.TrimSpace(s)
	if len(x) < 5 {
		return 0, false
	}
	h, e1 := strconv.Atoi(x[0:2])
	m, e2 := strconv.Atoi(x[3:5])
	if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// curveTimeIdx 每 every 分钟一条竖网格的下标（draw_curve:1936 `mm % 30 === 0`）。
// 认不出时间的点直接跳过 —— 不是按「每隔 N 个下标」猜，栅格缺分钟时会猜歪。
func curveTimeIdx(pts []promoCurveSeriesPoint, every int) []int {
	out := []int{}
	if every <= 0 {
		return out
	}
	for i, p := range pts {
		mm, ok := hm2Min(p.T)
		if ok && mm%every == 0 {
			out = append(out, i)
		}
	}
	return out
}

// curvePeakIdx 峰值下标：Ok **首次**取到最大值（draw_curve:1955 `>` 才换，所以并列取最早那个）。
func curvePeakIdx(pts []promoCurveSeriesPoint) int {
	ip, best := 0, math.Inf(-1)
	for i, p := range pts {
		if p.Ok > best {
			best, ip = p.Ok, i
		}
	}
	return ip
}

// ---------- 文字（逐字符对齐旧口的 Python 格式化）----------

// curvePctTick 左轴刻度 '%d%%'：Python 的 %.0f 是**半偶舍入**（2.5→2、7.5→8），
// Go 的 'f' 是半程舍入（2.5→3），直接 FormatFloat 会跟旧口差一个数（charts.js:935 pyFix 就是为这条写的）。
func curvePctTick(v float64) string {
	return strconv.FormatFloat(math.RoundToEven(v), 'f', 0, 64) + "%"
}

// curveCountTick 右轴刻度与图例里的只数 '%d'：**截断**不是四舍五入（charts.js:961 pyTrunc）。
func curveCountTick(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "-"
	}
	if v < 0 {
		return strconv.FormatFloat(math.Ceil(v), 'f', 0, 64)
	}
	return strconv.FormatFloat(math.Floor(v), 'f', 0, 64)
}

// curveRateText 峰值读数里的 'x.x%'（Python '%.1f'：同样是半偶舍入）。
func curveRateText(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "-"
	}
	s := strconv.FormatFloat(math.RoundToEven(v*10)/10, 'f', 1, 64)
	return s
}

// curveLegendItem 图例一段（文字 + 线上色）。
type curveLegendItem struct {
	Text string
	Col  style.Color
}

// curveLegendItems 图例内容（draw_curve:1961-1971）：主线一段 + 每个可见档位一段 + 右轴一段。
// 数值取**最后一个点**的只数，跟线上画的末点一致（不是全天的数，别混）。
func curveLegendItems(s promoCurveSeries, vis []int, showZT bool) []curveLegendItem {
	out := []curveLegendItem{}
	if len(s.Pts) == 0 {
		return out
	}
	last := s.Pts[len(s.Pts)-1]
	out = append(out, curveLegendItem{
		Text: fmt.Sprintf("连板总晋级 %s/%s", curveCountTick(last.Ok), curveCountTick(s.TotalAll)),
		Col:  curveMainCol,
	})
	for i, n := range vis {
		out = append(out, curveLegendItem{
			Text: fmt.Sprintf("%d进%d %s/%s", n, n+1, curveCountTick(last.tier(n)), curveCountTick(s.Denom[n])),
			Col:  curveTierColor(i),
		})
	}
	if showZT {
		out = append(out, curveLegendItem{Text: "涨停家数(右轴)", Col: curveZtCol})
	}
	return out
}

// curveEmptyMsg 画布空态。**句子照旧口**（charts.js:1028-1030），不自己编口径。
func curveEmptyMsg(s promoCurveSeries) string {
	if !s.HasPromo {
		return "暂无晋级率曲线（取不到昨日涨停池，或今日尚无连板数据）"
	}
	if len(s.Pts) == 0 {
		return "暂无晋级率曲线（取不到昨日涨停池，或今日尚无连板数据）"
	}
	return ""
}

// curveNotNumericNote 数据脏了要说出来（旧口不说，但这条与 chart_paint.go 的 droppedNote 同一习惯）。
func curveNotNumericNote(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("（%d 个点的 zt/ok 不是数，按 0 画）", n)
}

// ---------- 绘制 ----------

// curveCutIdx 线画到栅格里的第几个点为止（**当前时刻之后不画线**，2026-12-01 用户要求）。
//
// 为什么要裁：后端那份曲线是**整日 242 点栅格**，仍封着的股票段尾会一路填到收盘
// （Python 口径，`sealed_intervals` 段尾截到 14:56/15:00）——不裁的话，盘中就会看到
// 线平直地跑到「还没到的时间」上，像是已经走完了这一天。
//
// 裁的只是**画**：点列本身、读数句子（present.CurveNoteText 的「末点 15:00 …」）
// 都照旧口用整份，跨语言对拍与旧口对照不受影响。
//
// fullDay = 复盘/历史日期（盯盘日期不是今天）→ 整天都画。
// 午休（11:30~12:59）自然停在 11:29 那一点：栅格不留空位，但右边的轴照旧画满。
// 返回 -1 = 一个点都不该画（盘前）。
//
// 已知边角：周末/节假日盯的是「今天」，按钟表裁会在上午 10 点切一刀——但那种日子引擎
// 本来就没有当日封板区间（曲线全 0、页面上是「今日尚无连板数据」那条空态），
// 旧口画的也是一条 0 线，所以不额外查交易日历（那要新绑定，改契约不值）。
func curveCutIdx(pts []promoCurveSeriesPoint, now string, fullDay bool) int {
	if fullDay {
		return len(pts) - 1
	}
	i := -1
	for k, pt := range pts {
		if pt.T == "" {
			continue // 认不出时间的点不参与「现在到哪」的判断（照旧口：跳过）
		}
		if pt.T <= now {
			i = k
			continue
		}
		break // 点列就是栅格升序，后面只会更晚
	}
	return i
}

// curveGeom 算好的绘图区与量程（paintCurve 用；分开写是为了能单测「区太小就别画」这条）。
type curveGeom struct {
	Plot   ui.Rect
	TooBig bool // 窗口太小（旧口直接不画）
}

func curveLayout(r ui.Rect) curveGeom {
	g := curveGeom{Plot: rectInset(r, curvePadL, curvePadR, curvePadT, curvePadB)}
	if r.W < curveMinW || r.H < curveMinH || g.Plot.W < 40 || g.Plot.H < 30 {
		g.TooBig = true
	}
	return g
}

// paintCurve 画晋级率曲线。**没有十字光标**：旧口的 curve 只 bindInteract 了图例点击
// （charts.js:1021 那条路上 st.pick 从没被赋值 → 悬停什么都不显示），这里不自创。
func (u *uiRuntime) paintCurve(p *ui.Painter, r ui.Rect) {
	u.logRenderPath(p)
	p.Fill(r, chBG, 4)

	s := parseCurveSeries(u.m.curve, u.m.promo)
	if msg := curveEmptyMsg(s); msg != "" {
		u.drawCentered(p, r.X+r.W/2, r.Y+r.H/2, 13, msg, curveAxisCol)
		return
	}
	g := curveLayout(r)
	if g.TooBig {
		chartText(p, r.X+8, r.Y+8, fmt.Sprintf("窗口太小（画布只剩 %d×%d DIP，旧口这种情况直接不画）",
			int(r.W), int(r.H)), 11, ColWarn)
		return
	}
	lay := g.Plot
	x0, w := lay.X, lay.W
	y0, h := lay.Y, lay.H
	x1, y1 := x0+w, y0+h
	np := len(s.Pts)

	// **现在画到哪儿**：整日栅格np 个点，但只画到当前时刻那一个（见 curveCutIdx）。
	// 复盘/历史日期（状态里的盯盘日期不是今天）→ 整天都画。
	now := u.nowTime()
	today := now.Format("20060102")
	fullDay := true
	// Opts.Date 空串就是「今天」（状态条里也就不显示日期），所以空串要按今天算，
	// 只有盯的是**别的日子**（历史日期 / --date）才整条都画。
	if d := present.Str(u.m.status["date"]); d == "" || d == today {
		fullDay = false // 今天：盘中，右边那段还没走到
	}
	cut := curveCutIdx(s.Pts, now.Format("15:04"), fullDay)
	nd := cut + 1 // 要画的点数（0 = 盘前，一条都不画）
	if nd > np {
		nd = np
	}

	showSmall, showZT := u.m.promoShowSmall, u.m.promoRightAxis
	vis := curveVisibleTiers(s.Tiers, s.Denom, showSmall)

	// 主线值（连板总晋级率）与各档值 → 同一个左轴量程。量程只看**画出来的那一段**，
	// 不然右边那些「还没到的时间」上重复填的值会把 y 轴钉住。
	main := make([]float64, nd)
	vals := make([]float64, 0, nd*(1+len(vis)))
	maxZt := 0.0
	for i := 0; i < nd; i++ {
		pt := s.Pts[i]
		main[i] = curvePct(pt.Ok, s.TotalAll)
		vals = append(vals, main[i])
		if pt.ZT > maxZt {
			maxZt = pt.ZT
		}
		for _, n := range vis {
			vals = append(vals, curvePct(pt.tier(n), s.Denom[n]))
		}
	}
	ymax := curveYMax(vals)
	ztop := curveZTop(maxZt)

	// X：按**下标**等分（242 点栅格，午休没有点也不留空位）—— 与旧口一致，别改成按时间铺。
	// 注意即使只画到「现在」，刻度仍然是**整条交易日**的（09:30…15:00），
	// 用户 2026-12-01 要的就是这个：横坐标 = 交易时间轴，现在之后没线。
	xs := make([]float32, np)
	for i := 0; i < np; i++ {
		xs[i] = scaleX(i, np, x0, w)
	}

	// 横向网格 5 条 + 左轴 % 刻度 +（勾了右轴才有的）只数刻度。
	for i := 0; i <= curveGridRows; i++ {
		rv := ymax * float64(i) / float64(curveGridRows)
		cv := ztop * float64(i) / float64(curveGridRows)
		y := scaleY(rv, 0, ymax, y0, h)
		p.Line(x0, y, x1, y, 1, curveGridCol)
		lbl := curvePctTick(rv)
		u.drawRightText(p, x0-8, y-6, 12, lbl, curveAxisCol)
		if showZT {
			chartText(p, x1+8, scaleY(cv, 0, ztop, y0, h)-6, curveCountTick(cv), 12, curveAxisCol)
		}
	}
	// 竖网格：每 30 分钟一条 + HH:MM 标签（认不出时间的点跳过）。
	for _, i := range curveTimeIdx(s.Pts, 30) {
		if i >= np {
			continue
		}
		p.Line(xs[i], y0, xs[i], y1, 1, curveGridCol)
		u.drawCentered(p, xs[i], y1+4, 12, s.Pts[i].T, curveAxisCol)
	}
	// 画框（旧口先画框再画线，免得框压住线）。这里放在线之前，同一条规矩。
	p.Border(lay, curveFrameCol, 1, 0)

	// 右轴：当日涨停家数（虚线 1.2 / dash 5-3）。**只有勾了右轴才画** —— 勾掉就没有这条线、
	// 没有右列刻度、图例少一段（与旧口 chk('curveZt') 完全一致）。
	if showZT && nd >= 2 {
		// 虚线折线只能走 Path.Dash（StrokePolyline 没有虚线口）：逐段画。数值上面已经把非数按 0
		// 处理过，不会出现 NaN，也就不会莫名断线。
		zp := make([][2]float32, nd)
		for i := 0; i < nd; i++ {
			zp[i] = [2]float32{xs[i], scaleY(s.Pts[i].ZT, 0, ztop, y0, h)}
		}
		u.strokeDashedPolyline(p, zp, 1.2, curveZtCol, 5, 3)
	}

	// 各档晋级率（1.6）。档位可见性受「显示小样本档位」控制：不勾就跳过 total<3 的档。
	p.Clip(lay, 0, func() {
		if nd >= 2 {
			for i, n := range vis {
				ys := make([]float32, nd)
				for j := 0; j < nd; j++ {
					ys[j] = scaleY(curvePct(s.Pts[j].tier(n), s.Denom[n]), 0, ymax, y0, h)
				}
				p.StrokePolyline(pairXY(xs[:nd], ys), 1.6, curveTierColor(i))
			}
			// 主线（连板总晋级率，2.4）压在最上面。
			mainY := make([]float32, nd)
			for j := 0; j < nd; j++ {
				mainY[j] = scaleY(main[j], 0, ymax, y0, h)
			}
			p.StrokePolyline(pairXY(xs[:nd], mainY), 2.4, curveMainCol)
		}
		if nd == 1 {
			// 只有开盘那一分钟：一个点连不成线，打个点至少让人看到「线刚开始」。
			u.drawDot(p, xs[0], scaleY(main[0], 0, ymax, y0, h), 3, curveMainCol)
		}
	})

	// **「现在」这条竖线**（旧口没有，是有意加的）：裁掉当前时刻之后的线之后，
	// 右边那段空白必须能说清是「还没到」而不是「断了/没数据」。标签用当前时刻。
	if nd >= 1 && !fullDay {
		nx := xs[cut]
		p.Line(nx, y0, nx, y1, 1, curveNowCol)
		lbl := "现在 " + s.Pts[cut].T
		lw := u.textW(p, lbl, 11)
		tx := nx + 4
		if tx+lw > x1 {
			tx = nx - 4 - lw
		}
		chartText(p, tx, y0+2, lbl, 11, curveNowCol)
	}
	if nd == 0 {
		u.drawCentered(p, (x0+x1)/2, y0+h/2-6, 12,
			fmt.Sprintf("还没到开盘（现在 %s）：横轴是一整个交易日的时间轴", now.Format("15:04")), curveAxisCol)
	}

	// 峰值点 + 读数（draw_curve:1955-1958）——只看**画出来的那一段**。
	ip := curvePeakIdx(s.Pts[:nd])
	if ip >= 0 && ip < nd {
		px, py := xs[ip], scaleY(main[ip], 0, ymax, y0, h)
		u.drawDot(p, px, py, 4, curveMainCol)
		u.drawCentered(p, px, py-16-8, 12,
			fmt.Sprintf("峰值 %s %s", s.Pts[ip].T, curveRateText(main[ip])+"%"), curveMainCol)
	}

	// 图例（单行，放不下就截断补 '…' —— 旧口按 9*len(txt) 估宽，这里用 MeasureText，更准）。
	lx := x0 + 6
	legY := r.Y + 18 // 旧口图例在画布 y=18；Draw 的 r 是**窗口坐标**，不加 r.Y 就会画到品牌栏上去
	for _, it := range curveLegendItems(s, vis, showZT) {
		if lx > x1-90 {
			u.drawRightText(p, x1-6, r.Y+10, 12, "…", curveAxisCol)
			break
		}
		p.Line(lx, legY, lx+18, legY, 3, it.Col)
		chartText(p, lx+22, r.Y+12, it.Text, 12, curveLegendCol)
		lx += 26 + u.textW(p, it.Text, 12)
	}
	// 轴标题（旧口 gText(x0-8, y0-14) / gText(x1+8, y0-14)）
	titleY := lay.Y - 22
	u.drawRightText(p, x0-8, titleY, 12, "晋级率", curveAxisCol)
	if showZT {
		chartText(p, x1+8, titleY, "涨停只数", 12, curveAxisCol)
	}
	if nt := curveNotNumericNote(s.NotNumeric); nt != "" {
		u.drawRightText(p, x1, y1+18, 11, nt, ColWarn)
	}
}

// pairXY 两条平行切片 → StrokePolyline 要的点列。
func pairXY(xs, ys []float32) [][2]float32 {
	n := len(xs)
	if len(ys) < n {
		n = len(ys)
	}
	out := make([][2]float32, n)
	for i := 0; i < n; i++ {
		out[i] = [2]float32{xs[i], ys[i]}
	}
	return out
}

// strokeDashedPolyline 虚线折线：逐段 Path+Dash（旧口右轴那条是 dash 5/3、线宽 1.2）。
func (u *uiRuntime) strokeDashedPolyline(p *ui.Painter, pts [][2]float32, width float32, col style.Color, dash, gap float32) {
	if len(pts) < 2 {
		return
	}
	for i := 1; i < len(pts); i++ {
		p.StrokePath((&ui.Path{}).MoveTo(pts[i-1][0], pts[i-1][1]).LineTo(pts[i][0], pts[i][1]).Dash(0, dash, gap), width, col)
	}
}

// drawCentered 水平居中（x 是中心）。Painter.Text 的 y 是文字**上沿**。
func (u *uiRuntime) drawCentered(p *ui.Painter, cx, yTop float32, size float32, s string, col style.Color) {
	if s == "" {
		return
	}
	u.drawRightText(p, cx+u.textW(p, s, size)/2, yTop, size, s, col)
}

// drawRightText 右对齐（x 是右边界）。
func (u *uiRuntime) drawRightText(p *ui.Painter, rightX, yTop, size float32, s string, col style.Color) {
	if s == "" {
		return
	}
	chartText(p, rightX-u.textW(p, s, size), yTop, s, size, col)
}
