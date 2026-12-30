package uiapp

// charts_headless_test.go —— 用 `ui.NewTester` 的 CPU 渲染器**真画一帧**，然后数像素。
//
// 「绘图本身不必测」这条在这里为什么破例（三条理由，都是这个项目踩过的坑）：
//   1. 上一版 charts.go 是占位实现：它**编译过、跑起来也不报错**，只有看像素才知道它其实没画；
//   2. 「右侧空白」到底是没帧、没数据、还是没画，肉眼看 RDP 截图分不出来（spike README 的教训）；
//      headless 渲染器（ui/headless.go:255 `image()`、:293 `coreNewTester`）不需要真窗口，
//      所以这一步能在 CI/命令行里跑。
//   3. 十字光标依赖 Element.PointerPosition 在 build 期读 + flagTrackPointer 要帧
//      （ui/input.go:1961、497-503）。这条在 headless 里能用 tt.Move 复现 →
//      「交互根本没接上」也能被测出来，而不是等人工点。
//
// 断言的是**某颜色的像素数量级**，不做截图比对（抗锯齿/字体会漂，比对只会变成假失败）。
// 颜色都取自 theme.go 的 token，所以这里也能钉住「MA10 用的是 ColInfo」这类口径。

import (
	"image"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// countNear 数「与 want 相差在 tol 以内」的像素（抗锯齿边缘算进去，阈值才稳）。
func countNear(img *image.RGBA, want s.Color, tol int) int {
	n := 0
	for y := 0; y < img.Rect.Dy(); y++ {
		for x := 0; x < img.Rect.Dx(); x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if absi(int(r>>8)-int(want.R)) <= tol && absi(int(g>>8)-int(want.G)) <= tol && absi(int(b>>8)-int(want.B)) <= tol {
				n++
			}
		}
	}
	return n
}

func absi(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// diffPixels 两帧之间变了多少个像素（十字光标有没有真的画上去，就看这个）。
func diffPixels(a, b *image.RGBA) int {
	n := 0
	for y := 0; y < a.Rect.Dy() && y < b.Rect.Dy(); y++ {
		for x := 0; x < a.Rect.Dx() && x < b.Rect.Dx(); x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				n++
			}
		}
	}
	return n
}

// sessLabelAt 第 i 个分时点的时间戳，照 tdx 0x0fb4 的连续竞价顺序（`tdx.MinLabel`：
// 09:30-11:29、13:00-14:59，commands.go:533-542）——**满一天 240 个点，午休没有点**。
// 夹具必须按这个形状来：以前的 fixtureMinute 是 09:30 起连着数（会数出 11:31、12:00 这种
// 不存在的分钟），那样测不出「午休不占位」这条轴口径。
func sessLabelAt(i int) string {
	if i < 120 {
		return hms(9*60 + 30 + i)
	}
	return hms(13*60 + (i - 120))
}

// fixtureMinute 一条像样的分时：一天最多 240 个点、昨收 1430、有量。
func fixtureMinute(n int, prev float64) map[string]any {
	pts := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		pts = append(pts, map[string]any{
			"t": sessLabelAt(i),
			"p": 1430 + float64(i%17)*0.7 - 3,
			"v": int64(100 + i*3),
		})
	}
	return map[string]any{"points": pts, "prev": prev, "date": 20261128, "src": "通达信"}
}

// fixtureBars 45 根真日期、阴阳交替的日K（两种颜色都必须出现）。
func fixtureBars(n int) map[string]any {
	bars := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		d := 20261001 + i
		if d > 20261031 {
			d = 20261100 + (i - 30)
		}
		c := 10 + float64(i%9)*0.8
		o := c - 0.5
		if i%2 == 1 {
			o = c + 0.5 // 阴线
		}
		bars = append(bars, map[string]any{
			"d": d, "o": o, "h": c + 0.9, "l": o - 0.7, "c": c,
			"v": int64(1000 + i*37), "a": int64(1e6 + i),
		})
	}
	return map[string]any{"bars": bars}
}

// oneChartTester 只画一张图（不整屏），断言的颜色就不会被页签/表格那些无关元素污染。
func oneChartTester(u *uiRuntime, minute bool, h int) *ui.Tester {
	return ui.NewTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			if minute {
				u.drawMinute()
			} else {
				u.drawKline()
			}
		})
	}, 520, float32(h))
}

func newChartRuntime() *uiRuntime {
	return &uiRuntime{m: newModel(nil, nil)}
}

func TestHeadlessMinuteActuallyPaints(t *testing.T) {
	u := newChartRuntime()
	u.m.minute = fixtureMinute(240, 1430)
	tt := oneChartTester(u, true, 240)
	img := tt.Image()
	if got := countNear(img, ColInfo, 30); got < 300 {
		t.Errorf("分时折线（ColInfo）只落到 %d 个像素：根本没画出来", got)
	}
	// 均价线只有 1 DIP，又被半透明面积（ColInfo Alpha 0.12）压了一部分，
	// 所以「正好是 ColWarn」的像素比折线少一个数量级（实测 ~180）—— 阈值按实测留一半余量。
	if got := countNear(img, ColWarn, 30); got < 100 {
		t.Errorf("均价线（ColWarn）只落到 %d 个像素", got)
	}
	if got := countNear(img, ColDim, 30); got < 200 {
		t.Errorf("刻度/坐标轴文字（ColDim）只落到 %d 个像素：DirectWrite 这条路没走通", got)
	}
	if got := countNear(img, ColUp, 30) + countNear(img, ColDown, 30); got < 200 {
		t.Errorf("分时量能柱（红/绿）只落到 %d 个像素", got)
	}
	t.Logf("分时帧：线=%d 均价=%d 文字=%d 量涨=%d 量跌=%d",
		countNear(img, ColInfo, 30), countNear(img, ColWarn, 30), countNear(img, ColDim, 30),
		countNear(img, ColUp, 30), countNear(img, ColDown, 30))
}

// TestHeadlessMinuteFromStructPoints 钉住那条最容易漏的形状：
// BlockMinute 的 points 是 **[]trend.MinutePoint 结构体切片**（MyGo 口没有 JSON 往返）。
// 反射适配一旦退化，这张图就会变成「有数据但什么都没画」——像素数会直接归零。
func TestHeadlessMinuteFromStructPoints(t *testing.T) {
	u := newChartRuntime()
	pts := make([]minutePointLike, 0, 120) // 定义在 chart_paint_test.go：形状照 trend.MinutePoint
	for i := 0; i < 120; i++ {
		pts = append(pts, minutePointLike{Time: hms(9*60 + 31 + i), Price: 1000 + float64(i%13)*0.9, Vol: int64(200 + i)})
	}
	prev := 1005.0
	u.m.minute = map[string]any{"points": pts, "prev": &prev}
	img := oneChartTester(u, true, 240).Image()
	if got := countNear(img, ColInfo, 30); got < 300 {
		t.Errorf("结构体形态的 points 画出来只有 %d 个像素：取数适配退化了", got)
	}
}

// TestHeadlessEmptyStateSaysWhy 空态必须「画得出句子」而不是留白：
// 没有折线色（ColInfo==0），但有警示色的句子（空态文案用 ColWarn）。
func TestHeadlessEmptyStateSaysWhy(t *testing.T) {
	u := newChartRuntime()
	u.m.minute = nil // 没选中行
	img := oneChartTester(u, true, 240).Image()
	if got := countNear(img, ColInfo, 30); got != 0 {
		t.Errorf("空态不该有分时线，却有 %d 个 ColInfo 像素", got)
	}
	if got := countNear(img, ColWarn, 30); got < 300 {
		t.Errorf("空态的句子（ColWarn）只落到 %d 个像素：等于没写原因", got)
	}

	u2 := newChartRuntime()
	u2.m.kline = map[string]any{"bars": []map[string]any{}, "err": "7709 连接超时"}
	img = oneChartTester(u2, false, 420).Image()
	if got := countNear(img, ColWarn, 30); got < 200 {
		t.Errorf("日K 取数失败也要把 err 写出来，得 %d 个 ColWarn 像素", got)
	}
	if got := countNear(img, ColUp, 30) + countNear(img, ColDown, 30); got != 0 {
		t.Errorf("没有 bars 就不该出现蜡烛，得 %d 个红/绿像素", got)
	}
}

func TestHeadlessKlineActuallyPaints(t *testing.T) {
	u := newChartRuntime()
	u.m.kline = fixtureBars(45)
	img := oneChartTester(u, false, 420).Image()
	if got := countNear(img, ColUp, 30); got < 500 {
		t.Errorf("阳线（ColUp）只落到 %d 个像素：蜡烛没画出来", got)
	}
	if got := countNear(img, ColDown, 30); got < 500 {
		t.Errorf("阴线（ColDown）只落到 %d 个像素：蜡烛没画出来", got)
	}
	if got := countNear(img, ColWarn, 30); got < 200 {
		t.Errorf("MA5（ColWarn）只落到 %d 个像素", got)
	}
	if got := countNear(img, ColInfo, 30); got < 200 {
		t.Errorf("MA10（ColInfo）只落到 %d 个像素", got)
	}
	t.Logf("日K 帧：阳=%d 阴=%d MA5=%d MA10=%d 文字=%d",
		countNear(img, ColUp, 30), countNear(img, ColDown, 30),
		countNear(img, ColWarn, 30), countNear(img, ColInfo, 30), countNear(img, ColDim, 30))
}

// TestHeadlessCrosshairFollowsPointer 十字光标：**不**只测纯命中函数，
// 而是用 headless 的指针事件走一遍 PointerPosition → 下一帧真的多出像素。
func TestHeadlessCrosshairFollowsPointer(t *testing.T) {
	u := newChartRuntime()
	u.m.minute = fixtureMinute(240, 1430)
	tt := oneChartTester(u, true, 240)
	before := tt.Image()
	tt.MoveTo(ui.Point{X: 300, Y: 120}) // 落在分时绘图区里（绘图区 x∈[8,466]，价格区 y∈[20,175]）
	tt.Frame()
	after := tt.Image()
	if n := diffPixels(before, after); n < 200 {
		t.Errorf("指针移进去只变了 %d 个像素：十字光标/读数根本没画（PointerPosition 没接上？）", n)
	} else {
		t.Logf("悬停帧与静止帧相差 %d 个像素（十字光标 + 轴标签 + 读数框）", n)
	}
	// 指针移出绘图区：读数框和光标应当撤掉（不是把上一帧的读数留在屏上）。
	tt.MoveTo(ui.Point{X: 10, Y: 235})
	tt.Frame()
	if n := diffPixels(tt.Image(), after); n < 200 {
		t.Errorf("指针移出后只差 %d 个像素：读数框没撤掉", n)
	}
}
