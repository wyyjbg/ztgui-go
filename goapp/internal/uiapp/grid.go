package uiapp

// grid.go —— present.Grid → MyGo ui.Table 的**唯一**适配器。五张表（涨停/相位/热度/走势/事件）
// 共用它：列定义、排序口径、单元格文本与配色全在 present 里，这里只做映射。
//
// 三个必须记住的坑（都在 spike 里实测过，别再踩）：
//  1. 外层 Row 必须 AlignItems(ui.Stretch)，否则 Table 会按「全部行的自然高度」把自己撑开，
//     视口=自己 → 虚拟滚动失效（实测 layout 18~27ms、Visible=[0..240]）。
//  2. MyGo 第一次点列头是**升序**，而我们的口径是「换列默认降序」→ 在 setSort 里翻回来。
//  3. 逐格取单元格（g.Cell）而不是每格重算整行（g.Cells）：241×17 时后者是 17 倍的白工。

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dingpan/internal/present"
)

type tableOpts struct {
	table    string // 用哪张 Grid
	sortable bool   // 热度/走势表列头本来就不绑排序（与 Python/Wails 口一致）
	// 整行按状态着色这条**已经从界面上撤掉**（2026-12-01 顶栏精简，勾选框与代码一起删）：
	// MyGo 的 Table 没有行级样式钩子，整行底色只能每格套盒子，spike 实测 view +34%、堆 +50%；
	// 状态照样看得见——「状态」列的徽章 + 表上方那行三色图例（tabs.go）。
	rowHeight int              // 行高（0=默认 20）
	empty     string           // 没数据时显示的句子
	onDouble  func(key string) // 双击一行（旧口 app.js 里热度表双击 → 跳到概念100日走势）
}

// drawTable 画一张表。只读 Grid；用户的点击通过 setSort/selectRow 回到 Model。
func (u *uiRuntime) drawTable(o tableOpts) {
	g := u.m.gridOf(o.table)
	if g == nil {
		u.note("没有这张表的列定义：" + o.table)
		return
	}
	st := u.m.listOf(o.table)

	cols := make([]ui.TableColumn, 0, len(g.Cols))
	for _, col := range g.Cols {
		cols = append(cols, ui.TableColumn{
			Title:    col.Title,
			ID:       col.Key,
			Width:    mygoWidth(pxWidth(col.Width), col),
			Align:    alignOf(col),
			Sortable: o.sortable,
		})
	}

	rowHeight := float32(o.rowHeight)
	if rowHeight <= 0 {
		rowHeight = 20
	}
	items := func() []present.Row {
		st.rows.Get()
		return g.Rows()
	}
	ui.Show(func() bool { st.rows.Get(); return g.Visible() > 0 }, func() {
		tb := ui.Table(items, g.KeyOf, cols, func(row present.Row, col int) {
			u.cellsBuilt++
			u.drawCell(g, row, g.Cols[col], col)
		}).RowHeight(rowHeight).KeepOffset(true).Select(st.selected).Style(style.Grow(1), style.MinWidth(0))
		tb.Rows.TrackScroll(st.scroll)
		st.ls = tb.Rows
		ui.OnCleanup(func() {
			if st.ls == tb.Rows {
				st.ls = nil
			}
		})
		ui.Watch(st.selected.Get, func(key, _ string) {
			if u.m.currentTable() != o.table || key == "" || key == g.SelKey() {
				return
			}
			u.m.selectRow(key)
			if u.m.needCharts {
				u.requestRefresh()
			}
		})
		if o.sortable {
			tb.Sort(st.order)
			ui.Watch(st.order.Get, func(order, _ ui.SortOrder) {
				if order.Column == "" || (order.Column == g.SortKey && order.Descending != g.SortAsc) {
					return
				}
				u.m.setSort(o.table, order.Column, order.Descending)
				st.order.Set(ui.SortOrder{Column: g.SortKey, Descending: !g.SortAsc})
			})
		}
		if o.onDouble != nil {
			tb.OnActivate(func(row present.Row) { o.onDouble(g.KeyOf(row)); u.requestRefresh() })
		}
	}, func() { u.note(orDash(o.empty)) })
}

func (u *uiRuntime) drawCell(g *present.Grid, row present.Row, col present.Col, colIdx int) ui.Element {
	cell := g.Cell(col, row)

	if cell.Empty {
		// 空格子也要有个可命中的元素，否则这一格问不到行的双击（MyGo 的行信号挂在被悬停的节点上）。
		return ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
	}
	color := colorOfClass(cell.Class)
	mono := isMono(cell.Class)

	if cell.Mark != "" {

		box := ui.Box().Style(style.Padding(1, 3), style.Radius(3), style.Background(badgeOf(cell.Mark)))
		box.Children(func() { u.cellText(cell, color, mono) })
		return box
	}
	if col.Sem == "heat" {
		// 动态色块（走势表「今日%」）：底色垫在数字**后面**，深浅随幅度连续变（heatOf）。
		// 只包数字、不铺整格 —— 这是右对齐的数字列，铺满会把相邻的「5日%/20日%」糊成一片。
		// 字色**故意不用** up/down：红字压红底（绿字压绿底）在深色背景上读不出来，
		// 方向由「色块颜色 + 值上的正负号」两件事一起说，二者互为核对。

		return u.cellText(cell, style.Palette.Text, mono).Style(style.Padding(0, 3), style.Radius(2), style.Background(heatOf(row[col.Key])))
	}
	return u.cellText(cell, color, mono)
}

func (u *uiRuntime) cellText(cell present.Cell, color style.Color, mono bool) ui.Element {
	txt := ui.Text(cell.Text).Style(style.SingleLine(true), style.TextColor(color))
	if mono {

		txt.Style(style.Font(monoFont))
	}
	if cell.Title != "" {
		// 长文本（概念/风格/理由）在表格里被省略，全文挂 tooltip —— 与 Wails 口的 title 同源。
		txt.Tooltip(cell.Title)
	}
	return txt
}

// pxWidth 列宽提示（present 里是 "78px"）→ MyGo 的 DIP 宽度；解析不出来给 0（让列自适应）。
func pxWidth(s string) float32 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	n := strings.TrimSuffix(s, "px")
	f, err := strconv.ParseFloat(strings.TrimSpace(n), 32)
	if err != nil || f <= 0 {
		return 0
	}
	return float32(f)
}

// mygoWidth 同一列在 MyGo 里要多宽。
//
// 为什么要加：present 的列宽是从旧界面 CSS 抄来的，那套字是**浏览器 12px 系统字体**；
// MyGo 默认 13px，数字列还换成 Consolas（等宽、更宽），同一串「+10.00%」就是要多十个来 DIP。
// 不加这一档，界面上会看到「+10…」这种被省略号吃掉的涨幅（截图里第一次就是这样）。
//
// **只在这里加宽，present 的列定义一个数字都不改** —— 那列宽还是旧口的真相，
// 换回 Wails 时不该被这边污染。宽度只在界面侧调，不改文本口径。
func mygoWidth(px float32, col present.Col) float32 {
	if px <= 0 {
		return px // 0 = 让 MyGo 自适应，不插手
	}
	if col.Num || isMono(col.Class) {
		return px + 10
	}
	return px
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

// note 页面上的「为什么是空的」提示行。界面上必须能看到原因，否则现场只能靠猜。
func (u *uiRuntime) note(text string) {
	ui.Text(text).Style(style.TextColor(style.Palette.TextMuted), style.Padding(10, 8))
}
