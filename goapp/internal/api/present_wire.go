package api

// present_wire.go —— P2b：把 internal/present（界面口径层）**做成绑定**交给前端。
//
// 分工要说清楚（与 view_dump.go 的区别）：
//   - view_dump.go 是离线验证工具（--once --dump-view），一次性进程，不参与界面；
//   - 这份是界面运行时真的会调的绑定：前端把**已经拿到手的数据**喂进来，
//     拿回去的是「该显示成什么样」（单元格文本/类名/title、状态条句子、读数、详情句子…）。
//
// 为什么是**批量、低频**而不是一格一个调用：
//   界面每秒一帧、涨停表几百行 × 17 列 = 5000 多次 IPC，那是自杀。
//   所以一次渲染最多调几个：ViewCells（每张表一次）、PromoText（每轮一次）、
//   StatusBits（状态变了才调）、TrendView（取数完成/60 秒闸门）、SideInfo（选中行变化时）、
//   IdentCards / EventRows / PlaceholderRows（各自数据到手时）。
//   前端另有本地兜底副本（frontend/assets/app.js 里标了「兜底副本（P2b）」）：
//   绑定没注入 / 报错 / 超时就退回副本，界面不白屏；两边一致由
//   tools_test/present_parity.mjs + 本包的 present_wire_test.go 钉着。
//
// 并发与引擎：这些绑定**只读入参、不碰 a.src、不驱动引擎**（Engine 不并发安全，
// 加锁规矩见 engine_source.go 的 s.mu）。前端喂进来的 rows 是 rows:delta / CycleSnapshot
// 已经序列化出去的副本，所以这里连只读快照都不用取，天然无需加锁。
//
// 字段名契约不变：engine.FIELDS 那 41 列一个没动（API.md §1）。这一层只回答
// 「同一份数据怎么显示」，是显示层，不是新的数据口径。

import (
	"strings"
	"time"

	"dingpan/internal/present"
)

// 五张表的名字（前端传的 table 参数就是这些；与 app.js 里的 TABLES 一一对应）。
const (
	viewTableRow   = "row"   // 涨停列表
	viewTablePhase = "phase" // 周期相位
	viewTableHot   = "hot"   // 板块热度
	viewTableTrend = "trend" // 板块走势（原「概念100日走势」）
	viewTableEvent = "event" // 事件流
)

// cycleAtSep 状态条「周期 20261130 @15:04:05」里日期与时刻的分隔（抄 app.js 的 ' @'）。
const cycleAtSep = " @"

// scanMsUnit 「扫描 1240ms」那段的单位：今天的 HTML 是 扫描 <b>1240</b>ms，单位在 <b> 外。
const scanMsUnit = "ms"

// ViewGrid 表名 → 列定义 + 主键（**导出是给 MyGo 界面用的单一真相**：换 UI 不许再抄一份列注册表，
// 否则「Go 改了列、界面没跟上」这类漂移又会回来）。未知表名给 nil。
func ViewGrid(table string) *present.Grid { return viewGrid(table) }

// ViewSideKind 表 → 右侧详情区的口径种类（stock|concept|""），同样导出给界面层复用。
func ViewSideKind(table string) string { return viewSideKind(table) }

// viewGrid 表名 → 列定义 + 主键。未知表名给 nil，前端按「绑定不可用」退回副本。
func viewGrid(table string) *present.Grid {
	switch table {
	case viewTableRow:
		return present.NewGrid(present.RowColumns(), "code")
	case viewTablePhase:
		return present.NewGrid(present.PhaseColumns(), "concept")
	case viewTableHot:
		return present.NewGrid(present.HotColumns(), "name")
	case viewTableTrend:
		// 默认行序 = 今日% 降序（2026-12-01 用户要求「默认按 今日% 排序」）。
		// SortKey 落在 Grid 上，`SetAll` 每拍都会按它重排；列头本来不可点
		// （sortable=false，与旧口一致），所以这个默认序就是界面上看到的序。
		// 主键从 name 换成 key（`类型|板块名`）：2026-12-02 三类板块并进一张表后 name 会撞——
		// 聚氨酯/跨境电商/燃料电池 同时是概念板块名和行业板块名，用 name 当主键时
		// 后写入的那行会顶掉前一行（Grid 用 map[key] 存行、order 里却留两把同名键）。
		g := present.NewGrid(present.TrendColumns(), "key")
		g.SortKey, g.SortAsc = present.TrendDefaultSort()
		return g
	case viewTableEvent:
		return present.NewGrid(present.EventColumns(), "__k")
	}
	return nil
}

// viewSideKind 表 → 详情区（#sideInfo）的口径种类。
// 只有涨停表（个股）与相位表（概念）会驱动详情区：app.js 里 tblHot / tblTrend / tblEvents
// 的 onSelect 都不调 showSideInfo，所以这三张表给空串，别把无意义的句子塞给前端。
func viewSideKind(table string) string {
	switch table {
	case viewTableRow:
		return "stock"
	case viewTablePhase:
		return "concept"
	}
	return ""
}

// ViewColumns 一张表的列定义（key/title/w/align/cls/num/dec/title_of/sem）。
//
// 前端拿它做两件事：① 换 UI 时「列从哪儿来」的唯一清单；② 启动时与自己的列定义对一遍
// （app.js 的 wireCheckColumns：不一致就写日志页，不改变渲染，避免「Go 改了列、界面没跟上」）。
func (a *App) ViewColumns(table string) []map[string]any {
	g := viewGrid(table)
	if g == nil {
		return nil
	}
	out := make([]map[string]any, 0, len(g.Cols))
	for _, c := range g.Cols {
		m := map[string]any{
			"key":      c.Key,
			"title":    c.Title,
			"w":        c.Width,
			"align":    c.Align,
			"cls":      c.Class,
			"num":      c.Num,
			"sem":      c.Sem,
			"title_of": c.TitleOf,
			"sortable": table != viewTableHot && table != viewTableTrend, // 热度/走势表列头没绑 command（Python 如此）
		}
		if c.Dec != nil {
			m["dec"] = *c.Dec
		} else {
			m["dec"] = nil // JS 侧 c.dec === undefined 的对应物（当前五张表都没用定点小数位）
		}
		out = append(out, m)
	}
	return out
}

// ViewCells 一批行的单元格意图，**顺序与入参 rows 一一对应**（不排序、不过滤）。
//
// 为什么不过滤不排序：table.js 的语义就是「排序/过滤/CSV/行签名都用原始字段」，
// 前端自己维护显示顺序；这里若再排一遍，两边就会打架（而且每格都得回来问一次）。
// 所以只回答「这一行这一格显示成什么」。key 带回去只为对账，不参与前端定位。
//
// 每行：{key, row_class, side_info, cells:[{text,class,title,mark,empty}…]}，
// cells 的列顺序 = ViewColumns(table) 的顺序。
func (a *App) ViewCells(table string, rows []map[string]any) []map[string]any {
	g := viewGrid(table)
	if g == nil {
		return nil
	}
	side := viewSideKind(table)
	// 整行按状态着色只有涨停列表有（app.js 只给 tblRows 传了 rowClass）。
	rowClass := table == viewTableRow
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		if r == nil {
			// 保持与入参 1:1（前端按下标覆盖），空行给空单元格而不是错位。
			r = map[string]any{}
		}
		rc := ""
		if rowClass {
			rc = present.RowClass(r)
		}
		si := ""
		switch side {
		case "concept":
			si = present.SideInfoConcept(r)
		case "stock":
			si = present.SideInfoStock(r)
		}
		out = append(out, map[string]any{
			"key":       g.KeyOf(r),
			"row_class": rc,
			"side_info": si,
			"cells":     viewCellMaps(g, r),
		})
	}
	return out
}

// viewCellMaps 一行的单元格（字段名固定，缺值也给空串/false，免得前端两套判空）。
func viewCellMaps(g *present.Grid, r present.Row) []map[string]any {
	cells := g.Cells(r)
	out := make([]map[string]any, len(cells))
	for i, c := range cells {
		out[i] = map[string]any{
			"text":  c.Text,
			"class": c.Class,
			"title": c.Title,
			"mark":  c.Mark,
			"empty": c.Empty,
		}
	}
	return out
}

// PromoText 顶部晋级率摘要 + 口径差异 + 曲线读数（三条句子一次给，每轮最多调一次）。
// promo = Promotion() 的原样返回；curve = PromoCurve().points（前端已经拿到手的数据）。
func (a *App) PromoText(promo map[string]any, curve []map[string]any) map[string]any {
	return map[string]any{
		"summary":    present.PromoSummaryText(promo),
		"note":       present.PromoNoteText(promo),
		"curve_note": present.CurveNoteText(promo, curve),
	}
}

// StatusBits 状态条的十段（文案、出现条件、err 类都在 present.StatusBits）。
//
// 每段额外给 pre/bold/post：今天的界面是「站点 <b>116.128.203.70:7709</b>」这种形态，
// <b> 归前端加（present 只出纯文本），所以这里把「哪一段该加粗」标出来：
//
//	bold=null  → 整段不加粗（错误那段套 <span class="err">、通道那段是裸文本）
//	其余      → pre + <b>bold</b> + post，且 pre+bold+post === text
//
// rowCount 是**表格里渲染出来的行数**（不是 Rows() 的长度）：状态条那个「行」和
// 「模型有行但表格 0 行」的哨兵靠的就是这个数，别拿模型行数糊过去。
// lastCycleAtMillis = 前端收到上一次 cycle:snapshot 的时刻（一次性进程没有这个，界面上才有）。
func (a *App) StatusBits(status map[string]any, rowCount int, cycleDate string, lastCycleAtMillis float64, usePull bool) []map[string]any {
	var at time.Time
	if lastCycleAtMillis > 0 {
		at = time.UnixMilli(int64(lastCycleAtMillis))
	}
	bits := present.StatusBits(status, rowCount, cycleDate, at, usePull)
	out := make([]map[string]any, len(bits))
	for i, b := range bits {
		out[i] = statusBitMap(b)
	}
	return out
}

// statusBitMap 纯文本段 → {text, class, pre, bold, post}（见 StatusBits 的注释）。
func statusBitMap(b present.Bit) map[string]any {
	m := map[string]any{"text": b.Text, "class": b.Class}
	// 错误段由前端套 <span class="err">，通道段是裸文本：两段都不加粗。
	if b.Class == "err" || b.Text == present.ChannelPull || b.Text == present.ChannelEvents {
		m["pre"], m["bold"], m["post"] = b.Text, nil, ""
		return m
	}
	i := strings.IndexByte(b.Text, ' ')
	if i < 0 {
		m["pre"], m["bold"], m["post"] = b.Text, nil, ""
		return m
	}
	pre, rest := b.Text[:i+1], b.Text[i+1:]
	// 「周期 20261130 @15:04:05」：@时刻在 <b> 外面（抄 app.js renderStatus 的拼法）。
	if j := strings.Index(rest, cycleAtSep); j >= 0 {
		m["pre"], m["bold"], m["post"] = pre, rest[:j], rest[j:]
		return m
	}
	// 「扫描 1240ms」：单位 ms 也在 <b> 外面（今天就是 扫描 <b>1240</b>ms）。
	if strings.HasSuffix(rest, scanMsUnit) {
		m["pre"], m["bold"], m["post"] = pre, rest[:len(rest)-len(scanMsUnit)], scanMsUnit
		return m
	}
	m["pre"], m["bold"], m["post"] = pre, rest, ""
	return m
}

// TrendView 板块走势一屏要口径：14 列的行映射 + 页底口径说明 + 热度榜指纹（三档合并名单）。
//
// list 是 BlockTrend 的原样返回（{name,cnt,src,code,s,via,note,…}）。
// hot_key 是 `名:家数` 拼起来的指纹（present.TrendHotKey），60 秒闸门比的就是它——
// 界面上喂的是 HOT.data.concept（热度榜），所以同一个绑定调两次：
// 取数完成后喂 BlockTrend 行（要 rows/note），到点比指纹时喂热度榜（只要 hot_key）。
// 这里**不改刷新节奏**：闸门本身仍是前端的 60 秒计时（present.TrendGate 建模）。
func (a *App) TrendView(list []map[string]any) map[string]any {
	rows := present.TrendRows(list)
	return map[string]any{
		"rows":    rows,
		"note":    present.TrendNoteText(list),
		"hot_key": present.TrendHotKey(list),
	}
}

// SideInfo 选中一行时右侧详情区那句（kind=stock|concept）。
// 表格里的长文本被省略号截断，完整信息就在这一句里（概念/风格给全部）。
func (a *App) SideInfo(kind string, row map[string]any) string {
	switch kind {
	case "concept":
		return present.SideInfoConcept(row)
	case "stock":
		return present.SideInfoStock(row)
	}
	return ""
}

// IdentCards 辨识度卡片（概念 → 二阶段龙头 / 新卡位 两组候选）。
// identity = cycle:snapshot 里的 identity（map，键按字典序输出，与浏览器看到的一致）。
// DOM 归前端：这里给的是卡片顺序、组顺序与每条候选要显示的四个字段。
func (a *App) IdentCards(identity map[string]any) []map[string]any {
	cards := present.IdentCards(identity)
	out := make([]map[string]any, 0, len(cards))
	for _, c := range cards {
		groups := make([]map[string]any, 0, len(c.Groups))
		for _, g := range c.Groups {
			items := make([]map[string]any, 0, len(g.Items))
			for _, it := range g.Items {
				items = append(items, map[string]any{
					"score": it.Score, "code": it.Code, "name": it.Name, "text": it.Text,
				})
			}
			groups = append(groups, map[string]any{"key": g.Key, "label": g.Label, "items": items})
		}
		out = append(out, map[string]any{"concept": c.Concept, "sub": c.Sub, "groups": groups})
	}
	return out
}

// EventRows 事件流尾部 800 条 + 复合主键 __k（含下标：同一秒同一只票同一事件会出现两次，
// 不带下标就会被表格合并成一行）。输入必须是**整个** events 数组：__k 里的下标是
// len(events)-800+i，前端切片喂进来会把编号算歪（app.js 今天也是传整只数组）。
func (a *App) EventRows(events []map[string]any) []map[string]any {
	return present.EventRows(events)
}

// PlaceholderRows TopMovers → 涨停表的占位行（非交易时段先给涨幅前 30 顶着）。
// 字段名与默认值照抄 app.js：这些行会进表格、也会进「导出 CSV」。
func (a *App) PlaceholderRows(list []map[string]any) []map[string]any {
	return present.PlaceholderRows(list)
}
