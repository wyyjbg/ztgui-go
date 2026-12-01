package cycle

// 辨识度：rank-1 计数模型（「在稀缺维度上排第一」，不是加权平均）。
// 对应 sector_cycle.py 的 _rank1 / identity_scores。

import "sort"

// Identity 是 identity_scores 的一行输出（code/name/score/dims/text）。
type Identity struct {
	Code  any      `json:"code"`
	Name  any      `json:"name"`
	Score float64  `json:"score"`
	Dims  []string `json:"dims"`
	Text  string   `json:"text"`
}

// rank1 对应 _rank1(cands, key, reverse=True)：返回排第一的那些 code（允许并列）。
// 支持数值与字符串（如 '09:31'）。
//
// 语义细节（照搬 Python）：
//   - 先过滤掉值为 None 与 ” 的候选（`c.get(key) not in (None, ”)`，注意 0 不会被过滤）；
//   - **按第一个存活值的类型**决定走字符串比较还是数值比较（Python 就是 isinstance(vals[0][0], str)）；
//   - 数值并列的判据是 abs(v-best) < 1e-9；字符串并列是 v == best。
func rank1(cands []*Row, key string, reverse bool) map[string]bool {
	type entry struct {
		v    any
		code string
	}
	vals := make([]entry, 0, len(cands))
	for _, c := range cands {
		v := c.Get(key)
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok && s == "" {
			continue
		}
		vals = append(vals, entry{v: v, code: pyStr(c.Get("code"))})
	}
	if len(vals) == 0 {
		return map[string]bool{}
	}
	if _, isStr := vals[0].v.(string); isStr {
		best := pyStr(vals[0].v)
		for _, e := range vals[1:] {
			s := pyStr(e.v)
			if (reverse && s > best) || (!reverse && s < best) {
				best = s
			}
		}
		out := map[string]bool{}
		for _, e := range vals {
			if pyStr(e.v) == best {
				out[e.code] = true
			}
		}
		return out
	}
	best, _ := pyNum(vals[0].v)
	for _, e := range vals[1:] {
		f, _ := pyNum(e.v)
		if (reverse && f > best) || (!reverse && f < best) {
			best = f
		}
	}
	out := map[string]bool{}
	for _, e := range vals {
		f, _ := pyNum(e.v)
		if absF(f-best) < 1e-9 {
			out[e.code] = true
		}
	}
	return out
}

// IdentityScores 对应 identity_scores(cands, mode='leader2', exclude=”)：
// 给一组（同一板块的）候选股打辨识度分，返回按分数降序的列表。
//
// cands: [{code,name,lb,first_seal,seal_ratio,big_net_ratio,low_beat,attr_unique,
//
//	mem_cnt,pure_cnt,main_conf}, ...]
//
// 排序用 stable（Python 的 sort 是稳定的，分数并列时保持 pool 原顺序）。
func IdentityScores(cands []*Row, mode string, exclude string) []*Identity {
	if len(cands) == 0 {
		return []*Identity{} // Python 返回 []（不是 None）；Go 的 nil slice 会被编码成 null
	}
	pool := make([]*Row, 0, len(cands))
	for _, c := range cands {
		if pyStr(c.Get("code")) != exclude {
			pool = append(pool, c)
		}
	}
	if len(pool) == 0 { // `[c for ...] or list(cands)`
		pool = append(pool, cands...)
	}
	boost := IDModeBoost[mode]

	hits := map[string]map[string]bool{}

	// 身位：板块内最高板，并列取最早封
	lbMax := int64(0)
	{
		first := true
		for _, c := range pool {
			v := pyIntOr(c.Get("lb"), 0)
			if first || v > lbMax {
				lbMax = v
				first = false
			}
		}
	}
	hits["身位"] = map[string]bool{}
	var same []*Row
	for _, c := range pool {
		if pyIntOr(c.Get("lb"), 0) == lbMax {
			same = append(same, c)
		}
	}
	if len(same) > 0 {
		firstSeal := func(c *Row) string {
			v := c.Get("first_seal")
			if pyTruthy(v) {
				return pyStr(v)
			}
			return "99:99"
		}
		fs := firstSeal(same[0])
		for _, c := range same[1:] {
			if s := firstSeal(c); s < fs {
				fs = s
			}
		}
		for _, c := range same {
			if firstSeal(c) == fs {
				hits["身位"][pyStr(c.Get("code"))] = true
			}
		}
	}
	hits["时间"] = rank1(pool, "first_seal", false) // 字符串越小越早
	hits["资金"] = setUnion(rank1(pool, "seal_ratio", true), rank1(pool, "big_net_ratio", true))
	hits["属性"] = map[string]bool{}
	for _, c := range pool {
		if pyTruthy(c.Get("attr_unique")) {
			hits["属性"][pyStr(c.Get("code"))] = true
		}
	}
	hits["记忆"] = rank1(pool, "mem_cnt", true)
	hits["抗跌"] = rank1(pool, "low_beat", true)
	hits["纯正"] = rank1(pool, "main_conf", true)

	out := make([]*Identity, 0, len(pool))
	for _, c := range pool {
		code := pyStr(c.Get("code"))
		score := 0.0
		dims := []string{}
		for _, d := range IDDims {
			if hits[d.Name][code] {
				b := 1.0
				if v, ok := boost[d.Name]; ok {
					b = v
				}
				score += 10.0 * d.Weight * b
				dims = append(dims, d.Name)
			}
		}
		name := c.Get("name")
		if !pyTruthy(name) {
			name = ""
		}
		text := ""
		for i, d := range dims {
			if i > 0 {
				text += "、"
			}
			text += d
		}
		if text == "" {
			text = "-"
		}
		out = append(out, &Identity{
			Code:  c.Get("code"),
			Name:  name,
			Score: pyRound(score, 1),
			Dims:  dims,
			Text:  text,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

func setUnion(a, b map[string]bool) map[string]bool {
	out := make(map[string]bool, len(a)+len(b))
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}
