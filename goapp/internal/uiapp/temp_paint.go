package uiapp

// temp_paint.go —— 「情绪温度」页：纯计算 + 绘制。
//
// 口径照旧界面两处出处：
//   - 画法/几何：charts.js:1327-1467 `tempAvgInner`（app.js:662 调它：
//     `ZTChart.tempAvg($('#cvTemp'), c.temp, c.avg || [], {})`）
//     上图=温度**折线**（2026-11-28 按要求把温度柱取消了，只剩线 + 分档刻度 + 逐日读数），
//     下图=880003 平均股价日K + 它自己的量带；上下**共用一套交易日 X 轴**，
//     轴只保留温度覆盖的那些天（charts.js:1338-1341）。
//   - 数据：`cycle:snapshot` 的 `temp`（date/zt_n/lb_max/broken/temp/label，cycle/data.go:267-304）
//     与 `avg`（d/o/h/l/c/a/v，cycle_wire.go:292-309）。**两个字段后端都给了**，
//     所以这两张图不缺输入字段（缺的是界面侧的取数适配，见 tempRowMaps 注释）。
//   - 空态句子照旧口：「无数据」+「还没有温度数据（等周期线程算出第一份）」（charts.js:1335、311-315）；
//     880003 没有 → 「无数据（880003 平均股价暂时取不到）」（charts.js:1428）；
//     窗口太小 → 「窗口太小」（charts.js:1349）。
//   - 悬停十字光标 + 读数（charts.js:1445-1466）：旧口**有**，所以这里接。
//
// 颜色只用 theme.go 已有的 token：温度线 C.main #ffd166 == ColPromo（同一个色值）；
// 分档色 tempHot/tempMid/tempCool（#ff6b6b/#ffd166/#7fb0d0）色板里没有，按「不新增色值」退到
// ColUp / ColPromo / ColInfo（见 tempColorOf）；蜡烛仍是 ColUp/ColDown（与旧口同一色值）。

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ---------- 旧界面的分区几何（charts.js:1348-1355 的字面值）----------

const (
	tempPadL = float32(46)
	tempPadR = float32(46)
	tempPadT = float32(34) // 上面 34 DIP 放 header
	tempPadB = float32(18) // 下面 18 DIP 放日期刻度（footer 再往下是画布外）
	tempFoot = float32(14) // footer 那行字占的高度（旧口画在 H-4，会压在日期刻度下面）
	// 上图（温度）占「top..bottom」的 42%，中间留 22 DIP 空档（charts.js:1351-1352）。
	tempTopFrac = 0.42
	tempGap     = float32(22)
	tempMinH    = float32(150) // charts.js:1349 `g.H < 150` → 占位「窗口太小」
	tempMinW    = float32(40)  // x1-x0 < 40 同上
	// 880003 那张的量带占它自己高度的 16%（charts.js:1354）
	tempVolRatio = 0.16
)

// tempBands 上图的分档刻度（charts.js:1378 bands，**顺序与文字照旧口**）。
var tempBands = []struct {
	v    float64
	name string
}{
	{20, "冰点"}, {40, "退潮"}, {60, "温和"}, {80, "亢奋"},
}

// tempKeys 温度一行的短键名（与 cycle 的行、旧口 normTemp 完全一致）。
var tempKeys = []string{"date", "temp", "label", "zt_n", "lb_max", "broken"}

// ---------- 序列 ----------

// tempPoint 一个交易日的温度行。ZT/LB/Broken 允许是「后端没给」（旧口 num(x, null) 就是 null）。
type tempPoint struct {
	Date   string  // 原样（cycle 这里给的是**字符串**日期，见 data.go:268 的注释）
	Key    string  // 归一化日期键，用来跟 880003 的 int 日期对齐
	Temp   float64 // 取不到按 0（旧口 num(x.temp, 0)）
	Label  string
	ZT     float64
	HasZT  bool
	LB     float64
	HasLB  bool
	Broken float64
	HasBr  bool
}

// tempSeries 解析好的温度序列。
type tempSeries struct {
	P       []tempPoint
	Rows    int
	Dropped int // 连日期都取不到的行（这种行画不出点，必须能说出来）
}

// tempRowMaps 温度页的行来源（归一化成 []map[string]any）。
//
// 为什么要这层兜底：model.applyCycle 的 `cyc["temp"].([]map[string]any)` 断言**认不出来**
// —— App.CycleSnapshot 回的 temp 是 []*cycle.Row（cycle_wire.go:373 / cycle.Result.Temp），
// 于是 m.tempRows 一直是空的。这里不改 model.go/shell.go（不是我的文件），直接读 m.cycle，
// 用 rowAsMap 认 *cycle.Row 那个包着 map 的形状。m.tempRows 哪天被接上了也照常优先。
func tempRowMaps(m *Model) []map[string]any {
	if m == nil {
		return nil
	}
	if len(m.tempRows) > 0 {
		return m.tempRows
	}
	rows := rowsOf(m.cycle["temp"])
	if len(rows) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if mp := rowAsMap(row); mp != nil {
			out = append(out, mp)
		}
	}
	return out
}

// dayKey 日期归一化：字符串 "20261113"/"2026-11-13"、数字 20261113 → 都成 8 位数字键。
// 认不出来就返回去掉空白的原样（旧口也是按 String(d) 当键，认不出就各自成一组）。
func dayKey(v any) string {
	s := ""
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		s = x
	default:
		if f, ok := numVal(x); ok {
			s = strconv.FormatFloat(f, 'f', 0, 64)
		} else {
			s = fmt.Sprint(x)
		}
	}
	d := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	if len(d) == 8 {
		return d
	}
	if len(d) > 8 { // 带时间的脏值：取前 8 位
		return d[:8]
	}
	return strings.TrimSpace(s)
}

// parseTempSeries 解析温度行（map 行 / *cycle.Row 这类类型化行都认）。
func parseTempSeries(rows any) tempSeries {
	var s tempSeries
	list := rowsOf(rows)
	s.Rows = len(list)
	s.P = make([]tempPoint, 0, len(list))
	for _, row := range list {
		fs := make([]any, len(tempKeys))
		for i, k := range tempKeys {
			fs[i] = cellOf(row, k)
		}
		key := dayKey(fs[0])
		if key == "" {
			s.Dropped++
			continue // 没有日期就不知道这个点摆在哪，只能丢
		}
		p := tempPoint{
			Date:  cellText(fs[0]),
			Key:   key,
			Label: strings.TrimSpace(cellText(fs[2])),
		}
		if v, ok := numVal(fs[1]); ok {
			p.Temp = v
		}
		p.ZT, p.HasZT = numVal(fs[3])
		p.LB, p.HasLB = numVal(fs[4])
		p.Broken, p.HasBr = numVal(fs[5])
		s.P = append(s.P, p)
	}
	return s
}

// cellText 任何值 → 可印的文本（nil/缺键给空串，不印 "<nil>"）。
func cellText(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// tempAxisDates 上图/下图共用的日期轴：温度覆盖的那些天，去重 + 升序（charts.js:1338-1341）。
// 为什么按字符串排：日期是 YYYYMMDD，字典序就是时间序（旧口 dates.sort() 同一件事）。
func tempAxisDates(p []tempPoint) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, x := range p {
		if !seen[x.Key] {
			seen[x.Key] = true
			out = append(out, x.Key)
		}
	}
	sort.Strings(out)
	return out
}

// tempByDate 日期键 → 温度行下标。
func tempByDate(p []tempPoint) map[string]int {
	out := make(map[string]int, len(p))
	for i, x := range p {
		out[x.Key] = i // 同一天重复出现时取最后一条（旧口 tBy[d] = T[i] 也是覆盖）
	}
	return out
}

// tempAvgIndex 日期轴上的每一天 → avg 日K 里对应的下标（没有就 -1，旧口直接留空根）。
func tempAvgIndex(b barSeries, dates []string) []int {
	by := make(map[string]int, len(b.D))
	for i, d := range b.D {
		by[strconv.Itoa(d)] = i
	}
	out := make([]int, len(dates))
	for i, k := range dates {
		out[i] = -1
		if idx, ok := by[k]; ok {
			out[i] = idx
		}
	}
	return out
}

// tempClamp 温度画进 [0,100] 的固定量程（旧口 YT 就是 clamp(v,0,100)/100）。
// 为什么不跟着数据缩放量程：温度的 20/40/60/80 分档是**口径**，量程一随数据走
// 「看着像 80 度」就可能其实是 30 度。
func tempClamp(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// tempBandName 分档文案（charts.js:152-159 tempBand）：只在行里没有 label 时兜底。
func tempBandName(v float64) string {
	t := tempClamp(v)
	switch {
	case t >= 80:
		return "亢奋"
	case t >= 60:
		return "温和偏热"
	case t >= 40:
		return "温和"
	case t >= 20:
		return "退潮"
	}
	return "冰点"
}

// tempColorOf 分档色。**替换**：旧口 tempHot/tempMid/tempCool = #ff6b6b/#ffd166/#7fb0d0，
// 色板里只有中间那档有对应 token（ColPromo），上下两档按「不新增色值」退到 ColUp（热）/ColInfo（冷）。
func tempColorOf(v float64) style.Color {
	t := tempClamp(v)
	switch {
	case t >= 80:
		return ColUp
	case t < 40:
		return ColInfo
	}
	return ColPromo
}

// tempLabelEvery 逐日读数的最小间隔（charts.js:1389-1390）：
// 点距 >=30 DIP 就每个都写，否则按 34 DIP 一个反推。
func tempLabelEvery(stepPx float32) int {
	if stepPx >= 30 {
		return 1
	}
	if stepPx <= 0 {
		return 1
	}
	n := int(math.Round(34 / float64(stepPx)))
	if n < 1 {
		n = 1
	}
	return n
}

// tempDateEvery X 轴日期标签/竖网格的间隔（charts.js:1431 `Math.max(1, Math.floor(n/8))`）。
func tempDateEvery(n int) int {
	e := n / 8
	if e < 1 {
		e = 1
	}
	return e
}

// tempPriceDigits 880003 那根轴的位数（charts.js:134-139 priceDigits）。
func tempPriceDigits(lo, hi float64) int {
	r := math.Abs(hi - lo)
	switch {
	case r >= 2000:
		return 0
	case r >= 200:
		return 1
	}
	return 2
}

// tempDayShort 20261113 → 11-13（charts.js:118 fmtDay：不是 8 位就原样）。
func tempDayShort(key string) string {
	if len(key) == 8 {
		return key[4:6] + "-" + key[6:8]
	}
	return key
}

// tempDayFull 20261113 → 2026-11-13（charts.js:119 fmtDayFull）。
func tempDayFull(key string) string {
	if len(key) == 8 {
		return key[0:4] + "-" + key[4:6] + "-" + key[6:8]
	}
	return key
}

// tempHeadRight 头部右侧那句读数（charts.js:1440，逐段照旧口：
// 「当前温度 N（label）  涨停 X 只  最高 Y板  炸板率 Z%」）。
func tempHeadRight(p []tempPoint) string {
	if len(p) == 0 {
		return ""
	}
	t := p[len(p)-1]
	lbl := t.Label
	if lbl == "" {
		lbl = tempBandName(t.Temp)
	}
	s := fmt.Sprintf("当前温度 %s（%s）", strconv.FormatFloat(tempClamp(t.Temp), 'f', 0, 64), lbl)
	if t.HasZT {
		s += "  涨停 " + strconv.FormatFloat(t.ZT, 'f', 0, 64) + " 只"
	}
	if t.HasLB {
		s += "  最高 " + strconv.FormatFloat(t.LB, 'f', 0, 64) + "板"
	}
	if t.HasBr {
		s += "  炸板率 " + strconv.FormatFloat(t.Broken, 'f', 0, 64) + "%"
	}
	return s
}

// tempFooterNote 页底那句口径（charts.js:1441-1442，分档部分从 tempBands 生成，不会跟刻度脱钩）。
func tempFooterNote() string {
	names := make([]string, 0, len(tempBands))
	for _, b := range tempBands {
		names = append(names, strconv.FormatFloat(b.v, 'f', 0, 64)+" "+b.name)
	}
	return "X 轴按交易日对齐（只保留温度覆盖的交易日）；880003 缺的根直接留空，a/v 为 null 按 0 处理；温度分档：" +
		strings.Join(names, " / ")
}

// cycleErr 周期快照自带的错误句（cycle_wire.go:348/368/376 写的 error 键）。
// 界面上要原样打出来——「为什么这张图是空的」比留白有用。
func cycleErr(cyc map[string]any) string {
	if cyc == nil {
		return ""
	}
	if s, ok := cyc["error"].(string); ok {
		return s
	}
	return ""
}

// cycleAvgBars 周期快照里的 880003 日K（cycle:snapshot.avg）。
// 走 chart_paint.go 的 parseBarSeries（同一套反射适配 + 「旧→新」的顺序纠偏）。
func cycleAvgBars(cyc map[string]any) (barSeries, int) {
	if cyc == nil {
		return barSeries{}, 0
	}
	rows := rowsOf(cyc["avg"])
	return parseBarSeries(map[string]any{"bars": cyc["avg"]}), len(rows)
}

// ---------- 绘制 ----------

// tempPanels 算好的两个分区。
type tempPanels struct {
	X0, X1   float32
	Top      float32 // 上图（温度）顶
	TempBot  float32 // 上图（温度）底
	CTop     float32 // 下图顶
	CBot     float32 // 下图底（含它自己的量带）
	Lower    chartLayout
	TooSmall bool
}

func tempLayout(r ui.Rect) tempPanels {
	p := tempPanels{
		X0:  r.X + tempPadL,
		X1:  r.X + r.W - tempPadR,
		Top: r.Y + tempPadT,
	}
	// footer 那行字要留给它自己：旧口画在 H-4，日期刻度在 bottom+9（H-9），两行会打架，
	// 所以这里把 bottom 抬高 tempFoot（纯显示取舍，不改任何数值口径）。
	bottom := r.Y + r.H - tempPadB - tempFoot
	p.CBot = bottom
	p.TempBot = p.Top + float32(math.Round(float64(bottom-p.Top)*tempTopFrac))
	p.CTop = p.TempBot + tempGap
	p.Lower = layoutChart(ui.Rect{X: p.X0, Y: p.CTop, W: p.X1 - p.X0, H: p.CBot - p.CTop}, 0, 0, 0, 0, 0, tempVolRatio)
	if p.X1-p.X0 < tempMinW || r.H < tempMinH || p.TempBot-p.Top < 30 {
		p.TooSmall = true
	}
	return p
}

// paintTemp 画情绪温度（上=温度折线，下=880003 日K）。px/py/over 来自画布指针事件。
func (u *uiRuntime) paintTemp(p *ui.Painter, r ui.Rect, px, py float32, over bool) {
	u.logRenderPath(p)
	p.Fill(r, chBG, 4)

	rows := tempRowMaps(u.m)
	ts := parseTempSeries(rows)
	avg, avgRows := cycleAvgBars(u.m.cycle)
	errTxt := cycleErr(u.m.cycle)

	// 旧口 header 在画布顶部 15px 处（charts.js:324-326）：这里要加 r.Y —— Draw 的 r 是**窗口坐标**，
	// 画布不在窗口原点（真窗口里漏了就会盖到品牌栏上）。
	chartText(p, r.X+10, r.Y+7, "情绪温度 / 平均股价", 13, ColFG)
	if h := tempHeadRight(ts.P); h != "" {
		u.drawRightText(p, r.X+r.W-10, r.Y+7, 12, h, ColDim)
	}

	// 空态：句子照旧口，绝不留白。
	if len(ts.P) == 0 && avgRows == 0 {
		u.drawCentered(p, r.X+r.W/2, r.Y+r.H/2-16, 13, "无数据", ColDim)
		u.drawCentered(p, r.X+r.W/2, r.Y+r.H/2, 12, "还没有温度数据（等周期线程算出第一份）", ColDim)
		if errTxt != "" {
			u.drawCentered(p, r.X+r.W/2, r.Y+r.H/2+18, 12, "周期取数： "+errTxt, ColWarn)
		}
		return
	}

	lay := tempLayout(r)
	if lay.TooSmall {
		chartText(p, r.X+10, r.Y+28, fmt.Sprintf("窗口太小（画布只剩 %d×%d DIP，温度图至少要高 %d）",
			int(r.W), int(r.H), int(tempMinH)), 11, ColWarn)
		return
	}

	dates := tempAxisDates(ts.P)
	byDate := tempByDate(ts.P)
	n := len(dates)
	if n == 0 {
		// 只有 avg、没有 temp：旧口的轴就是按 avg 的日期铺（src = T.length ? T : A）。
		n = len(avg.D)
	}
	x0, w := lay.X0, lay.X1-lay.X0
	step, body := bandStep(n, w, 0.66)
	xt := func(i int) float32 { return bandX(i, x0, step) }
	yT := func(v float64) float32 { return scaleY(tempClamp(v), 0, 100, lay.Top, lay.TempBot-lay.Top) }

	// ---- 上图：分档刻度（虚线）+ 100/0 两端 + 画框 ----
	for _, b := range tempBands {
		y := yT(b.v)
		p.StrokePath((&ui.Path{}).MoveTo(x0, y).LineTo(lay.X1, y).Dash(0, 3, 3), 1, curveGridCol)
		lbl := strconv.FormatFloat(b.v, 'f', 0, 64) + " " + b.name
		u.drawRightText(p, x0-4, y-6, 11, lbl, ColDim)
	}
	u.drawRightText(p, x0-4, lay.Top-6, 11, "100", ColDim)
	u.drawRightText(p, x0-4, lay.TempBot-6, 11, "0", ColDim)
	p.Border(ui.Rect{X: x0, Y: lay.Top, W: w, H: lay.TempBot - lay.Top}, curveFrameCol, 1, 0)

	// ---- 下图：880003 日K ----
	hasIdx := avgRows > 0 && len(avg.C) > 0
	if hasIdx {
		lo, hi, ok := extentOf(avg.H, avg.L)
		if !ok {
			hasIdx = false
		} else {
			if hi-lo < 1e-9 {
				hi += 0.5
				lo -= 0.5
			}
			pad2 := (hi - lo) * 0.06
			lo, hi = lo-pad2, hi+pad2
			dg := tempPriceDigits(lo, hi)
			kTop, kH := lay.Lower.Price.Y, lay.Lower.Price.H
			for i := 0; i <= 4; i++ {
				pr := lo + (hi-lo)*float64(i)/4
				y := scaleY(pr, lo, hi, kTop, kH)
				p.Line(x0, y, lay.X1, y, 1, curveGridCol)
				if i%2 == 0 {
					u.drawRightText(p, x0-4, y-6, 11, strconv.FormatFloat(pr, 'f', dg, 64), ColDim)
				}
			}
			p.Border(ui.Rect{X: x0, Y: kTop, W: w, H: kH}, curveFrameCol, 1, 0)
			vmax := 0.0
			for _, v := range avg.V {
				if v > vmax {
					vmax = v
				}
			}
			idx := tempAvgIndex(avg, dates)
			p.Clip(lay.Lower.Plot, 0, func() {
				for i, at := range idx {
					if at < 0 || at >= len(avg.C) {
						continue // 缺的根直接留空（旧口就是这么裁的，不补值）
					}
					up := avg.C[at] >= avg.O[at]
					col := ColDown
					if up {
						col = ColUp
					}
					x := xt(i)
					p.Line(x, scaleY(avg.H[at], lo, hi, kTop, kH), x, scaleY(avg.L[at], lo, hi, kTop, kH), 1, col)
					t1 := scaleY(math.Max(avg.O[at], avg.C[at]), lo, hi, kTop, kH)
					t2 := scaleY(math.Min(avg.O[at], avg.C[at]), lo, hi, kTop, kH)
					if t2-t1 < 1 {
						t2 = t1 + 1
					}
					p.Fill(ui.Rect{X: x - body/2, Y: t1, W: body, H: t2 - t1}, col, 0)
					if vh := volBarH(avg.V[at], vmax, lay.Lower.Vol.H); vh > 0 {
						p.Fill(ui.Rect{X: x - body/2, Y: lay.Lower.Vol.Y + lay.Lower.Vol.H - vh, W: body, H: vh}, col.Alpha(0.62), 0)
					}
				}
			})
			chartText(p, x0+4, kTop+2, fmt.Sprintf("平均股价 880003（%d 个交易日）", n), 11, ColDim)
		}
	} else {
		u.drawCentered(p, (x0+lay.X1)/2, (lay.CTop+lay.CBot)/2-8, 12, "无数据（880003 平均股价暂时取不到）", ColDim)
	}

	// ---- 温度折线（上图主角）----
	line := make([][2]float32, 0, n)
	for i, k := range dates {
		at, ok := byDate[k]
		if !ok {
			continue
		}
		line = append(line, [2]float32{xt(i), yT(ts.P[at].Temp)})
	}
	if len(line) > 1 {
		// 旧口这条是 dash [2,2]、宽 1.2（charts.js:1402）：温度柱取消后，这条线就是唯一的形状，
		// 保持虚线才跟旧口一眼对得上。
		u.strokeDashedPolyline(p, line, 1.2, ColPromo, 2, 2)
	}

	// 逐日读数（label + 数值）与小圆点：间隔按旧口公式，另外**按文字宽度再放宽**
	// （旧口按点数猜间隔，20 日 + 长 label 时会糊成一排，这里只改密度、不改内容）。
	every := tempLabelEvery(step)
	nextFree := float32(math.Inf(-1))
	for i, k := range dates {
		at, ok := byDate[k]
		if !ok {
			continue
		}
		t := ts.P[at]
		x := xt(i)
		y := yT(t.Temp)
		lbl := t.Label
		if lbl == "" {
			lbl = tempBandName(t.Temp)
		}
		lbl = strings.TrimSpace(lbl) + " " + strconv.FormatFloat(tempClamp(t.Temp), 'f', 0, 64)
		tw := u.textW(p, lbl, 11)
		if i%every == 0 || i == n-1 {
			if x-tw/2 >= nextFree {
				u.drawCentered(p, x, y-9-11, 11, lbl, tempColorOf(t.Temp))
				nextFree = x + tw/2 + 6
				u.drawDot(p, x, y, 1.8, ColPromo)
			}
			continue
		}
		if x >= nextFree {
			u.drawDot(p, x, y, 1.8, ColPromo)
		}
	}

	// ---- 共用的 X 轴：竖网格贯穿上下两图 + 日期标签 ----
	e := tempDateEvery(n)
	for i := 0; i < n; i += e {
		x := xt(i)
		p.Line(x, lay.Top, x, lay.TempBot, 1, curveGridCol)
		if hasIdx {
			p.Line(x, lay.CTop, x, lay.CBot, 1, curveGridCol)
		}
		u.drawCentered(p, x, lay.CBot+3, 11, tempDayShort(dates[i]), ColDim)
	}
	chartText(p, r.X+10, r.Y+r.H-tempFoot, tempFooterNote(), 11, ColDim)

	// ---- 悬停：贯穿两图的竖线 + 读数（旧口 charts.js:1450-1466 有这条，所以接上）----
	if !over || n == 0 {
		return
	}
	wx, wy := r.X+px, r.Y+py
	if !rectHas(ui.Rect{X: x0 - 2, Y: lay.Top, W: w + 4, H: lay.CBot - lay.Top + 10}, wx, wy) {
		return
	}
	i := nearestIndexBand(wx, x0, step, n)
	if i < 0 || i >= n {
		return
	}
	x := xt(i)
	p.StrokePath((&ui.Path{}).MoveTo(x, lay.Top).LineTo(x, lay.CBot).Dash(0, 3, 3), 1, ColAcc)
	k := dates[i]
	lines := []readoutLine{{tempDayFull(k), ColFG}}
	if at, ok := byDate[k]; ok {
		t := ts.P[at]
		lbl := t.Label
		if lbl == "" {
			lbl = tempBandName(t.Temp)
		}
		lines = append(lines,
			readoutLine{fmt.Sprintf("温度 %s  %s", strconv.FormatFloat(tempClamp(t.Temp), 'f', 0, 64), lbl), tempColorOf(t.Temp)})
		lines = append(lines, readoutLine{fmt.Sprintf("涨停 %s 只  最高 %s板",
			numOrDash(t.ZT, t.HasZT), numOrDash(t.LB, t.HasLB)), ColDim})
		lines = append(lines, readoutLine{"炸板率 " + numOrDash(t.Broken, t.HasBr) + "%", ColDim})
	} else {
		lines = append(lines, readoutLine{"温度 无数据", ColDim})
	}
	if at, ok := avgAt(avg, k); ok {
		ac := pctOf(avg.C[at], avg.O[at])
		col := ColUp
		if avg.C[at] < avg.O[at] {
			col = ColDown
		}
		lines = append(lines, readoutLine{fmt.Sprintf("平均股价 %s  %s", chartPrice(avg.C[at]), chartPct(ac)), col})
		lines = append(lines, readoutLine{"量 " + chartVol(avg.V[at]), ColDim})
	} else {
		lines = append(lines, readoutLine{"平均股价 无数据（按空根处理）", ColDim})
	}
	u.drawReadout(p, x0+4, lay.Top+2, 11, lines)
}

// avgAt 880003 日K 里按日期键取那根。
func avgAt(b barSeries, key string) (int, bool) {
	n, err := strconv.Atoi(key)
	if err != nil {
		return 0, false
	}
	for i, d := range b.D {
		if d == n {
			return i, true
		}
	}
	return 0, false
}

// numOrDash 读数里的数：后端没给就写 '-'（旧口 num(v,null) 也是「没有」而不是 0）。
func numOrDash(v float64, has bool) string {
	if !has {
		return "-"
	}
	return strconv.FormatFloat(v, 'f', 0, 64)
}
