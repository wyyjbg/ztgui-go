package cycle

// 行/列的数据结构。
//
// Python 侧这些「行」都是 dict，键名前端与 Python 都用同一套（date/idx/zt_n/lb_max/
// broken_rate/zt_density/members/provisional/ladder/leader/leader_lb/strength/
// days_in_phase/evidence/reason/prev/divergent…）。为了让 JSON 输出与 Python **逐键一致**
// （包括「键缺失」与「值为 null」的区别，例如 attach_pool 只在有涨停时才写 leader），
// 这里用 struct + map 混合：
//   - Row / Idx 是包着 map[string]any 的 struct，JSON 与 Python dict 完全对齐；
//   - 业务代码通过下面这些**类型化访问器**（Date/Idx/ZtN/LbMax/BrokenRate/ZtDensity/
//     Members/Provisional/Leader/LeaderLb/Ladder/…）读值，语义等同 Python 的 .get(...)。

import (
	"bytes"
	"encoding/json"
	"errors"
)

// errNotObject：JSON 里期望 object 却拿到别的东西。
var errNotObject = errors.New("cycle: 期望 JSON object")

// Row 是「一个日度指标行」或「classify/phase_table 的一行输出」。
type Row struct {
	F map[string]any
}

// NewRow 建一个空行（等价 Python 的 {}）。
func NewRow() *Row { return &Row{F: map[string]any{}} }

// AsRow 把 map 包成 Row（nil → 空行）。
func AsRow(m map[string]any) *Row {
	if m == nil {
		return NewRow()
	}
	return &Row{F: m}
}

// Get 对应 row.get(key)：缺失或 null 都返回 nil。
func (r *Row) Get(key string) any {
	if r == nil || r.F == nil {
		return nil
	}
	return r.F[key]
}

// Has 对应 `key in row`。
func (r *Row) Has(key string) bool {
	if r == nil || r.F == nil {
		return false
	}
	_, ok := r.F[key]
	return ok
}

// Set 对应 row[key] = v。
func (r *Row) Set(key string, v any) {
	if r.F == nil {
		r.F = map[string]any{}
	}
	r.F[key] = v
}

// Empty 对应 Python 的 `not row`（空 dict 是假值）。
func (r *Row) Empty() bool { return r == nil || len(r.F) == 0 }

// Map 返回底层 map（供测试/上层直接序列化）。
func (r *Row) Map() map[string]any {
	if r == nil {
		return nil
	}
	return r.F
}

func (r *Row) MarshalJSON() ([]byte, error) {
	if r == nil || r.F == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(r.F)
}

func (r *Row) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return err
	}
	if m == nil {
		m = map[string]any{}
	}
	r.F = m
	return nil
}

// ---- 类型化访问器（语义 = Python 的 int(row.get(...) or 0) 等）----

// Date 对应 row.get('date')（原样返回，可能是 json.Number / nil）。
func (r *Row) Date() any { return r.Get("date") }

// DateInt 对应 int(row['date'])；缺失或非法 → ok=false。
func (r *Row) DateInt() (int64, bool) { return pyInt(r.Get("date")) }

// Idx 对应 `row.get('idx') or {}`：永远返回非 nil（空 = Python 的 {}）。
func (r *Row) Idx() *Idx {
	v := r.Get("idx")
	switch x := v.(type) {
	case *Idx:
		if x == nil {
			return NewIdx()
		}
		return x
	case map[string]any:
		return &Idx{F: x}
	}
	return NewIdx()
}

// ZtN 对应 `int(r.get('zt_n') or 0)`。
func (r *Row) ZtN() int64 { return pyIntOr(r.Get("zt_n"), 0) }

// LbMax 对应 `int(r.get('lb_max') or 0)`。
func (r *Row) LbMax() int64 { return pyIntOr(r.Get("lb_max"), 0) }

// BrokenRate 对应 `r.get('broken_rate')`（缺失/None → nil）。
func (r *Row) BrokenRate() *float64 { return pyOpt(r.Get("broken_rate")) }

// ZtDensity 对应 `r.get('zt_density')`（缺失/None → nil）。
func (r *Row) ZtDensity() *float64 { return pyOpt(r.Get("zt_density")) }

// Provisional 对应 `bool(r.get('provisional'))`。
func (r *Row) Provisional() bool { return pyTruthy(r.Get("provisional")) }

// Leader 对应 `row.get('leader')`。
func (r *Row) Leader() any { return r.Get("leader") }

// LeaderLb 对应 `int(row.get('leader_lb') or 0)`。
func (r *Row) LeaderLb() int64 { return pyIntOr(r.Get("leader_lb"), 0) }

// Ladder 对应 `row.get('ladder') or {}`：键是连板数的十进制字符串。
func (r *Row) Ladder() map[string]int64 {
	v, ok := r.Get("ladder").(map[string]any)
	if !ok {
		return map[string]int64{}
	}
	out := make(map[string]int64, len(v))
	for k, x := range v {
		out[k] = pyIntOr(x, 0)
	}
	return out
}

// Code / Name：identity 候选行的常用键。
func (r *Row) Code() any { return r.Get("code") }

// ---- Idx：板块指数日 K 的强度指标（index_metrics 的产物）----

// Idx 包着 index_metrics 返回的 dict（close/chg/chg5/ma5/ma10/ma20/above5/above10/
// above20/vol_ratio/up_ratio/dd5/hi5/amount）。
type Idx struct {
	F map[string]any
}

func NewIdx() *Idx { return &Idx{F: map[string]any{}} }

func (x *Idx) Get(key string) any {
	if x == nil || x.F == nil {
		return nil
	}
	return x.F[key]
}

func (x *Idx) Has(key string) bool {
	if x == nil || x.F == nil {
		return false
	}
	_, ok := x.F[key]
	return ok
}

func (x *Idx) Set(key string, v any) {
	if x.F == nil {
		x.F = map[string]any{}
	}
	x.F[key] = v
}

// Opt 对应 `idx.get(key)` 且按可空数值读（None/缺失 → nil）。
func (x *Idx) Opt(key string) *float64 { return pyOpt(x.Get(key)) }

// NumOr 对应 `idx.get(key) or def`。
func (x *Idx) NumOr(key string, def float64) float64 { return pyOr(x.Get(key), def) }

func (x *Idx) MarshalJSON() ([]byte, error) {
	if x == nil || x.F == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(x.F)
}

func (x *Idx) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return err
	}
	if m == nil {
		m = map[string]any{}
	}
	x.F = m
	return nil
}

// ---- Bar：板块指数日 K 的一根（index_metrics 的输入）----

// Bar 只用到 Python 版真正读的字段：b['c']、b['h']（未被使用）、b.get('a')、
// b.get('up')、b.get('down')。其余字段（d/o/l/v/net）忽略不回写，所以对拍不受影响。
type Bar struct {
	D    json.Number `json:"d"`
	O    json.Number `json:"o"`
	H    float64     `json:"h"`
	L    json.Number `json:"l"`
	C    float64     `json:"c"`
	V    json.Number `json:"v"`
	A    float64     `json:"a"`
	Up   *float64    `json:"up"`
	Down *float64    `json:"down"`
}

// ---- StrMap：必须保留插入顺序的 dict（涨停池 pool_by_date[date]）----

// StrMap 是「有序 map」：attach_pool 里 leader 的并列 tie-break 依赖 dict 插入顺序
// （Python 的 sorted 是稳定排序），Go 的原生 map 会打乱顺序，所以自己维护 Keys。
type StrMap struct {
	Keys []string
	M    map[string]any
}

func NewStrMap() *StrMap { return &StrMap{M: map[string]any{}} }

func (s *StrMap) Get(key string) any {
	if s == nil || s.M == nil {
		return nil
	}
	return s.M[key]
}

func (s *StrMap) Len() int {
	if s == nil {
		return 0
	}
	return len(s.Keys)
}

func (s *StrMap) Set(key string, v any) {
	if s.M == nil {
		s.M = map[string]any{}
	}
	if _, ok := s.M[key]; !ok {
		s.Keys = append(s.Keys, key)
	}
	s.M[key] = v
}

func (s *StrMap) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range s.Keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		vb, err := json.Marshal(s.M[k])
		if err != nil {
			return nil, err
		}
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (s *StrMap) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return errNotObject
	}
	s.Keys = s.Keys[:0]
	if s.M == nil {
		s.M = map[string]any{}
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		k, ok := kt.(string)
		if !ok {
			return errNotObject
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		s.Set(k, decodeOrderedValue(raw))
	}
	if _, err := dec.Token(); err != nil { // 吃掉 '}'
		return err
	}
	return nil
}

// decodeOrderedValue：嵌套的 object 也解成 *StrMap（保住插入顺序），其余按 UseNumber 解。
// 涨停池 pool_by_date[date] 的 code 顺序就靠这个保住 —— attach_pool 的 leader
// 并列 tie-break 依赖它（Python 的 sorted 是稳定排序）。
func decodeOrderedValue(raw []byte) any {
	if len(raw) > 0 && raw[0] == '{' {
		sm := NewStrMap()
		if err := json.Unmarshal(raw, sm); err == nil {
			return sm
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	return v
}
