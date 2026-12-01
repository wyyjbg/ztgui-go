package tableprobe

// 隔离复现台 v2：喂**真夹具数据** + 真 present 口径 + 与 grid.go 同款的单元格画法，
// 并且照现场那样「前两帧没有行、后面才有行」，看 MyGo 在无窗口下到底画不画得出行。

import (
	"encoding/json"
	"fmt"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"dingpan/internal/present"
)

func fixtureRows(t *testing.T) []present.Row {
	t.Helper()
	b, err := os.ReadFile(`..\fixture_rows_241.json`)
	if err != nil {
		t.Skipf("读不到夹具：%v", err)
	}
	var doc struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		var bare []map[string]any
		if err2 := json.Unmarshal(b, &bare); err2 != nil {
			t.Fatalf("解析夹具失败：%v / %v", err, err2)
		}
		doc.Rows = bare
	}
	out := make([]present.Row, 0, len(doc.Rows))
	for _, r := range doc.Rows {
		out = append(out, present.Row(r))
	}
	t.Logf("夹具行数=%d 首行 code=%v name=%v status=%v", len(out), out[0]["code"], out[0]["name"], out[0]["status"])
	return out
}

// —— 与 theme.go 同款的颜色口径（theme.go 不许我改，这里抄一份做对照） ——

func hexC(s string) ui.Color {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "#"), "0x"))
	if len(s) != 6 {
		return ui.RGB(0xD8, 0xDE, 0xE9)
	}
	var v uint64
	fmt.Sscanf(s, "%x", &v)
	return ui.RGB(byte(v>>16), byte(v>>8), byte(v))
}

func colorOfClass(class string, c *ui.Context) ui.Color {
	t := c.Theme()
	switch {
	case strings.Contains(class, "up"):
		return hexC("#e0483f")
	case strings.Contains(class, "down"):
		return hexC("#1fa860")
	case strings.Contains(class, "dim"), strings.Contains(class, "muted"):
		return t.TextMuted
	}
	return t.Text
}

func badgeOf(mark string, c *ui.Context) ui.Color {
	t := c.Theme()
	switch mark {
	case "sealed":
		return hexC("#e0483f")
	case "touch":
		return hexC("#e5a13c")
	case "!":
		return t.Danger
	}
	return ui.RGBA(0x8A, 0x90, 0x99, 0.18)
}

const monoFont = "Consolas"

// tableLikeGrid 照 internal/uiapp/grid.go::drawTable 的写法（ListState 装配 + 列映射 + Grow）。
func tableLikeGrid(c *ui.Context, g *present.Grid, s *st, rows []present.Row, painted *int) {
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
		drawCellLikeGrid(c, g, rows[row], g.Cols[col], new(string))
	})
	el.Grow(1)
}

// drawCellLikeGrid 照 internal/uiapp/grid.go::drawCell 的写法画一格。
func drawCellLikeGrid(c *ui.Context, g *present.Grid, row present.Row, col present.Col, cell *string) {
	cl := g.Cell(col, row)
	if cl.Empty {
		return
	}
	*cell = cl.Text
	color := colorOfClass(cl.Class, c)
	mono := strings.Contains(cl.Class, "mono")
	if cl.Mark != "" {
		box := ui.Box(c).Padding(1, 3).Radius(3).Background(badgeOf(cl.Mark, c))
		box.Children(func() { textOf(c, cl, color, mono) })
		return
	}
	textOf(c, cl, color, mono)
}

func textOf(c *ui.Context, cl present.Cell, color ui.Color, mono bool) {
	txt := ui.Text(c, cl.Text).SingleLine().TextColor(color)
	if mono {
		txt.Font(monoFont)
	}
	if cl.Title != "" {
		txt.Tooltip(cl.Title)
	}
}

// TestProbeFixtureFrames：0 行两帧 → 241 行若干帧，逐帧打可见行 / 建过的格子 / 行数。
func TestProbeFixtureFrames(t *testing.T) {
	rows := fixtureRows(t)
	g := present.NewGrid(present.RowColumns(), "code")
	s := &st{lastSel: -1, ls: ui.ListState{RowHeight: 20}}

	nRows := 0
	painted := 0
	firstText := ""
	frame := 0

	tt := ui.NewTester(func(c *ui.Context) {
		frame++
		th := c.Theme()
		ui.Column(c).Fill().Gap(0).Background(th.Background).Children(func() {
			ui.Row(c).Gap(6).Padding(8, 6).Children(func() {
				for i, name := range []string{"涨停列表", "晋级率曲线", "板块热度", "概念100日走势", "周期相位", "辨识度·信号", "情绪温度", "事件流", "日志"} {
					if i == 0 {
						ui.PrimaryButton(c, name)
					} else {
						ui.Button(c, name)
					}
				}
			})
			ui.Row(c).Grow(1).Gap(0).AlignItems(ui.Stretch).Children(func() {
				if nRows == 0 {
					ui.Text(c, "没有行：扫描没启动").TextColor(th.TextMuted).Padding(10, 8)
					return
				}
				tableGoapp(c, g, s, rows[:nRows], &painted)
				ui.Column(c).Width(520).Gap(8).Padding(6).Children(func() {
					ui.Text(c, "点一行看详情（选中后右侧图表跟着走）").TextColor(th.Text).FontSize(11)
					ui.Box(c).Height(230).Grow(0).Background(hexC("#14171B"))
					ui.Box(c).Grow(1).Background(hexC("#14171B"))
				})
			})
			ui.Row(c).Gap(10).Padding(6, 6).Background(th.Surface).Children(func() {
				ui.Text(c, "搜索").TextColor(th.TextMuted).FontSize(11)
				var q string
				ui.SearchField(c, &q)
				ui.Button(c, "停止扫描")
			})
			ui.Row(c).Gap(14).Padding(6, 8).Background(th.Surface).Children(func() {
				for _, b := range []string{"站点 116.128.203.70:7709", "日期 20261130", "行 241"} {
					ui.Text(c, b).FontSize(11)
				}
			})
		})
	}, 1520, 920)

	for i := 0; i < 6; i++ {
		if i >= 2 {
			nRows = len(rows)
			if g.Count() == 0 {
				g.SetAll(rows)
			}
		}
		painted = 0
		tt.Frame()
		first, last := s.ls.Visible()
		t.Logf("帧=%d 模型行=%d 可见行=%d..%d 本帧格子=%d", i+1, nRows, first, last, painted)
		if i == 5 {
			_, last = s.ls.Visible()
			for _, tx := range tt.Texts() {
				if strings.Contains(tx, "60") && len(tx) >= 6 {
					firstText = tx
					break
				}
			}
			t.Logf("Texts 采样=%q 采到的代码=%q", strings.Join(sample(tt.Texts(), 25), " | "), firstText)
			t.Logf("可见行末=%d 建过的行=%d", last, painted/len(g.Cols))
			saveImage(t, tt)
		}
	}
}

func sample(xs []string, n int) []string {
	if len(xs) <= n {
		return xs
	}
	return xs[:n]
}

func saveImage(t *testing.T, tt *ui.Tester) {
	img := tt.Image()
	if img == nil {
		t.Log("Image() 为 nil")
		return
	}
	f, err := os.Create(`..\mygo_probe_shot.png`)
	if err != nil {
		t.Logf("写图失败：%v", err)
		return
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Logf("编码失败：%v", err)
		return
	}
	t.Log("已写 debug\\mygo_probe_shot.png")
	// 顺带统计「表格 body 区域」里有多少非背景像素
	x0, y0, x1, y1 := 20, 140, 900, 800
	var nonbg int
	bg := img.RGBAAt(20, 400)
	for y := y0; y < y1; y += 2 {
		for x := x0; x < x1; x += 2 {
			p := img.RGBAAt(x, y)
			if p != bg {
				nonbg++
			}
		}
	}
	t.Logf("body 区域非背景采样像素=%d（背景=%v）", nonbg, bg)
}
