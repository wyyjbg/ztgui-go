package present

// 语义列与过滤：抄 app.js 的 statusCls / status 列 html 回调 / 值着色 / matchF。
// 这些规则以前只写在 JS 的回调里，换 UI 时最容易被抄错（尤其是「炸板」与「触板」的区分）。

import "strings"

// StatusClass = app.js `statusCls`：行底色与徽章的类名（只有 sealed/touch/fall 三个值，
// 与 Python 的 status 字段完全一致）。
func StatusClass(r Row) string {
	switch Str(r["status"]) {
	case "sealed":
		return "sealed"
	case "touch":
		return "touch"
	}
	return "fall"
}

// RowClass 在 table.go（整行按状态着色：封板红 / 触板琥珀 / 跌回灰蓝）。

// openedBefore 「今天到底封住过没有」——2026-11-28 的文案口径分叉点：
//
//	var opened = num(r.open_times) > 0 || num(r.tick_opens) > 0 ||
//	             (r.first_seal && r.first_seal !== '-');
func openedBefore(r Row) bool {
	if n, ok := Num(r["open_times"]); ok && n > 0 {
		return true
	}
	if n, ok := Num(r["tick_opens"]); ok && n > 0 {
		return true
	}
	fs := Str(r["first_seal"])
	return fs != "" && fs != "-"
}

// KindLabel 板块口径码 -> 中文。码表与 api.KindConcept/Style/Industry 一致
// （present 不依赖 api，所以两边各自写死，改一边忘了另一边会被
// TestKindLabelMatchesAPI / 前端自检抓住）。
// 未知码原样显示（至少说实话），空给 "-"。
func KindLabel(code string) string {
	switch code {
	case "concept":
		return "概念"
	case "style":
		return "风格"
	case "industry":
		return "行业"
	case "":
		return "-"
	}
	return code
}

// StatusLabel 状态列的中文文案。status 字段本身只有 sealed/touch/fall（与 Python 一致），
// **这里改的只是显示文案**：
//
//	sealed 现价=涨停价且卖一无量      → 封板
//	touch  现价仍在涨停价上、卖一有量 → 曾封过=炸板；从未封住=触板
//	fall   现价跌破涨停价            → 曾封过=跌回；从未封住=触板回落
func StatusLabel(r Row) string {
	v := Str(r["status"])
	opened := openedBefore(r)
	switch v {
	case "sealed":
		return "封板"
	case "touch":
		if opened {
			return "炸板"
		}
		return "触板"
	case "fall":
		if opened {
			return "跌回"
		}
		return "触板回落"
	}
	if v == "" {
		return "-"
	}
	return v
}

// ChgClass = 现价列的取值着色：看的是**涨幅**（不是现价本身）。
// JS: `num(r.chg_pct) > 0 ? 'up' : … < 0 ? 'down' : ”`
func ChgClass(r Row) string { return PctClass(r["chg_pct"]) }

// PctClass 涨幅/涨跌列的 up/down token。
func PctClass(v any) string {
	n, ok := Num(v)
	if !ok {
		return ""
	}
	switch {
	case n > 0:
		return "up"
	case n < 0:
		return "down"
	}
	return ""
}

// MarketOf = app.js `marketOf(code)`：00/30/20 → 深（0），其余 → 沪（1）。
// 前端选中行后要按代码推市场号（行上的 mkt 字段有时缺失），两处口径必须一致。
func MarketOf(code string) int {
	if len(code) < 2 {
		return 1
	}
	switch code[:2] {
	case "00", "30", "20":
		return 0
	}
	return 1
}

// RowMarket 行 → 通达信市场号（0=深 1=沪 2=北交所）。
//
// **`market` 这一列是字符串** "SH"/"SZ"/"BJ"（41 列契约，见 API.md 的 FIELDS），不是数字：
// 拿 `intOf(row["market"])` 一律得 0，于是沪市整片按深市去取 → 分时/日K 全空
// （2026-12-01 现场：108 行里 46 行沪市全中招，用户报的是 603306）。
// 字段缺或认不得时退回按代码推（`MarketOf`，与旧 JS 口 app.js:839 同一处）。
// 注意那条兜底是**旧口口径**：它对北交所（4x/8x/92x 开头）会给 1 而不是 2
// （旧 JS 压根没考虑北交所）。行上有 `market` 字段就走不到这里（2026-12-01 实测当天的表 108 行全都有），
// 真要覆盖北交所的缺字段情形，改的是 `MarketOf` 本身，那会同时改掉旧口的行为，得单独定调。
func RowMarket(row map[string]any) int {
	if row == nil {
		return 1
	}
	switch strings.ToUpper(strings.TrimSpace(Str(row["market"]))) {
	case "SH", "SS":
		return 1
	case "SZ":
		return 0
	case "BJ":
		return 2
	}
	return MarketOf(Str(row["code"]))
}

// MatchFields = app.js `matchF`：过滤串命中**任一**字段即通过（小写包含匹配）。
// 空过滤一律通过；空字段跳过（不拿 "" 去匹配空过滤）。
// 过滤框在 JS 里是 `this.value.trim()` 之后才写进 model 的 —— 传进来前先 Trim。
func MatchFields(filter string, fields ...string) bool {
	if filter == "" {
		return true
	}
	f := strings.ToLower(filter)
	for _, s := range fields {
		if s == "" {
			continue
		}
		if strings.Contains(strings.ToLower(s), f) {
			return true
		}
	}
	return false
}

// RowFilter 给 Grid 用的过滤器工厂：fields 是这条表要参与过滤的字段名
// （涨停表 = code/name/concept_blocks/style_blocks；相位表 = concept/phase/leader/leader_name）。
func RowFilter(filter string, fields ...string) func(Row) bool {
	f := strings.ToLower(filter)
	return func(r Row) bool {
		if f == "" {
			return true
		}
		for _, name := range fields {
			s := Str(r[name])
			if s == "" {
				continue
			}
			if strings.Contains(strings.ToLower(s), f) {
				return true
			}
		}
		return false
	}
}
