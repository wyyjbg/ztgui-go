package uiapp

// header_lines_test.go —— 「除了涨停列表页，其它功能页不显示晋级率行和站点行」（2026-12-01 你要求的布局）。
//
// 判据不是量像素猜：金色那行是 `promoBar` 的 summary（ColPromo 只在它身上用），
// `t.Surface`（ColBG2）那一整条只由状态条的背景铺出来 —— 两个信号都在 `headerLines`
// 这一棵子树里，别的东西（页签条、正文）进不来（画的就是这一棵）。
//
// 为什么两边都钉：只钉「别的页没有」会让"干脆谁都别画"也算通过；
// 只钉「涨停列表有」又看不出别的页有没有。少一行数据不算事，少了一整行布局现场就会问。

import (
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestHeaderLinesOnlyOnRowTab(t *testing.T) {
	for _, label := range []string{tabRow, tabPromo, tabHot, tabTrend, tabPhase, tabIdent, tabTemp, tabEvents, tabLog} {
		u := &uiRuntime{m: newModel(nil, nil)}
		u.m.tab = tabIndex(u.m, label)
		// 摘要给真形状（有 note 才会画第二段），状态条十段由 Model 自己算（有站点就有「站点 …」段）。
		u.m.promoTx = map[string]any{
			"summary": "晋级率（昨日 20261130 涨停 226 只）：1进2 6/80=8% ｜ 连板总晋级 21/226=9.3%",
			"note":    "分母是东财涨停池顶上：7709 自算那份还在扫，一到就换回",
		}
		tt := ui.NewTester(func() {
			applyBrandTheme()
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0)).Children(func() { u.headerLines() })
		}, 1520, 120)
		tt.Frame()
		img := tt.Image()

		gold := countNearIn(img, ColPromo, 20, allPx)
		note := countNearIn(img, ColNote, 8, allPx)
		surf := countNearIn(img, ColBG2, 4, allPx)
		visible := u.headerLinesVisible()

		if want := label == tabRow; visible != want {
			t.Errorf("页签「%s」headerLinesVisible=%v，要 %v", label, visible, want)
		}
		if want := label == tabRow; want {
			if gold < 40 {
				t.Errorf("页签「%s」金色晋级率行只落到 %d 个像素：这一页必须留着这两行", label, gold)
			}
			if note < 20 {
				t.Errorf("页签「%s」晋级率 note 只落到 %d 个像素：note 丢了（分母来源那句）", label, note)
			}
			if surf < 5000 {
				t.Errorf("页签「%s」状态条背景（ColBG2）只有 %d 个像素：站点那行没画出来", label, surf)
			}
		} else if gold != 0 || note != 0 || surf != 0 {
			t.Errorf("页签「%s」这两行没取消干净：金色=%d note=%d 状态条背景=%d", label, gold, note, surf)
		}
		t.Logf("页签 %-12s 可见=%-5v 金色=%-5d note=%-5d 状态条背景=%d", label, visible, gold, note, surf)
	}
}

// TestHeaderLinesSurvivesBadTabIndex 页签下标越界（换页签、界面还没跟上）不能 panic，
// 而且当作「不显示」处理。
func TestHeaderLinesSurvivesBadTabIndex(t *testing.T) {
	for _, tab := range []int{-1, 999} {
		u := &uiRuntime{m: newModel(nil, nil)}
		u.m.tab = tab
		if u.headerLinesVisible() {
			t.Errorf("tab=%d 说要显示这两行", tab)
		}
		tt := ui.NewTester(func() {
			applyBrandTheme()
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0)).Children(func() { u.headerLines() })
		}, 600, 120)
		tt.Frame()
		if n := countNearIn(tt.Image(), ColPromo, 20, allPx); n != 0 {
			t.Errorf("tab=%d 还画了晋级率行（金色 %d 像素）", tab, n)
		}
	}
}

// TestHeaderLinesDataStillThere 画不画是一回事，**数据还得照旧在**：
// 别的页签上 Model 的 bits（状态条十段）与 promoTx 照旧有值 ——
// 页脚诊断行、--dump-view、导出 CSV 都读它们，不能因为不画就断供。
func TestHeaderLinesDataStillThere(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	u.m.tab = tabIndex(u.m, tabLog)
	u.m.status = map[string]any{"site": "116.128.203.70:7709", "round": 17, "scan_ms": 1473}
	u.m.bits = u.presentBits(u.m.status, 134)
	if len(u.m.bits) == 0 {
		t.Fatal("日志页上状态条十段都不算了：口径还在 present.StatusBits，只是不画")
	}
	if got := u.m.bits[0].Text; got != "站点 116.128.203.70:7709" {
		t.Errorf("第一段应是站点，得 %q", got)
	}
}

// tabIndex 按标签找下标（界面上页签顺序可变，测试不写死第几格）。
func tabIndex(m *Model, label string) int {
	for k, l := range m.tabsOn {
		if l == label {
			return k
		}
	}
	return -1
}
