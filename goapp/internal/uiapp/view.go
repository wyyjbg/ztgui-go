package uiapp

// view.go —— 每帧重跑的界面树（MyGo 是 immediate-mode-ish：状态在 Model 里，view 只画）。
//
// 骨架**照旧界面逐段对齐**（前端功能清单 §2）：
//   品牌栏 + 顶栏控件（§2.1）→ 页签条 → 常驻晋级率条（§2.3）→ 主区（左页签内容 + 右详情/图表）→ 页脚（§2.4）
// 状态条十段的文案口径在 present.StatusBits，界面这里只排版（§2.2）。
// 色值全部来自 style.css:2-8（见 theme.go），别在界面代码里现调颜色。

import (
	"log"
	"time"

	"github.com/egoist/mygo/ui"
)

// view 一帧。绝不取数（见包注释规矩 1）。
func (u *uiRuntime) view(c *ui.Context) {
	if u.frames == 0 {
		u.m.firstPaint = time.Since(u.m.bootAt)
		logFirstPaint(u.m.firstPaint)
		u.footLeft = "窗口就绪" // 旧口首帧后固定这四个字（前端功能清单 §2.4）
	}
	u.frames++
	if u.frames <= 3 || u.frames%120 == 0 {
		// 帧数是最基础的自证：MyGo 在窗口不可见时**一帧都不画**（spike 实测），
		// 「界面空白」要先分清是没帧、还是有一帧但里面没数据。
		log.Printf("帧=%d（view 被调过）", u.frames)
	}
	// **每帧**都要染主题：MyGo 的 Theme() 是「本帧的主题」，每帧开头重置回系统外观
	// （vendor ui/context.go:132 与 :344 的注释）。只在第一帧染一次的话，从第二帧起
	// 窗口就变回白底 —— 截图上看着「主题没生效」正是这个（真窗口第一帧确实是深色）。
	applyBrandTheme(c)

	// F5：旧界面**唯一**的键盘绑定（app.js:1496-1498：F5 → location.reload()）。
	// 原生界面没有「刷新页面」这回事，等价动作 = 图表强制重取 + 踢取数泵立刻跑一拍。
	// MyGo 的 `c.KeyDown` 只说「按住没有」（input.go:2352），所以自己找上升沿；
	// 读了它之后按键状态变化会自己来一帧，不需要定时器。
	held := c.KeyDown(ui.KeyF5)
	if held && !u.f5Held {
		u.m.needCharts = true
		u.requestRefresh()
		if u.shell.App != nil {
			u.shell.App.Log("info", "[界面] F5：立刻取一轮（旧口这里是 location.reload）")
		}
	}
	u.f5Held = held

	t := c.Theme()
	ui.Column(c).Fill().Gap(0).Background(t.Background).Children(func() {
		u.brandBar(c)
		u.tabBar(c)
		u.headerLines(c) // 晋级率行 + 站点行（状态条十段）：**只有涨停列表页挂**，见 headerLines 的注释
		u.mainPanes(c)
		u.footBar(c)
	})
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
func (u *uiRuntime) headerLines(c *ui.Context) {
	if !u.headerLinesVisible() {
		return
	}
	u.promoBar(c)
	u.statusBarInto(c)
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

// mainPanes 页签主体 +（只在涨停列表/走势两页才有的）右侧详情与图表。
//
// **左右占比可以用鼠标拖**：MyGo 自带 `SplitPercent`（vendor ui/split.go:26-33）——
// 一条 1 DIP 的分隔线 + 一个 1.5 DIP 的拖拽柄（柄上带 `CursorResizeEW`，指针靠近就变双向箭头），
// 拖动改的就是 `Model.sidePct`（0..100，左边那块占的百分比），每 2.5 DIP 一档还能用方向键微调
// （分隔线是 `RoleSplitter`、可聚焦：split.go:177-195），**双击分隔线回到 `SplitReset` 说的默认**（66/34）。
//
// 为什么选 Percent 版而不是定 DIP 版（`Split`）：定 DIP 版拖完是「左边固定多少像素」，
// 窗口一放大右边就自己变宽；Percent 版两边跟着窗口一起缩，而「占比」正是你要调的那个东西。
// 默认 66/34 不是拍的：旧口 `#side{flex:0 0 34%;min-width:330px}`（style.css:117）就是右侧 34%
// ——旧口只有这个比例写死在 CSS 里、拖不动，这边保留同一个默认、把「拖」补上。
//
// 两条必须留住的布局约束（都踩过，别改）：① 每一块的内容都要 `Fill()`——Split 的 pane 是 `ui.Box`
// （= 一列，api_gen.go:1009），不 Fill 就不铺满那一格；② 要 `AlignItems(Stretch)`——不写它 `Table`
// 会按「所有行的自然高度」把自己撑开、虚拟滚动失效（见 grid.go 坑①；Split 内部的 row 已经 Stretch，
// 但这层 Column 是自己加的，得自己写）。
func (u *uiRuntime) mainPanes(c *ui.Context) {
	if !u.sideVisible() {
		ui.Column(c).Grow(1).MinWidth(0).AlignItems(ui.Stretch).Children(func() {
			u.tabBody(c)
		})
		return
	}
	clampSplit(&u.m.sidePct, sidePctMin, sidePctMax)
	ui.SplitPercent(c, &u.m.sidePct,
		func() {
			ui.Column(c).Fill().AlignItems(ui.Stretch).Children(func() { u.tabBody(c) })
		},
		func() {
			ui.Column(c).Fill().AlignItems(ui.Stretch).Children(func() { u.sidePanel(c) })
		},
	).Grow(1).MinWidth(0).SplitReset(sideSplitDefault)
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
func (u *uiRuntime) brandBar(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Gap(8).Padding(8, 6).Children(func() {
		ui.Text(c, "涨停盯盘").FontSize(15)
		ui.Text(c, "Go").TextColor(t.TextMuted).FontSize(11)

		ui.Text(c, "过滤").TextColor(t.TextMuted).FontSize(12)
		ui.SearchField(c, &u.m.filterText)
		if u.m.filterApplied != u.m.filterText {
			u.m.filterApplied = u.m.filterText
			u.m.setFilter(u.m.filterText)
		}
		if ui.Button(c, "导出 CSV").Clicked() {
			u.exportCSVToFile()
		}
	})
}

// tabBar 页签条。用 ui.Tabs（绑定到 Model.tab 的下标）。
func (u *uiRuntime) tabBar(c *ui.Context) {
	labels := make([]string, len(u.m.tabsOn))
	copy(labels, u.m.tabsOn)
	before := u.m.tab
	ui.Tabs(c, &u.m.tab, labels...)
	// **ui.Tabs 直接写我们的字段**（点一下、按左右键、Home/End 都算，见 vendor ui/base.go:260
	// 那处钳位），所以它绕过了 Model.setTab —— 那条路上的日志与「踢闸门」都不会发生。
	// 这里补一条：页签变了就记账，换 UI 期间「页面空了」先分清是切了页还是没取到数。
	if u.m.tab != before && u.m.tab >= 0 && u.m.tab < len(u.m.tabsOn) {
		log.Printf("界面：页签 %s → %s（页签条改的下标）", u.m.tabsOn[before], u.m.tabsOn[u.m.tab])
	}
	// ui.Tabs 只改下标；页签专属数据的补取在 fetchRound 里按 tab 判断（切页最多等半拍）。
}

// promoBar 晋级率那行（§2.3：左边金色 summary，右边灰色 note）。
// 旧口挂在统计条第二行、所有页都在；这边**只在涨停列表页画**（见 headerLines）。
func (u *uiRuntime) promoBar(c *ui.Context) {
	summary, note := "晋级率：计算中…", ""
	if u.m.promoTx != nil {
		summary = fmtSprint(u.m.promoTx["summary"])
		note = fmtSprint(u.m.promoTx["note"])
	}
	ui.Row(c).Gap(10).Padding(4, 6).Children(func() {
		ui.Text(c, summary).TextColor(ColPromo).FontSize(13)
		if note != "" {
			ui.Text(c, note).TextColor(ColNote).FontSize(12)
		}
	})
}

// footBar 页脚两段（§2.4）+ 一行诊断（换 UI 期间必须能看到「现在取到没有、几行、渲染了多少」）。
func (u *uiRuntime) footBar(c *ui.Context) {
	t := c.Theme()
	foot := presentFootRight(u.m)
	ui.Row(c).Gap(14).Padding(5, 8).Background(t.Surface).Children(func() {
		ui.Text(c, u.footLeft).TextColor(t.TextMuted).FontSize(12)
		ui.Text(c, foot).TextColor(t.TextMuted).FontSize(12)
		ui.Text(c, u.diagLine()).TextColor(t.TextMuted).FontSize(11)
	})
}

// statusBar 状态条十段（present 出口，一段都不在界面里造句子）。
// 段间分隔与 <b> 的切分都在 present_wire/statusBitMap 那套口径里，这里只把「标签 弱色 + 值 正文色」画出来。
func (u *uiRuntime) statusBarInto(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Gap(14).Padding(6, 8).Background(t.Surface).Children(func() {
		for _, b := range u.m.bits {
			if b.Class == "err" {
				ui.Text(c, b.Text).TextColor(ColWarn).FontSize(12)
				continue
			}
			i := indexSpace(b.Text)
			if i < 0 {
				ui.Text(c, b.Text).TextColor(t.Text).FontSize(12)
				continue
			}
			ui.Text(c, b.Text[:i]).TextColor(t.TextMuted).FontSize(12)
			ui.Text(c, b.Text[i+1:]).TextColor(t.Text).FontSize(12)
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
func (u *uiRuntime) sidePanel(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Gap(8).Padding(6).Children(func() {
		if s := u.m.sideInfoNow(); s == "" {
			ui.Text(c, "点一行看详情（选中后右侧图表跟着走）").TextColor(t.TextMuted).FontSize(12)
		} else {
			ui.Text(c, s).TextColor(t.Text).FontSize(12)
		}
		// 能拖这件事得写在脸上：分隔线只有 1 DIP，不写现场根本不知道可以拖。
		ui.Text(c, "拖左右之间那条竖线=改「表 / 图表」占比；拖两图之间那条横线=改「分时 / 日K」占比；双击=回默认（66/34、1:1）").
			TextColor(t.TextMuted).FontSize(11)
		clampSplit(&u.m.chartPct, chartPctMin, chartPctMax)
		ui.SplitVerticalPercent(c, &u.m.chartPct,
			func() { u.drawMinute(c) },
			func() { u.drawKline(c) },
		).Grow(1).MinHeight(0).SplitReset(chartSplitDefault)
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
