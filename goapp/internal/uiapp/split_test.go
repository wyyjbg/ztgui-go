package uiapp

// split_test.go —— 钉住「左右可拖、上下可拖」这两件事（2026-12-01 加的能力，旧口没有）。
//
// 旧口：`#side{flex:0 0 34%;min-width:330px}`（style.css:117）、`.chartbox{flex:1 1 50%}`（style.css:121）
// —— 比例写在 CSS 里，**鼠标拖不动**。这边默认沿用旧口的 66/34 与 1:1，但用 MyGo 的
// `SplitPercent`/`SplitVerticalPercent`（vendor ui/split.go）把分隔线做成可拖、可聚焦按方向键、双击回默认。
//
// 为什么测「分隔线在不在、拖了值会不会变」而不是测像素：`ui.Tester` 能把分隔线当无障碍元素读出来
// （`RoleSplitter` + Bounds），也能 Press/Move/Release 真的拖它 —— 这比数颜色诚实得多：
// 数颜色只能证明「画了」，证明不了「能拖」。

import (
	"math"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// splitterRect 取某条分隔线在最后一帧里的位置：stacked=false 是「左右拖」那条竖线，
// stacked=true 是「上下拖」那条横线（两张图之间）。
//
// 为什么按**几何**认（高比宽大 vs 宽比高大）而不按无障碍的 `Vertical`/`Horizontal` 标记：
// 实测 MyGo 给两条线的 AccessInfo 两个标记都留 false（split.go 只设 Role/Label/Range，
// 没设 aria-orientation），标记指望不上 —— 这一点本身也值得知道：读屏软件分不清这两条线。
func splitterRect(tt *ui.Tester, stacked bool) (ui.Rect, bool) {
	for _, a := range tt.AccessAll() {
		if a.Role != ui.RoleSplitter {
			continue
		}
		tall := a.Bounds.H > a.Bounds.W // 一条贯穿上下的线 = 左右分栏那条
		if tall != stacked {
			return a.Bounds, true
		}
	}
	return ui.Rect{}, false
}

// pin 把一个坐标夹进 [lo,hi]：往死里拖的测试要把指针留在窗口内（窗口外的坐标不算进拖拽位移）。
func pin(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// splitFixture 一个能拖的界面：241 行 + 选中第一行 + 两张图的空态。
// 只搭 `mainPanes` 那一层，不搭整张 `u.view`：brandBar 的控件回调要 `Shell.App`（这里是 nil，
// 真搭会 panic 在 view.go:122）——而这两件事（分隔线在不在、拖得动拖不动）跟品牌栏无关。
func splitFixture(t *testing.T, w, h int) (*uiRuntime, *ui.Tester) {
	t.Helper()
	u := &uiRuntime{m: newModel(nil, nil)}
	u.m.grid.SetAll(fakeRows(241))
	u.m.autoSelectFirst()
	tt := ui.NewTester(func() {
		applyBrandTheme()
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0)).Children(func() {
			u.mainPanes()
		})
	}, float32(w), float32(h))
	tt.Frame()
	return u, tt
}

// TestSplitsExistAtOldUIRatio 两条分隔线都在，并且默认位置就是旧口那两个比例。
func TestSplitsExistAtOldUIRatio(t *testing.T) {
	u, tt := splitFixture(t, 1520, 920)

	if u.m.sidePct != sideSplitDefault || u.m.chartPct != chartSplitDefault {
		t.Fatalf("默认占比不对：左右=%v 上下=%v（要 %v / %v）",
			u.m.sidePct, u.m.chartPct, sideSplitDefault, chartSplitDefault)
	}

	v, ok := splitterRect(tt, false)
	if !ok {
		t.Fatalf("找不到那条**竖**分隔线：右侧图表区不是 SplitPercent（旧口是 CSS 定比例，拖不动）")
	}
	// 66% 的 1520 ≈ 1003；主体上方还有品牌/页签/晋级率/状态条，所以竖线贯穿的是中间那段高度。
	t.Logf("竖分隔线 Bounds=%v（窗口 1520 宽 → 期望 x≈%.0f）", v, 1520*0.66)
	if math.Abs(float64(v.X)-float64(1520*sideSplitDefault/100)) > 30 {
		t.Errorf("竖分隔线不在 66%% 处：x=%.1f", v.X)
	}
	if v.H < 400 {
		t.Errorf("竖分隔线只有 %.1f DIP 高：说明左右两块没吃到主体的高度（Split 放错层了）", v.H)
	}

	hz, ok := splitterRect(tt, true)
	if !ok {
		t.Fatalf("找不到那条**横**分隔线：分时/日K 不是 SplitVerticalPercent（纵向占比调不了）")
	}
	// 两条图各占 pane 的一半 → 横线在该 pane 的中点。
	t.Logf("横分隔线 Bounds=%v", hz)
	if hz.W < 200 {
		t.Errorf("横分隔线只有 %.1f DIP 宽：不在两张图之间", hz.W)
	}
	if got := hz.Y; got < v.Y || got > v.Y+v.H {
		t.Errorf("横分隔线 y=%.1f 落在竖线覆盖的高度段（%.1f..%.1f）之外：分层不对", got, v.Y, v.Y+v.H)
	}
}

// TestCursorSaysDraggable 指针靠近竖分隔线时，光标要变成「左右 resize」——
// 这是用户知道能拖的唯一途径（1 DIP 的线看不见）。
func TestCursorSaysDraggable(t *testing.T) {
	_, tt := splitFixture(t, 1520, 920)
	v, ok := splitterRect(tt, false)
	if !ok {
		t.Fatalf("没有竖分隔线")
	}
	hz, ok := splitterRect(tt, true)
	if !ok {
		t.Fatalf("没有横分隔线")
	}
	tt.MoveTo(ui.Point{X: v.X + 1, Y: v.Y + v.H/2}) // 拖拽柄横跨分隔线两侧 ~1.5 DIP（split.go:212）
	tt.Frame()
	if g := tt.Cursor(); g != s.CursorResizeEW {
		t.Errorf("压在竖分隔线上光标是 %v，不是 CursorResizeEW：现场看不出这里能拖", g)
	}
	tt.MoveTo(ui.Point{X: hz.X + hz.W/2, Y: hz.Y + 1})
	tt.Frame()
	if g := tt.Cursor(); g != s.CursorResizeNS {
		t.Errorf("压在两图之间的横分隔线上光标是 %v，不是 CursorResizeNS", g)
	}
	// 离开分隔线要恢复普通光标，否则整屏都是「可以拖」的假信号。
	tt.MoveTo(ui.Point{X: v.X - 300, Y: v.Y + 20})
	tt.Frame()
	if g := tt.Cursor(); g == s.CursorResizeEW {
		t.Errorf("离开分隔线 300 DIP 还是 ResizeEW：光标提示粘住了")
	}
}

// TestSideSplitDragsAndDoubleClickResets 真拖一次：值要跟着变、线要真的挪、双击要回默认。
func TestSideSplitDragsAndDoubleClickResets(t *testing.T) {
	u, tt := splitFixture(t, 1520, 920)
	before, ok := splitterRect(tt, false)
	if !ok {
		t.Fatalf("没有竖分隔线")
	}
	from := u.m.sidePct

	// 往右拖 150 DIP：左块（表）占比要涨。
	tt.Press(ui.Point{X: before.X, Y: before.Y + before.H/2}, 0)
	tt.MoveTo(ui.Point{X: before.X + 75, Y: before.Y + before.H/2})
	tt.MoveTo(ui.Point{X: before.X + 150, Y: before.Y + before.H/2})
	tt.Release(ui.Point{X: before.X + 150, Y: before.Y + before.H/2})
	tt.Frame()

	after, ok := splitterRect(tt, false)
	if !ok {
		t.Fatalf("拖完之后找不到竖分隔线：界面结构被拖坏了")
	}
	t.Logf("拖 150 DIP：sidePct %.2f → %.2f，线 x %.1f → %.1f", from, u.m.sidePct, before.X, after.X)
	if u.m.sidePct <= from {
		t.Errorf("往右拖之后占比没涨（还是 %v）：SplitPercent 绑的值不是界面的值，或绑错了方向", u.m.sidePct)
	}
	if after.X-before.X < 100 {
		t.Errorf("线只挪了 %.1f DIP（拖了 150）：分隔线不跟着指针走", after.X-before.X)
	}

	// 双击回默认（SplitReset）。
	tt.ClickCount(ui.Point{X: after.X, Y: after.Y + after.H/2}, 2)
	tt.Frame()
	back, ok := splitterRect(tt, false)
	if !ok {
		t.Fatalf("双击之后找不到竖分隔线")
	}
	t.Logf("双击之后：sidePct=%.2f，线 x=%.1f", u.m.sidePct, back.X)
	if math.Abs(float64(u.m.sidePct-sideSplitDefault)) > 1 {
		t.Errorf("双击没回默认：sidePct=%v（要 %v）", u.m.sidePct, sideSplitDefault)
	}

	// 软上下限（view.go::clampSplit）：往死里拖也不会把哪一块挤没。
	// MyGo 自己的硬下限是各留 40 DIP（split.go:78 `minPane = t.Space(10)`），但这边**先到我们定的 75%/25%**：
	// 1520 宽下右侧最少 ≈380 DIP，跟旧口 `#side{min-width:330px}`（style.css:117）一个量级。
	x1 := pin(back.X+1200, 1, 1519)
	tt.Press(ui.Point{X: back.X, Y: back.Y + back.H/2}, 0)
	tt.MoveTo(ui.Point{X: x1, Y: back.Y + back.H/2})
	tt.Release(ui.Point{X: x1, Y: back.Y + back.H/2})
	tt.Frame()
	maxEdge, ok := splitterRect(tt, false)
	if !ok {
		t.Fatalf("拖到最右之后找不到竖分隔线")
	}
	left := 1520 - maxEdge.X // 分隔线右边那块还剩多宽
	t.Logf("往右拖 1200 DIP：sidePct=%.2f，右侧还剩 %.1f DIP", u.m.sidePct, left)
	if math.Abs(float64(u.m.sidePct-sidePctMax)) > 0.5 {
		t.Errorf("往右拖到头的占比是 %v，不在软上限 %v：软上下限没生效", u.m.sidePct, sidePctMax)
	}
	if left < 360 || left > 400 {
		t.Errorf("右侧被拖到 %.1f DIP（应在 25%%≈380 附近）：限位不对", left)
	}

	// 反向：拖到最左停在 25%（表不会被拖没）。
	x2 := pin(maxEdge.X-1200, 1, 1519)
	tt.Press(ui.Point{X: maxEdge.X, Y: maxEdge.Y + maxEdge.H/2}, 0)
	tt.MoveTo(ui.Point{X: x2, Y: maxEdge.Y + maxEdge.H/2})
	tt.Release(ui.Point{X: x2, Y: maxEdge.Y + maxEdge.H/2})
	tt.Frame()
	minEdge, ok := splitterRect(tt, false)
	if !ok {
		t.Fatalf("拖到最左之后找不到竖分隔线")
	}
	t.Logf("往左拖 1200 DIP：sidePct=%.2f，线 x=%.1f", u.m.sidePct, minEdge.X)
	if math.Abs(float64(u.m.sidePct-sidePctMin)) > 0.5 {
		t.Errorf("往左拖到头的占比是 %v，不在软下限 %v：表可能被拖没", u.m.sidePct, sidePctMin)
	}
}

// TestChartSplitDrags 两图之间那条横线也要能拖（用户问的第二件事），默认 1:1。
func TestChartSplitDrags(t *testing.T) {
	u, tt := splitFixture(t, 1520, 920)
	before, ok := splitterRect(tt, true)
	if !ok {
		t.Fatalf("没有横分隔线")
	}
	from := u.m.chartPct

	tt.Press(ui.Point{X: before.X + before.W/2, Y: before.Y}, 0)
	tt.MoveTo(ui.Point{X: before.X + before.W/2, Y: before.Y + 40})
	tt.MoveTo(ui.Point{X: before.X + before.W/2, Y: before.Y + 80})
	tt.Release(ui.Point{X: before.X + before.W/2, Y: before.Y + 80})
	tt.Frame()

	after, ok := splitterRect(tt, true)
	if !ok {
		t.Fatalf("拖完之后找不到横分隔线")
	}
	t.Logf("往下拖 80 DIP：chartPct %.2f → %.2f，线 y %.1f → %.1f", from, u.m.chartPct, before.Y, after.Y)
	if u.m.chartPct <= from {
		t.Errorf("往下拖之后分时占比没涨（还是 %v）：纵向那条线拖不动", u.m.chartPct)
	}
	if after.Y-before.Y < 50 {
		t.Errorf("横线只挪了 %.1f DIP（拖了 80）：分时的高度没跟着走", after.Y-before.Y)
	}

	tt.ClickCount(ui.Point{X: after.X + after.W/2, Y: after.Y}, 2)
	tt.Frame()
	if math.Abs(float64(u.m.chartPct-chartSplitDefault)) > 1 {
		t.Errorf("双击没回到 1:1：chartPct=%v（要 %v）", u.m.chartPct, chartSplitDefault)
	}

	// 软上下限：往死里拖也不会把哪张图压扁到看不见（MyGo 自己的硬下限是 40 DIP，太宽）。
	for _, want := range []struct {
		dy   float32
		pct  float32
		name string
	}{
		{+900, chartPctMax, "往下拖到顶"},
		{-900, chartPctMin, "往上拖到底"},
	} {
		cur, ok := splitterRect(tt, true)
		if !ok {
			t.Fatalf("找不到横分隔线")
		}
		y1 := pin(cur.Y+want.dy, 1, 919) // 指针不能出窗口（测试窗 920 高）：贴到边上就足够把占比顶到限位
		tt.Press(ui.Point{X: cur.X + cur.W/2, Y: cur.Y}, 0)
		tt.MoveTo(ui.Point{X: cur.X + cur.W/2, Y: y1})
		tt.Release(ui.Point{X: cur.X + cur.W/2, Y: y1})
		tt.Frame()
		t.Logf("%s：chartPct=%.2f（软限位 %v）", want.name, u.m.chartPct, want.pct)
		if math.Abs(float64(u.m.chartPct-want.pct)) > 0.5 {
			t.Errorf("%s 之后 chartPct=%v，不在软限位 %v", want.name, u.m.chartPct, want.pct)
		}
	}
}

// TestSplitOnlyOnChartPages 只有涨停列表/板块走势两页有那条竖线；
// 其余页签是整幅表，多一条线就把界面切成两半了（旧口 `#side.hide`：style.css:75 一侧的口径）。
func TestSplitOnlyOnChartPages(t *testing.T) {
	for _, label := range []string{tabPromo, tabHot, tabIdent, tabTemp, tabEvents, tabLog, tabPhase} {
		u := &uiRuntime{m: newModel(nil, nil)}
		i := 0
		for k, l := range u.m.tabsOn {
			if l == label {
				i = k
			}
		}
		u.m.tab = i
		tt := ui.NewTester(func() {
			applyBrandTheme()
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0)).Children(func() {
				u.mainPanes()
			})
		}, 1520, 920)
		tt.Frame()
		if _, ok := splitterRect(tt, false); ok {
			t.Errorf("页签「%s」里出现了竖分隔线：这一页不该有右侧图表区", label)
		}
		if _, ok := splitterRect(tt, true); ok {
			t.Errorf("页签「%s」里出现了横分隔线：这一页不该有两张图", label)
		}
	}
}
