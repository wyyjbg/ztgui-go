package cycle

// attach_pool / phase_table —— 对应 sector_cycle.py 的同名函数。
//
// 注意：build_series / trade_days 属于取数层（IO），不在本包（见 cycle.go 顶部说明）。

import (
	"sort"
	"strconv"
)

// pyStrKey 对应 Python 的 str(v)（用于 `d = str(row['date'])` 这类字典键）。
// 整数按十进制原样，浮点按最短形式。
func pyStrKey(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	if i, ok := pyInt(v); ok {
		if f, ok2 := pyNum(v); ok2 && f == float64(i) {
			return strconv.FormatInt(i, 10)
		}
	}
	if f, ok := pyNum(v); ok {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	return pyStr(v)
}

// intMembers 对应 attach_pool 开头那段 try/except：
//
//	try:
//	    members = int(members or 0)      # blocks 里的 count 可能是字符串
//	except (TypeError, ValueError):
//	    members = 0
func intMembers(v any) int64 {
	if !pyTruthy(v) {
		return 0
	}
	i, ok := pyInt(v)
	if !ok {
		return 0
	}
	return i
}

// infoField 读池子条目 / 实时行里的字段，兼容 *StrMap（保序解码）与 map[string]any
// 两种上游形态。
func infoField(v any, key string) any {
	switch x := v.(type) {
	case *StrMap:
		return x.Get(key)
	case map[string]any:
		return x[key]
	case PoolInfo:
		return x[key]
	}
	return nil
}

// AttachPool 对应 attach_pool(series, pool_by_date, concept, concepts_of, prev_pool=None, members=0)：
// 把「当日涨停池」按概念落进序列：zt_n / lb_max / ladder / broken_rate / leader。
//
//	poolByDate: {date: {code: info}}（**必须保序**：leader 的并列 tie-break 依赖 dict 插入顺序）
//	conceptsOf: {code: [概念名,...]}（主概念归属前的原始概念表）
//	prevPool:   Python 里没用到，保留入参以对齐签名
//
// 返回的是**同一个 series**（Python 是原地改 row，这里也一样），调用方拿到的行会被写入
// zt_n/members/zt_density/lb_max/ladder/[leader,leader_lb]/broken_rate。
func AttachPool(series []*Row, poolByDate *StrMap, concept string,
	conceptsOf map[string][]string, prevPool *StrMap, members any) []*Row {
	_ = prevPool
	mem := intMembers(members)

	var prevCodes map[string]bool
	prevSet := false // Python 的 prev_codes = None 与 prev_codes = {} 是两回事

	for _, row := range series {
		d := pyStrKey(row.Get("date"))
		var pool *StrMap
		if v, ok := poolByDate.Get(d).(*StrMap); ok {
			pool = v
		} else if v2, ok2 := poolByDate.Get(d).(map[string]any); ok2 {
			sm := NewStrMap()
			for k, vv := range v2 {
				sm.Set(k, vv)
			}
			pool = sm
		}
		if pool == nil {
			pool = NewStrMap() // `or {}`
		}

		type item struct {
			code string
			lb   int64
			name string
		}
		mine := make([]item, 0, pool.Len())
		for _, code := range pool.Keys {
			hit := false
			for _, cn := range conceptsOf[code] {
				if cn == concept {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
			raw := pool.M[code]
			lbv := pyIntOr(infoField(raw, "lianban"), 0)
			nv := infoField(raw, "name")
			name := ""
			if pyTruthy(nv) {
				name = pyStr(nv)
			}
			mine = append(mine, item{code: code, lb: lbv, name: name})
		}

		row.Set("zt_n", len(mine))
		row.Set("members", mem)
		if mem != 0 {
			row.Set("zt_density", 100.0*float64(len(mine))/float64(mem))
		} else {
			row.Set("zt_density", nil)
		}
		lbm := int64(0)
		for _, m := range mine {
			if m.lb > lbm {
				lbm = m.lb
			}
		}
		row.Set("lb_max", lbm)

		ladder := map[string]int64{}
		for _, m := range mine {
			k := strconv.FormatInt(m.lb, 10)
			ladder[k]++
		}
		row.Set("ladder", ladder)

		if len(mine) > 0 {
			sorted := make([]item, len(mine))
			copy(sorted, mine)
			// key=lambda kv: (-lianban, name)，Python 的 sorted 是稳定排序
			sort.SliceStable(sorted, func(a, b int) bool {
				if sorted[a].lb != sorted[b].lb {
					return sorted[a].lb > sorted[b].lb
				}
				return sorted[a].name < sorted[b].name
			})
			row.Set("leader", sorted[0].code)
			row.Set("leader_lb", sorted[0].lb)
		}

		codes := make(map[string]bool, len(mine))
		for _, m := range mine {
			codes[m.code] = true
		}
		if prevSet && len(prevCodes) > 0 {
			missed := 0
			for k := range prevCodes {
				if !codes[k] {
					missed++
				}
			}
			row.Set("broken_rate", 100.0*float64(missed)/float64(len(prevCodes)))
		} else {
			row.Set("broken_rate", nil)
		}
		prevCodes = codes
		prevSet = true
	}
	return series
}

// PhaseTable 对应 phase_table(series, phases)：把相位结果与日度指标拼成一张可打印的表。
func PhaseTable(series []*Row, phases []*Row) []*Row {
	pmap := map[string]*Row{}
	for _, p := range phases {
		pmap[pyStrKey(p.Get("date"))] = p // 同 date 后者覆盖前者（Python dict 推导同语义）
	}
	out := make([]*Row, 0, len(series))
	for _, row := range series {
		p := pmap[pyStrKey(row.Get("date"))]
		if !pyTruthy(p) {
			p = NewRow() // `or {}`
		}
		idx := row.Idx()

		getOr := func(r *Row, k string, def any) any {
			if r.Has(k) {
				return r.Get(k)
			}
			return def
		}
		n := NewRow()
		n.Set("date", row.Get("date"))
		n.Set("phase", getOr(p, "phase", "S0"))
		n.Set("strength", getOr(p, "strength", nil))
		n.Set("days_in_phase", getOr(p, "days_in_phase", nil))
		n.Set("members", getOr(p, "members", nil))
		n.Set("zt_density", getOr(p, "zt_density", nil))
		n.Set("divergent", getOr(p, "divergent", nil))
		n.Set("provisional", getOr(p, "provisional", false))
		n.Set("reason", getOr(p, "reason", ""))
		n.Set("zt_n", getOr(row, "zt_n", 0))
		n.Set("lb_max", getOr(row, "lb_max", 0))
		n.Set("broken", getOr(row, "broken_rate", nil))
		n.Set("chg", idx.Get("chg"))
		n.Set("chg5", idx.Get("chg5"))
		n.Set("up_ratio", idx.Get("up_ratio"))
		n.Set("vol_ratio", idx.Get("vol_ratio"))
		n.Set("dd5", idx.Get("dd5"))
		n.Set("leader", getOr(row, "leader", ""))
		n.Set("leader_lb", getOr(row, "leader_lb", 0))
		out = append(out, n)
	}
	return out
}
