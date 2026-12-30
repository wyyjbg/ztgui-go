package uiapp

// panes_test.go —— 钉住表上方那一行（图例 + meta 句子）与「首轮自动选第一行」。
// 这两条都是 A/B 时对旧口发现的缺口：旧口有「241 只 + 封板/触板·跌回」图例、
// 并且首轮就选中第一行（右侧两张图立刻有内容）；换 UI 后这两处都容易“看起来正常但少了东西”。

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestAutoSelectFirstRowFollowsOldUI(t *testing.T) {
	m := newModel(nil, nil)
	m.grid.SetAll(fakeRows(5))
	if m.grid.SelKey() != "" {
		t.Fatalf("新 Model 一开始就不该有选中：%q", m.grid.SelKey())
	}
	m.autoSelectFirst()
	if got := m.grid.SelKey(); got != "000001" {
		t.Errorf("自动选中的不是显示首行：选中=%q", got)
	}
	if m.sideInfo == "" {
		t.Errorf("自动选中之后详情句是空的：右侧详情区还是没内容")
	}
	if !m.needCharts {
		t.Errorf("自动选中没置「图表要重取」：两张图会一直空着（旧口选完第一只就会去取分时/日K）")
	}

	// 已有选中：一个字都不许改（别抢用户的选择）
	m2 := newModel(nil, nil)
	m2.grid.SetAll(fakeRows(5))
	m2.grid.Select("000003")
	m2.autoSelectFirst()
	if got := m2.grid.SelKey(); got != "000003" {
		t.Errorf("用户已选 000003，自动选却改成了 %q", got)
	}

	// 空表：不该 panic，也不该造出选中
	m3 := newModel(nil, nil)
	m3.autoSelectFirst()
	if m3.grid.SelKey() != "" {
		t.Errorf("没行却出现了选中：%q", m3.grid.SelKey())
	}
}

// TestRowLegendPaintsSwatches 只渲页头那一行，然后数三个色块的像素。
// **为什么要单独渲这一行**：把它放在整页里数，表里第一屏的「封板」红徽章会一起进计数
// （实测 682 像素，全是徽章贡献的），图例被压扁了都测不出来。隔离之后每个方块应当 ~81（9×9）。
func TestRowLegendPaintsSwatches(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	u.m.grid.SetAll(fakeRows(40))
	tt := ui.NewTester(func() {
		applyBrandTheme()
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0), s.NoShrink(true)).Children(func() {
			u.rowLegend()
		})
	}, 1520, 60)
	tt.Frame()
	img := tt.Image()

	for _, want := range []struct {
		name string
		col  s.Color
	}{
		{"封板", LegSealed}, {"触板/炸板", LegTouch}, {"跌回", LegFall},
	} {
		n := countNearIn(img, want.col, 26, allPx)
		t.Logf("图例 %s：=%d 像素（9×9 方块≈81）", want.name, n)
		if n < 40 {
			t.Errorf("图例 %s 只落到 %d 个像素：色块没画出来或被压扁", want.name, n)
		}
		if n > 200 {
			t.Errorf("图例 %s 落了 %d 个像素：比一个 9×9 方块多太多，多半是别的元素也算进来了（测试本身要改）", want.name, n)
		}
	}
}

// TestPhaseLegendMetaAndSwatches 相位页头：S1…S9 色块 + 「!=背离」那句在，
// 并且 meta 句子在没有快照时写的是「周期 -（0 个交易日）· 0 个概念」而不是空白或 <nil>。
func TestPhaseLegendMetaAndSwatches(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	if got := phaseMetaText(u.m); got != "周期：未刷新" {
		t.Errorf("没快照时应写旧口那句「周期：未刷新」（index.html:110），实际：%q", got)
	}
	u.m.cycle = map[string]any{"date": "20261130", "days": 20}
	u.m.phaseGrid.SetAll([]map[string]any{
		{"concept": "光模块"}, {"concept": "算力"}, {"concept": "固态电池"},
	})
	if got := phaseMetaText(u.m); got != "周期 20261130（20 个交易日）· 3 个概念" {
		t.Errorf("有快照时的句子不对：%q", got)
	}

	// 切到相位页再渲一帧：S3 那个绿块必须落在页头
	i := 0
	for k, label := range u.m.tabsOn {
		if label == tabPhase {
			i = k
		}
	}
	u.m.tab = i
	tt := ui.NewTester(func() {
		applyBrandTheme()
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0), s.NoShrink(true)).Children(func() {
			u.phaseLegend()
		})
	}, 1520, 60)
	tt.Frame()
	img := tt.Image()
	if n := countNearIn(img, LegS3, 26, allPx); n < 40 {
		t.Errorf("S3 色块只落到 %d 个像素：相位页图例没画出来", n)
	}

	// 「!=背离」必须和色块**同一行**（第一版写在 legendLine 外面，掉到了下一行）。
	// 判据：先找出最后一个色块（S9）落在哪几条 y 上，再看同一 y 段、色块右边有没有正文色像素。
	ys := map[int]bool{}
	for y := 0; y < 60; y++ {
		if countNearIn(img, LegS9, 26, band(y, y+1)) > 0 {
			ys[y] = true
		}
	}
	if len(ys) == 0 {
		t.Fatalf("没找到 S9 色块所在的行：图例排布变了，这个测试要先改")
	}
	n := 0
	for y := range ys {
		n += countNearIn(img, ColFG, 30, band(y, y+1))
	}
	t.Logf("S9 色块所在行（y=%d..%d）右侧的正文色像素=%d", minKey(ys), maxKey(ys), n)
	if n < 20 {
		t.Errorf("色块同一行右侧几乎没有正文色文字（%d 像素）：「!=背离」又掉到别的行去了", n)
	}
}

// allPx / band 是 countNearIn 的区域谓词。
func allPx(x, y int) bool { return true }

func band(y0, y1 int) func(x, y int) bool {
	return func(x, y int) bool { return y >= y0 && y < y1 && x > 900 }
}

func minKey(m map[int]bool) int {
	best := -1
	for k := range m {
		if best < 0 || k < best {
			best = k
		}
	}
	return best
}

func maxKey(m map[int]bool) int {
	best := -1
	for k := range m {
		if k > best {
			best = k
		}
	}
	return best
}

// TestSidePanelSurvivesWideTable 钉住当初自己造出来的那个回归：给涨停页加了一层包图例的 Column 之后，
// 右边那块（默认 34% ≈ 517 DIP）被宽表挤没，截图上表格直接顶到窗口右边、两张图消失。
// 现在走的是 `mainPanes` 的 SplitPercent（两块各有 minPane，谁也挤没不了谁），
// 所以这条测的是**真实路径**：右侧那块还在、里面那两行橙色空态提示还在。
func TestSidePanelSurvivesWideTable(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	u.m.grid.SetAll(fakeRows(241)) // 17 列 × 241 行：就是要最挤的那种内容
	if !u.sideVisible() {
		t.Fatalf("涨停页本该显示侧栏（旧口 SIDE_TABS：app.js:1426）")
	}
	tt := ui.NewTester(func() {
		applyBrandTheme()
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0)).Children(func() {
			u.mainPanes()
		})
	}, 1520, 920)
	tt.Frame()
	img := tt.Image()

	// 侧栏在右边：右侧区域里必须有那两行**橙色**的「没有分时数据 / 没有日K」提示。
	// 区域从**分隔线的实际位置**起算，而不是写死 x>1000（占比一改，写死的区域就切错边）。
	// 为什么不用 ColBG2 判：图是空的（没数据）时 paintMinute 根本不铺画布底色，第一版这样数得到 0，
	// 于是「侧栏在不在」测不出来。ColWarn 在这个区域只有那两行提示在用（图例色块在左边那块）。
	div, ok := splitterRect(tt, false)
	if !ok {
		t.Fatalf("没有竖分隔线：右侧那块不是可拖的 SplitPercent（见 split_test.go）")
	}
	n := countNearIn(img, ColWarn, 20, func(x, y int) bool { return float32(x) > div.X+10 && y > 120 })
	t.Logf("右侧区域 ColWarn（空态提示字）像素=%d", n)
	if os.Getenv("ZT_UI_SHOT") != "" { // 布局对不对，肉眼看一张图比数像素快
		f, err := os.Create(filepath.Join("..", "..", "debug", "side_probe.png"))
		if err == nil {
			_ = png.Encode(f, img)
			_ = f.Close()
			t.Logf("图已存：goapp\\debug\\side_probe.png")
		}
	}
	if n < 100 {
		t.Errorf("分隔线右侧看不到空态提示（%d 像素）：右侧图表区被挤没了 / 不画了", n)
	}
}

// countNearIn 只数落在某区域（谓词 in）里的像素：页头那行只在顶部，
// 不限制区域就会把表里的红/橙徽章一起算进来，测试就成了「反正能过」。
func countNearIn(img image.Image, want s.Color, tol int, in func(x, y int) bool) int {
	n := 0
	r0 := img.Bounds()
	for y := r0.Min.Y; y < r0.Max.Y; y++ {
		for x := r0.Min.X; x < r0.Max.X; x++ {
			if !in(x, y) { // **谓词要在内层判**：早先图省事按 y 跳过整行，结果传进去的 x 永远是 0，
				// 「x>1000」这种条件恒为假 → 计数恒为 0，测试看着像「界面坏了」其实是测试自己写错。
				continue
			}
			r, g, b, _ := img.At(x, y).RGBA()
			ri, gi, bi := int(r>>8), int(g>>8), int(b>>8)
			if absNear(ri, int(want.R), tol) && absNear(gi, int(want.G), tol) && absNear(bi, int(want.B), tol) {
				n++
			}
		}
	}
	return n
}
