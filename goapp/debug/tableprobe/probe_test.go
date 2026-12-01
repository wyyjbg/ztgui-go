package tableprobe

// 隔离复现台（不属于交付测试）：把 goapp 的 view 骨架与 spike 的骨架各搭一遍，
// 用 ui.NewTester 无窗口跑帧，看 ListState.Visible() 到底给什么。
// 跑法：cd goapp; go test ./debug/tableprobe -run Probe -v -count=1

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"

	"dingpan/internal/present"
)

type st struct {
	ls      ui.ListState
	sortO   ui.SortOrder
	lastSel int
}

func rows241(n int) []present.Row {
	out := make([]present.Row, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, present.Row{
			"code":             fmt.Sprintf("%06d", 1000+i),
			"name":             fmt.Sprintf("名称%d", i),
			"status":           "封板",
			"first_seal":       "09:30:00",
			"last_seal":        "09:31:00",
			"tick_opens":       i % 5,
			"board_type":       "一字",
			"lianban":          i % 7,
			"n_day_n_board":    fmt.Sprintf("%d天%d板", 1+i%5, 1+i%7),
			"price":            10.0 + float64(i)/10,
			"chg_pct":          9.99,
			"seal_amount":      float64(i) * 1e6,
			"seal_pct_floatmv": 1.23,
			"turnover_pct":     4.56,
			"float_mv":         float64(i) * 1e8,
			"concept_hot":      fmt.Sprintf("概念%d(3)", i),
			"style_blocks":     "标准风格",
		})
	}
	return out
}

// tableGoapp 完全照 internal/uiapp/grid.go 现在的写法。
func tableGoapp(c *ui.Context, g *present.Grid, s *st, rows []present.Row, painted *int) {
	cols := make([]ui.TableColumn, 0, len(g.Cols))
	for _, col := range g.Cols {
		cols = append(cols, ui.TableColumn{
			Title:    col.Title,
			ID:       col.Key,
			Width:    pxWidth(col.Width),
			Align:    alignOf(col),
			Sortable: true,
		})
	}
	s.ls.Sort = &s.sortO
	s.ls.Selected = &s.lastSel
	s.ls.RowHeight = 20
	s.ls.Key = func(row int) any {
		if row >= 0 && row < len(rows) {
			return g.KeyOf(rows[row])
		}
		return row
	}
	el := ui.Table(c, &s.ls, cols, len(rows), func(row, col int) {
		*painted++
		cell := g.Cell(g.Cols[col], rows[row])
		t := ui.Text(c, cell.Text).SingleLine()
		if cell.Title != "" {
			t.Tooltip(cell.Title)
		}
	})
	el.Grow(1)
}

func pxWidth(s string) float32 {
	var f float64
	if _, err := fmt.Sscanf(s, "%f", &f); err != nil {
		return 0
	}
	return float32(f)
}

func alignOf(col present.Col) ui.Align {
	if col.Num {
		return ui.End
	}
	switch col.Align {
	case "center":
		return ui.Center
	case "right":
		return ui.End
	}
	return ui.Start
}

func report(t *testing.T, tag string, tt *ui.Tester, s *st, painted int) {
	t.Helper()
	first, last := s.ls.Visible()
	tf, okT := tt.AccessByRole(ui.RoleTable, "")
	t.Logf("%s: 可见行=%d..%d 建过格子=%d 表格role命中=%v", tag, first, last, painted, okT)
	if okT {
		t.Logf("%s: 表格 bounds=%v", tag, tf.Bounds)
	}
	if r, ok := tt.Find("代码"); ok {
		t.Logf("%s: 表头「代码」 rect=%v", tag, r)
	}
	if r, ok := tt.Find("001001"); ok {
		t.Logf("%s: 首行代码 rect=%v", tag, r)
	} else {
		t.Logf("%s: 首行代码找不到（没画出来）", tag)
	}
}

// ProbeSpike：spike/mygo_p1 的骨架（页签 Row + Row(Grow,Stretch){table; Column(520)} + 状态 Row）。
func TestProbeSpike(t *testing.T) {
	g := present.NewGrid(present.RowColumns(), "code")
	rows := rows241(241)
	g.SetAll(rows)
	s := &st{lastSel: -1, ls: ui.ListState{RowHeight: 20}}
	painted := 0

	tt := ui.NewTester(func(c *ui.Context) {
		th := c.Theme()
		ui.Column(c).Fill().Gap(0).Background(th.Background).Children(func() {
			ui.Row(c).Gap(6).Padding(8, 6).Children(func() {
				for i := 0; i < 8; i++ {
					ui.Button(c, fmt.Sprintf("页签%d", i))
				}
			})
			ui.Row(c).Grow(1).Gap(0).AlignItems(ui.Stretch).Children(func() {
				tableGoapp(c, g, s, rows, &painted)
				ui.Column(c).Width(520).Gap(8).Children(func() {
					ui.Box(c).Height(230)
					ui.Box(c).Grow(1)
				})
			})
			ui.Row(c).Gap(14).Padding(6, 8).Background(th.Surface).Children(func() {
				ui.Text(c, "状态一段").FontSize(11)
			})
		})
	}, 1520, 920)
	for i := 0; i < 4; i++ {
		painted = 0
		tt.Frame()
	}
	report(t, "spike骨架", tt, s, painted)
}

// ProbeGoapp：goapp view.go 现在的骨架（多一条工具条 + 状态条，sidePanel 带 Padding 与文本）。
func TestProbeGoapp(t *testing.T) {
	g := present.NewGrid(present.RowColumns(), "code")
	rows := rows241(241)
	g.SetAll(rows)
	s := &st{lastSel: -1, ls: ui.ListState{RowHeight: 20}}
	painted := 0

	tt := ui.NewTester(func(c *ui.Context) {
		th := c.Theme()
		ui.Column(c).Fill().Gap(0).Background(th.Background).Children(func() {
			ui.Row(c).Gap(6).Padding(8, 6).Children(func() {
				for i := 0; i < 9; i++ {
					ui.Button(c, fmt.Sprintf("页签%d", i))
				}
				ui.Text(c, "表=row 行=241/241 过滤=\"\" 排序=- t=false 选中=- 图表请求=0 上次取数=17:56:16").TextColor(th.TextMuted).FontSize(11)
			})
			ui.Row(c).Grow(1).Gap(0).AlignItems(ui.Stretch).Children(func() {
				tableGoapp(c, g, s, rows, &painted)
				ui.Column(c).Width(520).Gap(8).Padding(6).Children(func() {
					ui.Text(c, "点一行看详情（选中后右侧图表跟着走）").TextColor(th.Text).FontSize(11)
					ui.Box(c).Height(230).Grow(0)
					ui.Box(c).Grow(1)
				})
			})
			ui.Row(c).Gap(10).Padding(6, 6).Background(th.Surface).Children(func() {
				ui.Text(c, "搜索").TextColor(th.TextMuted).FontSize(11)
				var q string
				ui.SearchField(c, &q)
				var mode string = "full"
				ui.Select(c, &mode, []string{"full", "zt", "off"})
				ui.Button(c, "停止扫描")
				ui.Button(c, "开始扫描")
				ui.Button(c, "导出 CSV")
				var cb bool
				ui.Checkbox(c, &cb, "整行着色")
			})
			ui.Row(c).Gap(14).Padding(6, 8).Background(th.Surface).Children(func() {
				for _, b := range []string{"站点 116.128.203.70:7709", "日期 20261130", "轮 5", "扫描 25236ms", "行 241", "通道 Events"} {
					ui.Text(c, b).FontSize(11)
				}
			})
		})
	}, 1520, 920)
	for i := 0; i < 4; i++ {
		painted = 0
		tt.Frame()
	}
	report(t, "goapp骨架", tt, s, painted)
}
