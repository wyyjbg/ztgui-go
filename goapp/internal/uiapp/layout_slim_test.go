package uiapp

// layout_slim_test.go —— 2026-12-01 按用户要求的三处"减法"，钉住别再长回来：
//   ① 首行只剩「标题 + 过滤 + 导出 CSV」，启动/停止/取数模式/刷新周期/重算/重取图表/整行着色
//      连同它们在这一侧的代码一起删；
//   ② 涨停列表选中行的详情句里不再有「概念 / 风格」两段（完整清单在表格列与 tooltip 里）；
//   ③ 「概念100日走势」页右侧分时图上的两条说明（顶部标题行、底部纵轴口径）都不画，
//      而**数据缺陷**那几句在任何页都还得画（空态为什么空、跳了几个坏点、几个点没时间戳）。
//
// ①用**辅助功能树**数（读屏器看到的与用户看到的应当是同一件事，比数像素稳）；
// ③用像素带（画没画上，只有像素作证）。

import (
	"strings"
	"testing"

	"dingpan/internal/present"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TestTopRowIsFilterAndExportOnly 首行只有：标题两个 text、「过滤」标签 + 一个输入框、一个「导出 CSV」按钮。
func TestTopRowIsFilterAndExportOnly(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	tt := ui.NewTester(func() {
		applyBrandTheme()
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { u.brandBar() })
	}, 1200, 60)
	tt.Frame()

	var names []string
	buttons := map[string]int{}
	fields := 0
	for _, a := range tt.AccessAll() {
		if a.Name != "" {
			names = append(names, a.Name)
		}
		if a.Role == ui.RoleButton {
			buttons[a.Name]++
		}
		if a.Role == ui.RoleTextField {
			fields++
		}
	}
	joined := strings.Join(names, "|")
	t.Logf("首行可读到的元素：%v", names)

	// 撤掉的控件：名字一个都不许再出现（连下拉的取值 full/zt/off、20/40/60 也不许，
	// 因为只要下拉还在，选项就会进这棵树）。
	for _, gone := range []string{"启动", "停止", "取数模式", "刷新周期", "重算", "重取图表", "整行着色", "full", "zt", "off"} {
		if strings.Contains(joined, gone) {
			t.Errorf("首行还剩 %q：按要求这一行只留过滤与导出", gone)
		}
	}
	if len(buttons) != 1 || buttons["导出 CSV"] != 1 {
		t.Errorf("首行的按钮应当正好一个「导出 CSV」，得 %v", buttons)
	}
	if fields != 1 {
		t.Errorf("首行的输入框应当只有一个（过滤），得 %d", fields)
	}
	for _, want := range []string{"涨停盯盘", "Go", "过滤"} {
		if !strings.Contains(joined, want) {
			t.Errorf("首行少了 %q：%v", want, names)
		}
	}
}

// TestMinuteCaptionsByTab 说明画不画，按页签定（纯决策，先钉住）。
func TestMinuteCaptionsByTab(t *testing.T) {
	for _, want := range []struct {
		tab         string
		title, axis bool
		why         string
	}{
		{tabRow, true, true, "涨停列表那页只有这两行说清画的是哪天、数据哪来、轴按什么算"},
		{tabTrend, false, false, "用户要求：这一页的分时图不要说明，重点在图"},
		{tabPromo, true, true, "别的页本来也没有这张图，默认按画处理"},
	} {
		u := newChartRuntime()
		u.m.tab = tabIndexOf(u.m, want.tab)
		title, axis := u.minuteCaptions()
		if title != want.title || axis != want.axis {
			t.Errorf("页签「%s」的分时说明：title=%v axis=%v，要 %v/%v（%s）",
				want.tab, title, axis, want.title, want.axis, want.why)
		}
		if u.onTrendTab() != (want.tab == tabTrend) {
			t.Errorf("页签「%s」的 onTrendTab=%v", want.tab, u.onTrendTab())
		}
	}
}

// TestTrendMinutePaintsWithoutCaptions 真画一帧：走势页顶部标题行与底部纵轴说明都不落地，
// 图本身（折线 ColInfo）照旧画满；涨停列表那页两条都在。
func TestTrendMinutePaintsWithoutCaptions(t *testing.T) {
	for _, want := range []struct {
		tab   string
		title bool
		axis  bool
	}{
		{tabRow, true, true},
		{tabTrend, false, false},
	} {
		u := newChartRuntime()
		u.m.minute = fixtureMinute(240, 1430)
		u.m.tab = tabIndexOf(u.m, want.tab)
		img := oneChartTester(u, true, 240).Image()

		// 顶部标题行：画在 y=r.Y+4、字号 11 ⇒ 落在 y≈4..18；x 只取中段（150..468），
		// 避开左右两条刻度（它们本来就在别的 x 上，实测 y=72..75 那几个点是刻度不是标题）。
		inTop := func(x, y int) bool { return x >= 150 && x <= 468 && y >= 4 && y <= 18 }
		head := countNearIn(img, ColDim, 30, inTop)
		// 底部那条纵轴口径是**右对齐**在绘图区右边。实测（240 高的图）它落在 y=180 与 y=187 两条上；
		// y=97 那条 147 个点是**昨收虚线**（两页都有，别当成文字），y=229 是 x 轴时间标签。
		// x 取 150..468：左边避开「量（手）」，右边避开价格刻度。
		inNote := func(x, y int) bool { return x >= 150 && x <= 468 && y >= 176 && y <= 192 }
		note := countNearIn(img, ColDim, 30, inNote)
		line := countNear(img, ColInfo, 30)
		t.Logf("页签 %-12s 顶部文字=%-4d 底部说明=%-4d 折线=%d", want.tab, head, note, line)

		if line < 300 {
			t.Errorf("页签「%s」的折线只落了 %d 个像素：撤说明把图也撤了", want.tab, line)
		}
		if want.title && head < 60 {
			t.Errorf("页签「%s」顶部标题行只落了 %d 个像素：这一页得留着", want.tab, head)
		}
		if !want.title && head > 8 {
			t.Errorf("页签「%s」顶部标题行还落了 %d 个像素：说明没撤干净", want.tab, head)
		}
		if want.axis && note < 60 {
			t.Errorf("页签「%s」底部纵轴口径只落了 %d 个像素：这一页得留着", want.tab, note)
		}
		if !want.axis && note > 8 {
			t.Errorf("页签「%s」底部纵轴说明还落了 %d 个像素：说明没撤干净", want.tab, note)
		}
	}
}

// TestSideInfoTracksLatestRowData 详情句必须跟着这一行**此刻**的数据，不能停在选中那一刻的旧串。
// 2026-12-01 排查 ST 档位时被它骗过：引擎里已经是 涨停价 3.58 / sealed / 首封 09:31:00，
// 界面那句还停在 3.41 / 触板 / 首封 -，看上去就像"修了没用"。
func TestSideInfoTracksLatestRowData(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	before := present.Row{"code": "603378", "name": "*ST亚士", "status": "touch",
		"limit_up": 3.41, "prev_close": 3.25, "price": 3.58,
		"first_seal": "-", "tick_opens": 0, "seal_minutes": 0}
	u.m.grid.SetAll([]present.Row{before})
	u.m.selectRow("603378")
	old := u.m.sideInfoNow()
	if !strings.Contains(old, "3.41") {
		t.Fatalf("第一轮详情句应当按当时的数据：%s", old)
	}
	after := present.Row{"code": "603378", "name": "*ST亚士", "status": "sealed",
		"limit_up": 3.58, "prev_close": 3.25, "price": 3.58,
		"first_seal": "09:31:00", "last_seal": "09:36:00", "tick_opens": 5,
		"_opens_src": "tick", "seal_minutes": 300}
	u.m.grid.SetAll([]present.Row{after})
	got := u.m.sideInfoNow()
	t.Logf("旧句：%s\n新句：%s", old, got)
	if !strings.Contains(got, "3.58") || !strings.Contains(got, "09:31:00") {
		t.Errorf("详情句没跟着行上的新数据走：%s", got)
	}
	if got == old {
		t.Errorf("两轮一模一样，说明还是在读选中那一刻的缓存")
	}
	if u.m.sideInfo != old {
		t.Errorf("现算不该改写 Model 里那份缓存（规矩：Model 只在 win.Update 里动）")
	}
}

// tabIndexOf 按标签找页签下标（页签顺序可变，测试不写死第几格）。
func tabIndexOf(m *Model, label string) int {
	for k, l := range m.tabsOn {
		if l == label {
			return k
		}
	}
	return -1
}
