package uiapp

// tabs.go —— 九个页签的主体。九页都已接线：涨停 / 晋级率曲线 / 板块热度 / 板块走势 /
// 周期相位 / 辨识度·信号 / 情绪温度 / 事件流 / 日志。
// 两张图的画法不在这里（曲线在 promo_paint.go、温度在 temp_paint.go、分时日K 在 charts.go），
// 这里只排版 + 空态句子；热度行**双击跳走势页**通过 tableOpts.onDouble 接（grid.go）。

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dingpan/internal/api"
	"dingpan/internal/present"
)

func (u *uiRuntime) tabBody() {

	switch u.m.tabsOn[u.m.tab] {
	case tabRow:
		// 表上方那行「N 只 + 三色图例」不是装饰：整行**不着色**（2026-12-01 连勾选框与代码一起删了，
		// 代价见 grid.go::tableOpts 那段注释），没有图例就看不出行的状态分类从哪来。
		// 外面这层 Column 必须 AlignItems(Stretch)：否则 Table 会按全部行的自然高度把自己撑开（见 grid.go 坑①）。
		// 还必须 **MinWidth(0)**：Table 的 min-content 宽度是「17 列加起来的 1758 DIP」（第一帧还没标记横向滚动），
		// 这层 Column 夹在中间就会把这个最小宽度往上汇报，右侧 520 DIP 的侧栏直接被推出屏幕
		// （实测截图里表格顶到窗口右边、两张图消失；layout.go:471 autoMinWidth 只有显式 minW 才会短路）。
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(0), style.Align(style.Stretch)).Children(func() {
			section(&u.m.listOf("row").rows, u.rowLegend)
			u.drawTable(tableOpts{
				table:    "row",
				sortable: true,
				empty:    "没有行：扫描没启动 / 今天没有涨停 / 搜索没命中（先看状态条那十段）",
			})
		})
	case tabPhase:
		empty := "周期快照还没取到（切到这里 60 秒内取一次；板块日K 与涨停池都落了盘，热缓存不到 1 秒）"
		if atomic.LoadInt32(&u.cycleBusy) != 0 {
			// 空态句子分两种：**没开始取** 与 **正在取**。后者不写清楚，现场就是「切了页半天没动静，
			// 是坏了还是在算？」——冷缓存（第一次启动、或换了站点）一次周期取数实测过 10 秒以上。
			empty = "正在加载板块日 K 和涨停池，首次全市场扫描可能需要几分钟，完成后自动显示"
		}
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(0), style.Align(style.Stretch)).Children(func() {
			section(&u.m.changed.cycle, u.phaseLegend)
			u.drawTable(tableOpts{table: "phase", sortable: true, empty: empty})
		})
	case tabHot:
		u.hotTab()
	case tabTrend:
		u.trendTab()
	case tabEvents:
		u.drawTable(tableOpts{table: "event", sortable: false, empty: "还没有事件（封板/开板告警会实时进这里）"})
	case tabLog:
		u.logView()
	case tabPromo:
		u.promoView()
	case tabIdent:
		section(&u.m.changed.cycle, u.identView)
	case tabTemp:
		section(&u.m.changed.cycle, u.tempView)
	}
}

// hotTab 板块热度：概念/风格/行业三个子页单选 + 三列表（列定义三档共用一份）。
// 旧口是「一次取两档、切档只重渲染」（app.js:1084-1091）；这里改成按需取单档（少一半请求），
// 代价是切档后最多等一拍（hotKind 变了会立刻重取，见 shell.go）。
// 列头**不可排序**（sortable:false，与 Python/旧口一致）。
func (u *uiRuntime) hotTab() {
	ui.Column().Style(style.Grow(1), style.Gap(6), style.Align(style.Stretch)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Padding(2, 2)).Children(func() {
			kind := ui.NewSignal(u.m.hotKind)
			for _, one := range []struct{ key, label string }{
				{api.KindConcept, "概念板块"}, {api.KindStyle, "风格板块"}, {api.KindIndustry, "行业板块"},
			} {
				ui.Button(one.label).Selected(func() bool { return kind.Get() == one.key }).OnClick(func() {
					if u.m.hotKind == one.key {
						return
					}
					u.m.hotKind = one.key
					kind.Set(one.key)
					u.m.hotGrid.SetAll(u.m.hotByKind[one.key])
					u.m.syncList("hot")
					u.m.hotKindFetched = ""
					u.m.changed.hot.Notify()
					u.m.changed.footer.Notify()
					u.requestRefresh()
				})
			}
			ui.Text(func() string { u.m.changed.hot.Get(); return "取数 " + mTime(u.m.hotAt) }).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))
		})
		section(&u.m.changed.hot, func() {
			if note := present.HotKindNote(u.m.hotKind); note != "" {
				ui.Text(note).Style(style.TextColor(ColNote), style.FontSize(12))
			}
		})
		u.drawTable(tableOpts{
			table:    "hot",
			sortable: false,
			onDouble: u.m.jumpToTrend,
			empty:    "热度榜还没取到（本页 20 秒刷一次）",
		})
	})
}

// trendTab 板块走势：工具条（回看/数据源/联网/重新取数）+ 14 列表 + 页底口径说明。
// 2026-12-02：页签从「概念100日走势」改名，行集合从只有概念扩成
// 概念/风格/行业三档各前 25 合并，默认按今日% 降序（= 按涨幅排）。
// 控件与默认值照旧口（index.html:91-105）；「叠加对比」暂未接（只影响绘制，不影响口径）。
func (u *uiRuntime) trendTab() {
	ui.Column().Style(style.Grow(1), style.Gap(6), style.Align(style.Stretch)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Padding(2, 2)).Children(func() {
			ui.Text("回看").Style(style.TextColor(style.Palette.TextMuted), style.FontSize(12))

			days, src, online := ui.NewSignal(u.m.trendDaysLabel), ui.NewSignal(u.m.trendSrc), ui.NewSignal(u.m.trendOnline)
			apply := func() {
				u.m.trendDaysLabel = days.Peek()
				u.m.trendDays = trendDaysOf(u.m.trendDaysLabel)
				u.m.trendSrc, u.m.trendOnline = src.Peek(), online.Peek()
				u.updateTrendQuery(false)
			}
			ui.Select(days, []string{"60", "100", "180", "250"}).OnChange(apply)
			ui.Text("数据源").Style(style.TextColor(style.Palette.TextMuted), style.FontSize(12))
			ui.Select(src, []string{"auto", "tdx7709", "em"}).OnChange(apply)
			ui.Checkbox(online, "联网").OnChange(apply)
			ui.Button("重新取数").OnClick(func() { u.updateTrendQuery(true) })
			ui.Text(func() string { u.m.changed.trend.Get(); return "取数 " + mTime(u.m.trendAt) }).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))
		})
		section(&u.m.changed.trend, func() {
			if u.m.trendNote != "" {
				ui.Text(u.m.trendNote).Style(style.TextColor(ColNote), style.FontSize(12))
			}
		})
		u.drawTable(tableOpts{table: "trend", sortable: false, empty: "板块走势还没取到（60 秒闸门 + 热度榜指纹没变就不重取，点「重新取数」可强推）"})
	})
}

func (u *uiRuntime) updateTrendQuery(force bool) {
	m := u.m
	query := m.trendQuery()
	if !force && query == m.trendParams {
		return
	}
	if query != m.trendParams {
		m.trendParams = query
		m.trendGrid.SetAll(nil)
		m.syncChartTarget()
		m.trendNote = ""
		m.trendAt = time.Time{}
		m.syncList("trend")
		m.changed.trend.Notify()
	}
	m.trendSeq++
	m.trendForce = true
	u.requestRefresh()
}

// logStickGap 「贴在底部」的容差（DIP）：离底不超过一行也算贴底，继续跟随。
// 不留容差就是「恰好等于」，而偏移是 float32、容器每帧把它夹到 MaxY（vendor ui/layout.go:149），
// 零点几个 DIP 的误差就会把「其实贴底」判成「他往上翻了」。旧口那侧唯一带容差的跟随判据
// 是表格自动跟随选中行的 40px（table.js:326-329），这里取一行的量级。
const logStickGap = 24.0

// logAtEnd 判断「滚动位置贴在内容末尾」。纯函数：只吃数字，好测（见 logview_test.go）。
// maxScroll 是上一帧布局算出来的最大偏移，也就是 MyGo 写回 ScrollState.MaxY 的那个值
// （vendor ui/scroll.go:14-16 字段说明；vendor ui/layout.go:157-158 写回处）。
// 内容比视口还矮时 maxScroll 为 0（甚至为负）→ 没什么可跟，返回 true 让它停在末尾。
func logAtEnd(scrollTop, maxScroll, gap float64) bool {
	return maxScroll-scrollTop <= gap
}

// logShouldFollow 「要不要滚到底」的完整口径：输入 = 滚动位置 / 内容高度 / 视口高度 / 阈值。
// 内容高 - 视口高 = 最大偏移，与 MyGo 自己的算法一致（vendor ui/scroll.go:221-229 maxScroll）。
// logView 用的是 logAtEnd 那一头（ScrollState 已经把最大偏移算好给了我们），两者必须等价。
func logShouldFollow(scrollTop, contentHeight, viewportHeight, gap float64) bool {
	return logAtEnd(scrollTop, contentHeight-viewportHeight, gap)
}

// 按固定行高虚拟化，保留全部历史的滚动范围，仅为可见窗口创建控件。
func (u *uiRuntime) logView() {
	m := u.m
	items := func() []int {
		m.changed.logs.Get()
		ids := make([]int, len(m.logs))
		for i := range ids {
			ids[i] = m.logOffset + i
		}
		return ids
	}
	list := ui.List(items, func(id int) int { return id }, func(id int, _ ui.ListRow) {
		i := id - m.logOffset
		if i < 0 || i >= len(m.logs) {
			return
		}
		l := m.logs[i]
		col := style.Palette.Text
		switch l.Level {
		case "err", "error", "warn", "warning":
			col = ColWarn
		}
		ui.Textf("%s [%s] %s", l.TS, l.Level, l.Text).Style(style.SingleLine(true), style.TextColor(col), style.FontSize(12), style.Font(monoFont))
	}).RowHeight(18).FollowEnd().Style(style.Grow(1))
	list.TrackScroll(m.logScroll)
	m.logList = list
	ui.OnCleanup(func() {
		if m.logList == list {
			m.logList = nil
		}
	})
}

func (u *uiRuntime) promoView() {
	ui.Column().Style(style.Grow(1), style.Gap(8), style.Padding(8), style.Align(style.Stretch)).Children(func() {
		ui.Row().Style(style.Gap(12)).Children(func() {

			small, right := ui.NewSignal(u.m.promoShowSmall), ui.NewSignal(u.m.promoRightAxis)
			ui.Checkbox(small, "显示小样本档位(昨日<3只)").OnChange(func() { u.m.promoShowSmall = small.Peek(); u.m.changed.promo.Notify() })
			ui.Checkbox(right, "右轴：当日涨停家数").OnChange(func() { u.m.promoRightAxis = right.Peek(); u.m.changed.promo.Notify() })
			ui.Text("口径：某分钟仍封在涨停上的昨日 n 板只数 ÷ 昨日 n 板只数（分母固定）").
				Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))
		})

		section(&u.m.changed.promo, func() {
			if u.m.promoTx == nil {
				ui.Text("晋级率还没取到（每 2 秒一轮，看状态条有没有错误段）").Style(style.TextColor(style.Palette.TextMuted))
			} else {
				ui.Text(fmtSprint(u.m.promoTx["summary"])).Style(style.TextColor(ColPromo), style.FontSize(13))
				if n := fmtSprint(u.m.promoTx["note"]); n != "" {
					ui.Text(n).Style(style.TextColor(ColNote), style.FontSize(12))
				}
				ui.Text(fmtSprint(u.m.promoTx["curve_note"])).Style(style.TextColor(ColNote), style.FontSize(12))
			}
			// 曲线本体。Draw 里不取数、不改状态（只读 m.curve / m.promo / 两个勾选）。
			// 旧口这张画布没有十字光标（charts.js 那条路上 st.pick 从没赋值），所以这里不接悬停。
		})
		box := ui.Box().Style(style.Grow(1))
		ui.Effect(func() { u.m.changed.promo.Get(); box.Repaint() })
		box.Draw(func(p *ui.Painter, r ui.Rect) { u.paintCurve(p, r) })
	})
}

// identView 辨识度页：概念 → 两组候选（二阶段龙头 / 新卡位）。
// 卡片顺序、组顺序、每条四个字段全在 present.IdentCards，界面只排版。
func (u *uiRuntime) identView() {

	if len(u.m.ident) == 0 {
		ui.Text("暂无辨识度信号，等待周期快照或新的候选").Style(style.TextColor(style.Palette.TextMuted), style.Padding(8))
		return
	}
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(10), style.Padding(8)).Children(func() {

			for _, card := range u.m.ident {
				ui.Text(fmt.Sprint(card["concept"])).Style(style.FontSize(13))
				if sub := fmt.Sprint(card["sub"]); sub != "" && sub != "<nil>" {
					ui.Text(sub).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))
				}
				groups, _ := card["groups"].([]map[string]any)
				for _, g := range groups {
					ui.Text(fmt.Sprint(g["label"])).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11))
					items, _ := g["items"].([]map[string]any)
					if len(items) == 0 {
						ui.Text("无候选").Style(style.TextColor(style.Palette.TextMuted), style.FontSize(11)) // 旧口空组就这么写
						continue
					}
					for _, it := range items {
						ui.Row().Style(style.Gap(6)).Children(func() {
							ui.Text(fmt.Sprint(it["score"])).Style(style.TextColor(ColAcc), style.FontSize(11))
							ui.Textf("%v  %v  %v", it["code"], it["name"], it["text"]).Style(style.FontSize(11))
						})
					}
				}
			}
		})
	})
}

// tempView 情绪温度页：上图=温度折线、下图=880003 平均股价日K（画法与口径全在 temp_paint.go，
// 照 charts.js:1327-1467 = app.js:662 那条 `ZTChart.tempAvg($('#cvTemp'), c.temp, c.avg || [], {})`），
// 下面那张逐日明细列表**旧口没有**，这里留着当「图上读不出来的数一眼能查到」的兜底（也当空态证据）。
func (u *uiRuntime) tempView() {
	rows := tempRowMaps(u.m)
	ui.Column().Style(style.Grow(1), style.Gap(6), style.Padding(8), style.Align(style.Stretch)).Children(func() {
		// 页内 caption：句子照旧口 index.html:116（一个字没改）
		ui.Text("情绪温度（涨停相对 20 日均量 45 + 最高连板 30 + 封板率 25）"+
			"—— 上图按要求只画折线（温度柱已取消）＋ 下图平均股价 880003").
			Style(style.TextColor(style.Palette.TextMuted), style.FontSize(12))

		if len(rows) == 0 {
			ui.Text("情绪温度还没有：等周期快照（本页 60 秒内取一次）").Style(style.TextColor(style.Palette.TextMuted), style.FontSize(12))
			if e := cycleErr(u.m.cycle); e != "" {
				ui.Text("周期取数："+e).Style(style.TextColor(ColWarn), style.FontSize(12))
			}
		}
		box := ui.Box().Style(style.Grow(3))

		trackChart(box, u.paintTemp)

		if len(rows) > 0 {
			ui.ScrollView().Style(style.Grow(1)).Children(func() {
				ui.Column().Style(style.Gap(4)).Children(func() {
					for _, row := range rows {
						ui.Textf("%v  涨停 %v ｜ 最高连板 %v ｜ 炸板 %v ｜ 温度 %v ｜ %v",
							row["date"], row["zt_n"], row["lb_max"], row["broken"], row["temp"], row["label"]).Style(style.FontSize(12))
					}
				})
			})
		}
	})
}

// csvBOM 与旧口/Python 出口一致：带 BOM，Excel 直接可读。
var csvBOM = []byte{0xEF, 0xBB, 0xBF}

// csvBytes CSV 文本 + BOM（内容口径不在这里改，还是 present.Grid.CSV() 那一份）。
func csvBytes(s string) []byte {
	return append(append([]byte{}, csvBOM...), []byte(s)...)
}

// exportDeps 导出 CSV 要用的三件外部动作：问路径、落盘、记日志。
// 全做成字段是为了能测：真「另存为」对话框要真窗口（App 没 Run 时 mygo 直接 panic，
// 见 vendor mygo/app.go:161-169 needsApp），测试里一律注入假件（见 dialog_test.go）。
type exportDeps struct {
	// askPath 弹系统「另存为」，返回用户选的路径；**返回 "" = 用户取消**
	// （vendor mygo/dialog.go:215-216 Save 的说明）；非 nil 的 err = 对话框本身不可用/出错。
	askPath func(defaultName string) (string, error)
	// writeCSV 落盘（真路是 os.WriteFile，perm 0o644，与旧口那条路一致）。
	writeCSV func(path string, data []byte) error
	// logf 记日志（真路 = log.Printf + App.Log）。级别沿用旧口：info / warn / err。
	logf func(level, msg string)
	// fallbackDir 兜底目录：<工作目录>\output（对话框不可用时退回这里）。
	fallbackDir string
	// now 兜底文件名用的时间戳来源。
	now func() time.Time
}

// exportBusy 在 Model 上（`exportBusy int32`）：「另存为」对话框是否已经开着（0/1，走 atomic 不走布尔）。
// 对话框是模态的、会一直开着，期间界面还在出帧，用户再点一次就该排第二个框。

// runExport 把已经生成好的 CSV 写出去，返回**真正写出来的路径**（"" = 什么都没写）。
// 三种结果都在这，都可测：
//
//	① 用户选了路径 → 写到他选的地方；
//	② 用户取消 → 什么都不写，也不报错（只留一句 info）；
//	③ 对话框不可用/出错 → 先记明「为什么退回」，再落到 fallbackDir\zt_<表>_<时间戳>.csv（绝不静默）。
//
// 覆盖已有文件**不在这里二次确认**：Windows 的保存对话框自带 FOS_OVERWRITEPROMPT
// （vendor mygo/internal/windows/dialog.go:111-117 ShowSaveDialog），
// MyGo 的 Save 也只在取消时返回 ""（vendor mygo/dialog.go:215-217），再弹一层就是我们自己加戏。
// 没扩展名时补一个 .csv，与 MyGo 自己的导出路一致（GTK 的对话框不补：vendor mygo/document_flow.go:452-458）。
func runExport(csv, table string, d exportDeps) string {
	if csv == "" {
		d.logf("warn", "当前页没有可导出的表")
		return ""
	}
	name := fmt.Sprintf("zt_%s.csv", table)
	path, err := d.askPath(name)
	switch {
	case err != nil:
		// ③ 对话框不可用/出错：退回旧那条 <工作目录>\output\ 的路，并把为什么写进日志
		stamp := d.now().Format("20060102_150405")
		fb := filepath.Join(d.fallbackDir, fmt.Sprintf("zt_%s_%s.csv", table, stamp))
		d.logf("warn", "另存为对话框不可用（"+err.Error()+"）：退回默认路径 "+fb)
		if merr := os.MkdirAll(d.fallbackDir, 0o755); merr != nil {
			d.logf("err", "导出 CSV 失败：建目录 "+d.fallbackDir+"："+merr.Error())
			return ""
		}
		if werr := d.writeCSV(fb, csvBytes(csv)); werr != nil {
			d.logf("err", "导出 CSV 失败："+werr.Error())
			return ""
		}
		d.logf("info", "已导出 CSV："+fb)
		return fb

	case path == "":
		// ② 取消：不是错误，也不该顺手往 output\ 写一份用户没要的文件（连目录都不建）
		d.logf("info", "已取消导出 CSV（没有写任何文件）")
		return ""

	default:
		// ① 用户选的路径
		if filepath.Ext(path) == "" {
			path += ".csv"
		}
		if werr := d.writeCSV(path, csvBytes(csv)); werr != nil {
			// 用户选的地方写不进去：这就是错误，不再换个地方写第二遍
			d.logf("err", "导出 CSV 失败："+werr.Error())
			return ""
		}
		d.logf("info", "已导出 CSV："+path)
		return path
	}
}

// exportCSVToFile 「导出 CSV」按钮。内容口径一个字没改（present.Grid.CSV，与旧口 table.js 同源）；
// 改的只是落点：系统「另存为」对话框，对话框不灵时才退回 <工作目录>\output\。
//
// 这里在 view 的 Clicked 里只做**读快照**（规矩①：exportCSV / currentTable 读的都是已算好的快照，不取数），
// 弹对话框排到本帧之后：win.Update 就是 postMain，从主线程也是排队而不是就地跑，
// 所以不会在 build 期阻塞主线程等用户（vendor mygo/content.go:169-195 Update；
// vendor mygo/loop.go:19-32 post、:34-55 drain）。
func (u *uiRuntime) exportCSVToFile() {
	// 表名走 csvTable()：热度页三档导出的文件名要带档名（zt_hot_industry.csv），
	// 否则三档导出的文件同名，现场分不出谁是谁。
	csv, table := u.m.exportCSV(), u.m.csvTable()
	if u.win == nil {
		// 连窗口都没有就弹不了对话框：走兜底路，但把「为什么没弹」当成对话框不可用记进日志（不静默）。
		d := u.exportDeps()
		d.askPath = func(string) (string, error) {
			return "", errors.New("窗口还没建起来，弹不了另存为对话框")
		}
		runExport(csv, table, d)
		return
	}
	u.win.Update(func() { u.doExport(csv, table) })
}

// doExport 在 UI 线程、帧与帧之间跑：只吃传进来的值，不读 Model，也不另起协程去偷状态。
// mygo.Dialog.Save 按 MyGo 的约定「方法会阻塞到对话框关掉，任意 goroutine 可调」
// （vendor mygo/dialog.go:10-12），在主线程调也安全：它把弹对话框排进主线程队列
// （vendor mygo/dialog.go:217-244 Save → postMain），await 在主线程会持续处理原生事件
// （vendor mygo/loop.go:118-133），而 drain 会把排在后面的闭包跑掉——模态框正是这么出来的
// （vendor mygo/loop.go:34-37 的注释明写了「a modal dialog」这一种）。
func (u *uiRuntime) doExport(csv, table string) {
	d := u.exportDeps()
	if !atomic.CompareAndSwapInt32(&u.m.exportBusy, 0, 1) {
		d.logf("info", "另存为对话框已经开着，等它关掉再导")
		return
	}
	defer atomic.StoreInt32(&u.m.exportBusy, 0)
	runExport(csv, table, d)
}

// exportDeps 把 exportDeps 接到真件上：MyGo 的保存对话框 + os.WriteFile + 双份日志。
// 签名核实（vendor mygo/dialog.go）：
//
//	func (DialogModule) Save(opts SaveDialogOptions) (string, error)      // dialog.go:217
//	type SaveDialogOptions struct { Parent *Window; Title, DefaultPath,
//	    ButtonLabel, Message, NameFieldLabel string; Filters []FileFilter;
//	    ShowHiddenFiles, CreateDirectories, TreatPackagesAsDirectories bool }  // dialog.go:59-73
//	type FileFilter struct { Name string; Extensions, MIMETypes []string }     // dialog.go:21-34
func (u *uiRuntime) exportDeps() exportDeps {
	return exportDeps{
		askPath: func(name string) (string, error) {
			// DefaultPath：Windows 那侧会把它拆成「打开到的目录 + 预填的文件名」
			// （vendor mygo/internal/windows/dialog.go:157-170）。指到工作目录而不是 output\，
			// 是为了「取消时什么都不写」——那条路连目录都不该顺手创建。
			return mygo.Dialog.Save(mygo.SaveDialogOptions{
				Parent:      u.win,
				Title:       "导出 CSV",
				DefaultPath: filepath.Join(u.shell.Base, name),
				Filters:     []mygo.FileFilter{{Name: "CSV（逗号分隔）", Extensions: []string{"csv"}}},
			})
		},
		writeCSV: func(p string, b []byte) error { return os.WriteFile(p, b, 0o644) },
		logf: func(level, msg string) {
			log.Printf("导出 CSV %s：%s", level, msg)
			if u.shell.App != nil { // 真跑才有 App；没 App 也别炸（上面那条文件日志已经留了证据）
				u.shell.App.Log(level, msg)
			}
		},
		fallbackDir: filepath.Join(u.shell.Base, "output"),
		now:         time.Now,
	}
}

func logFirstPaint(d time.Duration) {
	log.Printf("MyGo 首帧：进程起→首次 view = %dms（对标旧口的 OnDomReady）", d.Milliseconds())
}

// trendDaysOf 回看下拉 → 天数。
func trendDaysOf(label string) int {
	switch label {
	case "60":
		return 60
	case "180":
		return 180
	case "250":
		return 250
	}
	return trendDays
}

func mTime(t time.Time) string {
	if t.IsZero() {
		return "未取"
	}
	return t.Format("15:04:05")
}
