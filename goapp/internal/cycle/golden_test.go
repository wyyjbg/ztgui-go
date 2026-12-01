package cycle

// TestCycleGolden —— 金标准对拍：把 tools/gen_go_golden_cycle.py 产出的夹具按 kind 分派，
// 喂给 Go 实现，再用 goldcmp.RequireEqual 与 Python 的返回值逐节点比较（含中文 reason）。
//
// 夹具：goapp/testdata/golden/cycle.json
//   {"cases":[{"name","kind","input","python"}, ...]}
// kind ∈ classify | index_metrics | strength_of | evidence_of | quality_score |
//        time_decay | identity_scores | attach_pool | phase_table | session_progress

import (
	"bytes"
	"encoding/json"
	"sort"
	"testing"

	"dingpan/internal/goldcmp"
)

// decInto 把夹具里的 input 节点重新编码后按 UseNumber 解码进 Go 类型，
// 保证「数字原样往返」（json.Number），与 Python 侧喂的是同一份字面值。
func decInto(t *testing.T, v any, dst any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("重新编码 input 失败: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		t.Fatalf("解码 input 失败: %v", err)
	}
}

// inputMap 取 input 里的某个字段（map[string]any）。
func inputMap(t *testing.T, c goldcmp.Case, key string) map[string]any {
	t.Helper()
	m, ok := c.Sub(key).(map[string]any)
	if !ok {
		t.Fatalf("%s: %s 不是 object", c.Name, key)
	}
	return m
}

func inputRows(t *testing.T, c goldcmp.Case, in map[string]any, key string) []*Row {
	t.Helper()
	v, ok := in[key]
	if !ok {
		t.Fatalf("%s: input 缺 %s", c.Name, key)
	}
	var out []*Row
	decInto(t, v, &out)
	return out
}

func inputCfg(in map[string]any) map[string]any {
	if v, ok := in["cfg"].(map[string]any); ok {
		return v
	}
	return nil
}

func TestCycleGolden(t *testing.T) {
	cases := goldcmp.Cases(t, "cycle.json")
	if len(cases) == 0 {
		t.Fatal("夹具里没有用例")
	}
	byKind := map[string]int{}
	for _, c := range cases {
		kind := c.Str("kind")
		byKind[kind]++
		golden := c.Sub("python")

		switch kind {
		case "session_progress":
			hm, _ := c.Sub("input").(map[string]any)["hm"].(string)
			got := SessionProgressHM(hm)
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "index_metrics":
			in := inputMap(t, c, "input")
			var bars []Bar
			decInto(t, in["bars"], &bars)
			idx := -1 // Python 默认 idx=-1（注意 0 是真参数，不能按 or 语义吞掉）
			if v, ok := in["idx"]; ok {
				if i, ok2 := pyInt(v); ok2 {
					idx = int(i)
				}
			}
			volWin := 20
			if v, ok := in["vol_win"]; ok {
				if i, ok2 := pyInt(v); ok2 {
					volWin = int(i)
				}
			}
			prog := pyOr(in["progress"], 1.0)
			got := IndexMetrics(bars, idx, volWin, prog)
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "strength_of":
			in := inputMap(t, c, "input")
			idx := NewIdx()
			decInto(t, in["idx"], idx)
			zt := pyIntOr(in["zt_n"], 0)
			lb := pyIntOr(in["lb"], 0)
			got := StrengthOf(idx, zt, lb, in["up"], in["zt_avg"], nil)
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "evidence_of":
			in := inputMap(t, c, "input")
			row := NewRow()
			decInto(t, in["row"], row)
			var prev *Row
			if pv, ok := in["prev"]; ok && pv != nil {
				prev = NewRow()
				decInto(t, pv, prev)
			}
			got := EvidenceOf(row, prev, inputCfg(in))
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "classify":
			in := inputMap(t, c, "input")
			rows := inputRows(t, c, in, "rows")
			got := Classify(rows, inputCfg(in))
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "quality_score":
			in := inputMap(t, c, "input")
			row := NewRow()
			decInto(t, in["row"], row)
			got := QualityScore(row, inputCfg(in))
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "time_decay":
			in := inputMap(t, c, "input")
			got := TimeDecay(in["days"], inputCfg(in))
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "identity_scores":
			in := inputMap(t, c, "input")
			cands := inputRows(t, c, in, "cands")
			mode, _ := in["mode"].(string)
			excl, _ := in["exclude"].(string)
			got := IdentityScores(cands, mode, excl)
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "attach_pool":
			in := inputMap(t, c, "input")
			series := inputRows(t, c, in, "series")
			pool := NewStrMap()
			decInto(t, in["pool_by_date"], pool)
			concept, _ := in["concept"].(string)
			conceptsOf := map[string][]string{}
			decInto(t, in["concepts_of"], &conceptsOf)
			got := AttachPool(series, pool, concept, conceptsOf, nil, in["members"])
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "phase_table":
			in := inputMap(t, c, "input")
			series := inputRows(t, c, in, "series")
			phases := inputRows(t, c, in, "phases")
			got := PhaseTable(series, phases)
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		case "identity_for":
			// cycle_data 的 identity 段（真实 e2e 输入）：obs + 涨停池 + 概念表 + 实时行
			in := inputMap(t, c, "input")
			obs := inputRows(t, c, in, "obs")
			pool := NewStrMap()
			decInto(t, in["pool_by_date"], pool)
			conceptsOf := map[string][]string{}
			decInto(t, in["concepts_of"], &conceptsOf)
			live := []map[string]any{}
			decInto(t, in["live_rows"], &live)
			got := IdentityFor(obs, pool, conceptsOf, live)
			goldcmp.RequireEqual(t, c.Name, golden, goldcmp.Marshal(got))

		default:
			t.Fatalf("%s: 未知 kind %q", c.Name, kind)
		}
	}
	t.Logf("对拍用例 %d 个：%v", len(cases), sortedKinds(byKind))
}

func sortedKinds(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
