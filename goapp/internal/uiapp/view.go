package uiapp

// view.go 构建保留式视图。窗口结构只挂载一次，数据由局部信号更新。
//
// 骨架**照旧界面逐段对齐**（前端功能清单 §2）：
//   品牌栏 + 顶栏控件（§2.1）→ 页签条 → 常驻晋级率条（§2.3）→ 主区（左页签内容 + 右详情/图表）→ 页脚（§2.4）
// 状态条十段的文案口径在 present.StatusBits，界面这里只排版（§2.2）。
// 色值全部来自 style.css:2-8（见 theme.go），别在界面代码里现调颜色。

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// view 在窗口挂载时执行，业务取数由后台完成。
func (u *uiRuntime) view() {
	u.viewContext.Store(ui.Current())
	if u.mounts == 0 {
		u.m.firstPaint = time.Since(u.m.bootAt)
		logFirstPaint(u.m.firstPaint)
		u.footLeft = "窗口就绪"
	}
	u.mounts++
	applyBrandTheme()
	ui.Shortcut(0, ui.KeyF5, func() {
		u.m.needCharts = true
		u.requestRefresh()
		if u.shell != nil && u.shell.App != nil {
			u.shell.App.Log("info", "[界面] F5 刷新行情")
		}
	})
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Gap(0), style.Background(style.Palette.Background)).Children(func() {
		u.brandBar()
		u.tabBar()
		// 切页只替换内容区。顶栏、搜索焦点和页脚保留在窗口中。
		ui.DynamicOn(u.m.active.Get, func(_ int) { u.headerLines(); u.mainPanes() })
		u.footBar()
	})
}

// 数据本身由业务模型持有。按区域订阅，只有结构变化的子树需要重新挂载。
func section(change *ui.Signal[struct{}], build func()) {
	ui.Dynamic(func() { change.Get(); build() })
}

func splitSignal(p *float32, lo, hi float32) *ui.Signal[float32] {
	clampSplit(p, lo, hi)
	size := ui.NewSignal(*p)
	ui.Watch(size.Get, func(v, _ float32) {
		*p = v
		clampSplit(p, lo, hi)
		if *p != v {
			size.Set(*p)
		}
	})
	return size
}

// headerLines 顶部那两行：常驻晋级率条（§2.3）+ 状态条十段（§2.2，旧口 index.html:34）。
//
// **2026-12-01 按你的要求改了布局：除了「涨停列表」页，其它功能页这两行都不显示。**
// 这是与旧口有意的一处分歧 —— 旧口这两行常驻（`#promo`/`#status` 在所有页都在），
// 这边只改**画不画**，不改任何口径：`present.PromoText`/`present.StatusBits` 照旧每轮算，
// 数据也照旧进 `Model`（页脚诊断行、`--dump-view`、导出 CSV 都不受影响），
// 别的页省下来的那一截高度归正文（`mainPanes` 是 `Grow(1)`，曲线页的图直接变高）。
//
// 为什么敢在曲线页去掉：那页自己要什么有什么 —— 图例里就写着「连板总晋级 21/226」
// （promo_paint.go:375），分母来源那句在 `curve_note` 里，摘要行只是重复一遍。
// 反过来，涨停列表页留着：那一页的行是主角，抬头一眼要能看到「今天几张板、分母谁给的、
// 站点通不通、这轮扫了几毫秒」。
func (u *uiRuntime) headerLines() {
	if !u.headerLinesVisible() {
		return
	}
	section(&u.m.changed.promo, u.promoBar)
	section(&u.m.changed.header, u.statusBarInto)
}

// headerLinesVisible 这两行只在「涨停列表」页挂（下标越界一律当作不挂）。
func (u *uiRuntime) headerLinesVisible() bool {
	return u.m.tab >= 0 && u.m.tab < len(u.m.tabsOn) && u.m.tabsOn[u.m.tab] == tabRow
}

// 占比的软上下限（百分比）。MyGo 自己只保证两边各留 40 DIP（split.go:78 `minPane = t.Space(10)`），
// 对盯盘屏不够：表被挤到 40 DIP 等于没了，分时被挤到 40 DIP 也没法看。旧口那侧靠 CSS 兜着
// （`#side{min-width:330px}`，style.css:117），这边没有 CSS，只能在建树前夹一道。
// 为什么夹在 view 里：MyGo 的顺序是「输入 → 分隔条写 `*size` → 建树」，建树前夹的就是**本帧**要用的值，
// 不会出现「拖过去、下一帧弹回来」的错帧（拖到限位时是软停，不是抖动）。
// 数字按 1520 宽算：侧栏 380..1140 DIP（25%..75%），表反之；两张图各留 20%..80%。
const (
	sidePctMin, sidePctMax   = float32(25), float32(75)
	chartPctMin, chartPctMax = float32(20), float32(80)
)

// clampSplit 把一个占比就地夹进 [lo,hi]。
func clampSplit(p *float32, lo, hi float32) {
	if *p < lo {
		*p = lo
	} else if *p > hi {
		*p = hi
	}
}

// mainPanes 在涨停列表和板块走势两页挂载右侧详情和图表。
func (u *uiRuntime) mainPanes() {

	if !u.sideVisible() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Stretch)).Children(func() {
			u.tabBody()
		})
		return
	}

	ui.SplitPercent(splitSignal(&u.m.sidePct, sidePctMin, sidePctMax),
		func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch)).Children(func() { u.tabBody() })
		},
		func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch)).Children(func() { u.sidePanel() })
		},
	).Reset(sideSplitDefault).Style(style.Grow(1), style.MinWidth(0))
}

// brandBar 顶栏（首行）。**2026-12-01 按用户要求精简：只剩「过滤」和「导出 CSV」两个功能框**
// （标题留着认门）。原来这一行的 启动 / 停止 / 取数模式 / 刷新周期 / 重算 / 重取图表 / 整行着色
// 连同它们在这边的代码一起删了，行为按默认走：
//
//	取数   = 开机自动起（shell.go 吃 --start），要停就关窗口或走 CLI；
//	模式   = --mode（默认 full），界面上不再给入口；
//	周期   = cycleDaysDefault（20 日），到闸门自己取（state.go::roundPlan 那三页）；
//	图表   = 选中一行就 force 重取（state.go::selectRow），F5 也照旧踢一拍；
//	着色   = 整行不着色（代价见 theme.go 原注释），状态靠「状态」列的徽章 + 表上方那行三色图例。
//
// 只删界面这一侧：api 的 StartScan/StopScan/SetMode/CycleSnapshot 与 CLI 的 --mode/--start/
// --interval 都还在 —— Wails 回滚口和命令行在用（用户 2026-12-01 确认的删除范围）。
func (u *uiRuntime) brandBar() {
	ui.Row().Style(style.Gap(8), style.Padding(8, 6)).Children(func() {
		ui.Text("涨停盯盘").Style(style.FontSize(15))
		ui.Text("Go").Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))

		ui.Text("过滤").Style(style.TextColor(style.Palette.TextMuted), style.FontSize(12))

		query := ui.NewSignal(u.m.filterText)
		ui.SearchField(query).Placeholder("代码、名称或板块").Label("过滤股票").Style(style.Width(228)).OnChange(func() {
			u.m.setFilter(query.Peek())
			u.m.bits = u.presentBits(u.m.status, u.m.grid.Visible())
			u.m.changed.header.Notify()
			u.m.changed.footer.Notify()
			if u.m.needCharts {
				u.requestRefresh()
			}
		})
		ui.Button("导出 CSV").OnClick(func() {
			u.exportCSVToFile()
		})
	})
}

// tabBar 页签条。用 ui.Tabs（绑定到 Model.tab 的下标）。
func (u *uiRuntime) tabBar() {
	ui.Tabs(u.m.active, u.m.tabsOn...)
	ui.Watch(u.m.active.Get, func(i, _ int) {
		if u.m.setTab(i) {
			u.requestRefresh()
		}
	})
}

func (u *uiRuntime) promoBar() {
	summary, note := "晋级率：计算中…", ""
	if u.m.promoTx != nil {
		summary = fmtSprint(u.m.promoTx["summary"])
		note = fmtSprint(u.m.promoTx["note"])
	}
	ui.Row().Style(style.Gap(10), style.Padding(4, 6)).Children(func() {
		ui.Text(summary).Style(style.TextColor(ColPromo), style.FontSize(13))
		if note != "" {
			ui.Text(note).Style(style.TextColor(ColNote), style.FontSize(12))
		}
	})
}

// footBar 页脚两段（§2.4）+ 一行诊断（换 UI 期间必须能看到「现在取到没有、几行、渲染了多少」）。
func (u *uiRuntime) footBar() {
	ui.Row().Style(style.Gap(14), style.Padding(5, 8), style.Background(style.Palette.Surface)).Children(func() {
		ui.Text(u.footLeft).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(12))
		ui.Text(func() string { u.m.changed.footer.Get(); return presentFootRight(u.m) }).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(12))
		ui.Text(func() string { u.m.changed.footer.Get(); return u.diagLine() }).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))
	})
}

func (u *uiRuntime) statusBarInto() {
	ui.Row().Style(style.Gap(14), style.Padding(6, 8), style.Background(style.Palette.Surface)).Children(func() {

		for _, b := range u.m.bits {
			if b.Class == "err" {
				ui.Text(b.Text).Style(style.TextColor(ColWarn), style.FontSize(12))
				continue
			}
			i := indexSpace(b.Text)
			if i < 0 {
				ui.Text(b.Text).Style(style.TextColor(style.Palette.Text), style.FontSize(12))
				continue
			}
			ui.Text(b.Text[:i]).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(12))
			ui.Text(b.Text[i+1:]).Style(style.TextColor(style.Palette.Text), style.FontSize(12))
		}
	})
}

// onTrendTab 当前是不是「板块走势」页（原「概念100日走势」）。
// 2026-12-01 按用户要求：这一页右侧分时图上的说明文字（顶部「当日分时 · 日期 … 源 …」标题行、
// 底部「纵轴以昨收为零轴 …」那条）都不画，让图本身占满注意力（见 charts.go::paintMinute）。
// 涨停列表那页**照旧**画——那一页上方只剩详情句，日期/来源还得靠这行说清楚。
func (u *uiRuntime) onTrendTab() bool {
	return u.m.tab >= 0 && u.m.tab < len(u.m.tabsOn) && u.m.tabsOn[u.m.tab] == tabTrend
}

// sideVisible 右侧详情/图表只在「涨停列表」和「板块走势」两页显示
// （与旧口完全一致：app.js:1426 SIDE_TABS + style.css:75 #side.hide，
// frontend_check.mjs:1013-1021 就是钉这条的）。
func (u *uiRuntime) sideVisible() bool {
	switch u.m.tabsOn[u.m.tab] {
	case tabRow, tabTrend:
		return true
	}
	return false
}

// sidePanel 右侧：选中行的详情句 + 分时 + 日K。
//
// 宽度不再写死：整块由 `mainPanes` 的 SplitPercent 决定（旧口 `#side{flex:0 0 34%;min-width:330px}`，
// style.css:117；现在那条竖线能拖，默认仍按旧口的 66/34）。
//
// 两张图的**纵向占比也能拖**：`SplitVerticalPercent` 绑 `Model.chartPct`，默认 50 = 1:1。
// 旧口 `.chartbox{flex:1 1 50%}`（style.css:121）**本来就各占一半**，只是拖不动；
// MyGo 先前写死 `Height(230)` + 剩余，其实偏离了旧口——这次一并改回 1:1，并且加上可拖。
// 双击两图之间那条横线回到 1:1。上下软限位是 20%..80%（见上面 clampSplit 那段）：
// MyGo 自己的硬下限只有「各留 40 DIP」（split.go:78），对两张图来说太宽了——挤到 40 DIP 那张图就等于没有。
func (u *uiRuntime) sidePanel() {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Gap(8), style.Padding(6)).Children(func() {

		ui.Text(func() string {
			u.m.changed.detail.Get()
			if info := u.m.sideInfoNow(); info != "" {
				return info
			}
			return "点一行看详情（选中后右侧图表跟着走）"
		}).Style(style.TextColor(style.Palette.Text), style.FontSize(12))
		ui.Text("拖左右之间那条竖线=改「表 / 图表」占比；拖两图之间那条横线=改「分时 / 日K」占比；双击=回默认（66/34、1:1）").
			Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))

		ui.SplitVerticalPercent(splitSignal(&u.m.chartPct, chartPctMin, chartPctMax),
			func() { u.drawMinute() },
			func() { u.drawKline() },
		).Reset(chartSplitDefault).Style(style.Grow(1), style.MinHeight(0))
	})
}

// indexSpace 第一个空格的位置（状态条「标签 值」的切分点；present 的 Bit.Text 就是这个形态）。
func indexSpace(s string) int {
	for i, r := range s {
		if r == ' ' {
			return i
		}
	}
	return -1
}
