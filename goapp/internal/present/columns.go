package present

// 五张表的列定义：逐列抄 app.js 的 rowCols / phaseCols / evCols / hotCols / trendCols。
// 宽度、对齐、类名都照搬（w → Width，num → Num，cls → Class，titleOf → TitleOf），
// 换 UI 时这是「界面长什么样」的唯一清单；改列只改这里 + 前端模板，别再散在各处。

// ptr 给 Dec（定点小数位）用；当前列定义里没人用 dec，留着与 table.js 对齐。
func ptr(i int) *int { return &i }

// RowColumns 涨停列表（41 字段里的 17 列）。key=code，过滤字段见 RowFilter。
func RowColumns() []Col {
	return []Col{
		{Key: "code", Title: "代码", Width: "78px", Class: "mono"},
		{Key: "name", Title: "名称", Width: "92px"},
		{Key: "status", Title: "状态", Width: "76px", Sem: "status"},
		{Key: "first_seal", Title: "首封", Width: "82px", Class: "mono"},
		{Key: "last_seal", Title: "末封", Width: "82px", Class: "mono"},
		// 「开板」列（poll 口径那列已按要求删除）。2026-12-01 起 Title 去掉「(逐笔)」：
		// 本站点盘中 0x0fb5 对**当天**返回 0 笔（实测见 engine/minute_board.go 顶部），
		// 这一列的数字来源链是 逐笔(收盘后) → 当日 1 分钟分时(盘中，下限) → 没数过=印 `-`；
		// 来源写在 `open_times_src` 里，选中行时详情句会写「开板 4（当日分时）」，不假装都是逐笔。
		{Key: "tick_opens", Title: "开板", Width: "78px", Num: true, Sem: "opens"},
		{Key: "board_type", Title: "板型", Width: "66px"},
		{Key: "lianban", Title: "连板", Width: "52px", Num: true},
		{Key: "n_day_n_board", Title: "N天M板", Width: "78px"},
		{Key: "price", Title: "现价", Width: "72px", Num: true, Sem: "price"},
		{Key: "chg_pct", Title: "涨幅%", Width: "72px", Num: true, Sem: "chg"},
		{Key: "seal_amount", Title: "封单金额", Width: "96px", Num: true, Sem: "wan"},
		{Key: "seal_pct_floatmv", Title: "封成比%", Width: "78px", Num: true, Sem: "f2"},
		{Key: "turnover_pct", Title: "换手%", Width: "70px", Num: true, Sem: "f2"},
		{Key: "float_mv", Title: "流通市值", Width: "96px", Num: true, Sem: "wan"},
		// 长文本两列：显示「最热概念」（带涨停家数，短），完整清单挂 title（数据字段一个没少）。
		{Key: "concept_hot", Title: "最热概念", Width: "230px", Class: "wrap", TitleOf: "concept_blocks_full"},
		{Key: "style_blocks", Title: "所属风格板块", Width: "190px", Class: "wrap", TitleOf: "style_blocks_full"},
		// 「首封来源」「观察时间」两列已按要求取消（后端字段仍在，CSV/对拍不受影响）
	}
}

// PhaseColumns 周期相位表（cycle:snapshot 的 rows）。key=concept。
func PhaseColumns() []Col {
	return []Col{
		{Key: "concept", Title: "概念", Width: "130px"},
		{Key: "index", Title: "指数", Width: "72px", Class: "mono dim"},
		{Key: "phase", Title: "相位", Width: "86px", Sem: "phase"},
		{Key: "strength", Title: "强度", Width: "62px", Num: true, Sem: "round"},
		{Key: "days_in_phase", Title: "天数", Width: "54px", Num: true},
		{Key: "zt_n", Title: "涨停", Width: "54px", Num: true},
		{Key: "lb_max", Title: "最高板", Width: "62px", Num: true},
		{Key: "up_ratio", Title: "宽度%", Width: "68px", Num: true, Sem: "f2"},
		{Key: "zt_density", Title: "密度%", Width: "66px", Num: true, Sem: "f2"},
		{Key: "divergent", Title: "背离", Width: "48px", Sem: "divergent"},
		{Key: "chg", Title: "今日%", Width: "70px", Num: true, Sem: "pct"},
		{Key: "chg5", Title: "5日%", Width: "70px", Num: true, Sem: "pct"},
		{Key: "dd5", Title: "回撤%", Width: "70px", Num: true, Sem: "pct"},
		{Key: "vol_ratio", Title: "量比", Width: "62px", Num: true, Sem: "f2"},
		{Key: "broken", Title: "断板率%", Width: "74px", Num: true, Sem: "f2"},
		{Key: "qscore", Title: "承接分", Width: "66px", Num: true},
		{Key: "leader_name", Title: "龙头", Width: "92px"},
		{Key: "members", Title: "成分", Width: "58px", Num: true},
		{Key: "reason", Title: "判定理由", Width: "320px", Class: "wrap", Sem: "reason"},
	}
}

// EventColumns 事件流。key=__k（app.js renderEvents 现造的复合键，见 EventKey）。
func EventColumns() []Col {
	return []Col{
		{Key: "time", Title: "时间", Width: "92px", Class: "mono"},
		{Key: "code", Title: "代码", Width: "82px", Class: "mono"},
		{Key: "name", Title: "名称", Width: "100px"},
		{Key: "event", Title: "事件", Width: "96px"},
		{Key: "price", Title: "价格", Width: "80px", Num: true, Sem: "f2"},
		{Key: "seal_amount", Title: "封单", Width: "110px", Num: true, Sem: "wan"},
		{Key: "note", Title: "备注", Width: "300px", Class: "wrap"},
	}
}

// HotColumns 板块热度三列（后端已排序、已取前 25，前端不再排、不再画条形）。
// 概念/风格/行业三个子页共用这一份列定义——「板块」这一列在行业档就是行业名。
func HotColumns() []Col {
	return []Col{
		{Key: "name", Title: "板块", Width: "180px", Align: "left"},
		{Key: "cnt", Title: "涨停家数", Width: "80px", Align: "right", Num: true},
		// codes 的 fmt 是 String(v ?? '')：空值显示空串而不是 '-'（与 defFmt 不同）
		{Key: "codes", Title: "代表个股(按封单)", Width: "720px", Align: "left", Sem: "raw"},
	}
}

// TrendColumns 板块走势 14 列（2026-12-02：页签从「概念100日走势」改名，行集合从只有概念
// 扩成概念/风格/行业三类，并加「类型」列 ⇒ 13 列变 14 列。列集合是界面契约：
// Wails 口 app.js 里有一份手工副本，靠 present_parity.mjs 逐字段对账）。
func TrendColumns() []Col {
	return []Col{
		{Key: "name", Title: "板块", Width: "96px", Align: "left"},
		// 类型：2026-12-02 板块走势页把概念/风格/行业三类并进一张表，必须有这一列才看得懂
		// 一行是哪类板块（指数码 880xxx 同时是概念和风格、881xxx 是行业，光看码不直观）。
		// 行数据里给的是口径码（concept/style/industry），显示文案在 Cell 的 Sem="kind" 分支。
		{Key: "kind", Title: "类型", Width: "48px", Align: "center", Sem: "kind"},
		{Key: "cnt", Title: "涨停", Width: "36px", Align: "right", Num: true},
		{Key: "src", Title: "来源", Width: "60px", Align: "center"},
		// 指数列：这一页现在同时出现 880xxx（概念/风格）与 881xxx（行业），这列要能整串读出来
		// 才算自证（哪档配的哪家指数）。旧宽 54px 在 MyGo 口被格子内边距吃掉，只剩 4 个字符
		// （截图上打成「881…」）。72px = 6 位码 + 内边距，两个口都够。
		{Key: "code", Title: "指数", Width: "72px", Align: "left"},
		{Key: "rng", Title: "区间", Width: "104px", Align: "left"},
		{Key: "chg", Title: "区间%", Width: "56px", Align: "right", Num: true},
		{Key: "c20", Title: "20日%", Width: "52px", Align: "right", Num: true},
		{Key: "c5", Title: "5日%", Width: "52px", Align: "right", Num: true},
		// 今日% 是这一页的"现在"：2026-12-01 用户要求 ① 列表默认按它排（TrendDefaultSort）
		// ② 用动态色块标出来（涨红跌绿、深浅随幅度，Sem=heat）。
		// NumSort=true 是必需的：这一列的值在 TrendRows 里已经 PySigned 成 "+0.50" 这种
		// **带符号字符串**（旧口口径，显示没问题），按字典序比会把负数排到正数后面、
		// 还会说 "+10.00" 比 "+7.00" 小。别处的比较口径（cmpVals=JS 行为）一律不动。
		{Key: "td", Title: "今日%", Width: "52px", Align: "right", Num: true, Sem: "heat", NumSort: true},
		{Key: "hi", Title: "距高点%", Width: "58px", Align: "right", Num: true},
		{Key: "ma", Title: "MA20", Width: "40px", Align: "center"},
		{Key: "br", Title: "涨/跌", Width: "60px", Align: "right", Num: true},
		{Key: "bw", Title: "宽度20d", Width: "52px", Align: "right", Num: true},
	}
}

// TrendDefaultSort 板块走势表的**默认行序**：今日% 降序（三类板块放一起，涨得最凶的排最上面）。
// 2026-12-01 用户要求「默认按 今日% 排序」；同一天该列还加了动态色块（Sem=heat）。
// 2026-12-02 三类板块合并进这一张表，用户要的「按涨幅排序」就是这一条：仍然只有默认序，
// 列头不绑点击（见 api.viewGrid 里 hot/trend 两张表的 sortable=false）。
//
// 为什么写在这里而不是界面里：默认序属于**这张表的口径**，Wails 口和 MyGo 口都从
// present.Grid 拿行序（api.viewGrid 在建表时落到 SortKey/SortAsc），两边不该各定一套。
// 读法与 Grid.Sort/Resort 一致：SortAsc=false = 降序（与「点列头换列默认降序」同向）。
func TrendDefaultSort() (key string, asc bool) { return "td", false }
