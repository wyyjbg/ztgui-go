package cycle

// e2e_test.go —— 端到端对拍（全离线，不联网）。
//
// 主力用例 TestCycleE2EFull：吃 lead 用 tools/gen_go_golden_e2e.py 现跑现生成的
// **同源**金标准 testdata/golden/e2e_full_20261113.json：
//
//	inputs = {date, days, temp_days, dates[], gn{}, concepts_of{}, pool{}, bars{},
//	          live_rows[], names{}}   ← 交易日历 / 概念表 / 涨停池 / 板块指数日K(含 up/down)
//	        out    = {date, days, rows[], obs[], identity{}, temp[], avg[]}  ← Python cycle_data 的返回
//
// 五个桩（fullPool/fullConcepts/fullKline/fullLive/fullAvg）**只吃 inputs**，
// 不再读 bars_cache / block_trend_cache，保证 Python 与 Go 拿到的是同一份输入；
// Today = inputs.date、Progress = 1.0 钉死（provisional 与盘中量比折算不随执行时刻漂）。
// 对拍 rows/obs/identity/temp/avg 五段 + date/days，全部 RequireEqual，不 SKIP。
//
// 第二个用例 TestCycleE2EStaleGoldenRows：对旧的 output/cycle_20261113.json 快照
// （15:32 那一轮，只有 date/rows/identity）做**行序与计数**回归 —— 它的 identity 与
// e2e_state(16:03)/cache_pool_bars(16:20) 不同源，所以那一段不在这里断言
// （已验证：连 Python 自己用那两份缓存也复现不出它的 identity）。

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"dingpan/internal/goldcmp"
)

// loadJSON 读一个 golden 文件并按 UseNumber 解码（对象字段用 StrMap 时保序）。
func loadJSON(t *testing.T, name string, dst any) {
	t.Helper()
	raw, err := os.ReadFile(goldcmp.Path(t, name))
	if err != nil {
		t.Fatalf("读 %s: %v", name, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		t.Fatalf("解 %s: %v", name, err)
	}
}

// ---- 同源夹具的五个离线桩 ----

type fullFixture struct {
	Meta struct {
		GeneratedAt string `json:"generated_at"`
		Concepts    int    `json:"concepts"`
		PoolDates   int    `json:"pool_dates"`
		Rows        int    `json:"rows"`
		Obs         int    `json:"obs"`
	} `json:"meta"`
	Inputs struct {
		Date       json.Number      `json:"date"`
		Days       int              `json:"days"`
		TempDays   int              `json:"temp_days"`
		Dates      []json.Number    `json:"dates"`
		Gn         *StrMap          `json:"gn"` // 顺序 = Python dict 插入序
		ConceptsOf map[string][]any `json:"concepts_of"`
		Pool       *StrMap          `json:"pool"` // 值也是 *StrMap（保序）
		Bars       map[string][]Bar `json:"bars"`
		LiveRows   []map[string]any `json:"live_rows"`
		Names      *StrMap          `json:"names"`
		AvgBars    []map[string]any `json:"avg_bars"` // 可选：880003 原始日K
	} `json:"inputs"`
	Out struct {
		Date     string                                 `json:"date"`
		Days     int                                    `json:"days"`
		Rows     []map[string]any                       `json:"rows"`
		Obs      []map[string]any                       `json:"obs"`
		Identity map[string]map[string][]map[string]any `json:"identity"`
		Temp     []map[string]any                       `json:"temp"`
		Avg      []map[string]any                       `json:"avg"`
	} `json:"out"`
}

// fullPool：PoolSource（交易日历 + 涨停池）。
type fullPool struct {
	dates []string
	pool  PoolByDate
}

func (s *fullPool) Calendar(count int) []string {
	if count <= 0 || count > len(s.dates) {
		count = len(s.dates)
	}
	return s.dates[len(s.dates)-count:]
}

func (s *fullPool) PoolBars(dates []string, cnt int, wait bool) (PoolByDate, bool) {
	out := NewStrMap()
	for _, d := range dates {
		if v := s.pool.Get(d); v != nil {
			out.Set(d, v)
		}
	}
	return out, true
}

// fullConcepts：ConceptSource（gn 顺序就是 Python 的插入序）。
type fullConcepts struct {
	names   []string
	gn      *StrMap
	gmap    map[string][]string
	members map[string]any
}

func (s *fullConcepts) Names() []string              { return s.names }
func (s *fullConcepts) Members(n string) any         { return s.members[n] }
func (s *fullConcepts) ConceptsOf(c string) []string { return s.gmap[c] }
func (s *fullConcepts) IndexOf(n string) string {
	return pyStr(infoField(s.gn.M[n], "index"))
}

// fullKline：KlineSource（板块指数日K，含 up/down；按 block_kline 的 bars[-days:] 口径裁）。
type fullKline struct{ bars map[string][]Bar }

func (s *fullKline) BlockKline(concept string, days int) []Bar {
	bb := s.bars[concept]
	if len(bb) > days {
		bb = bb[len(bb)-days:]
	}
	return bb
}

// fullLive：LiveSource（rows_for_output 口径 + name_of）。
type fullLive struct {
	rows  []map[string]any
	names map[string]string
}

func (s *fullLive) LiveRows() []map[string]any   { return s.rows }
func (s *fullLive) StockName(code string) string { return s.names[code] }

// fullAvg：AvgSource（880003 日K；夹具没给就不注入）。
type fullAvg struct{ raw []map[string]any }

func (s *fullAvg) AvgBars(count int) []map[string]any { return s.raw }

// TestCycleE2EFull —— cycle_data 全链路硬对拍：date/days + rows/obs/identity/temp/avg。
func TestCycleE2EFull(t *testing.T) {
	name := "e2e_full_20261113.json"
	if _, err := os.Stat(goldcmp.Path(t, name)); err != nil {
		t.Fatalf("缺金标准 %s（由 tools/gen_go_golden_e2e.py 生成）", name)
	}
	var f fullFixture
	loadJSON(t, name, &f)
	if f.Inputs.Pool == nil || f.Inputs.Gn == nil || len(f.Inputs.Bars) == 0 {
		t.Fatalf("夹具 inputs 不完整：pool=%v gn=%v bars=%d",
			f.Inputs.Pool != nil, f.Inputs.Gn != nil, len(f.Inputs.Bars))
	}

	dates := make([]string, 0, len(f.Inputs.Dates))
	for _, d := range f.Inputs.Dates {
		dates = append(dates, d.String())
	}
	names := make([]string, 0, f.Inputs.Gn.Len())
	members := map[string]any{}
	for _, n := range f.Inputs.Gn.Keys {
		names = append(names, n)
		members[n] = infoField(f.Inputs.Gn.M[n], "count")
	}
	gmap := map[string][]string{}
	for c, v := range f.Inputs.ConceptsOf {
		list := make([]string, 0, len(v))
		for _, x := range v {
			list = append(list, pyStr(x))
		}
		gmap[c] = list
	}

	// 名字表（m.name_of 的口径）：夹具的 inputs.names 是空的，但池子里每条都带 name，
	// 而 rows 里的 leader 必然来自池子（attach_pool 的 mine ⊆ pool）→ 从池子补出来。
	nm := map[string]string{}
	for _, dk := range f.Inputs.Pool.Keys {
		pd, _ := f.Inputs.Pool.M[dk].(*StrMap)
		if pd == nil {
			continue
		}
		for _, c := range pd.Keys {
			if v := infoField(pd.M[c], "name"); pyTruthy(v) && nm[c] == "" {
				nm[c] = pyStr(v)
			}
		}
	}
	if f.Inputs.Names != nil {
		for _, c := range f.Inputs.Names.Keys {
			if v := f.Inputs.Names.M[c]; pyTruthy(v) {
				nm[c] = pyStr(v)
			}
		}
	}

	one := 1.0
	if f.Inputs.AvgBars == nil {
		t.Fatalf("夹具缺 inputs.avg_bars（880003 原始日K）：avg 段必须硬对拍，不许降级")
	}
	deps := &Deps{
		Pool:     &fullPool{dates: dates, pool: f.Inputs.Pool},
		Kline:    &fullKline{bars: f.Inputs.Bars},
		Concepts: &fullConcepts{names: names, gn: f.Inputs.Gn, gmap: gmap, members: members},
		Live:     &fullLive{rows: f.Inputs.LiveRows, names: nm},
		Avg:      &fullAvg{raw: f.Inputs.AvgBars},
	}

	res := CycleData(deps, Options{Days: f.Inputs.Days, TempDays: f.Inputs.TempDays,
		AllConcepts: true, Today: f.Inputs.Date.String(), Progress: &one})
	if res.Err != "" {
		t.Fatalf("CycleData 失败: %s", res.Err)
	}
	if res.Date != f.Out.Date || res.Days != f.Out.Days {
		t.Errorf("date/days：got %s/%d golden %s/%d", res.Date, res.Days, f.Out.Date, f.Out.Days)
	}

	goldcmp.RequireEqual(t, "rows", goldcmp.Marshal(f.Out.Rows), goldcmp.Marshal(res.Rows))
	goldcmp.RequireEqual(t, "obs", goldcmp.Marshal(f.Out.Obs), goldcmp.Marshal(res.Obs))
	goldcmp.RequireEqual(t, "identity", goldcmp.Marshal(f.Out.Identity),
		goldcmp.Marshal(res.Identity))
	goldcmp.RequireEqual(t, "temp", goldcmp.Marshal(f.Out.Temp), goldcmp.Marshal(res.Temp))
	goldcmp.RequireEqual(t, "avg", goldcmp.Marshal(f.Out.Avg), goldcmp.Marshal(res.Avg))

	// meta 自洽性（顺便把 lead 给的验收数字钉在这里）
	cnt := map[string]int{}
	div := 0
	for _, r := range res.Rows {
		cnt[phaseOf(r)]++
		if pyTruthy(r.Get("divergent")) {
			div++
		}
	}
	if f.Meta.Rows > 0 && len(res.Rows) != f.Meta.Rows {
		t.Errorf("rows=%d，meta.rows=%d", len(res.Rows), f.Meta.Rows)
	}
	if f.Meta.Obs > 0 && len(res.Obs) != f.Meta.Obs {
		t.Errorf("obs=%d，meta.obs=%d", len(res.Obs), f.Meta.Obs)
	}
	t.Logf("rows=%d obs=%d identity=%d temp=%d avg=%d 相位=%v 背离=%d 温度末点=%v %q",
		len(res.Rows), len(res.Obs), len(res.Identity), len(res.Temp), len(res.Avg),
		cnt, div, res.Temp[len(res.Temp)-1].Get("temp"),
		res.Temp[len(res.Temp)-1].Get("label"))
}

// TestCycleE2EStaleGoldenRows —— 旧快照（output/cycle_20261113.json 的拷贝）的
// 行序 / 计数回归：这份只有 date/rows/identity，没有同源输入，所以只校
// 「我的 SortRows/obs/计数口径能复现 Python 排好的 264 行」。
func TestCycleE2EStaleGoldenRows(t *testing.T) {
	const name = "e2e_cycle_20261113.json"
	if _, err := os.Stat(goldcmp.Path(t, name)); err != nil {
		t.Skipf("没有旧快照 %s（不影响主对拍）", name)
	}
	var gold struct {
		Date string `json:"date"`
		Rows []*Row `json:"rows"`
	}
	loadJSON(t, name, &gold)
	if len(gold.Rows) != 264 || gold.Date != "20261113" {
		t.Fatalf("旧快照不对：date=%s rows=%d", gold.Date, len(gold.Rows))
	}
	cnt := map[string]int{}
	div := 0
	for _, r := range gold.Rows {
		cnt[phaseOf(r)]++
		if pyTruthy(r.Get("divergent")) {
			div++
		}
	}
	for ph, want := range map[string]int{"S0": 219, "S2": 9, "S9": 36, "S3": 0} {
		if got := cnt[ph]; got != want {
			t.Errorf("相位 %s 计数 = %d，期望 %d（全部 %v）", ph, got, want, cnt)
		}
	}
	if div < 24 || div > 25 {
		t.Errorf("背离个数 = %d，期望 24~25", div)
	}
	// Python 已经排好序：我的 SortRows 必须原样保持（顺序 + 同分并列都一致）
	before := make([]string, len(gold.Rows))
	for i, r := range gold.Rows {
		before[i] = pyStr(r.Get("concept")) + "|" + phaseOf(r) + "|" + pyStr(r.Get("strength"))
	}
	SortRows(gold.Rows)
	for i, r := range gold.Rows {
		if got := pyStr(r.Get("concept")) + "|" + phaseOf(r) + "|" + pyStr(r.Get("strength")); got != before[i] {
			t.Fatalf("SortRows 复现不了 Python 的行序：[%d] got=%s want=%s", i, got, before[i])
		}
	}
	if n := len(ObsOf(gold.Rows)); n != cnt["S2"]+cnt["S3"] {
		t.Errorf("obs=%d，期望 %d", n, cnt["S2"]+cnt["S3"])
	}
}
