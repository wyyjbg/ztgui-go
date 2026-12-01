package cycle

// data.go —— zt_monitor.py 的 cycle_data / _cycle_prepare / 情绪温度计 的 Go 移植。
//
// 对应关系（逐段照搬，别改顺序）：
//
//	zt_monitor._cycle_prepare(m, days, all_concepts)   -> prepare()
//	zt_monitor.cycle_data(...) 主循环 3820-3861        -> CycleData() 的 rows 段
//	zt_monitor.cycle_data(...) 温度计 3862-3884        -> TempSeries()
//	zt_monitor.cycle_data(...) 排序/过滤/obs 3885-3890 -> SortRows() / FilterMinStrength() / ObsOf()
//	zt_monitor.cycle_data(...) identity 3891-3937      -> IdentityFor()
//	zt_monitor.cycle_data(...) 平均股价 3938-3951      -> AvgNormalize()
//	zt_monitor.temp_label(v)                           -> TempLabel()
//	sector_cycle.build_series 的纯计算半边             -> buildSeries()（取 bars 的 IO 半边在 KlineSource）
//
// 上游只依赖下面这几个**小接口**（api 层写适配器接 engine/blocks/trend）：
// PoolSource / KlineSource / ConceptSource / LiveSource / AvgSource。
// 本文件不 import engine / trend / blocks，避免包互相咬。
//
// 输出字段名、排序、取舍（min_strength、obs=phase∈{S2,S3}、identity 只取前 8 个 obs、
// 每套取前 3）与 Python 逐一对齐。

import (
	"encoding/json"
	"sort"
	"time"
)

// PoolCount 对应 zt_monitor.POOL_COUNT（每只票取多少根日线）。
const PoolCount = 45

// PoolInfo 是涨停池里一只票的条目（{code: info}）。用 map 是为了与 Python dict 逐键一致
// （attach_pool 只用 lianban/name，温度计只用 lianban）。
type PoolInfo map[string]any

// PoolByDate 是 {date: {code: PoolInfo}}，**必须保序**：
// attach_pool 里 leader 的并列 tie-break 依赖 dict 插入顺序（Python sorted 是稳定排序）。
// 结构 = *StrMap，键是 'YYYYMMDD' 字符串，值也是 *StrMap（code → PoolInfo）。
type PoolByDate = *StrMap

// PoolSource：交易日历 + 全市场日线涨停池（对应 sc.trade_days / m.pool_bars）。
type PoolSource interface {
	// Calendar 返回最近 count 个交易日（升序，'YYYYMMDD' 字符串）。
	// 等同 sc.trade_days(count)：内部一般是 trade_calendar(count=max(40,count+10))[-count:]。
	Calendar(count int) []string
	// PoolBars 对应 m.pool_bars(dates, wait=wait, count=count)。
	// cycle_data 的调用口径是 count = max(POOL_COUNT, len(dates)+14)、wait=True；
	// 离线走缓存时适配器可以忽略 wait。bool = 是否拿到了池子。
	PoolBars(dates []string, count int, wait bool) (PoolByDate, bool)
}

// KlineSource：板块指数日K（对应 bt.block_kline(concept, days=...)['bars']）。
type KlineSource interface {
	// BlockKline 返回升序日K。**必须带 up/down 涨跌家数**（本机 vipdoc 的 .day 没有这两项，
	// 用它会让 up_ratio 全成 null、相位与「背离」计数都对不上）；取不到返回 nil。
	BlockKline(concept string, days int) []Bar
}

// ConceptSource：通达信概念表 GN（对应 m.tdx_data['blocks']['GN'] / ['map']['GN']）。
type ConceptSource interface {
	// Names 返回全部概念名，**顺序 = Python dict 的插入顺序**（names 用的是稳定排序）。
	Names() []string
	// Members 对应 gn[name]['count']（blocks 里可能是字符串，attach_pool 会 int() 它）。
	Members(name string) any
	// IndexOf 对应 gn[name]['index']（880xxx）。
	IndexOf(name string) string
	// ConceptsOf 对应 gmap[code]：该票所属的概念名列表。
	ConceptsOf(code string) []string
}

// LiveSource：实时行（对应 m.rows_for_output() 与 m.name_of()，identity 用）。
type LiveSource interface {
	// LiveRows 顺序 = Python 里 rows_for_output() 的顺序（identity 的 codes 按它迭代）。
	LiveRows() []map[string]any
	// StockName 对应 m.name_of(code)。
	StockName(code string) string
}

// AvgSource：平均股价指数 880003 日K（对应 cli.bars(1,'880003',category=9,...)）。
type AvgSource interface {
	AvgBars(count int) []map[string]any
}

// Deps 是注入点。Live / Avg 可以为 nil（对应 Python 里取不到实时行 / 取不到 880003）。
type Deps struct {
	Pool     PoolSource
	Kline    KlineSource
	Concepts ConceptSource
	Live     LiveSource
	Avg      AvgSource
}

// Options 对应 cycle_data 的关键字参数。
type Options struct {
	Days        int  // 0 → 20（Python: days or 20）
	AllConcepts bool // false = 只判定「涨停池里出现过」的概念
	// WithIdentity 三态：nil = 默认 True。
	WithIdentity *bool
	TempDays     int     // 0 → Days
	MinStrength  float64 // 0 = 不过滤（Python: if min_strength:）
	// LiveRows 对应 live_rows（GUI 把引擎实时行推过来）；nil = 走 Live.LiveRows()。
	LiveRows []map[string]any
	// Today / Progress 对应 build_series 里的 now / session_progress()。
	// 离线对拍必须钉死，否则 provisional 与量能折算会随执行时刻漂。
	Today    string   // 'YYYYMMDD'；空 = time.Now()
	Progress *float64 // nil = SessionProgress(now)
}

// Result 对应 cycle_data 的返回 dict。
type Result struct {
	Date     string                            `json:"date"`
	Days     int                               `json:"days"`
	Rows     []*Row                            `json:"rows"`
	Obs      []*Row                            `json:"obs"`
	Identity map[string]map[string][]*Identity `json:"identity"`
	Temp     []*Row                            `json:"temp"`
	Avg      []map[string]any                  `json:"avg"`
	Err      string                            `json:"-"`
}

// MarshalJSON：失败路径只输出 {"error": "..."}（Python 就是 {'error': ...}）。
func (r *Result) MarshalJSON() ([]byte, error) {
	if r.Err != "" {
		return json.Marshal(map[string]string{"error": r.Err})
	}
	type plain struct {
		Date     string                            `json:"date"`
		Days     int                               `json:"days"`
		Rows     []*Row                            `json:"rows"`
		Obs      []*Row                            `json:"obs"`
		Identity map[string]map[string][]*Identity `json:"identity"`
		Temp     []*Row                            `json:"temp"`
		Avg      []map[string]any                  `json:"avg"`
	}
	return json.Marshal(&plain{r.Date, r.Days, r.Rows, r.Obs, r.Identity, r.Temp, r.Avg})
}

// TempLabel 对应 zt_monitor.temp_label：情绪温度 -> 一行话。
func TempLabel(v float64) string {
	switch {
	case v < 20:
		return "冰点（只做超跌修复）"
	case v < 40:
		return "退潮（轻仓/观望）"
	case v < 60:
		return "温和（可正常做修复）"
	case v < 80:
		return "亢奋（做龙头、控回撤）"
	}
	return "过热（只减不加）"
}

// prepared 对应 _cycle_prepare 的五元组返回。
type prepared struct {
	dates      []string
	pool       PoolByDate
	hasGN      bool
	conceptsOf map[string][]string
	names      []string
}

// prepare 对应 _cycle_prepare(m, days, all_concepts)。
func prepare(d *Deps, days int, allConcepts bool) prepared {
	dates := d.Pool.Calendar(days)
	if len(dates) == 0 {
		return prepared{}
	}
	cnt := PoolCount
	if len(dates)+14 > cnt {
		cnt = len(dates) + 14
	}
	pool, _ := d.Pool.PoolBars(dates, cnt, true)
	if pool == nil {
		pool = NewStrMap()
	}
	names := d.Concepts.Names()
	if len(names) == 0 { // Python: if not gn: return dates, pool, {}, {}, []
		return prepared{dates: dates, pool: pool, hasGN: false}
	}
	conceptsOf := map[string][]string{}
	hit := map[string]int64{}
	for _, dkey := range pool.Keys { // for _d, pd in pool.items()
		pd, _ := pool.M[dkey].(*StrMap)
		if pd == nil {
			continue
		}
		for _, c := range pd.Keys { // for c in pd
			if _, ok := conceptsOf[c]; !ok {
				conceptsOf[c] = d.Concepts.ConceptsOf(c) // gmap.get(c) or []
			}
			for _, nm := range conceptsOf[c] {
				hit[nm]++
			}
		}
	}
	pick := make([]string, 0, len(names))
	for _, n := range names {
		if allConcepts || hit[n] > 0 {
			pick = append(pick, n)
		}
	}
	// sorted(key=lambda n: -hit.get(n,0))：稳定排序 → 同票数保持 Names() 原顺序
	sort.SliceStable(pick, func(a, b int) bool { return hit[pick[a]] > hit[pick[b]] })
	return prepared{dates: dates, pool: pool, hasGN: true, conceptsOf: conceptsOf, names: pick}
}

// buildSeries 对应 sector_cycle.build_series 的纯计算半边（取 bars 的 IO 在 KlineSource）。
func buildSeries(bars []Bar, dates []string, today string, prog float64) []*Row {
	byDate := map[int64]int{}
	for i, b := range bars {
		if dv, ok := pyInt(b.D); ok {
			byDate[dv] = i // 同 date 后者覆盖（Python dict 推导同语义）
		}
	}
	out := make([]*Row, 0, len(dates))
	for _, ds := range dates {
		dv, ok := pyInt(ds)
		if !ok {
			continue
		}
		isToday := ds == today
		pr := 1.0
		if isToday {
			pr = prog
		}
		idx := NewIdx()
		if i, have := byDate[dv]; have {
			idx = IndexMetrics(bars, i, 20, pr)
		}
		row := NewRow()
		row.Set("date", dv)
		row.Set("idx", idx)
		row.Set("provisional", isToday && prog < 0.99)
		out = append(out, row)
	}
	return out
}

// TempSeries 对应 cycle_data 里 3862-3884 的温度计序列（含 temp/label 字段）。
func TempSeries(dates []string, pool PoolByDate) []*Row {
	out := make([]*Row, 0, len(dates))
	var prevCodes map[string]bool
	for _, ds := range dates {
		pd, _ := pool.Get(ds).(*StrMap)
		if pd == nil {
			pd = NewStrMap() // pool.get(d) or {}
		}
		lb := int64(0)
		codes := make(map[string]bool, pd.Len())
		for _, c := range pd.Keys {
			if v := pyIntOr(infoField(pd.M[c], "lianban"), 0); v > lb {
				lb = v
			}
			codes[c] = true
		}
		var broken any // Python: None 或 float
		if len(prevCodes) > 0 {
			missed := 0
			for k := range prevCodes {
				if !codes[k] {
					missed++
				}
			}
			broken = 100.0 * float64(missed) / float64(len(prevCodes))
		}
		prevCodes = codes
		r := NewRow()
		r.Set("date", ds) // 注意：这里是**字符串**日期（与 build_series 的 int 不同）
		r.Set("zt_n", pd.Len())
		r.Set("lb_max", lb)
		r.Set("broken", broken)
		out = append(out, r)
	}
	zts := make([]int64, 0, len(out))
	for _, x := range out {
		zts = append(zts, pyIntOr(x.Get("zt_n"), 0))
	}
	base := 1.0
	if len(zts) > 1 {
		var sum int64
		for _, v := range zts[:len(zts)-1] {
			sum += v
		}
		div := len(zts) - 1
		if div < 1 {
			div = 1
		}
		base = float64(sum) / float64(div)
	} else if len(zts) > 0 {
		base = float64(zts[len(zts)-1])
	}
	base = mathMax(pyOr(base, 0), 15.0) // 低迷期也留个下限，免得行情一冷温度就爆表
	for _, x := range out {
		ztS := mathMin(1.0, float64(pyIntOr(x.Get("zt_n"), 0))/base) * 45.0
		lbS := mathMin(1.0, float64(pyIntOr(x.Get("lb_max"), 0))/6.0) * 30.0
		br := 50.0
		if v := pyOpt(x.Get("broken")); v != nil {
			br = *v
		}
		sealS := (1.0 - br/100.0) * 25.0
		tm := pyRound(ztS+lbS+sealS, 1)
		x.Set("temp", tm)
		x.Set("label", TempLabel(tm))
	}
	return out
}

// SortRows 对应 3885-3887 的行排序（稳定）。
func SortRows(rows []*Row) {
	order := map[string]int{"S3": 0, "S2": 1, "S4": 2, "S1": 3, "S0": 4, "S9": 5}
	key := func(r *Row) (int, float64, float64) {
		o, ok := order[phaseOf(r)]
		if !ok {
			o = 9
		}
		return o, pyOr(r.Get("strength"), 0), pyOr(r.Get("zt_n"), 0)
	}
	sort.SliceStable(rows, func(a, b int) bool {
		oa, sa, za := key(rows[a])
		ob, sb, zb := key(rows[b])
		if oa != ob {
			return oa < ob
		}
		if sa != sb {
			return sa > sb
		}
		return za > zb
	})
}

// FilterMinStrength 对应 3888-3889（min_strength 为 0/假值时不过滤）。
func FilterMinStrength(rows []*Row, minStrength float64) []*Row {
	if minStrength == 0 {
		return rows
	}
	keep := make([]*Row, 0, len(rows))
	for _, r := range rows {
		if pyOr(r.Get("strength"), 0) >= minStrength {
			keep = append(keep, r)
		}
	}
	return keep
}

// ObsOf 对应 3890：obs = phase ∈ {S2,S3}。
func ObsOf(rows []*Row) []*Row {
	obs := make([]*Row, 0)
	for _, r := range rows {
		if p := phaseOf(r); p == "S2" || p == "S3" {
			obs = append(obs, r)
		}
	}
	return obs
}

// IdentityFor 对应 cycle_data 的 identity 段（3891-3937）：
// 取 obs 的前 8 个概念，每套（leader2 / newlead）取前 3 个候选。
//
// liveRows 是引擎实时行（rows_for_output 的口径），顺序必须与 Python 一致：
// codes 按它的插入序迭代；同 code 后来者覆盖值但保持原位置（dict 语义）。
func IdentityFor(obs []*Row, pool PoolByDate, conceptsOf map[string][]string,
	liveRows []map[string]any) map[string]map[string][]*Identity {
	ident := map[string]map[string][]*Identity{}
	rn := NewStrMap()
	for _, row := range liveRows {
		code := pyStr(row["code"])
		if code == "" || !pyTruthy(row["code"]) { // `if r.get('code')`
			continue
		}
		rn.Set(code, row)
	}
	for _, r := range obs[:minInt(8, len(obs))] {
		name := pyStr(r.Get("concept"))
		codes := make([]string, 0)
		for _, c := range rn.Keys {
			for _, cn := range conceptsOf[c] {
				if cn == name {
					codes = append(codes, c)
					break
				}
			}
		}
		if len(codes) == 0 {
			continue
		}
		secChg := pyOr(r.Get("chg"), 0.0)
		lbMax := pyIntOr(r.Get("lb_max"), 0)
		cands := make([]*Row, 0, len(codes))
		for _, c := range codes {
			raw := rn.M[c]
			fmv := pyOr(infoField(raw, "float_mv"), 0)
			sa := pyOr(infoField(raw, "seal_amount"), 0)
			attr := ""
			if len(c) >= 2 {
				switch c[:2] {
				case "30", "68":
					attr = "20cm"
				case "43", "83", "87", "92":
					attr = "30cm"
				}
			}
			if attr == "" && pyOr(infoField(raw, "price"), 0) < 5 {
				attr = "低价"
			}
			var mem int64
			for _, dk := range pool.Keys {
				pd, _ := pool.M[dk].(*StrMap)
				if pd == nil {
					continue
				}
				if _, ok := pd.M[c]; !ok {
					continue
				}
				for _, cn := range conceptsOf[c] {
					if cn == name {
						mem++
						break
					}
				}
			}
			sr := 0.0
			if fmv != 0 { // round(sa/fmv*100, 3) if fmv else 0.0
				sr = pyRound(sa/fmv*100.0, 3)
			}
			lian := pyIntOr(infoField(raw, "lianban"), 0)
			mainConf := 0.5
			if lbMax != 0 && lian >= lbMax {
				mainConf = 1.0
			}
			fs := "99:99"
			if v := infoField(raw, "first_seal"); pyTruthy(v) {
				fs = pyStr(v)
			}
			nm := ""
			if v := infoField(raw, "name"); pyTruthy(v) {
				nm = pyStr(v)
			}
			cd := NewRow()
			cd.Set("code", c)
			cd.Set("name", nm)
			cd.Set("lb", lian)
			cd.Set("first_seal", fs)
			cd.Set("seal_ratio", sr)
			cd.Set("low_beat", pyRound(pyOr(infoField(raw, "chg_pct"), 0)-secChg, 2))
			cd.Set("mem_cnt", mem)
			cd.Set("pure_cnt", len(conceptsOf[c]))
			cd.Set("main_conf", mainConf)
			cd.Set("attr", attr)
			cands = append(cands, cd)
		}
		seen := map[string]int{}
		for _, x := range cands {
			if a := pyStr(x.Get("attr")); a != "" {
				seen[a]++
			}
		}
		for _, x := range cands {
			a := pyStr(x.Get("attr"))
			x.Set("attr_unique", a != "" && seen[a] == 1)
		}
		lead := IdentityScores(cands, "leader2", "")
		excl := ""
		if v := r.Get("leader"); pyTruthy(v) {
			excl = pyStr(v)
		}
		nl := IdentityScores(cands, "newlead", excl)
		ident[name] = map[string][]*Identity{
			"leader2": lead[:minInt(3, len(lead))],
			"newlead": nl[:minInt(3, len(nl))],
		}
	}
	return ident
}

// AvgNormalize 对应 3938-3951：只保留温度覆盖到的交易日，并把 a/v 补成数值。
func AvgNormalize(raw []map[string]any, temp []*Row) []map[string]any {
	want := map[int64]bool{}
	for _, x := range temp {
		if v, ok := pyInt(x.Get("date")); ok {
			want[v] = true
		}
	}
	avg := []map[string]any{}
	for _, b := range raw {
		dd, ok := pyInt(b["d"])
		if !ok || !want[dd] {
			continue
		}
		avg = append(avg, map[string]any{
			"d": dd,
			"o": pyOr(b["o"], 0), "h": pyOr(b["h"], 0), "l": pyOr(b["l"], 0),
			"c": pyOr(b["c"], 0), "a": pyOr(b["a"], 0), "v": pyOr(b["v"], 0),
		})
	}
	sort.SliceStable(avg, func(a, b int) bool {
		x, _ := pyInt(avg[a]["d"])
		y, _ := pyInt(avg[b]["d"])
		return x < y
	})
	return avg
}

// CycleData 对应 zt_monitor.cycle_data。
func CycleData(d *Deps, opt Options) *Result {
	if opt.Days == 0 {
		opt.Days = 20
	}
	span := opt.Days
	if opt.TempDays > span {
		span = opt.TempDays
	}
	pre := prepare(d, span, opt.AllConcepts)
	if len(pre.dates) == 0 {
		return &Result{Err: "取不到交易日历（站点连不上？）"}
	}
	if !pre.hasGN {
		return &Result{Err: "没有概念板块数据：板块文件没读到（--show-tdx 看看）"}
	}
	today := opt.Today
	if today == "" {
		today = time.Now().Format("20060102")
	}
	prog := 1.0
	if opt.Progress != nil {
		prog = *opt.Progress
	} else {
		prog = SessionProgress(time.Now())
	}
	wantDays := 60
	if len(pre.dates)+25 > wantDays {
		wantDays = len(pre.dates) + 25
	}

	rows := make([]*Row, 0, len(pre.names))
	for _, name := range pre.names {
		bars := d.Kline.BlockKline(name, wantDays)
		if len(bars) == 0 {
			continue // Python 里 block_kline 返回 None → build_series 抛异常 → continue
		}
		series := buildSeries(bars, pre.dates, today, prog)
		anyIdx := false
		for _, r := range series {
			if pyTruthy(r.Get("idx")) {
				anyIdx = true
				break
			}
		}
		if !anyIdx {
			continue
		}
		AttachPool(series, pre.pool, name, pre.conceptsOf, nil, d.Concepts.Members(name))
		phases := Classify(series, nil)

		qScore, qText := 0.0, ""
		for i := len(phases) - 1; i >= 0; i-- {
			if ph := phaseOf(phases[i]); ph == "S2" {
				q := QualityScore(series[i], nil)
				qScore, qText = q.Score, q.Text
				break
			}
		}
		last := NewRow()
		last.Set("phase", "S0")
		last.Set("reason", "")
		if len(phases) > 0 {
			last = phases[len(phases)-1]
		}
		lastSeries := NewRow()
		if len(series) > 0 {
			lastSeries = series[len(series)-1]
		}
		idx := lastSeries.Idx()

		leader := ""
		if v := lastSeries.Get("leader"); pyTruthy(v) {
			leader = pyStr(v)
		}
		var s1 any
		for _, p := range phases {
			if phaseOf(p) == "S1" {
				s1 = p.Get("date")
				break
			}
		}
		mem := last.Get("members")
		if !pyTruthy(mem) {
			mem = d.Concepts.Members(name) // gn[name]['count']（可能是字符串）
		}
		if !pyTruthy(mem) {
			mem = 0
		}

		r := NewRow()
		r.Set("concept", name)
		r.Set("index", d.Concepts.IndexOf(name))
		r.Set("members", d.Concepts.Members(name)) // 下面还会再写一次（Python 同）
		r.Set("phase", phaseOf(last))
		reason := ""
		if v := last.Get("reason"); v != nil {
			reason = pyStr(v)
		}
		r.Set("reason", reason)
		r.Set("zt_n", getOr(lastSeries, "zt_n", 0))
		r.Set("lb_max", getOr(lastSeries, "lb_max", 0))
		r.Set("broken", lastSeries.Get("broken_rate"))
		r.Set("chg", idx.Get("chg"))
		r.Set("chg5", idx.Get("chg5"))
		r.Set("up_ratio", idx.Get("up_ratio"))
		r.Set("vol_ratio", idx.Get("vol_ratio"))
		r.Set("dd5", idx.Get("dd5"))
		r.Set("qscore", qScore)
		r.Set("qtext", qText)
		r.Set("leader", leader)
		nameOf := ""
		if d.Live != nil {
			nameOf = d.Live.StockName(leader)
		}
		r.Set("leader_name", nameOf)
		lb := int64(0)
		if v := lastSeries.Get("leader_lb"); pyTruthy(v) {
			lb = pyIntOr(v, 0)
		}
		r.Set("leader_lb", lb)
		r.Set("s1_start", s1)
		r.Set("strength", last.Get("strength"))
		r.Set("days_in_phase", last.Get("days_in_phase"))
		r.Set("provisional", pyTruthy(last.Get("provisional")))
		r.Set("members", mem) // 第二次写：lastp['members'] or gn[name]['count'] or 0
		r.Set("zt_density", last.Get("zt_density"))
		r.Set("divergent", pyTruthy(last.Get("divergent")))
		rows = append(rows, r)
	}

	temp := TempSeries(pre.dates, pre.pool)
	SortRows(rows)
	rows = FilterMinStrength(rows, opt.MinStrength)
	obs := ObsOf(rows)

	ident := map[string]map[string][]*Identity{}
	withIdent := true
	if opt.WithIdentity != nil {
		withIdent = *opt.WithIdentity
	}
	if withIdent {
		src := opt.LiveRows
		if src == nil && d.Live != nil {
			src = d.Live.LiveRows()
		}
		ident = IdentityFor(obs, pre.pool, pre.conceptsOf, src)
	}

	avg := []map[string]any{}
	if d.Avg != nil {
		cnt := 60
		if len(pre.dates)+5 > cnt {
			cnt = len(pre.dates) + 5
		}
		avg = AvgNormalize(d.Avg.AvgBars(cnt), temp)
	}

	return &Result{Date: pre.dates[len(pre.dates)-1], Days: len(pre.dates),
		Rows: rows, Obs: obs, Identity: ident, Temp: temp, Avg: avg}
}

// ---- 小工具 ----

func phaseOf(r *Row) string { s, _ := r.Get("phase").(string); return s }

func getOr(r *Row, k string, def any) any {
	if r.Has(k) {
		return r.Get(k)
	}
	return def
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func mathMax(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func mathMin(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
