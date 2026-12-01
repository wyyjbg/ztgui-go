// Package present 是「界面口径」层：把 frontend/assets 里 app.js + table.js 的**显示逻辑**
// （数字格式化、增量表格、过滤、排序、刷新闸门、状态条/读数文案）搬成纯 Go 函数。
//
// 为什么要有这一层：
//   - 这些规则原本只活在 JS 里，靠 334 条前端自检（node + DOM/canvas 垫片）兜；搬过来后
//     它们有表驱动的 Go 用例，改文案/改格式不再只能靠前端跑一遍；
//   - 换 UI（Wails → MyGo/别的）时这一层原样带走，只剩「怎么画」要重写；
//   - CLI 也能出「界面看到的那份视图」（--dump-present），离线可对拍（含与 JS 现实现对拍）。
//
// 铁律：**不动后端字段口径**。字段名/取值以 API.md 为唯一事实来源（跨语言对拍靠它），
// 这里只回答「同一份数据怎么显示」。输入就是绑定层的 map[string]any（Row 的 JSON 形态）。
//
// 与 JS 的对齐是逐字符的（连半偶舍入这种坑都对齐），每段都注明抄的是哪个函数。
package present

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Row 就是一行数据（engine.Row.Columns() → FIELDS 的 map 形态，或它 JSON 化之后的样子）。
type Row = map[string]any

// Has 等价于 JS 的「字段存在且不是 null/undefined」（`v !== null && v !== undefined`）。
func Has(r Row, key string) bool {
	v := Get(r, key)
	return v != nil && !isUndef(v)
}

// Undef 代表 JS 的 `undefined`（字段整个不存在）。
//
// Go 里「map 没这个键」和「值是 null」都是 nil，而 JS 分得很清楚：
//
//	Number(undefined) === NaN → pyFix 给 '-'
//	Number(null)      ===   0 → pyFix 给 '0'
//
// 所以读可能缺失的字段要用 Get(row, key)：缺键返回 Undef（→ '-'），
// 显式 null 返回 nil（→ 0，与界面现在看到的一致）。引擎侧从不写 null，
// 只省略键，所以进程内这条路能完全保住 JS 的语义。
type undef struct{}

// Undef 是「字段不存在」的哨兵值。
var Undef = undef{}

func isUndef(v any) bool { _, ok := v.(undef); return ok }

// Get 按 JS 读属性的方式取字段：缺键 → Undef。
func Get(r Row, key string) any {
	if r == nil {
		return Undef
	}
	v, ok := r[key]
	if !ok {
		return Undef
	}
	return v
}

// Num 把任意值取成 float64。对齐 app.js 的 `num(v)`：
//
//	function num(v) { return typeof v === 'number' && isFinite(v) ? v : null; }
//
// 也就是说**数字字符串不算数**（"3.5" → 不可用），nil / "-" / "" 同样不可用。
// 这不是苛刻，是故意：行字段里数字与文本是分开的，把 "8.88" 当数字会让某些列
// 在数据源退化时悄悄改变显示口径。
func Num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case int:
		return float64(x), true
	case int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return float64(toInt64(x)), true
	}
	return 0, false
}

// Coerce = JS 的 `Number(v)`（charts.js 的 pyFix/pySigned/pyTrunc 都先用它，
// 所以**数字字符串会被接受**："3.5" → 3.5，"" → 0，null → 0，true → 1）。
// 与 Num 的严格口径分开是故意的：文案层拿到的 orphans/档位有时是字符串，
// Python 侧 '%d' % int(v) 也一样会接受它，这里不能比 Python 更严。
func Coerce(v any) (float64, bool) {
	switch x := v.(type) {
	case undef:
		_ = x
		return 0, false // Number(undefined) === NaN → '-'
	case nil:
		return 0, true // Number(null) === 0
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, true
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	}
	return Num(v)
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int8:
		return int64(x)
	case int16:
		return int64(x)
	case int32:
		return int64(x)
	case int64:
		return x
	case uint:
		return int64(x)
	case uint8:
		return int64(x)
	case uint16:
		return int64(x)
	case uint32:
		return int64(x)
	case uint64:
		return int64(x)
	}
	return 0
}

// Str 把值取成显示字符串：nil → ""，其余按 JS String(v) 的口径。
// 数字用 JSNumber（最短可回读表示），bool 用 true/false。
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case undef:
		return "" // 缺失即空串（JS 的 String(undefined) 是 "undefined"，界面上没有那种地方）
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64, float32:
		f, _ := Num(x)
		return JSNumber(f)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return strconv.FormatInt(toInt64(x), 10)
	}
	return fmt.Sprint(v) // 兜底：走 Go 的默认表示（行字段不该到这里）
}

// JSNumber 复刻 JS `String(number)`：最短能回读的十进制表示，整数不带小数点。
// （Go 的 'g' 会在 1e6 处写成 1e+06，JS 写成 1000000，所以整数走整数格式化。）
func JSNumber(x float64) string {
	if math.IsNaN(x) {
		return "NaN"
	}
	if math.IsInf(x, 1) {
		return "Infinity"
	}
	if math.IsInf(x, -1) {
		return "-Infinity"
	}
	if x == math.Trunc(x) && math.Abs(x) < 1e21 {
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return strconv.FormatFloat(x, 'g', -1, 64)
}

// JSRound = JS `Math.round(x)`：**半个单位向 +∞**（-2.5 → -2，2.5 → 3），
// 与 Go 的 math.Round（远离零）不同。
func JSRound(x float64) float64 { return math.Floor(x + 0.5) }

// ToFixed 复刻 JS `Number.prototype.toFixed(d)`：就近取整，**平局取较大的 n**
// （2.5.toFixed(0) = "3"），保留 d 位小数；负号照带（(-0.001).toFixed(2) = "-0.00"）。
// Go 的 strconv.FormatFloat 是「就近、平局取偶」，直接用它会在 2.5 这种地方差一个字符。
func ToFixed(x float64, d int) string {
	if d < 0 {
		d = 0
	}
	neg := x < 0
	x = math.Abs(x)
	m := math.Pow(10, float64(d))
	r := math.Floor(x*m + 0.5)
	s := strconv.FormatFloat(r, 'f', 0, 64)
	if d > 0 {
		for len(s) <= d {
			s = "0" + s
		}
		s = s[:len(s)-d] + "." + s[len(s)-d:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

// PyFix = charts.js `pyFix(v, d)`：**Python 的 '%.df'**（半偶舍入：'%.0f' % 2.5 = "2"）。
// `toFixed` 不是这个口径，所以曲线/走势的读数一律走这里，两处（画图与文案）必须一致。
//
//	function pyFix(v, d) { ... var r = (rem > 0.5) ? f+1 : (rem < 0.5 ? f : ((f % 2 === 0) ? f : f+1)); ... }
func PyFix(v any, d int) string {
	x, ok := Coerce(v)
	if !ok {
		return "-"
	}
	return pyFixAbs(x, d)
}

// pyFixAbs 半偶舍入的正文（x 已是可用数字）。
func pyFixAbs(x float64, d int) string {
	if d < 0 {
		d = 0
	}
	neg := x < 0
	x = math.Abs(x)
	m := math.Pow(10, float64(d))
	y := x * m
	f := math.Floor(y)
	rem := y - f
	var r float64
	switch {
	case rem > 0.5:
		r = f + 1
	case rem < 0.5:
		r = f
	case math.Mod(f, 2) == 0:
		r = f
	default:
		r = f + 1
	}
	s := strconv.FormatFloat(r, 'f', 0, 64)
	if d > 0 {
		for len(s) <= d {
			s = "0" + s
		}
		s = s[:len(s)-d] + "." + s[len(s)-d:]
	}
	if neg && r != 0 {
		s = "-" + s
	}
	return s
}

// PySigned = charts.js `pySigned(v, d)`：Python 的 '%+.df'（正数也带符号）。
func PySigned(v any, d int) string {
	x, ok := Coerce(v)
	if !ok {
		return "-"
	}
	sign := "+"
	if x < 0 {
		sign = "-"
	}
	return sign + pyFixAbs(math.Abs(x), d)
}

// PyInt = charts.js `pyTrunc(v)`：Python 的 '%d'（**截断**，不是四舍五入：7.5 → "7"）。
func PyInt(v any) string {
	x, ok := Coerce(v)
	if !ok {
		return "-"
	}
	if x < 0 {
		return strconv.FormatInt(int64(math.Ceil(x)), 10)
	}
	return strconv.FormatInt(int64(math.Floor(x)), 10)
}

// PyFixStrict = **严格 Python 口径**的 '%.df'。
//
// 为什么需要它：charts.js 的 pyFix 是「先乘 10^d 再半偶取整」的模拟，乘这一步会把
// 一部分本该 <0.5 的值抹成正好 0.5，于是和 Python 的真 '%.df' 在少数 tie 上不同
// （现跑 python3.13 对拍）：
//
//	'%.1f' % 0.35   → Python "0.3"，pyFix "0.4"（0.35*10 在 float64 里正好是 3.5）
//	'%.2f' % 2.675  → Python "2.67"，pyFix "2.68"
//	'%.2f' % -0.005 → Python "-0.01"，pyFix "0.00"（结果是 0，负号被 pyFix 丢掉）
//
// Go 的 strconv.FormatFloat 按二进制精确值就近取偶，和 CPython 的算法一致，所以这一版直接用它。
//
// **2026-11-30 定调：以界面口径为准，Python 侧这类数值差异今后不再追。**
// 界面显示的是 PyFix（=charts.js 现行为），PyFixStrict 只留作对照。
// 真要换成严格口径，必须连 charts.js 一起改（曲线读数和画图共用同一个 pyFix），
// 不能只在这边单方面动。
func PyFixStrict(v any, d int) string {
	x, ok := Coerce(v)
	if !ok {
		return "-"
	}
	if d < 0 {
		d = 0
	}
	return strconv.FormatFloat(x, 'f', d, 64)
}

// F2 = app.js `f2(v)`：两位小数，非数给 '-'。
func F2(v any) string {
	x, ok := Num(v)
	if !ok {
		return "-"
	}
	return ToFixed(x, 2)
}

// Pct = app.js `pct(v, sign)`：两位小数 + '%'；sign=true 时正数带 '+'。
func Pct(v any, sign bool) string {
	x, ok := Num(v)
	if !ok {
		return "-"
	}
	s := ""
	if sign && x > 0 {
		s = "+"
	}
	return s + ToFixed(x, 2) + "%"
}

// Signed2 「今日%」这类**带方向色块**列的文本口径：两位小数、正数带 '+'、**不带 '%'**
// （列名里已经写了 %，值里再写一遍就重复；见 present.TrendColumns 的 td 列 + Sem=heat）。
// 负数走 ToFixed 自带的 '-'，非数给 '-'（与 Pct/F2 一致）。
func Signed2(v any) string {
	x, ok := Num(v)
	if !ok {
		return "-"
	}
	if x > 0 {
		return "+" + ToFixed(x, 2)
	}
	return ToFixed(x, 2)
}

// Wan = app.js `wan(v)`：≥1e8 → 「x.xx亿」，≥1e4 → 「x万」，否则整数。
// 封单金额/流通市值/代表个股那几列都靠它，别在别处另写一份。
func Wan(v any) string {
	n, ok := Num(v)
	if !ok {
		return "-"
	}
	a := math.Abs(n)
	switch {
	case a >= 1e8:
		return ToFixed(n/1e8, 2) + "亿"
	case a >= 1e4:
		return ToFixed(n/1e4, 0) + "万"
	}
	return JSNumber(JSRound(n))
}

// RoundIntStr = phase 表「强度」列的 `String(Math.round(n))`。
func RoundIntStr(v any) string {
	n, ok := Num(v)
	if !ok {
		return "-"
	}
	return JSNumber(JSRound(n))
}

// GroupThousands = JS `Math.round(v).toLocaleString('en-US')`（trend 表的涨/跌家数）。
func GroupThousands(v any) string {
	n, ok := Num(v)
	if !ok {
		return "-"
	}
	i := int64(JSRound(n))
	neg := i < 0
	if neg {
		i = -i
	}
	s := strconv.FormatInt(i, 10)
	var b strings.Builder
	for k, c := range s {
		if k > 0 && (len(s)-k)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// DefFmt = table.js `defFmt(v, col)`：默认单元格文本。
//
//	'' / nil / 缺失 → '-'；数字带 col.dec → toFixed(dec)；|v| ≥ 1e4 → 千分位；
//	其余数字 → String(Math.round(v*100)/100)；字符串原样。
func DefFmt(v any, dec *int) string {
	if v == nil || isUndef(v) {
		return "-"
	}
	if s, ok := v.(string); ok {
		if s == "" {
			return "-"
		}
		return s
	}
	n, ok := Num(v)
	if !ok {
		s := Str(v)
		if s == "" {
			return "-"
		}
		return s
	}
	if dec != nil {
		return ToFixed(n, *dec)
	}
	if math.Abs(n) >= 10000 {
		return GroupThousands(n)
	}
	return JSNumber(JSRound(n*100) / 100)
}
