// Package goldcmp 是 Python ↔ Go 对拍的公共工具。
//
// 规则（全项目统一，别各自造轮子）：
//   - 金标准文件放在 testdata/golden/*.json，由 tools/gen_go_golden.py 之类脚本产出；
//   - Go 侧把「计算结果」序列化成 JSON 再解码成 any，然后和金标准逐节点比较；
//   - 数字：绝对误差 <= 1e-9 或相对误差 <= 1e-9 视为相等（Python round 与 Go 格式化差异兜底）；
//   - 字符串必须完全相等；数组长度与顺序必须完全相等；
//   - Go 的 json 编码把 int64/float64 都写成数字，Python 的 int 解码成 float64，所以不区分整浮。
package goldcmp

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Dir 返回 testdata/golden 的绝对路径（从测试的工作目录向上找）。
func Dir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for i := 0; i < 8; i++ {
		p := filepath.Join(dir, "testdata", "golden")
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Join("testdata", "golden")
}

// Load 读取一个 golden JSON 文件。
func Load(t *testing.T, name string) any {
	t.Helper()
	path := name
	if !filepath.IsAbs(path) {
		if _, err := os.Stat(path); err != nil {
			path = filepath.Join(Dir(t), name)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 golden 失败 %s: %v", path, err)
	}
	var v any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("解析 golden 失败 %s: %v", path, err)
	}
	return v
}

// Path 返回 golden 文件的绝对路径（存在才返回）。
func Path(t *testing.T, name string) string {
	t.Helper()
	p := name
	if !filepath.IsAbs(p) {
		if _, err := os.Stat(p); err != nil {
			p = filepath.Join(Dir(t), name)
		}
	}
	return p
}

// Marshal 把任意 Go 值转成 JSON 再解码成 any，供 Diff 使用。
func Marshal(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("<marshal error: %v>", err)
	}
	var out any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return fmt.Sprintf("<decode error: %v>", err)
	}
	return out
}

// Diff 递归比较，返回差异描述（最多 40 条，避免刷屏）。
func Diff(golden, got any) []string {
	var out []string
	diff("", golden, got, &out)
	return out
}

const maxDiff = 40

func add(out *[]string, s string) {
	if len(*out) < maxDiff {
		*out = append(*out, s)
	}
}

func num(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case nil:
		return 0, false
	}
	return 0, false
}

func diff(path string, a, b any, out *[]string) {
	if *out != nil && len(*out) >= maxDiff {
		return
	}
	// null / 缺失
	if a == nil || b == nil {
		if a != b {
			add(out, fmt.Sprintf("%s: golden=%v got=%v", pathOr(path), a, b))
		}
		return
	}
	switch av := a.(type) {
	case map[string]any:
		bm, ok := b.(map[string]any)
		if !ok {
			add(out, fmt.Sprintf("%s: 类型不同 golden=object got=%T", pathOr(path), b))
			return
		}
		keys := make([]string, 0, len(av)+len(bm))
		seen := map[string]bool{}
		for k := range av {
			keys = append(keys, k)
			seen[k] = true
		}
		for k := range bm {
			if !seen[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			avv, oka := av[k]
			bvv, okb := bm[k]
			if !oka {
				add(out, fmt.Sprintf("%s.%s: golden 缺少该键（got 多出）=%v", pathOr(path), k, bvv))
				continue
			}
			if !okb {
				add(out, fmt.Sprintf("%s.%s: got 缺少该键（golden 有）=%v", pathOr(path), k, avv))
				continue
			}
			diff(joinPath(path, k), avv, bvv, out)
		}
	case []any:
		bl, ok := b.([]any)
		if !ok {
			add(out, fmt.Sprintf("%s: 类型不同 golden=array got=%T", pathOr(path), b))
			return
		}
		if len(av) != len(bl) {
			add(out, fmt.Sprintf("%s: 长度不同 golden=%d got=%d", pathOr(path), len(av), len(bl)))
			return
		}
		for i := range av {
			diff(fmt.Sprintf("%s[%d]", pathOr(path), i), av[i], bl[i], out)
		}
	default:
		// 数字
		an, aok := num(a)
		bn, bok := num(b)
		if aok && bok {
			if an == bn {
				return
			}
			if math.IsNaN(an) && math.IsNaN(bn) {
				return
			}
			d := math.Abs(an - bn)
			rel := d / math.Max(1.0, math.Abs(an))
			if d <= 1e-9 || rel <= 1e-9 {
				return
			}
			add(out, fmt.Sprintf("%s: golden=%v got=%v (Δ=%.10g)", pathOr(path), a, b, d))
			return
		}
		// 布尔 / 字符串
		if fmt.Sprintf("%v", a) != fmt.Sprintf("%v", b) {
			add(out, fmt.Sprintf("%s: golden=%q got=%q", pathOr(path), a, b))
		}
	}
}

func pathOr(p string) string {
	if p == "" {
		return "$"
	}
	return p
}

func joinPath(p, k string) string {
	if p == "" {
		return k
	}
	return p + "." + k
}

// RequireEqual 断言无差异，失败时打印前 N 条。
func RequireEqual(t *testing.T, label string, golden, got any) {
	t.Helper()
	d := Diff(golden, got)
	if len(d) > 0 {
		t.Errorf("%s: 对拍失败 %d 处（最多显示 %d）\n  %s",
			label, len(d), maxDiff, strings.Join(d, "\n  "))
	}
}

// Case 是 {"cases":[{...}]} 形式的夹具条目。
type Case struct {
	Name string
	Raw  map[string]any
}

// Cases 读取 {"cases":[...]} 夹具。
func Cases(t *testing.T, name string) []Case {
	t.Helper()
	v := Load(t, name)
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s: 顶层不是 object", name)
	}
	list, ok := m["cases"].([]any)
	if !ok {
		t.Fatalf("%s: 缺少 cases 数组", name)
	}
	out := make([]Case, 0, len(list))
	for i, it := range list {
		mm, ok := it.(map[string]any)
		if !ok {
			t.Fatalf("%s: cases[%d] 不是 object", name, i)
		}
		nm, _ := mm["name"].(string)
		if nm == "" {
			nm = fmt.Sprintf("case%d", i)
		}
		out = append(out, Case{Name: nm, Raw: mm})
	}
	return out
}

// Str 安全取字符串字段。
func (c Case) Str(key string) string {
	s, _ := c.Raw[key].(string)
	return s
}

// Sub 安全取子节点。
func (c Case) Sub(key string) any { return c.Raw[key] }
