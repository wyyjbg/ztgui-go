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
	"log"
	"strconv"
	"strings"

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
func (u *uiRuntime) drawTable(c *ui.Context, o tableOpts) {
	g := u.m.gridOf(o.table)
	if g == nil {
		u.note(c, "没有这张表的列定义："+o.table)
		return
	}
	rows := g.Rows()
	if len(rows) == 0 {
		u.note(c, orDash(o.empty))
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
	st.ls.Sort = &st.sortO
	st.ls.Selected = &st.lastSel
	st.ls.RowHeight = rowHeight
	st.ls.Key = func(row int) any {
		if row >= 0 && row < len(rows) {
			return g.KeyOf(rows[row])
		}
		return row
	}

	el := ui.Table(c, &st.ls, cols, len(rows), func(row, col int) {
		if !u.cellSeen {
			u.cellSeen = true
			log.Printf("渲染自证：cell 回调首次被调用 row=%d col=%d", row, col)
		}
		// 越界保护。注意是 `col >= len`：这里先前写成 `col < len(g.Cols)`，
		// 于是**每一格都直接 return**，表头在、body 空 —— 就是那次「只有表头没有行」的唯一原因。
		if row < 0 || row >= len(rows) || col < 0 || col >= len(g.Cols) {
			return
		}
		u.cellsPainted++
		cell := u.drawCell(c, g, rows[row], g.Cols[col], col)
		// 双击一行的信号只能从**格子**问（rowclick.go：`RowDoubleClicked` 在行构建期报告，
		// 且要 pointer 正.hovered 在这个格上）；故意不用 `Clicked()` —— 那会把「选中这一行」
		// 从 ListState 抢走，选择就不再走我们的 selectRow。17 个格子里只有被悬停的那个为真，
		// 所以每行恰好一次。
		if o.onDouble != nil && cell.RowDoubleClicked() {
			o.onDouble(g.KeyOf(rows[row]))
		}
	})
	el.Grow(1)
	// 渲染自证（前 3 帧 + 每 30 帧一次）：**旧口的 rowCount 用的是「渲染出来的行数」**，
	// 状态条与「模型有行但表格 0 行」那条哨兵依赖它（前端功能清单 §2.2）。
	// MyGo 里等价的信号就是 ListState.Visible()：它同时暴露虚拟滚动有没有生效
	// （不生效时 first..last 会等于整个 0..n-1）。
	if first, last := st.ls.Visible(); u.frames <= 3 || u.frames%60 == 0 || last < first {
		log.Printf("渲染自证：帧=%d 页=%s 表=%s 模型行=%d 可见行=%d..%d 本帧格子=%d 表头列=%d",
			u.frames, u.m.tabsOn[u.m.tab], o.table, len(rows), first, last, u.cellsPainted, len(cols))
	}
	// 哨兵：**有行却一格没画**是最难从界面上看出来的失败（表头照常画，body 是空的），
	// 上面那个越界写反就是这么躲过肉眼半天的。这条必须响。
	if u.cellsPainted == 0 {
		log.Printf("渲染自证：表=%s 模型有 %d 行，但本帧 cell 回调没产出任何格子 —— 适配器空转", o.table, len(rows))
	}
	u.cellsPainted = 0

	// 点列头：MyGo 写回 Sort，我们按自己的口径落到 Grid（含首次点击方向翻转）。
	if st.sortO.Column != "" &&
		(st.sortO.Column != g.SortKey || st.sortO.Descending == g.SortAsc) {
		u.m.setSort(o.table, st.sortO.Column, st.sortO.Descending)
	}
	// 点行：下标 → 主键 → selectRow（详情句与右侧图表都跟着它走）。
	if st.lastSel >= 0 && st.lastSel < len(rows) {
		if k := g.KeyOf(rows[st.lastSel]); k != g.SelKey() {
			u.m.selectRow(k)
		}
	}
}

// drawCell 一格。present 给的是「显示意图」（文本/class/title/mark/empty），这里只翻译成 widget。
// 返回值是这一格的**根元素**（可能是盒子也可能是文本），调用方要拿它问 RowDoubleClicked。
func (u *uiRuntime) drawCell(c *ui.Context, g *present.Grid, row present.Row, col present.Col, colIdx int) ui.Element {
	cell := g.Cell(col, row)
	if cell.Empty {
		// 空格子也要有个可命中的元素，否则这一格问不到行的双击（MyGo 的行信号挂在被悬停的节点上）。
		return ui.Box(c).Fill()
	}
	color := colorOfClass(cell.Class, c)
	mono := isMono(cell.Class)

	if cell.Mark != "" {
		box := ui.Box(c).Padding(1, 3).Radius(3).Background(badgeOf(cell.Mark, c))
		box.Children(func() { u.cellText(c, cell, color, mono) })
		return box
	}
	if col.Sem == "heat" {
		// 动态色块（走势表「今日%」）：底色垫在数字**后面**，深浅随幅度连续变（heatOf）。
		// 只包数字、不铺整格 —— 这是右对齐的数字列，铺满会把相邻的「5日%/20日%」糊成一片。
		// 字色**故意不用** up/down：红字压红底（绿字压绿底）在深色背景上读不出来，
		// 方向由「色块颜色 + 值上的正负号」两件事一起说，二者互为核对。
		return u.cellText(c, cell, c.Theme().Text, mono).Padding(0, 3).Radius(2).Background(heatOf(row[col.Key]))
	}
	return u.cellText(c, cell, color, mono)
}

func (u *uiRuntime) cellText(c *ui.Context, cell present.Cell, color ui.Color, mono bool) ui.Element {
	txt := ui.Text(c, cell.Text).SingleLine().TextColor(color)
	if mono {
		txt.Font(monoFont)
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

// note 页面上的「为什么是空的」提示行。界面上必须能看到原因，否则现场只能靠猜。
func (u *uiRuntime) note(c *ui.Context, text string) {
	ui.Text(c, text).TextColor(c.Theme().TextMuted).Padding(10, 8)
}
