package uiapp

// charts.go —— 右侧两张图：**当日分时**（折线 + 面积 + 昨收基准 + 量能 + 分时均价）与
// **日K**（蜡烛实体/上下影 + MA5/10/20 + 量能 + 昨收基准 + 坐标轴），两张都带十字光标与悬停读数。
//
// 绘制层的用法照抄 spike\mygo_p1\chart.go（那份在本机实测出图：D3D11、242 点分时、45 根 K），
// 十字光标与悬停读数是原型没有的，这里自己搭。**纯计算与取数适配全在 chart_paint.go**
// （映射、MA/VWAP、量能刻度、命中下标、空态句子、格式化 —— 那份有 headless 测试），
// 这个文件只干两件事：按算好的坐标画、把指针位置喂给命中判定。
//
// 核对过的 MyGo v0.10.0 事实（都在 vendor 源码里，file:line）：
//   - Painter.Line 只画水平/垂直线，两点都不同时就会画成包围盒较长的那条边
//     （vendor/github.com/egoist/mygo/ui/paint.go:1763-1778）→ 斜线一律走 StrokePolyline
//     （ui/polyline.go:9-19：GPU 上逐段画成圆角矩形，专给「每帧都变的折线」；
//     NaN 点会**断开**折线 —— MA 前 n-1 个空窗口正好靠它断线）；
//   - Element.PointerPosition 必须在 **build 期**读：返回「相对元素盒子的局部坐标」+ 是否在元素上，
//     并给元素打上 flagTrackPointer（ui/api_gen.go:6992-7004、ui/input.go:1953-1967）。
//     打了这个标记的元素，指针在它上面移动（input.go:497-503）以及进/出它（hoverNeeds，
//     input.go:273-298：元素在 old 或 chain 里就 build=true）都会要一帧
//     → 十字光标不需要 AnimationFrameRate(30) 那种白工的定时重绘，也不需要自己起定时器；
//   - Draw 拿到的 r 是**窗口坐标**（ui/paint.go:366 `box := Rect{e.x, e.y, e.w, e.h}`），
//     PointerPosition 给的是**局部坐标** → 两者相差 r.X/r.Y，下面换算过一次
//     （sidePanel 这条路上没有任何 Transform；若将来给图表套 ui.Transform 的祖先，这里要反算）。
//
// 还没做/故意不做的，写在各处注释里，汇总在移植报告：涨跌停线（缺 prev_close/涨跌停字段，
// 按 10% 猜会把指数和 20% 板块画错）、分时成交额均价线（缺每分钟成交额）。

import (
	"fmt"
	"log"
	"math"
	"strings"

	"github.com/egoist/mygo/ui"
)

// 图表专用色：**全部从 theme.go 的 token 里取**（不新增色值）。
// 图底用 ColBG2（卡片底）、网格用 ColLine（分隔线）、读数框底用 ColBG3 压透明度；
// 语义色（红涨绿跌/弱化/警示）照旧走 ColUp/ColDown/ColDim/ColWarn/ColInfo。
var (
	chBG    = ColBG2
	chGrid  = ColLine
	chTagBg = ColBG3.Alpha(0.92)
	chArea  = ColInfo.Alpha(0.12) // 分时线下的面积：同一个信息色只压透明度（Color.Alpha：ui/color.go:93）

	// MA 三条也从色板挑：MA5 橙（警示色，最贴 A股软件的 MA5 黄）/ MA10 蓝 / MA20 灰。
	chMA5, chMA10, chMA20 = ColWarn, ColInfo, ColNote
)

// readoutLine 读数框/图例里的一段（文字 + 颜色）。
type readoutLine struct {
	Text string
	Col  ui.Color
}

// drawMinute 分时图。高度固定 230（与旧口那两张图的比例一致），宽度跟着侧栏走。
//
// 十字光标为什么这么接：PointerPosition 要在 build 期读（见文件头），读到的局部坐标
// 用闭包带进 Draw —— 这样「命中判定」和「画」用的是同一帧的同一个指针位置，
// 不需要往 Model 里塞 hover 状态，也就不需要新的输入字段。
func (u *uiRuntime) drawMinute(c *ui.Context) {
	// Fill()：分时现在住在 SplitVerticalPercent 的一块 pane 里（view.go::sidePanel），
	// pane 是 `ui.Box`（一列），不 Fill 就只按内容高 → 上下占比拖了也没用。
	// 旧口是 `.chartbox{flex:1 1 50%}`（style.css:121）：两张图本来就各占一半。
	// 先前这边写死 `Height(230)` + 剩余，比例其实跟着窗口高度飘（窗口一矮就不像 1:1），
	// 现在改成「默认 1:1、能拖」。
	box := ui.Box(c).Fill()
	px, py, over := box.PointerPosition()
	box.Draw(func(p *ui.Painter, r ui.Rect) { u.paintMinute(p, r, px, py, over) })
}

// drawKline 日K 图（下半块，同样是 pane 里 Fill；占比由 chartPct 决定）。
func (u *uiRuntime) drawKline(c *ui.Context) {
	box := ui.Box(c).Fill()
	px, py, over := box.PointerPosition()
	box.Draw(func(p *ui.Painter, r ui.Rect) { u.paintKline(p, r, px, py, over) })
}

// logRenderPath 第一帧把渲染路径钉进日志：GPU(D3D11，含 WARP) 还是 CPU raster。
// 「图是空的」和「有一帧但里面没数据」得能分开（字段在 shell.go::uiRuntime，与 spike 同一招）。
func (u *uiRuntime) logRenderPath(p *ui.Painter) {
	if u.accelKnown {
		return
	}
	u.accel, u.accelKnown = p.Accelerated(), true
	log.Printf("[mygo] 图表渲染路径：Accelerated()=%v（true=D3D11 在画，含 WARP；false=CPU raster）", u.accel)
}

// ---------- 分时 ----------

// minuteCaptions 分时图上那两条**说明**画不画：顶部「当日分时 · 日期 … 源 … N 条」标题行、
// 底部「纵轴以昨收为零轴，上下 ±x%」那条。「板块走势」页（原「概念100日走势」）两条都不画（2026-12-01 用户要求
// 让页面重点突出），其它页照旧画（那一页只有这两行说清"画的是哪天、数据哪来的、轴按什么算"）。
//
// 这里管的只是**说明**。图上那些自证的东西不受影响：空态为什么空（minuteEmptyMsg）、
// 坏点跳了几个（droppedNote）、有多少点没时间戳按顺序排位 —— 那些缺了就等于说「数据是完整的」。
func (u *uiRuntime) minuteCaptions() (title, axis bool) {
	if u.onTrendTab() {
		return false, false
	}
	return true, true
}

func (u *uiRuntime) paintMinute(p *ui.Painter, r ui.Rect, px, py float32, over bool) {
	u.logRenderPath(p)
	p.Fill(r, chBG, 4)

	res := u.m.minute
	s := parseMinuteSeries(res)
	capTitle, capAxis := u.minuteCaptions()
	if capTitle {
		p.Text(r.X+8, r.Y+4, "当日分时 · "+resTag(res), 11, ColDim)
	}

	// 空态：必须说清「为什么是空的」（没选中行 / 站点不给分时 / err 的内容），不留白当谜。
	if len(s.P) < 2 {
		p.Text(r.X+8, r.Y+26, minuteEmptyMsg(res, s), 11, ColWarn)
		return
	}

	// 右边让 54 DIP 给**价格**刻度，左边让 44 给**涨跌幅**刻度。
	// 旧口是左价格/右涨幅（charts.js:545-546）；这边镜像过来（价格一贯在右，跟日K 同一侧），
	// 反正两条刻度各占一边，不会互相挤。
	lay := layoutChart(r, 44, 54, 20, 18, 0, 0.16)
	if lay.TooSmall {
		p.Text(r.X+8, r.Y+26, fmt.Sprintf("绘图区只剩 %d×%d DIP，画不出分时（把窗口或侧栏拉大）",
			int(lay.Plot.W), int(lay.Plot.H)), 11, ColWarn)
		return
	}

	n := len(s.P)
	x0, w := lay.Plot.X, lay.Plot.W
	y0, h := lay.Price.Y, lay.Price.H

	// x：**连续竞价 240 分钟的固定栅格**，午休不占位（口径见 chart_paint.go 那一段）。
	// 这一步同时解决两件事：盘中轴不跟着点数伸缩；11:29→13:01 之间不会出现半屏空档。
	fracs, guessed := minuteFracsOf(s.T)
	xs := make([]float32, n)
	for i := range xs {
		xs[i] = minuteFracX(fracs[i], x0, w)
	}

	// y：以昨收为 0 轴的**对称**区间（这次的要求：上下均衡、以盘中最高/最低为限）。
	// 没有昨收就退到点的 min/max，并把「退化了」写在图上，不假装还是那条 0 轴。
	lo, hi, ok := extentOf(s.P)
	if !ok {
		p.Text(r.X+8, r.Y+26, "分时点的价格全不可用（p 不是数）", 11, ColWarn)
		return
	}
	base, baseLbl := s.Prev, "昨收"
	symmetric := false
	if l2, h2, ok2 := minuteYSpan(s.Prev, lo, hi); ok2 {
		lo, hi, symmetric = l2, h2, true
	} else {
		base, baseLbl = s.P[0], "首点"
		lo, hi = padSpan(lo, hi)
	}
	// 轴口径（「纵轴以昨收为零轴、上下 ±x%」）与**数据缺陷**（「N 个点没时间戳，按顺序排位」）
	// 分开攒：前者在「板块走势」页按用户要求不画（那一页要突出图本身），
	// 后者**照旧必须画** —— 不画就等于告诉看的人「数据是完整的」（volCaption 上立的规矩）。
	axisMode := ""
	if symmetric {
		axisMode = fmt.Sprintf("纵轴以%s为零轴，上下 ±%s", baseLbl, strings.TrimPrefix(chartPct(pctOf(hi, base)), "+"))
		if src := s.PrevSrc; src != "" {
			axisMode += fmt.Sprintf("（%s来自%s，站点没给）", baseLbl, src)
		}
	} else {
		axisMode = "纵轴按当日高低（昨收未知，零轴无参照）"
	}
	axisNote := axisMode
	if !capAxis {
		axisNote = ""
	}
	if guessed > 0 {
		if axisNote != "" {
			axisNote += " · "
		}
		axisNote += fmt.Sprintf("%d 个点没时间戳，按顺序排位", guessed)
	}

	// 五档刻度要的是**值域**（lo/hi 已定），先算好每个点的屏幕坐标。
	ys := make([]float32, n)
	line := make([][2]float32, n)
	for i, v := range s.P {
		ys[i] = scaleY(v, lo, hi, y0, h)
		line[i] = [2]float32{xs[i], ys[i]}
	}

	// 横向网格 + 两侧刻度：五档（±半量程、±半量程/2、0），旧口 kk=[1,.5,0,-.5,-1]。
	for _, tv := range minuteTicks(base, lo, hi) {
		y := scaleY(tv, lo, hi, y0, h)
		p.Line(x0, y, x0+w, y, 1, chGrid)
		p.Text(x0+w+5, y-6, chartPrice(tv), 10, ColDim)
		if symmetric {
			lbl := chartPct(pctOf(tv, base))
			p.Text(x0-4-u.textW(p, lbl, 10), y-6, lbl, 10, ColDim)
		}
	}
	// 纵向网格 + 时间刻度：**按固定栅格画**，与有没有点无关（10:30 那一格在开盘后也一直在那）。
	u.minuteAxisGrid(p, lay)

	// 昨收基准（虚线）。对称值域下它正好落在价格区正中；没有昨收就明说，不拿首点冒充昨收。
	if s.Prev > 0 {
		zy := scaleY(s.Prev, lo, hi, y0, h)
		p.StrokePath((&ui.Path{}).MoveTo(x0, zy).LineTo(x0+w, zy).Dash(0, 5, 4), 1, ColDim)
		p.Text(x0+3, zy-12, "昨收 "+chartPrice(s.Prev), 10, ColDim)
	} else {
		p.Text(x0+3, y0+1, "昨收未知（分时未带 prev）：下面的涨跌幅按首点算", 10, ColWarn)
	}

	// 量能（下带）。用 p.Line 画竖条：Line 只画水平/垂直，但宽度就是槽宽，
	// 240 根柱子省下 240 次 Fill 的路径开销。
	vmax := 0.0
	for _, v := range s.V {
		if v > vmax {
			vmax = v
		}
	}
	u.volCaption(p, lay, s.Dropped, axisNote)
	slotW := w / float32(sessSpan) // **一格一分钟**，不随点数变：盘中柱子粗细也固定
	for i, v := range s.V {
		if v <= 0 {
			continue
		}
		hh := volBarH(v, vmax, lay.Vol.H)
		col := ColUp
		if !minuteBarUp(s.P, s.Prev, i) {
			col = ColDown
		}
		p.Line(xs[i], lay.Vol.Y+lay.Vol.H-hh, xs[i], lay.Vol.Y+lay.Vol.H, max(0.7, slotW), col)
	}

	// 面积 + 分时折线 + 均价线，一起裁在价格区里（裁了就不会盖到量能带和刻度上）。
	avg := vwapOf(s.P, s.V)
	avgLine := make([][2]float32, n)
	for i, v := range avg {
		avgLine[i] = [2]float32{xs[i], scaleY(v, lo, hi, y0, h)}
	}
	// 面积沿**首点到末点**闭合，不铺到绘图区右边缘：固定栅格下右半边是「还没到的时间」，
	// 铺过去就等于画出一块不存在数据的色块。
	var area ui.Path
	area.MoveTo(xs[0], y0+h)
	for i := range line {
		area.LineTo(line[i][0], line[i][1])
	}
	area.LineTo(xs[n-1], y0+h)
	area.Close()
	p.Clip(lay.Price, 0, func() {
		p.FillPath(&area, chArea)
		// 均价线：站点没给**每分钟成交额**，只能按 Σ(价×量)/Σ(量) 近似，标「近似」不撒谎。
		p.StrokePolyline(avgLine, 1.0, ColWarn)
		p.StrokePolyline(line, 1.4, ColInfo)
	})

	// 末价 + 涨跌（红涨绿跌）摆在标题行右边；末点在图上打个点，方便一眼看到「现在在哪」。
	last := s.P[n-1]
	pct := pctOf(last, base)
	col := ColDim
	if !math.IsNaN(pct) {
		col = ColDown
		if pct >= 0 {
			col = ColUp
		}
	}
	u.drawSegsRight(p, r.X+r.W-8, r.Y+4, 11, []readoutLine{
		{fmt.Sprintf("末 %s %s(%s %s)", chartPrice(last), chartPct(pct), baseLbl, chartPrice(base)), col},
	})
	u.drawDot(p, xs[n-1], ys[n-1], 2.4, col)

	// ---- 十字光标 + 悬停读数 ----
	if !over {
		return
	}
	wx, wy := r.X+px, r.Y+py // PointerPosition 是局部坐标，Draw 的 r 是窗口坐标（见文件头）
	i, ok := hitMinute(lay, wx, wy, fracs)
	if !ok {
		return
	}
	// 站点没给时间戳时，读数用**栅格反推**的那一分钟（轴是固定的，反推出来就是它该在的时间）。
	haveT := strings.TrimSpace(s.T[i])
	if haveT == "" {
		haveT = sessionLabelOfFrac(fracs[i])
	}
	u.drawCrosshair(p, lay, xs[i], wy, xs[i], ys[i], col)
	// 右侧价签给的是**指针所在 y** 的值（要的是「这一点多少钱」，不是「这个点多少钱」——
	// 数据值在下面的读数框里，两者分开才不会打架）。
	u.drawTag(p, x0+w+3, wy-7, chartPrice(invScaleY(wy, y0, h, lo, hi)), 10, ColInfo)
	if lbl := haveT; lbl != "" {
		tw := u.textW(p, lbl, 10)
		u.drawTag(p, clampF(xs[i]-tw/2-3, x0, x0+w-tw), lay.Plot.Y+lay.Plot.H+2, lbl, 10, ColInfo)
	}
	rowCol := col
	if math.IsNaN(pctOf(s.P[i], base)) {
		rowCol = ColDim
	}
	u.drawReadout(p, x0+4, lay.Price.Y+2, 10, []readoutLine{
		{fmt.Sprintf("%s  %s  %s", haveT, chartPrice(s.P[i]), chartPct(pctOf(s.P[i], base))), rowCol},
		{fmt.Sprintf("量 %s 手 · 均价(近似) %s · %s %s", chartVol(s.V[i]), chartPrice(avg[i]), baseLbl, chartPrice(base)), ColDim},
	})
}

// minuteAxisGrid 分时 x 轴：五根竖网格 + 时间标签，**按固定栅格画**。
// 关键点是「不看点」：开盘后头十分钟也应该有 10:30/11:30/14:00/15:00 这几格 ——
// 轴是「整个交易时间」这条固定尺子，不是「已有点数」的序号（chart_paint.go 里那段口径）。
// 「11:30/13:00」合并成一格，就是「午休不占位」的可见证据，所以不再另画一条午休分隔虚线
// （那条是给旧的「按点数均匀铺开」的画法补的，现在轴本身就说明了午休，画两条反而疑冢）。
func (u *uiRuntime) minuteAxisGrid(p *ui.Painter, lay chartLayout) {
	bottom := lay.Plot.Y + lay.Plot.H
	right := lay.Plot.X + lay.Plot.W
	for k, tk := range minuteTickLabels {
		x := minuteFracX(minuteGridFrac(tk.h, tk.m), lay.Plot.X, lay.Plot.W)
		p.Line(x, lay.Price.Y, x, bottom, 1, chGrid)
		lbl := tk.text
		tw := u.textW(p, lbl, 10)
		switch {
		case k == 0: // 首格左对齐，别把 09:30 写出绘图区外
			p.Text(x, bottom+3, lbl, 10, ColDim)
		case k == len(minuteTickLabels)-1: // 末格右对齐，15:00 才不会溢出
			p.Text(right-tw, bottom+3, lbl, 10, ColDim)
		default:
			p.Text(clampF(x-tw/2, lay.Plot.X, right-tw), bottom+3, lbl, 10, ColDim)
		}
	}
}

// ---------- 日K ----------

func (u *uiRuntime) paintKline(p *ui.Painter, r ui.Rect, px, py float32, over bool) {
	u.logRenderPath(p)
	p.Fill(r, chBG, 4)

	res := u.m.kline
	b := parseBarSeries(res)
	n := len(b.C)
	p.Text(r.X+8, r.Y+4, fmt.Sprintf("日K（%d 根）· %s", n, resTag(res)), 11, ColDim)
	if n < 2 {
		p.Text(r.X+8, r.Y+26, klineEmptyMsg(res, b, u.m.chartSkip), 11, ColWarn)
		return
	}

	lay := layoutChart(r, 8, 54, 20, 18, 0, 0.18)
	if lay.TooSmall {
		p.Text(r.X+8, r.Y+26, fmt.Sprintf("绘图区只剩 %d×%d DIP，画不出日K（把窗口或侧栏拉大）",
			int(lay.Plot.W), int(lay.Plot.H)), 11, ColWarn)
		return
	}
	x0, w := lay.Plot.X, lay.Plot.W
	y0, h := lay.Price.Y, lay.Price.H
	step, body := bandStep(n, w, 0.62)

	ma5, ma10, ma20 := maOf(b.C, 5), maOf(b.C, 10), maOf(b.C, 20)
	lo, hi, ok := extentOf(b.H, b.L, ma5, ma10, ma20)
	if !ok {
		p.Text(r.X+8, r.Y+26, "日K 的高低区间全不可用（h/l 不是数）", 11, ColWarn)
		return
	}
	lo, hi = padSpan(lo, hi)

	for _, t := range niceTicks(lo, hi, 4) {
		y := scaleY(t, lo, hi, y0, h)
		p.Line(x0, y, x0+w, y, 1, chGrid)
		p.Text(x0+w+5, y-6, chartPrice(t), 10, ColDim)
	}
	bottom := lay.Plot.Y + lay.Plot.H
	for _, i := range evenIdx(n, 4) {
		if i >= n {
			continue
		}
		x := bandX(i, x0, step)
		p.Line(x, y0, x, bottom, 1, chGrid)
		lbl := chartDayShort(b.D[i])
		tw := u.textW(p, lbl, 10)
		p.Text(clampF(x-tw/2, x0, x0+w-tw), bottom+3, lbl, 10, ColDim)
	}

	// 昨收基准：站点没给 prev，就按「最后一根的前一根收盘」推（prevFromBars），并写出来。
	prev, havePrev := prevFromBars(b, 0)
	if havePrev {
		zy := scaleY(prev, lo, hi, y0, h)
		p.StrokePath((&ui.Path{}).MoveTo(x0, zy).LineTo(x0+w, zy).Dash(0, 5, 4), 1, ColDim)
		p.Text(x0+3, zy-12, "昨收 "+chartPrice(prev), 10, ColDim)
	} else {
		p.Text(x0+3, y0+1, "昨收未知（不足两根可用日K）", 10, ColWarn)
	}
	// 涨跌停线**故意不画**：结果里没有 prev_close/涨跌停价，按 10% 猜会把指数、ST、
	// 科创板/创业板（20%）画错。缺的字段写进移植报告，不是「TODO 忘了」。

	vmax := 0.0
	for _, v := range b.V {
		if v > vmax {
			vmax = v
		}
	}
	u.volCaption(p, lay, b.Dropped, "")

	// 蜡烛 + 量能。p.Line 画上下影（垂直线是允许的用法）、p.Fill 画实体（照抄 spike）。
	p.Clip(lay.Plot, 0, func() {
		for i := 0; i < n; i++ {
			up := b.C[i] >= b.O[i] // 平盘（开=收）按阳色，与旧口一致
			col := ColDown
			if up {
				col = ColUp
			}
			x := bandX(i, x0, step)
			p.Line(x, scaleY(b.H[i], lo, hi, y0, h), x, scaleY(b.L[i], lo, hi, y0, h), 1, col)
			top := scaleY(math.Max(b.O[i], b.C[i]), lo, hi, y0, h)
			bot := scaleY(math.Min(b.O[i], b.C[i]), lo, hi, y0, h)
			if bot-top < 1 {
				bot = top + 1 // 一字/十字星：实体至少 1 DIP，否则会整根看不见
			}
			p.Fill(ui.Rect{X: x - body/2, Y: top, W: body, H: bot - top}, col, 0)
			if vh := volBarH(b.V[i], vmax, lay.Vol.H); vh > 0 {
				p.Fill(ui.Rect{X: x - body/2, Y: lay.Vol.Y + lay.Vol.H - vh, W: body, H: vh}, col, 0)
			}
		}
	})

	// MA 三条。NaN 位（窗口不够）显式喂 NaN：StrokePolyline 遇非有限点**断开**折线
	// （polyline.go:20-21、36-40），正好画成「MA20 从第 20 根才开始」。
	for _, m := range []struct {
		v   []float64
		col ui.Color
	}{
		{ma5, chMA5}, {ma10, chMA10}, {ma20, chMA20},
	} {
		pa := make([][2]float32, n)
		for i, v := range m.v {
			if math.IsNaN(v) {
				// StrokePolyline 遇非有限点**断开**折线（ui/polyline.go:20-21、36-40）：
				// MA 前 n-1 位的 NaN 就照原样喂进去，画成「MA20 从第 20 根才开始」。
				pa[i] = [2]float32{float32(math.NaN()), float32(math.NaN())}
				continue
			}
			pa[i] = [2]float32{bandX(i, x0, step), scaleY(v, lo, hi, y0, h)}
		}
		p.Clip(lay.Price, 0, func() { p.StrokePolyline(pa, 1.1, m.col) })
	}

	// 图例（最新值，右对齐在标题行）。数值都取自序列末尾，跟图上的线一致。
	lastSeg := func(v []float64) string {
		if len(v) == 0 {
			return "—"
		}
		return chartPrice(v[len(v)-1])
	}
	u.drawSegsRight(p, r.X+r.W-8, r.Y+4, 10, []readoutLine{
		{" MA5 " + lastSeg(ma5), chMA5},
		{" MA10 " + lastSeg(ma10), chMA10},
		{" MA20 " + lastSeg(ma20), chMA20},
	})

	if !over {
		return
	}
	wx, wy := r.X+px, r.Y+py
	i, ok := hitBar(lay, wx, wy, n, step)
	if !ok {
		return
	}
	x := bandX(i, x0, step)
	col := ColUp
	if b.C[i] < b.O[i] {
		col = ColDown
	}
	u.drawCrosshair(p, lay, x, wy, x, scaleY(b.C[i], lo, hi, y0, h), col)
	u.drawTag(p, x0+w+3, wy-7, chartPrice(invScaleY(wy, y0, h, lo, hi)), 10, ColInfo)
	if lbl := chartDayShort(b.D[i]); lbl != "-" {
		tw := u.textW(p, lbl, 10)
		u.drawTag(p, clampF(x-tw/2, x0, x0+w-tw), bottom+2, lbl, 10, ColInfo)
	}
	pct := barPctAt(b.C, i)
	u.drawReadout(p, x0+4, lay.Price.Y+2, 10, []readoutLine{
		{fmt.Sprintf("%s  收 %s  %s", chartDayInt(b.D[i]), chartPrice(b.C[i]), chartPct(pct)), col},
		{fmt.Sprintf("开 %s 高 %s 低 %s", chartPrice(b.O[i]), chartPrice(b.H[i]), chartPrice(b.L[i])), ColDim},
		{fmt.Sprintf("量 %s 手 · 额 %s", chartVol(b.V[i]), chartVol(b.A[i])), ColDim},
	})
}

// ---------- 画的小件（都不含业务口径，只是排版） ----------

// padSpan 值域退化时（一字板/只有一根）补一点余量：hi==lo 时线会画在正中间，
// 看的人以为「半山腰」，其实是全天一个价。按 0.2% 给窗口，至少 2 分钱。
func padSpan(lo, hi float64) (float64, float64) {
	if hi > lo {
		return lo, hi
	}
	span := math.Abs(lo) * 0.002
	if span < 0.02 {
		span = 0.02
	}
	return lo - span, hi + span
}

// volCaption 量能带的那行小字：单位 + （有的话）「跳过了几个坏点」，右边再放轴口径（分时专用）。
// 为什么放价格区与量能区之间的空档：压在柱子上看不清，放 x 轴那一行又会跟日期/时间标签打架。
// 「跳过几个点」必须出现在图上：不出现就等于告诉看的人「数据是完整的」。
// axisNote 是「这条轴按什么算」（纵轴以昨收为零轴、上下 ±x%；有多少点没时间按序排）——
// 轴的口径改了之后看的人第一反应是「怎么跟我以前看的不一样」，把它写在图上比写在文档里有用。
func (u *uiRuntime) volCaption(p *ui.Painter, lay chartLayout, dropped int, axisNote string) {
	y := lay.Price.Y + lay.Price.H + 2
	p.Text(lay.Plot.X, y, "量（手）", 10, ColDim)
	if nt := droppedNote(dropped); nt != "" {
		p.Text(lay.Plot.X+u.textW(p, "量（手）", 10)+8, y, nt, 10, ColWarn)
	}
	if axisNote != "" {
		u.drawRightText(p, lay.Plot.X+lay.Plot.W, y, 10, axisNote, ColDim)
	}
}

// textW 文字宽度：优先 Painter.MeasureText（ui/richtext.go:332-337，源码核对过）。
// 万一在 Draw 期给出 0（这条**未验证**：文档只写它是 Painter 方法，没写 Draw 期的取文本引擎行为），
// 退回 estTextWidth 的粗估，读数框不会缩成一团。
func (u *uiRuntime) textW(p *ui.Painter, s string, size float32) float32 {
	if w, _ := p.MeasureText(0, ui.Span{Text: s, Size: size}); w > 0 {
		return w
	}
	return estTextWidth(s, size)
}

// drawSegsRight 从右往左排几段异色文字（末价涨跌、MA 图例）。MyGo 的 Painter.Text
// 一次只吃一个颜色，所以「一段一色」只能自己排版。返回最左边的 x（调用方接着往左排用）。
func (u *uiRuntime) drawSegsRight(p *ui.Painter, rightX, y, size float32, segs []readoutLine) float32 {
	x := rightX
	for i := len(segs) - 1; i >= 0; i-- {
		w := u.textW(p, segs[i].Text, size)
		x -= w
		p.Text(x, y, segs[i].Text, size, segs[i].Col)
	}
	return x
}

// drawCrosshair 十字光标：两条虚线 + 落在数据上的小圆点。
// 虚线走 Path.Dash（ui/path.go:162），**不用** Painter.StrokeDashed —— 它画的是矩形边框的虚线
// （paint.go:1702-1716），拿 H=0 的退化矩形当直线这件事在 API 清单里标的是「未验证」，不赌。
func (u *uiRuntime) drawCrosshair(p *ui.Painter, lay chartLayout, x, y, markX, markY float32, col ui.Color) {
	top, bot := lay.Price.Y, lay.Plot.Y+lay.Plot.H
	p.StrokePath((&ui.Path{}).MoveTo(x, top).LineTo(x, bot).Dash(0, 3, 3), 1, ColInfo)
	if y >= lay.Price.Y && y <= lay.Price.Y+lay.Price.H {
		p.StrokePath((&ui.Path{}).MoveTo(lay.Plot.X, y).LineTo(lay.Plot.X+lay.Plot.W, y).Dash(0, 3, 3), 1, ColInfo)
	}
	u.drawDot(p, markX, markY, 2.6, col)
}

// drawDot 小圆点（Path.Circle + FillPath：ui/path.go:284、ui/path.go:1006）。
func (u *uiRuntime) drawDot(p *ui.Painter, x, y, rad float32, col ui.Color) {
	var pa ui.Path
	pa.Circle(x, y, rad)
	p.FillPath(&pa, col)
}

// drawTag 坐标轴上的小标签（十字光标跟着走的那两颗）。
// 参数顺序按「先坐标、再文字、再字号色」写，与 Painter.Text(x,y,s,size,color) 一致
// （ui/paint.go:1781）—— 上一版这里把 x,y,s 挤在同一个分组里，调用处就全错位了。
func (u *uiRuntime) drawTag(p *ui.Painter, x, y float32, s string, size float32, fg ui.Color) {
	if s == "" {
		return
	}
	w := u.textW(p, s, size)
	p.Fill(ui.Rect{X: x, Y: y, W: w + 6, H: size + 5}, chTagBg, 2)
	p.Text(x+3, y+2, s, size, fg)
}

// drawReadout 悬停读数框：底色 + 若干行文字。框钉在绘图区左上角而不是跟着指针跑 ——
// 侧栏只有 520 DIP，跟着跑的框会把蜡烛和线盖掉，读不到旁边的东西。
func (u *uiRuntime) drawReadout(p *ui.Painter, x, y, size float32, lines []readoutLine) {
	if len(lines) == 0 {
		return
	}
	lineH := size + 3
	var w float32
	for _, l := range lines {
		if tw := u.textW(p, l.Text, size); tw > w {
			w = tw
		}
	}
	h := float32(len(lines))*lineH + 6
	p.Fill(ui.Rect{X: x, Y: y, W: w + 10, H: h}, chTagBg, 3)
	for i, l := range lines {
		p.Text(x+5, y+3+float32(i)*lineH, l.Text, size, l.Col)
	}
}

// clampF 把 x 钳到 [lo, hi]（hi<lo 时返回 lo：窄到放不下标签就贴着左边画，溢出由 Clip 兜）。
func clampF(x, lo, hi float32) float32 {
	if hi < lo {
		return lo
	}
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}
