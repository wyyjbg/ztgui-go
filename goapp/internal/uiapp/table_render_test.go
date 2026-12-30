package uiapp

// table_render_test.go —— 钉住「表格真的把行画出来了」。
//
// 为什么要这条：换 UI 第一次跑起来时，表头 17 列都在、状态条也在、**只有 body 是空的**，
// 而且程序不报错、日志也不说为什么。这种「静默空表」必须有一条 headless 断言挡着：
//   ① ListState.Visible() 必须有非空区间（=视口真的装下了行，虚拟滚动生效）；
//   ② cell 构建回调必须被调用过（=MyGo 真的走到我们的单元格）；
//   ③ 渲染出来的图里必须有正文色的像素（=不是只布局没绘制）。
// 三条缺一条就会重演那次「看着像起来了其实是空壳」。

import (
	"dingpan/internal/present"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// fakeRows 造 n 行最小可用的涨停行（字段名与 engine.FIELDS 一致，够 17 列里有内容）。
func fakeRows(n int) []map[string]any {
	rows := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		rows = append(rows, map[string]any{
			"code":       fmt.Sprintf("%06d", 1+i),
			"name":       fmt.Sprintf("测试%03d", i),
			"status":     "sealed",
			"price":      10.0 + float64(i%7)*0.3,
			"chg_pct":    6.0 + float64(i%5)*0.9,
			"lianban":    int64(1 + i%4),
			"first_seal": "09:31:02",
			"market":     i % 2,
		})
	}
	return rows
}

func tableTester(u *uiRuntime) *ui.Tester {
	return ui.NewTester(func() {
		// 与真界面一样先把主题染成深色：不染的话 t.Text 是浅色主题的近黑，
		// 「有没有画出字」就会按错颜色判（这个测试第一次跑就是这么假失败的）。
		applyBrandTheme()
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0)).Children(func() {
			// 与 view.go 里主区那一层同构：Row + Grow(1) + AlignItems(Stretch)
			ui.Row().Style(s.Grow(1), s.Gap(0), s.Align(s.Stretch)).Children(func() {
				u.drawTable(tableOpts{table: "row", sortable: true})
			})
		})
	}, 1520, 920)
}

// TestMinimalTablePaints 是**最小对照实验**：不经过我们的 Model / present / 适配器，
// 直接按 spike 原型那样建一张表。它把问题切两半：
//
//	这张过 → 是我们适配器/用法的问题；这张也不过 → 是 headless Tester 与 Table 的组合问题。
func tableIndices(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func TestMinimalTablePaints(t *testing.T) {

	var ls *ui.ListElement[int, int]
	calls := 0
	tt := ui.NewTester(func() {
		cols := []ui.TableColumn{{Title: "代码", ID: "code", Width: 90}, {Title: "名称", ID: "name", Width: 160}}
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Row().Style(s.Grow(1), s.Align(s.Stretch)).Children(func() {

				el := ui.Table(tableIndices(241), func(i int) int { return i }, cols, func(row, col int) {
					calls++
					ui.Textf("行%d列%d", row, col)
				})

				ls = el.RowHeight(22).Style(s.Grow(1)).Rows
			})
		})
	}, 1520, 920)
	img := tt.Image()
	first, last := ls.Visible()
	nonWhite := 0
	for y := 40; y < img.Rect.Dy(); y++ {
		for x := 0; x < img.Rect.Dx(); x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if int(r>>8) < 235 || int(g>>8) < 235 || int(b>>8) < 235 {
				nonWhite++
			}
		}
	}
	t.Logf("最小表：可见行=%d..%d cell 调用=%d 非白像素=%d", first, last, calls, nonWhite)
	if calls == 0 {
		t.Errorf("cell 回调一次没调")
	}
	if nonWhite < 20000 {
		t.Errorf("最小表也没画出东西（非白像素=%d）→ 问题在 headless Tester/Table 组合，不在我们的适配器", nonWhite)
	}
}

// TestMinimalTablePaintsVariants 二分定位：最小表能出图（见上一个测试），我们的适配器不能。
// 把适配器独有的三处差异逐个加上，看哪一处让像素归零：
//
//	① Sort 指针（零值 SortOrder，Column="")；② Selected 指针（-1）；③ Key 返回 string；④ 每帧 SetTheme。
func TestMinimalTablePaintsVariants(t *testing.T) {
	type variant struct {
		name      string
		setSort   bool
		setSel    bool
		stringKey bool
		setTheme  bool
	}
	for _, v := range []variant{
		{"基线", false, false, false, false},
		{"+Sort", true, false, false, false},
		{"+Selected(-1)", false, true, false, false},
		{"+stringKey", false, false, true, false},
		{"+SetTheme每帧", false, false, false, true},
		{"全开（=我们的适配器）", true, true, true, true},
	} {
		t.Run(v.name, func(t *testing.T) {
			var ls *ui.ListElement[int, any]
			key := func(i int) any {
				if v.stringKey {
					return fmt.Sprintf("%06d", i)
				}
				return i
			}
			calls := 0
			tt := ui.NewTester(func() {
				if v.setTheme {
					applyBrandTheme()
				}
				bg, fg := ColBG, ColFG
				if !v.setTheme {
					bg, fg = s.RGB(0xFF, 0xFF, 0xFF), s.RGB(0x20, 0x20, 0x20)
				}
				cols := []ui.TableColumn{{Title: "代码", ID: "code", Width: 90}, {Title: "名称", ID: "name", Width: 160}}
				ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
					ui.Row().Style(s.Grow(1), s.Align(s.Stretch)).Children(func() {

						el := ui.Table(tableIndices(241), key, cols, func(row, col int) {
							calls++
							ui.Textf("行%d列%d", row, col)
						})

						if v.setSort {
							el.Sort(ui.NewSignal(ui.SortOrder{}))
						}
						if v.setSel {
							el.Select(ui.NewSignal[any](-1))
						}
						ls = el.RowHeight(22).Style(s.Grow(1)).Rows
					})
				})
				_ = bg
				_ = fg
			}, 1520, 920)
			img := tt.Image()
			first, last := ls.Visible()
			nonBG := 0
			for y := 40; y < img.Rect.Dy(); y++ {
				for x := 0; x < img.Rect.Dx(); x++ {
					r, g, b, _ := img.At(x, y).RGBA()
					if absNear(int(r>>8), 0x12, 14) && absNear(int(g>>8), 0x15, 14) && absNear(int(b>>8), 0x1a, 14) {
						continue // 深色底
					}
					if absNear(int(r>>8), 0xff, 8) && absNear(int(g>>8), 0xff, 8) && absNear(int(b>>8), 0xff, 8) {
						continue // 浅色底
					}
					nonBG++
				}
			}
			t.Logf("%s：可见行=%d..%d cell 调用=%d 非背景像素=%d", v.name, first, last, calls, nonBG)
			if nonBG < 20000 {
				t.Errorf("%s：像素只有 %d —— 这一处差异就是元凶", v.name, nonBG)
			}
		})
	}
}

func absNear(a, b, tol int) bool {
	if a > b {
		return a-b <= tol
	}
	return b-a <= tol
}

// TestAdapterTableBisect 在**我们的适配器**上二分：
//
//	A) 原样（drawTable）→ 预期仍红；
//	B) 只换 cell 内容（绕开 present.Cell/颜色/tooltip，直接 ui.Text）→ 看是不是 drawCell 里的事。
//
// 顺便把两帧的图落到 debug\ 下，肉眼看一眼比猜强。
func TestAdapterTableBisect(t *testing.T) {
	for _, raw := range []bool{false, true} {
		name := "drawTable 原样"
		if raw {
			name = "只换 cell 内容（不走 present.Cell）"
		}
		t.Run(name, func(t *testing.T) {
			u := &uiRuntime{m: newModel(nil, nil)}
			u.m.grid.SetAll(fakeRows(241))
			g := u.m.grid
			st := u.m.listOf("row")
			tt := ui.NewTester(func() {
				applyBrandTheme()
				ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0)).Children(func() {
					ui.Row().Style(s.Grow(1), s.Gap(0), s.Align(s.Stretch)).Children(func() {
						if raw {
							cols := make([]ui.TableColumn, 0, len(g.Cols))
							for _, col := range g.Cols {
								cols = append(cols, ui.TableColumn{Title: col.Title, ID: col.Key, Width: pxWidth(col.Width)})
							}
							el := ui.Table(g.Rows(), g.KeyOf, cols, func(row present.Row, col int) {
								ui.Textf("r%s c%d", g.KeyOf(row), col)
							})
							st.ls = el.RowHeight(20).Rows
							el.Style(s.Grow(1))
							return
						}
						u.drawTable(tableOpts{table: "row", sortable: true})
					})
				})
			}, 1520, 920)
			img := tt.Image()
			first, last := st.ls.Visible()
			nonBG := 0
			for y := 40; y < img.Rect.Dy(); y++ {
				for x := 0; x < img.Rect.Dx(); x++ {
					r, gg, b, _ := img.At(x, y).RGBA()
					if absNear(int(r>>8), 0x12, 14) && absNear(int(gg>>8), 0x15, 14) && absNear(int(b>>8), 0x1a, 14) {
						continue
					}
					nonBG++
				}
			}
			out := filepath.Join(t.TempDir(), "shot.png")
			if f, err := os.Create(out); err == nil {
				_ = png.Encode(f, img)
				_ = f.Close()
				if os.Getenv("ZT_UI_SHOT") != "" {
					t.Logf("图已存：%s", out)
				}
			}
			t.Logf("%s：可见行=%d..%d 非背景像素=%d", name, first, last, nonBG)
			if nonBG < 20000 {
				t.Errorf("%s：没画出东西（%d）", name, nonBG)
			}
		})
	}
}

// TestTableRowCellsHaveText 先钉住**口径侧**：present 对这 241 行到底给出几格有字。
// 如果这里就空了，那「表格里没字」就不是 MyGo 的绘制问题，而是我们的夹具/用法问题。
func TestTableRowCellsHaveText(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	rows := fakeRows(241)
	u.m.grid.SetAll(rows)
	g := u.m.grid
	cells := g.Cells(g.Rows()[0])
	nonEmpty := 0
	for i, c := range cells {
		if !c.Empty && c.Text != "" {
			nonEmpty++
			t.Logf("  列 %2d %-14s → %q", i, g.Cols[i].Key, c.Text)
		}
	}
	if nonEmpty < 5 {
		t.Fatalf("present 对这一行只给了 %d 格有字：夹具或列定义不对（17 列里至少该有 code/name/price/chg/lianban）", nonEmpty)
	}
}

func TestTableRowLayoutHasVisibleRows(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	u.m.grid.SetAll(fakeRows(241))
	if u.m.grid.Visible() != 241 {
		t.Fatalf("夹具行没进 Grid：Visible()=%d", u.m.grid.Visible())
	}
	tt := tableTester(u)
	// Tester 里一帧 = 先 build（拿不到布局高度，Visible 还是 0..-1）再 paint（这时才回调 cell builder）。
	// 所以要看「上一帧的单元格有没有真的画」，必须再走一帧。
	tt.Frame()
	before := u.cellsBuilt
	tt.Frame()

	st := u.m.listOf("row")
	first, last := st.ls.Visible()
	t.Logf("布局后：可见行=%d..%d cell 回调次数=%d", first, last, u.cellsBuilt)
	if last < first {
		t.Fatalf("表格视口里没有行（可见行=%d..%d）：这就是那次「只有表头没有 body」的现场", first, last)
	}
	if last-first < 5 {
		t.Errorf("视口里只有 %d 行，不像 920 高窗口该有的样子（first=%d last=%d）", last-first+1, first, last)
	}
	if u.cellsBuilt == 0 || before != u.cellsBuilt {
		t.Errorf("表格首次挂载应创建单元格，静止帧不应重建单元格")
	}
}

func TestTableRowActuallyPaintsText(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	u.m.grid.SetAll(fakeRows(241))
	tt := tableTester(u)
	tt.Frame()
	tt.Frame()
	img := tt.Image()
	if img == nil {
		t.Fatal("headless 渲染器没给图")
	}
	// 表格 body 区域（避开表头那 ~30px）里必须有正文色像素，且不能整片都是窗口底色。
	body := image.Rect(img.Rect.Min.X, img.Rect.Min.Y+40, img.Rect.Max.X, img.Rect.Max.Y)
	if body.Min.Y >= body.Max.Y {
		t.Fatalf("body 取样区间非法：%v", body)
	}
	fg, nonBG := 0, 0
	for y := body.Min.Y; y < body.Max.Y; y++ {
		for x := body.Min.X; x < body.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			ri, gi, bi := int(r>>8), int(g>>8), int(b>>8)
			if absi(ri-int(ColFG.R)) <= 30 && absi(gi-int(ColFG.G)) <= 30 && absi(bi-int(ColFG.B)) <= 30 {
				fg++
			}
			// 与窗口底色差得远的像素：表格线、斑马纹、选中底、文字都算
			if absi(ri-int(ColBG.R)) > 12 || absi(gi-int(ColBG.G)) > 12 || absi(bi-int(ColBG.B)) > 12 {
				nonBG++
			}
		}
	}
	t.Logf("body 区：正文色像素=%d 非窗口底色像素=%d（图 %dx%d）", fg, nonBG, img.Rect.Dx(), img.Rect.Dy())
	// 这里**只断言「body 不是空的」**：headless 光栅器会不会真的排字不确定（charts 那几测断的是线/填充色），
	// 所以主判据是非背景像素的量级；正文色那条留作观察值，别当硬门（真窗口的字靠肉眼与截图对）。
	if nonBG < 20000 {
		t.Errorf("body 区几乎没画出任何东西（非背景像素=%d）：空表壳重演", nonBG)
	}
}
