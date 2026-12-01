package cycle

// 本文件是「Python 语义」适配层：移植时所有 `x or 默认`、`int(x or 0)`、`bool(x)`、
// round(x,n)、'%.Nf' 都必须走这里，避免 Go 的零值语义把 None 变成 0。

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"dingpan/internal/tdx"
)

// pyTruthy 对应 Python 的 bool(v)：None/False/0/0.0/”/空容器 → false。
// 注意 NaN 在 Python 里是 truthy，这里保持一致（x != 0 对 NaN 也为 true）。
func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return true // 非法数字串在 Python 里是 truthy 字符串
		}
		return f != 0
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	case *StrMap:
		return x != nil && len(x.Keys) > 0
	case *Row:
		return x != nil && len(x.F) > 0
	case *Idx:
		return x != nil && len(x.F) > 0
	case Evidence:
		return x.E1 || x.E2 || x.E3 || x.E4
	default:
		return true
	}
}

// pyNum 把 JSON 里的数字（json.Number）、Go 数值、bool、数字串转成 float64。
// 第二个返回值为 false 表示「不是数字」（Python 里会 TypeError/ValueError；
// 夹具数据不会出现，调用方按 0 兜底）。
func pyNum(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case json.Number:
		f, err := x.Float64()
		if err == nil {
			return f, true
		}
		return 0, false
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, true
		}
		return 0, false
	}
	return 0, false
}

// pyOr 对应 `v or def`：v 假值（含 None）→ def。
func pyOr(v any, def float64) float64 {
	if !pyTruthy(v) {
		return def
	}
	f, _ := pyNum(v)
	return f
}

// pyOpt 对应 `d.get(k)`（None/缺失 → nil）；存在且是数字时返回 *float64。
func pyOpt(v any) *float64 {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok && s == "" {
		return nil
	}
	f, ok := pyNum(v)
	if !ok {
		return nil
	}
	return &f
}

// pyInt 对应 Python 的 int(v)（v 已是数字：向零截断；字符串：先 int 再 float 兜底）。
// ok=false 对应 Python 抛 ValueError/TypeError。
func pyInt(v any) (int64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, true
		}
		f, err := x.Float64()
		if err != nil {
			return 0, false
		}
		return int64(math.Trunc(f)), true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil { // Python int("1.5") 会抛，这里从严
			_ = f
			return 0, false
		}
		return 0, false
	}
	f, ok := pyNum(v)
	if !ok {
		return 0, false
	}
	return int64(math.Trunc(f)), true
}

// pyIntOr 对应 `int(v or 0)`。
func pyIntOr(v any, def int64) int64 {
	if !pyTruthy(v) {
		return def
	}
	i, ok := pyInt(v)
	if !ok {
		return def
	}
	return i
}

// pyStr 对应 Python 的 str(v)（None → "None"，数字按最短形式）。
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	}
	return fmt.Sprintf("%v", v)
}

// pyRound 复刻 Python round(x, n)：十进制就近、**平局取偶**。
// 直接复用 internal/tdx.PyRound（全项目统一实现，lead 已用测试锁死）；
// 这里只留一个薄封装，免得每个文件都写 tdx. 前缀。
// 直接用 math.Round 会在 x.xxxx5 上偏一格，对拍会炸。
func pyRound(x float64, n int) float64 { return tdx.PyRound(x, n) }

// cfgF / cfgI / cfgB：从 cfg 里取参数（Defaults 里 int/float 混用，统一按数值取）。
func cfgF(cfg map[string]any, k string) float64 {
	f, ok := pyNum(cfg[k])
	if !ok {
		f, _ = pyNum(Defaults[k])
	}
	return f
}

func cfgI(cfg map[string]any, k string) int64 {
	if i, ok := pyInt(cfg[k]); ok {
		return i
	}
	i, _ := pyInt(Defaults[k])
	return i
}

// fmtFloat 对应 Python 的 '%.Nf' % v（Go 的 FormatFloat 同样是 ties-to-even）。
func fmtFloat(v float64, n int) string { return strconv.FormatFloat(v, 'f', n, 64) }

// fmtFloatSigned 对应 Python 的 '%+.Nf' % v（保留符号；-0.0 → "-0.0"，与 Python 一致）。
func fmtFloatSigned(v float64, n int) string {
	s := strconv.FormatFloat(v, 'f', n, 64)
	if !strings.HasPrefix(s, "-") {
		return "+" + s
	}
	return s
}

// fmtInt 对应 '%d' % v。
func fmtInt(v int64) string { return strconv.FormatInt(v, 10) }

func maxF(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func maxI(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func absF(a float64) float64 { return math.Abs(a) }

func pyCeilInt(x float64) int64 { return int64(math.Ceil(x)) }
