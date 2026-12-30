package uiapp

// heat_cell_test.go —— 2026-12-01 用户要求：「概念100日走势」列表默认按 今日% 排，
// 并且这一列用**动态色块**标出来（涨=红、跌=绿）。
//
// 三层各钉一件事：
//   1. heatOf 的取色（含一个真踩过的坑：这一列的值到界面上是 **带符号字符串** "+3.90"，
//      只认数的 Num 会认不出来 → 整列透明，界面上就是"色块没生效"）；
//   2. 默认行序在界面上真的生效（界面用的表注册表只有一份 = api.ViewGrid）；
//   3. 像素作证：色块画出来了、方向对、深浅随幅度变、没数就不画。

import (
	"image"
	"strings"
	"testing"

	"dingpan/internal/api"
	"dingpan/internal/present"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TestHeatOfDirectionAndRamp 取色：方向对、深浅连续、没数透明。
func TestHeatOfDirectionAndRamp(t *testing.T) {
	// 关键：字符串也要认（真数据是 PySigned 过的串），只认数的 Num 会在这儿全军覆没。
	for _, v := range []any{"+3.90", 3.9, "+0.05"} {
		c := heatOf(v)
		if !(c.R > c.G && c.R > c.B) || c.A == 0 {
			t.Errorf("heatOf(%v)=%v：涨应当是带 alpha 的红", v, c)
		}
	}
	for _, v := range []any{"-3.14", -3.14, "-0.05"} {
		c := heatOf(v)
		if !(c.G > c.R && c.G >= c.B) || c.A == 0 {
			t.Errorf("heatOf(%v)=%v：跌应当是带 alpha 的绿", v, c)
		}
	}
	// 深浅随幅度连续变（不是开关）：0.3 → 3 → 6 的 alpha 严格递增，并且封顶。
	prev := uint8(0)
	for _, s := range []string{"+0.3", "+3.0", "+6.0"} {
		a := heatOf(s).A
		if a <= prev {
			t.Errorf("heatOf(%s).A=%d 没有比上一档 %d 更深：动态色块变成开关了", s, a, prev)
		}
		prev = a
	}
	if a := heatOf("+99").A; a != heatOf("+6.0").A {
		t.Errorf("超过封顶幅度还给更深的色：A=%d vs %d（±6%% 就该涂满）", a, heatOf("+6.0").A)
	}
	// 没数 → 完全透明：绝不能把"缺数"画成"持平"，更不能画成涨或跌。
	for _, v := range []any{nil, "", "-", "--"} {
		if c := heatOf(v); c.A != 0 {
			t.Errorf("heatOf(%v).A=%d：没数不许有色块", v, c.A)
		}
	}
	// 正好 0 → 中性灰（R≈G≈B），不站方向。
	if c := heatOf(0.0); c.A == 0 || c.R > c.G+8 || c.G > c.R+8 {
		t.Errorf("heatOf(0)=%v：持平应当是不站方向的中性色块", c)
	}
}

// TestTrendGridDefaultsToTodayDesc 界面吃的那一份表（api.ViewGrid）带着默认行序下来，
// 而且按**真实形状**（带符号字符串）排得出数值序。
func TestTrendGridDefaultsToTodayDesc(t *testing.T) {
	g := api.ViewGrid("trend")
	if g == nil {
		t.Fatal("api.ViewGrid(\"trend\") 给了 nil")
	}
	if g.SortKey != "td" || g.SortAsc {
		t.Errorf("走势表默认排序 = (%q,asc=%v)，要 td 降序", g.SortKey, g.SortAsc)
	}
	m := newModel(nil, nil)
	// 界面自己那份 Grid（newModel 从 api.ViewGrid 拿的）必须也带着这个默认序：
	// 注册表每次给**新实例**，但默认序是建表时落的，两边同源。
	if m.trendGrid.SortKey != "td" || m.trendGrid.SortAsc {
		t.Errorf("界面那份走势表的排序 = (%q,asc=%v)，没继承默认序", m.trendGrid.SortKey, m.trendGrid.SortAsc)
	}
	m.trendGrid.SetAll([]present.Row{
		{"key": "concept|弱", "kind": "concept", "name": "弱", "td": "-3.00"},
		{"key": "concept|中", "kind": "concept", "name": "中", "td": "+1.20"},
		{"key": "concept|强", "kind": "concept", "name": "强", "td": "+10.50"},
	})
	var got []string
	for _, r := range m.trendGrid.Rows() {
		got = append(got, present.Str(r["name"]))
	}
	want := "强,中,弱" // "+10.50" 必须压过 "+1.20"：字典序会说它小
	if joinNames(got) != want {
		t.Errorf("界面里的默认行序 = %v，要 %s", got, want)
	}
}

// TestTrendGridKeyKeepsSameNameApart 走势表的行主键是 `类型|板块名`，不是 name。
// 现场（三级口径那天的实测宇宙）：「聚氨酯」「跨境电商」「燃料电池」三个名字**同时**是
// 概念板块名和行业板块名。合并三档后若还用 name 当键，present.Grid 的 map[key] 会被
// 后写入那行顶掉、而 order 里留着两把同名键 —— 表里看着有两行，选中/增量刷新全是错的。
func TestTrendGridKeyKeepsSameNameApart(t *testing.T) {
	g := api.ViewGrid("trend")
	if g == nil {
		t.Fatal("api.ViewGrid(\"trend\") 给了 nil")
	}
	if g.Key != "key" {
		t.Fatalf("走势表主键应为 key（类型|板块名），实为 %q", g.Key)
	}
	g.SetAll([]present.Row{
		{"key": api.TrendRowKey("concept", "聚氨酯"), "kind": "concept", "name": "聚氨酯", "td": "+3.00"},
		{"key": api.TrendRowKey("industry", "聚氨酯"), "kind": "industry", "name": "聚氨酯", "td": "+1.00"},
	})
	if g.Count() != 2 {
		t.Fatalf("同名跨档应有两行，实得 %d（key 又撞回 name 了）", g.Count())
	}
	rows := g.Rows()
	if present.Str(rows[0]["kind"]) != "concept" || present.Str(rows[1]["kind"]) != "industry" {
		t.Errorf("两行被混成同一行：row0.kind=%q row1.kind=%q", rows[0]["kind"], rows[1]["kind"])
	}
	// 选中一条不能把另一条也带走（图表取的就是选中那一行的 code/kind）。
	g.Select(api.TrendRowKey("industry", "聚氨酯"))
	sel := g.Selected()
	if sel == nil || present.Str(sel["kind"]) != "industry" {
		t.Errorf("按 key 选中行业那一行没生效：%+v", sel)
	}
}

// TestTrendDiagLineReportsSort 界面底部那行排障小字必须说实话：走势页 排序=td ↑=false。
// （默认序挂在 Grid 上、列头又不可点，光看列头箭头是看不出这页按什么排的。）
func TestTrendDiagLineReportsSort(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	u.m.tab = tabIndexOf(u.m, tabTrend)
	u.m.trendGrid.SetAll([]present.Row{
		{"key": "concept|弱", "kind": "concept", "name": "弱", "td": "-3.00"},
		{"key": "concept|强", "kind": "concept", "name": "强", "td": "+10.50"},
	})
	line := u.diagLine()
	t.Logf("排障小字：%s", line)
	if !strings.Contains(line, "表=trend") || !strings.Contains(line, "排序=td ↑=false") {
		t.Errorf("走势页的排障小字没标出默认序：%s", line)
	}
}

func joinNames(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += ","
		}
		out += v
	}
	return out
}

// TestHeatCellPaintsBlock 真画一帧这一格：色块落像素、方向对、深浅随幅度、没数不画。
// 只画这一格（不画整表），因为同一行「涨/跌」列的字本来也是红/绿 —— 混在一起数就说不清了。
func TestHeatCellPaintsBlock(t *testing.T) {
	g := api.ViewGrid("trend")
	col := present.Col{}
	for _, c := range g.Cols {
		if c.Key == "td" {
			col = c
		}
	}
	if col.Sem != "heat" {
		t.Fatalf("今日%% 列不是 Sem=heat：%+v", col)
	}
	u := &uiRuntime{m: newModel(nil, nil)}
	imgOf := func(td any) *image.RGBA {
		tt := ui.NewTester(func() {
			applyBrandTheme()
			ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				u.drawCell(g, present.Row{"name": "甲", "td": td}, col, 0)
			})
		}, 120, 26)
		tt.Frame()
		return tt.Image()
	}

	up, down, tiny, none := imgOf("+6.00"), imgOf("-3.14"), imgOf("+0.20"), imgOf("-")
	// 「没数」那一格是**基准**：画布底色 #12151a 本身就 B>G>R（R-G≈-3），
	// 所以判红/绿只能看「比基准多出来的那部分」，不能看绝对值。
	redBase, greenBase := meanDiff(none, 0, 1), meanDiff(none, 1, 0)
	redUp, greenUp := meanDiff(up, 0, 1)-redBase, meanDiff(up, 1, 0)-greenBase
	redDn, greenDn := meanDiff(down, 0, 1)-redBase, meanDiff(down, 1, 0)-greenBase
	redTiny := meanDiff(tiny, 0, 1) - redBase
	t.Logf("相对基准的色差：涨+6 R=%+.1f G=%+.1f ｜ 跌-3.14 R=%+.1f G=%+.1f ｜ 微+0.2 R=%+.1f ｜ 基准 R=%+.1f G=%+.1f",
		redUp, greenUp, redDn, greenDn, redTiny, redBase, greenBase)

	if redUp < 15 {
		t.Errorf("涨的格子比基准只多出 %.1f 的红：红色块没画上", redUp)
	}
	if greenDn < 8 {
		t.Errorf("跌的格子比基准只多出 %.1f 的绿：绿色块没画上", greenDn)
	}
	if redDn > 0 {
		t.Errorf("跌的格子里红反而比基准多了 %.1f：方向画反了", redDn)
	}
	if greenUp > 0 {
		t.Errorf("涨的格子里绿反而比基准多了 %.1f：方向画反了", greenUp)
	}
	if !(redTiny > 2 && redTiny < redUp) {
		t.Errorf("微小值只多出 %.1f 的红：要么没画（<=2），要么动态深浅没生效（+6 是 %.1f）", redTiny, redUp)
	}
	if absF(meanDiff(none, 0, 1)-redBase) > 0.1 || absF(meanDiff(none, 1, 0)-greenBase) > 0.1 {
		t.Errorf("没数（\"-\"）的格子画出了色块：色差和基准对不上")
	}
}

// meanDiff 全图 (通道a - 通道b) 的均值。
// 用 **RGBAAt（预乘）** 而不是 NRGBAAt：色块是带 alpha 的，预乘才把"深浅"落到像素上
// （NRGBA 会把 18% 与 78% 的红看成同一个红，动态就白验了）。没画到的像素是透明黑，差值 0。
func meanDiff(img *image.RGBA, a, b int) float64 {
	sum, n := 0.0, 0
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			px := img.RGBAAt(x, y)
			ch := [4]uint8{px.R, px.G, px.B, px.A}
			sum += float64(int(ch[a]) - int(ch[b]))
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
