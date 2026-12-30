package tableprobe

// 隔离复现台（不属于交付测试）：把 goapp 的 view 骨架与 spike 的骨架各搭一遍，
// 用 ui.NewTester 无窗口跑帧，看 ListState.Visible() 到底给什么。
// 跑法：cd goapp; go test ./debug/tableprobe -run Probe -v -count=1

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dingpan/internal/present"
)

type st struct {
	ls *ui.ListElement[present.Row, string]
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
func tableGoapp(g *present.Grid, s *st, rows []present.Row, painted *int) {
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
	el := ui.Table(rows, g.KeyOf, cols, func(row present.Row, col int) {
		*painted++
		cell := g.Cell(g.Cols[col], row)
		t := ui.Text(cell.Text).Style(style.SingleLine(true))
		if cell.Title != "" {
			t.Tooltip(cell.Title)
		}
	})

	s.ls = el.Sort(ui.NewSignal(ui.SortOrder{})).Select(ui.NewSignal("")).RowHeight(20).Style(style.Grow(1)).Rows
}

func pxWidth(s string) float32 {
	var f float64
	if _, err := fmt.Sscanf(s, "%f", &f); err != nil {
		return 0
	}
	return float32(f)
}

func alignOf(col present.Col) style.Alignment {
	if col.Num {
		return style.End
	}
	switch col.Align {
	case "center":
		return style.Center
	case "right":
		return style.End
	}
	return style.Start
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

	s := &st{}
	painted := 0

	tt := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Gap(0), style.Background(style.Palette.Background)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Padding(8, 6)).Children(func() {
				for i := 0; i < 8; i++ {
					ui.Button(fmt.Sprintf("页签%d", i))
				}
			})
			ui.Row().Style(style.Grow(1), style.Gap(0), style.Align(style.Stretch)).Children(func() {
				tableGoapp(g, s, rows, &painted)
				ui.Column().Style(style.Width(520), style.Gap(8)).Children(func() {
					ui.Box().Style(style.Height(230))
					ui.Box().Style(style.Grow(1))
				})
			})
			ui.Row().Style(style.Gap(14), style.Padding(6, 8), style.Background(style.Palette.Surface)).Children(func() {
				ui.Text("状态一段").Style(style.FontSize(11))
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

	s := &st{}
	painted := 0

	tt := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Gap(0), style.Background(style.Palette.Background)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Padding(8, 6)).Children(func() {
				for i := 0; i < 9; i++ {
					ui.Button(fmt.Sprintf("页签%d", i))
				}
				ui.Text("表=row 行=241/241 过滤=\"\" 排序=- t=false 选中=- 图表请求=0 上次取数=17:56:16").Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))
			})
			ui.Row().Style(style.Grow(1), style.Gap(0), style.Align(style.Stretch)).Children(func() {
				tableGoapp(g, s, rows, &painted)
				ui.Column().Style(style.Width(520), style.Gap(8), style.Padding(6)).Children(func() {
					ui.Text("点一行看详情（选中后右侧图表跟着走）").Style(style.TextColor(style.Palette.Text), style.FontSize(11))
					ui.Box().Style(style.Height(230), style.Grow(0))
					ui.Box().Style(style.Grow(1))
				})
			})
			ui.Row().Style(style.Gap(10), style.Padding(6, 6), style.Background(style.Palette.Surface)).Children(func() {
				ui.Text("搜索").Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))
				var q string

				ui.SearchField(ui.NewSignal(q))
				var mode string = "full"

				ui.Select(ui.NewSignal(mode), []string{"full", "zt", "off"})
				ui.Button("停止扫描")
				ui.Button("开始扫描")
				ui.Button("导出 CSV")
				var cb bool

				ui.Checkbox(ui.NewSignal(cb), "整行着色")
			})
			ui.Row().Style(style.Gap(14), style.Padding(6, 8), style.Background(style.Palette.Surface)).Children(func() {
				for _, b := range []string{"站点 116.128.203.70:7709", "日期 20261130", "轮 5", "扫描 25236ms", "行 241", "通道 Events"} {
					ui.Text(b).Style(style.FontSize(11))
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
