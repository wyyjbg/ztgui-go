package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"dingpan/internal/goldcmp"
	"dingpan/internal/tdx"
)

// ---------------------------------------------------------------------------
// 金标准对拍：夹具由 tools/gen_go_golden_engine.py 产出（直接调用 zt_monitor 的引擎函数）。
// 每个 case 按 kind 分派到本包对应的 Go 实现，逐字段对拍。
// ---------------------------------------------------------------------------

// eq 先把 Go 侧结果过一遍 JSON（类型归一到 any），再和金标准逐节点比。
// 这一步不能省：直接传 *LianbanInfo 之类的 Go 类型，goldcmp 会判「类型不同」。
func eq(t *testing.T, label string, golden, got any) {
	t.Helper()
	goldcmp.RequireEqual(t, label, golden, goldcmp.Marshal(got))
}

// fakeSrc 是 Source 的回放实现（对应 test_engine.py 里的 PoolCli / BarsCli / MinCli / All77Cli）。
type fakeSrc struct {
	bars     map[string][]tdx.Bar
	mins     map[string][]tdx.MinutePoint
	ticks    map[string][]tdx.Tick
	quotes   []tdx.Quote
	passThru bool // true = 照发回显代码不等于请求代码的记录（北交所「张冠李戴」场景）
	calls    map[string]int
}

func newFakeSrc() *fakeSrc {
	return &fakeSrc{bars: map[string][]tdx.Bar{}, mins: map[string][]tdx.MinutePoint{},
		ticks: map[string][]tdx.Tick{}, calls: map[string]int{}}
}

func (f *fakeSrc) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	f.calls["bars"]++
	rows := f.bars[code]
	if category == 9 && start == 0 && count == 1 && len(rows) > 0 {
		rows = rows[len(rows)-1:] // 复刻 0x052d「只取最后一根」
	}
	return rows, nil
}

func (f *fakeSrc) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	f.calls["minute"]++
	return f.mins[code], nil
}

func (f *fakeSrc) HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error) {
	f.calls["ticks"]++
	return f.ticks[code], nil
}

func (f *fakeSrc) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) {
	f.calls["quotes"]++
	want := map[string]bool{}
	for _, p := range pairs {
		want[p.Code] = true
	}
	out := []tdx.Quote{}
	for _, q := range f.quotes {
		if f.passThru || want[q.Code] {
			out = append(out, q)
		}
	}
	return out, nil
}

// mapBlocks 是 BlocksProvider 的夹具实现（构造表；E2E 用真实板块数据）。
type mapBlocks struct{ m map[string]Blocks }

func (b mapBlocks) BlocksOf(code string) Blocks { return b.m[code] }

func blocksFromRaw(raw any) mapBlocks {
	out := mapBlocks{m: map[string]Blocks{}}
	mm, ok := raw.(map[string]any)
	if !ok {
		return out
	}
	for code, v := range mm {
		row, _ := v.(map[string]any)
		var b Blocks
		b.StyleAll = strList(row["style_all"])
		b.ConceptAll = strList(row["concept_all"])
		b.Industry = normCell(row["industry"])
		if b.Industry == "" {
			b.Industry = "-"
		}
		b.Market = mktName(int(ofFloat(row["mkt"])))
		out.m[code] = b
	}
	return out
}

func mktName(m int) string {
	if v, ok := MKTEM[m]; ok {
		return v
	}
	return "?"
}

func strList(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		out = append(out, normCell(x))
	}
	return out
}

// ---- JSON 搬运小工具 ----

func reMarshal(t *testing.T, v any, dst any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatalf("unmarshal %s: %v", string(b)[:minInt(300, len(string(b)))], err)
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func barsTableFromRaw(t *testing.T, raw any) map[string][]tdx.Bar {
	out := map[string][]tdx.Bar{}
	mm, _ := raw.(map[string]any)
	for code, v := range mm {
		var bs []Bar
		reMarshal(t, v, &bs)
		td := make([]tdx.Bar, 0, len(bs))
		for _, b := range bs {
			td = append(td, tdx.Bar{D: itoa(b.D), O: b.O, H: b.H, L: b.L, C: b.C,
				Vol: b.V, Amount: b.A})
		}
		out[code] = td
	}
	return out
}

func minutesFromRaw(t *testing.T, raw any) map[string][]tdx.MinutePoint {
	out := map[string][]tdx.MinutePoint{}
	mm, _ := raw.(map[string]any)
	for code, v := range mm {
		var rows [][]any
		reMarshal(t, v, &rows)
		pts := make([]tdx.MinutePoint, 0, len(rows))
		for _, r := range rows {
			pts = append(pts, tdx.MinutePoint{Time: normCell(r[0]), Price: ofFloat(r[1]),
				Vol: int64(ofFloat(r[2]))})
		}
		out[code] = pts
	}
	return out
}

func ticksFromRaw(t *testing.T, raw any) map[string][]tdx.Tick {
	out := map[string][]tdx.Tick{}
	mm, _ := raw.(map[string]any)
	for code, v := range mm {
		var tk []tdx.Tick
		reMarshal(t, v, &tk)
		out[code] = tk
	}
	return out
}

func quoteFromRaw(t *testing.T, raw any) *Quote {
	var q Quote
	reMarshal(t, raw, &q)
	return &q
}

func quotesFromRaw(t *testing.T, raw any) map[string]*Quote {
	out := map[string]*Quote{}
	mm, _ := raw.(map[string]any)
	for c, v := range mm {
		out[c] = quoteFromRaw(t, v)
	}
	return out
}

// rowsFromStateRaw 按夹具给的顺序把行字典灌进引擎状态（保持插入顺序）。
func rowsFromStateRaw(t *testing.T, m *Engine, raw any) []*Row {
	list, _ := raw.([]any)
	rows := make([]*Row, 0, len(list))
	for _, it := range list {
		var r Row
		reMarshal(t, it, &r)
		if r.Code == "" {
			t.Fatalf("夹具行缺 code")
		}
		m.State[r.Code] = &r
		m.stateOrder = append(m.stateOrder, r.Code)
		rows = append(rows, &r)
	}
	return rows
}

// gotRowFor 按金标准的键集合拼出「Go 侧同一行」，供逐字段对拍。
func gotRowFor(r *Row, golden map[string]any) map[string]any {
	cols := r.Columns()
	out := map[string]any{}
	for i, k := range FIELDS {
		if _, ok := golden[k]; ok {
			out[k] = cols[i]
		}
	}
	for k := range golden {
		switch k {
		case "prev_close":
			out[k] = r.PrevClose
		case "mkt":
			out[k] = r.Mkt
		case "open_price":
			out[k] = r.OpenPrice
		case "_segs":
			segs := r.Segs
			if segs == nil {
				segs = []LimitSeg{}
			}
			out[k] = segs
		}
	}
	return out
}

func rowsGot(rows []*Row, golden []any) []any {
	out := make([]any, 0, len(rows))
	for i, r := range rows {
		var gm map[string]any
		if i < len(golden) {
			gm, _ = golden[i].(map[string]any)
		}
		if gm == nil {
			gm = map[string]any{}
			for _, k := range FIELDS {
				gm[k] = nil
			}
		}
		out = append(out, gotRowFor(r, gm))
	}
	return out
}

func newEngineFor(date string, src Source, bl BlocksProvider) *Engine {
	o := DefaultOptions()
	o.Date = date
	o.Precise = true
	m := New(o)
	m.Src = src
	m.Bl = bl
	m.Mode = "live"
	m.Now = fixedClock
	return m
}

var fixedTime = time.Date(2026, 11, 13, 15, 30, 0, 0, time.Local)

func fixedClock() time.Time { return fixedTime }

// ---------------------------------------------------------------------------

func TestEngineGolden(t *testing.T) {
	SetClock(func() float64 { return float64(fixedTime.UnixNano()) / 1e9 })
	defer SetClock(nil)

	cases := goldcmp.Cases(t, "engine.json")
	byKind := map[string]int{}
	for _, c := range cases {
		byKind[c.Str("kind")]++
	}
	t.Logf("夹具 %d 例：%v", len(cases), byKind)

	for _, c := range cases {
		c := c
		kind := c.Str("kind")
		t.Run(c.Name, func(t *testing.T) {
			switch kind {
			case "norm_hhmmss":
				eq(t, c.Name, c.Sub("want"), NormHHMMSS(c.Str("inp")))
			case "hhmm_to_hms":
				got := HHMMToHMS(normCell(c.Sub("inp")))
				eq(t, c.Name, c.Sub("want"), got)
			case "clamp_session_hms":
				eq(t, c.Name, c.Sub("want"), ClampSessionHMS(c.Str("inp")))
			case "hm2min":
				eq(t, c.Name, c.Sub("want"), HHMM(c.Str("inp")))
			case "market_phase":
				tm, err := time.ParseInLocation("20060102T15:04", c.Str("iso"), time.Local)
				if err != nil {
					t.Fatalf("解析 iso: %v", err)
				}
				eq(t, c.Name, c.Sub("want"), MarketPhase(tm))
			case "temp_label":
				eq(t, c.Name, c.Sub("want"), TempLabel(ofFloat(c.Sub("v"))))
			case "limit_ratio":
				got := LimitRatio(c.Str("code"), int(ofFloat(c.Sub("mkt"))),
					c.Sub("is_st") == true)
				eq(t, c.Name, c.Sub("want"), got)
			case "limit_price":
				got := LimitPrice(ofFloat(c.Sub("prev")), ofFloat(c.Sub("ratio")))
				eq(t, c.Name, c.Sub("want"), got)
			case "is_limit_bar":
				got := IsLimitBar(ofFloat(c.Sub("prev")), ofFloat(c.Sub("close")),
					ofFloat(c.Sub("high")), ofFloat(c.Sub("ratio")))
				eq(t, c.Name, c.Sub("want"), got)
			case "board_type":
				got := BoardType(c.Str("first"), ofFloat(c.Sub("open_price")),
					ofFloat(c.Sub("limit")), int(ofFloat(c.Sub("open_times"))))
				eq(t, c.Name, c.Sub("want"), got)
			case "derive_limits":
				m := newEngineFor("20261113", nil, nil)
				q := quoteFromRaw(t, c.Sub("quote"))
				up, dn, ok := m.DeriveLimits(c.Str("code"), q)
				var got any
				if ok {
					got = []any{up, dn}
				}
				eq(t, c.Name, c.Sub("want"), got)
			case "quote_judge":
				q := quoteFromRaw(t, c.Sub("quote"))
				got := map[string]any{"at_limit": IsAtLimit(q), "sealed": IsSealed(q),
					"has_book": HasBook(q)}
				amt := 0.0
				if IsSealed(q) {
					amt = SealAmount(q)
				}
				got["seal_amount"] = amt
				eq(t, c.Name, c.Sub("want"), got)
			case "rt_compare":
				q1 := quoteFromRaw(t, c.Sub("q1"))
				q2 := quoteFromRaw(t, c.Sub("q2"))
				bad, pd, sd := RTCompare(q1, q2)
				b2 := make([]any, 0, len(bad))
				for _, x := range bad {
					b2 = append(b2, []any{x.What, x.A, x.B})
				}
				eq(t, c.Name, c.Sub("want"),
					map[string]any{"bad": b2, "pdiff": pd, "sdiff": sd})
			case "board_ratio":
				var bars []Bar
				reMarshal(t, c.Sub("bars"), &bars)
				r, src := BoardRatio(c.Str("code"), int(ofFloat(c.Sub("mkt"))), bars,
					c.Str("stock"))
				eq(t, c.Name, c.Sub("want"), []any{r, src})
			case "lu_flags":
				var bars []Bar
				reMarshal(t, c.Sub("bars"), &bars)
				got := LUFlags(bars, ofFloat(c.Sub("ratio")))
				eq(t, c.Name, c.Sub("want"), got)
			case "lianban":
				var bars []Bar
				reMarshal(t, c.Sub("bars"), &bars)
				got := LianbanFromBars(bars, c.Str("code"), int(ofFloat(c.Sub("mkt"))),
					c.Str("stock"), int(ofFloat(c.Sub("asof"))),
					int(ofFloat(c.Sub("gap"))), int(ofFloat(c.Sub("window"))))
				eq(t, c.Name, c.Sub("want"), got)
			case "zt_pool":
				eq(t, c.Name, c.Sub("want"), runZTPool(t, c))
			case "backfill":
				runBackfill(t, c)
			case "backfill_http":
				runBackfillHTTP(t, c)
			case "bars_for":
				runBarsFor(t, c)
			case "pool_bars":
				runPoolBars(t, c)
			case "update_one", "update_seq":
				runUpdate(t, c)
			case "update_poll_fix":
				runPollFix(t, c)
			case "rows_for_output":
				runRowsForOutput(t, c)
			case "apply_precise":
				runApplyPrecise(t, c)
			case "update_no_book_strict":
				runUpdateNoBookStrict(t, c)
			case "trade_calendar":
				runTradeCalendarGolden(t, c)
			case "cache_read":
				runCacheRead(t, c)
			case "cache_gap_mismatch":
				runCacheGap(t, c)
			case "cache_write_shape":
				runCacheWriteShape(t, c)
			case "state_roundtrip":
				runStateRoundtrip(t, c)
			case "e2e":
				runE2E(t, c)
			default:
				t.Fatalf("未知 kind %q", kind)
			}
		})
	}
}

func runZTPool(t *testing.T, c goldcmp.Case) any {
	src := newFakeSrc()
	src.bars = barsTableFromRaw(t, c.Sub("bars_table"))
	var codes []CodeMkt
	var rawCodes [][]any
	reMarshal(t, c.Sub("codes"), &rawCodes)
	for _, p := range rawCodes {
		codes = append(codes, CodeMkt{Code: normCell(p[0]), Mkt: int(ofFloat(p[1]))})
	}
	names := NewNameMap()
	if nm, ok := c.Sub("names").(map[string]any); ok {
		for k, v := range nm {
			names.SetCode(k, normCell(v))
		}
	}
	wall := 240.0
	if v, ok := c.Raw["wall"]; ok {
		wall = ofFloat(v)
	}
	pool, meta := MarketZTPool(codes, strList(c.Sub("dates")), src, names,
		PoolCount, PoolGap, PoolWindow, wall)
	gm, _ := c.Sub("want").(map[string]any)
	metaOnly := map[string]any{}
	if want, ok := gm["meta"].(map[string]any); ok {
		for k := range want {
			switch k {
			case "codes":
				metaOnly[k] = meta.Codes
			case "got":
				metaOnly[k] = meta.Got
			case "no_bar":
				metaOnly[k] = meta.NoBar
			case "lu":
				metaOnly[k] = meta.Lu
			case "err":
				metaOnly[k] = meta.Err
			case "partial":
				metaOnly[k] = meta.Partial
			case "threads":
				metaOnly[k] = meta.Threads
			case "secs":
				metaOnly[k] = meta.Seconds
			}
		}
	}
	return map[string]any{"pool": pool, "meta": metaOnly}
}

func runBackfill(t *testing.T, c goldcmp.Case) {
	src := newFakeSrc()
	src.mins = minutesFromRaw(t, c.Sub("minutes"))
	m := newEngineFor(c.Str("date"), src, nil)
	if d := c.Str("date"); d == "" {
		m.Opts.Date = "20260105"
	} else {
		m.Opts.Date = d
	}
	limit := ofFloat(c.Sub("limit"))
	openPrice := ofFloat(c.Sub("open_price"))
	t1, s1 := m.BackfillFirstSeal(c.Str("code"), int(ofFloat(c.Sub("mkt"))), limit, openPrice)
	second := c.Str("second_code")
	if second == "" {
		second = c.Str("code")
	}
	t2, s2 := m.BackfillFirstSeal(second, int(ofFloat(c.Sub("mkt"))), limit, openPrice)
	got := []any{[]any{nilOrStr(t1), nilOrStr(s1)}, []any{nilOrStr(t2), nilOrStr(s2)},
		src.calls["minute"]}
	eq(t, c.Name, c.Sub("want"), got)
	if c.Raw["until_gt_now"] == true {
		if !(m.bfHTTPUntil > m.now()) {
			t.Errorf("%s: 7709 无分时后应熔断 HTTP 兜底（until=%v now=%v）",
				c.Name, m.bfHTTPUntil, m.now())
		}
	}
}

func nilOrStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func runBackfillHTTP(t *testing.T, c goldcmp.Case) {
	m := newEngineFor("20260105", nil, nil)
	m.HTTP = stubHTTP{em: minutesHighFromRaw(t, c.Sub("em"))}
	limit := ofFloat(c.Sub("limit"))
	openPrice := ofFloat(c.Sub("open_price"))
	t1, s1 := m.BackfillFirstSeal(c.Str("code"), int(ofFloat(c.Sub("mkt"))), limit, openPrice)
	t2, s2 := m.BackfillFirstSeal(c.Str("code"), int(ofFloat(c.Sub("mkt"))), limit, openPrice)
	got := []any{[]any{nilOrStr(t1), nilOrStr(s1)}, []any{nilOrStr(t2), nilOrStr(s2)}}
	eq(t, c.Name, c.Sub("want"), got)
}

type stubHTTP struct {
	em    []MinuteHigh
	txPts []MinuteCum
}

func (s stubHTTP) EmMinuteBars(market int, code, date string) ([]MinuteHigh, error) {
	return s.em, nil
}
func (s stubHTTP) TXMinute(market int, code string) ([]MinuteCum, error) {
	return s.txPts, nil
}

func minutesHighFromRaw(t *testing.T, raw any) []MinuteHigh {
	var rows [][]any
	reMarshal(t, raw, &rows)
	out := make([]MinuteHigh, 0, len(rows))
	for _, r := range rows {
		out = append(out, MinuteHigh{HM: normCell(r[0]), High: ofFloat(r[1])})
	}
	return out
}

func runBarsFor(t *testing.T, c goldcmp.Case) {
	src := newFakeSrc()
	src.bars = barsTableFromRaw(t, c.Sub("fetch_table"))
	m := newEngineFor(c.Str("date"), src, nil)
	var mem []Bar
	reMarshal(t, c.Sub("mem"), &mem)
	key := barKey{c.Str("date"), c.Str("code")}
	if len(mem) > 0 {
		m.barsMem[key] = mem
		m.barsTS[key] = m.now()
	}
	var q *Quote
	if c.Raw["quote"] != nil {
		q = &Quote{}
		reMarshal(t, c.Raw["quote"], q)
		// 夹具用的是 7709 原始字段名（open/high/low/price/vol/amount），
		// Quote 里 vol/amount 与 vol_hand/amount_wan 是分开的两个字段。
		raw, _ := c.Raw["quote"].(map[string]any)
		q.Vol = ofFloat(raw["vol"])
		q.Amount = ofFloat(raw["amount"])
	}
	force := c.Raw["force"] == true
	bars := m.BarsFor(c.Str("code"), int(ofFloat(c.Sub("mkt"))),
		BarsOpts{Force: force, Quote: q})
	got := map[string]any{"bars": bars, "fetch_delta": m.BarsFetched()}
	eq(t, c.Name, c.Sub("want"), got)
}

func runPoolBars(t *testing.T, c goldcmp.Case) {
	m := newEngineFor(c.Str("date"), nil, nil)
	pc := map[string]map[string]*LianbanInfo{}
	reMarshal(t, c.Sub("pool_cache"), &pc)
	m.SetPoolCache(pc)
	ts := map[string]float64{}
	reMarshal(t, c.Sub("pool_ts"), &ts)
	m.poolTS = ts
	var newPool map[string]map[string]*LianbanInfo
	reMarshal(t, c.Sub("new_pool"), &newPool)
	calls := 0
	m.RunPool = func(dates []string, workers int, wall float64, count int) map[string]map[string]*LianbanInfo {
		calls++
		return newPool
	}
	got := m.PoolBars(PoolQuery{Dates: strList(c.Sub("dates")), Wait: c.Raw["wait"] == true})
	want, _ := c.Sub("want").(map[string]any)
	gm := map[string]any{"dates": sortedKeys(got)}
	if _, ok := want["lianban"]; ok {
		d := strList(c.Sub("dates"))[0]
		gm["lianban"] = got[d]["600001"].Lianban
	}
	if _, ok := want["ran"]; ok {
		gm["ran"] = calls
	}
	eq(t, c.Name, want, gm)
}

func sortedKeys(m map[string]map[string]*LianbanInfo) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func runUpdate(t *testing.T, c goldcmp.Case) {
	m := newEngineFor(c.Str("date"), nil, blocksFromRaw(c.Sub("blocks")))
	mkt := int(ofFloat(c.Sub("mkt")))
	var want map[string]any
	gw, _ := c.Sub("want").(map[string]any)
	want, _ = gw["row"].(map[string]any)
	var last *Row
	if list, ok := c.Sub("quotes").([]any); ok {
		for _, it := range list {
			q := quoteFromRaw(t, it)
			last = m.UpdateFromQuote(q, mkt, false)
		}
	} else {
		q := quoteFromRaw(t, c.Sub("quote"))
		last = m.UpdateFromQuote(q, mkt, false)
	}
	eq(t, c.Name+".row", want, gotRowFor(last, want))
	gotEv := make([]any, 0, len(m.Events))
	for _, e := range m.Events {
		gotEv = append(gotEv, []any{e.Time, e.Event})
	}
	eq(t, c.Name+".events", gw["events"], gotEv)
}

func runPollFix(t *testing.T, c goldcmp.Case) {
	src := newFakeSrc()
	src.mins = minutesFromRaw(t, c.Sub("minutes"))
	m := newEngineFor("20260105", src, blocksFromRaw(c.Sub("blocks")))
	q := quoteFromRaw(t, c.Sub("quote"))
	r1 := m.UpdateFromQuote(q, int(ofFloat(c.Sub("mkt"))), true)
	gw, _ := c.Sub("want").(map[string]any)
	w1, _ := gw["after_first"].(map[string]any)
	eq(t, c.Name+".first", w1, gotRowFor(r1, w1))
	// 人为污染成 poll（模拟「软件刚打开时看到的这次封板」/上次运行留下的状态）
	r1.FirstSeal, r1.FirstSealSrc = "14:50:00", "poll"
	r2 := m.UpdateFromQuote(quoteFromRaw(t, c.Sub("quote")), int(ofFloat(c.Sub("mkt"))), true)
	w2, _ := gw["after_second"].(map[string]any)
	eq(t, c.Name+".second", w2, gotRowFor(r2, w2))
}

func runUpdateNoBookStrict(t *testing.T, c goldcmp.Case) {
	// 严格对拍模式：复刻 Python update_from_quote 在「五档全空」时的现行为
	// （判成 touch、封单清零、多算一次炸板）。Go 生产默认是冻结状态，见 runNoBookGate。
	m := newEngineFor(c.Str("date"), nil, blocksFromRaw(c.Sub("blocks")))
	m.Opts.AllowStatusDropOnEmptyBook = true
	q1 := quoteFromRaw(t, c.Sub("quote"))
	q2 := quoteFromRaw(t, c.Sub("empty_quote"))
	mkt := int(ofFloat(c.Sub("mkt")))
	r1 := m.UpdateFromQuote(q1, mkt, false)
	r2 := m.UpdateFromQuote(q2, mkt, false)
	gw, _ := c.Sub("want").(map[string]any)
	w1, _ := gw["after_sealed"].(map[string]any)
	w2, _ := gw["after_empty"].(map[string]any)
	eq(t, c.Name+".sealed", w1, gotRowFor(r1, w1))
	eq(t, c.Name+".empty", w2, gotRowFor(r2, w2))
	eq(t, c.Name+".has_book", gw["has_book"], []any{HasBook(q1), HasBook(q2)})
}

func runTradeCalendarGolden(t *testing.T, c goldcmp.Case) {
	src := newFakeSrc()
	var rows []map[string]any
	reMarshal(t, c.Sub("bars"), &rows)
	bs := make([]tdx.Bar, 0, len(rows))
	for _, r := range rows {
		bs = append(bs, tdx.Bar{D: normCell(r["d"]), O: ofFloat(r["o"]), H: ofFloat(r["h"]),
			L: ofFloat(r["l"]), C: ofFloat(r["c"]), Vol: ofFloat(r["vol"]),
			Amount: ofFloat(r["amount"])})
	}
	src.bars = map[string][]tdx.Bar{"000001": bs}
	m := newEngineFor("20261113", src, nil)
	got := m.TradeCalendar(true, 40)
	eq(t, c.Name, c.Sub("want"), got)
}

func runRowsForOutput(t *testing.T, c goldcmp.Case) {
	m := newEngineFor(c.Str("date"), nil, blocksFromRaw(c.Sub("blocks")))
	rowsIn := rowsFromStateRaw(t, m, c.Sub("state"))
	_ = rowsIn
	rows := m.RowsForOutput()
	golden, _ := c.Sub("want").([]any)
	if len(golden) != len(rows) {
		t.Fatalf("%s: 行数 golden=%d got=%d", c.Name, len(golden), len(rows))
	}
	eq(t, c.Name, golden, rowsGot(rows, golden))
}

func runApplyPrecise(t *testing.T, c goldcmp.Case) {
	src := newFakeSrc()
	src.ticks = ticksFromRaw(t, c.Sub("ticks"))
	m := newEngineFor(c.Str("date"), src, blocksFromRaw(c.Sub("blocks")))
	m.Opts.Precise = true
	rowsIn := rowsFromStateRaw(t, m, c.Sub("state"))
	rows := m.ApplyPrecise(rowsIn)
	golden, _ := c.Sub("want").([]any)
	if len(golden) != len(rows) {
		t.Fatalf("%s: 行数 golden=%d got=%d", c.Name, len(golden), len(rows))
	}
	eq(t, c.Name, golden, rowsGot(rows, golden))
}

func runCacheRead(t *testing.T, c goldcmp.Case) {
	dir := t.TempDir()
	name := c.Str("file")
	writeRaw(t, filepath.Join(dir, name), c.Sub("content"))
	m := New(DefaultOptions())
	m.Opts.Date = c.Str("date")
	if m.Opts.Date == "" {
		m.Opts.Date = "20261113"
	}
	m.Opts.CacheDir = dir
	m.Now = fixedClock
	switch name {
	case "static_cache_20261113.json":
		m.LoadStaticCache()
		codes := make([]string, 0, len(m.Static))
		for k := range m.Static {
			codes = append(codes, k)
		}
		sort.Strings(codes)
		sample := map[string]any{}
		want, _ := c.Sub("want").(map[string]any)
		for code := range want["sample"].(map[string]any) {
			q := m.Static[code]
			if q == nil {
				continue
			}
			sample[code] = map[string]any{"name": q.Name, "price": q.Price,
				"prev_close": q.PrevClose, "limit_up": q.LimitUp, "limit_down": q.LimitDown,
				"float_mv_yi": q.FloatMvYi, "turnover": q.Turnover,
				"amount_wan": q.AmountWan, "src": q.Src}
		}
		eq(t, c.Name, want,
			map[string]any{"codes": codes, "n": len(m.Static), "sample": sample})
	case "bars_cache_20261113.json":
		m.LoadBarsCache()
		want, _ := c.Sub("want").(map[string]any)
		codes := make([]string, 0, len(m.barsMem))
		ts := map[string]any{}
		for k, v := range m.barsMem {
			codes = append(codes, k.code)
			ts[k.code] = m.barsTS[k]
			_ = v
		}
		sort.Strings(codes)
		sample := map[string]any{}
		for code := range want["sample"].(map[string]any) {
			sample[code] = m.barsMem[barKey{m.Opts.Date, code}]
		}
		tsWant := map[string]any{}
		for code := range want["ts"].(map[string]any) {
			tsWant[code] = m.barsTS[barKey{m.Opts.Date, code}]
		}
		eq(t, c.Name, want, map[string]any{"codes": codes,
			"n": len(m.barsMem), "sample": sample, "ts": tsWant})
	case "zt_pool_bars_cache.json":
		m.Opts.BoardGap = int(ofFloat(c.Sub("gap")))
		m.Opts.PoolWindow = int(ofFloat(c.Sub("window")))
		m.LoadPoolCache()
		want, _ := c.Sub("want").(map[string]any)
		dates := make([]string, 0, len(m.poolCache))
		for d := range m.poolCache {
			dates = append(dates, d)
		}
		sort.Strings(dates)
		sd, _ := want["sample_date"].(string)
		sample := map[string]any{}
		for code := range want["sample"].(map[string]any) {
			sample[code] = m.poolCache[sd][code]
		}
		eq(t, c.Name, want, map[string]any{"dates": dates,
			"n": len(m.poolCache), "sample_date": sd, "sample": sample})
	case "tick_sum_20261113.json":
		m.LoadTickCache()
		want, _ := c.Sub("want").(map[string]any)
		codes := make([]string, 0, len(m.tickSum))
		for k := range m.tickSum {
			codes = append(codes, k.code)
		}
		sort.Strings(codes)
		sample := map[string]any{}
		for code := range want["sample"].(map[string]any) {
			sample[code] = m.tickSum[tickKey{m.Opts.Date, code}]
		}
		eq(t, c.Name, want, map[string]any{"codes": codes,
			"n": len(m.tickSum), "sample": sample})
	default:
		t.Fatalf("未知缓存文件 %s", name)
	}
}

func runCacheGap(t *testing.T, c goldcmp.Case) {
	dir := t.TempDir()
	writeRaw(t, filepath.Join(dir, c.Str("file")), c.Sub("content"))
	m := New(DefaultOptions())
	m.Opts.Date = "20261113"
	m.Opts.CacheDir = dir
	m.Opts.BoardGap = int(ofFloat(c.Sub("gap")))
	m.Opts.PoolWindow = int(ofFloat(c.Sub("window")))
	m.LoadPoolCache()
	eq(t, c.Name, c.Sub("want"), map[string]any{"n": len(m.poolCache)})
}

// runCacheWriteShape 要求 Go 写出来的缓存文件字段名/结构与 Python 完全一致
// （Python 能读回去，P2/P3 互操作的基础）。
func runCacheWriteShape(t *testing.T, c goldcmp.Case) {
	dir := t.TempDir()
	m := New(DefaultOptions())
	m.Opts.Date = "20261113"
	m.Opts.CacheDir = dir
	m.Now = fixedClock

	// 先读 Python 写的原文件（在 testdata 里），再让 Go 写回，比字段名。
	for _, fn := range []string{"cache_bars_20261113.json", "cache_static_20261113.json",
		"cache_pool_bars.json", "cache_tick_sum_20261113.json"} {
		src := goldcmp.Path(t, fn)
		if _, err := os.Stat(src); err != nil {
			t.Skipf("缺 %s（lead 的缓存快照）", fn)
		}
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("读 %s: %v", src, err)
		}
		target := filepath.Join(dir, map[string]string{
			"cache_bars_20261113.json":     "bars_cache_20261113.json",
			"cache_static_20261113.json":   "static_cache_20261113.json",
			"cache_pool_bars.json":         POOLCacheFile,
			"cache_tick_sum_20261113.json": "tick_sum_20261113.json"}[fn])
		if err := os.WriteFile(target, b, 0o644); err != nil {
			t.Fatalf("复制 %s: %v", target, err)
		}
	}
	m.LoadAllCaches()
	if len(m.barsMem) == 0 || len(m.Static) == 0 || len(m.poolCache) == 0 || len(m.tickSum) == 0 {
		t.Fatalf("读 Python 缓存为空：bars=%d static=%d pool=%d tick=%d",
			len(m.barsMem), len(m.Static), len(m.poolCache), len(m.tickSum))
	}
	m.staticDirty = map[string]bool{}
	for code, q := range m.Static {
		m.staticRaw[code] = map[string]any{"name": q.Name, "limit_up": q.LimitUp}
		m.staticDirty[code] = true
	}
	if err := m.SaveBarsCache(false); err != nil {
		t.Fatalf("save bars: %v", err)
	}
	if err := m.SaveTickCache(); err != nil {
		t.Fatalf("save tick: %v", err)
	}
	if err := m.SavePoolCache(); err != nil {
		t.Fatalf("save pool: %v", err)
	}
	if err := m.SaveStaticCache(); err != nil {
		t.Fatalf("save static: %v", err)
	}
	want, _ := c.Sub("keys").(map[string]any)
	fileOf := map[string]string{
		"bars": "bars_cache_20261113.json", "static": "static_cache_20261113.json",
		"pool": POOLCacheFile, "tick": "tick_sum_20261113.json"}
	for name, keysAny := range want {
		fname, ok := fileOf[name]
		if !ok {
			t.Errorf("未知缓存标签 %s", name)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, fname))
		if err != nil {
			t.Fatalf("读回 %s: %v", name, err)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(raw, &top); err != nil {
			t.Fatalf("解析 %s: %v", name, err)
		}
		gotKeys := make([]string, 0, len(top))
		for k := range top {
			gotKeys = append(gotKeys, k)
		}
		sort.Strings(gotKeys)
		wantKeys := strList(keysAny)
		sort.Strings(wantKeys)
		if fmt.Sprint(gotKeys) != fmt.Sprint(wantKeys) {
			t.Errorf("%s 顶层字段名 golden=%v got=%v", name, wantKeys, gotKeys)
		}
	}
	// bar / lianban / tick 记录的字段名也要一致
	raw, err := os.ReadFile(filepath.Join(dir, "bars_cache_20261113.json"))
	if err != nil {
		t.Fatalf("读 bars: %v", err)
	}
	var bf barsCacheFile
	if err := json.Unmarshal(raw, &bf); err != nil {
		t.Fatalf("解析 bars: %v", err)
	}
	for _, v := range bf.Bars {
		b, _ := json.Marshal(v[0])
		var mm map[string]json.RawMessage
		json.Unmarshal(b, &mm)
		gk := make([]string, 0, len(mm))
		for k := range mm {
			gk = append(gk, k)
		}
		sort.Strings(gk)
		wk := strList(c.Sub("bar_keys"))
		sort.Strings(wk)
		if fmt.Sprint(gk) != fmt.Sprint(wk) {
			t.Errorf("bar 字段名 golden=%v got=%v", wk, gk)
		}
		break
	}
	raw, err = os.ReadFile(filepath.Join(dir, POOLCacheFile))
	if err != nil {
		t.Fatalf("读 pool: %v", err)
	}
	var pf poolCacheFile
	if err := json.Unmarshal(raw, &pf); err != nil {
		t.Fatalf("解析 pool: %v", err)
	}
	for _, pool := range pf.Pool {
		for _, v := range pool {
			b, _ := json.Marshal(v)
			var mm map[string]json.RawMessage
			json.Unmarshal(b, &mm)
			gk := make([]string, 0, len(mm))
			for k := range mm {
				gk = append(gk, k)
			}
			sort.Strings(gk)
			wk := strList(c.Sub("lianban_keys"))
			sort.Strings(wk)
			if fmt.Sprint(gk) != fmt.Sprint(wk) {
				t.Errorf("lianban 字段名 golden=%v got=%v", wk, gk)
			}
			break
		}
		break
	}
}

func runStateRoundtrip(t *testing.T, c goldcmp.Case) {
	dir := t.TempDir()
	writeRaw(t, filepath.Join(dir, "state_20260106.json"), c.Sub("file_content"))
	m := New(DefaultOptions())
	m.Opts.Date = "20260106"
	m.Opts.OutDir = dir
	m.Opts.Fresh = false
	m.Now = fixedClock
	if err := m.LoadState(); err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if len(m.State) != 3 {
		t.Fatalf("状态行数 got=%d", len(m.State))
	}
	rows := []*Row{m.State["600001"], m.State["600002"], m.State["600003"]}
	golden, _ := c.Sub("want").([]any)
	eq(t, c.Name, golden, rowsGot(rows, golden))
	gotTO := map[string]any{}
	for code, r := range m.State {
		gotTO[code] = r.TOld
	}
	eq(t, c.Name+".t_old", c.Sub("t_old"), gotTO)
}

// ---------------------------------------------------------------------------
// 端到端：五档 → merge_rt → update_from_quote → rows_for_output → fill_lianban → apply_precise
// ---------------------------------------------------------------------------

func runE2E(t *testing.T, c goldcmp.Case) {
	if clk := c.Str("clock"); clk != "" {
		if tm, err := time.ParseInLocation("2006-01-02T15:04:05", clk, time.Local); err == nil {
			fixedTime = tm
		}
	}
	defer func() { fixedTime = time.Date(2026, 11, 13, 15, 30, 0, 0, time.Local) }()

	src := newFakeSrc()
	src.bars = barsTableFromRaw(t, c.Sub("bars_table"))
	src.mins = minutesFromRaw(t, c.Sub("minutes"))
	src.ticks = ticksFromRaw(t, c.Sub("ticks"))
	reMarshal(t, c.Sub("raw_quotes"), &src.quotes)

	bl := realBlocks(t)
	o := DefaultOptions()
	o.Date = c.Str("date")
	o.Precise = true
	m := New(o)
	m.Src = src
	m.Bl = bl
	m.Now = fixedClock
	m.Mode = "live"

	for code, rec := range c.Sub("static").(map[string]any) {
		q := &Quote{}
		reMarshal(t, rec, q)
		m.SetStaticQuote(code, q, false)
	}

	watch := strList2(c.Sub("watch"))
	pairs := make([]CodeMkt, 0, len(watch))
	for _, w := range watch {
		pairs = append(pairs, CodeMkt{Code: w[0], Mkt: atoiQuick(w[1])})
	}
	q77, meta := m.TdxQuotes(pairs, "15:30:00")
	gotMeta := map[string]any{"req": meta.Req, "got": meta.Got, "mismatch": meta.Mismatch,
		"batches": meta.Batches, "err": meta.Err}
	eq(t, c.Name+".meta", c.Sub("meta"), gotMeta)

	quotes, srcs := m.MergeRT(q77, nil)
	gotSrcs := make([]string, 0, len(srcs))
	for k := range srcs {
		gotSrcs = append(gotSrcs, k)
	}
	sort.Strings(gotSrcs)
	eq(t, c.Name+".srcs", c.Sub("srcs"), gotSrcs)

	for _, w := range watch {
		code, mk := w[0], atoiQuick(w[1])
		q := quotes[code]
		if q == nil {
			continue
		}
		// 夹具这一支没走 one_round 的事件分支（只喂状态机 + open_price），保持一致
		row := m.UpdateFromQuote(q, mk, true)
		row.OpenPrice = q.Open
	}
	rows := m.RowsForOutput()
	rows = m.FillLianban(rows, quotes)
	rows = m.ApplyPrecise(rows)

	golden, _ := c.Sub("want").([]any)
	if len(golden) != len(rows) {
		t.Fatalf("%s: 行数 golden=%d got=%d（codes=%v）", c.Name, len(golden), len(rows),
			codesOf(rows))
	}
	eq(t, c.Name, golden, rowsGot(rows, golden))

	gotEv := make([]any, 0, len(m.Events))
	for _, e := range m.Events {
		gotEv = append(gotEv, []any{e.Time, e.Code, e.Event})
	}
	eq(t, c.Name+".events", c.Sub("want_events"), gotEv)
}

func codesOf(rows []*Row) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Code)
	}
	return out
}

func strList2(v any) [][]string {
	l, _ := v.([]any)
	out := make([][][]string, 0, len(l))
	res := [][]string{}
	for _, it := range l {
		row, _ := it.([]any)
		cur := []string{}
		for _, x := range row {
			cur = append(cur, normCell(x))
		}
		res = append(res, cur)
	}
	_ = out
	return res
}

func writeRaw(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("写 %s: %v", path, err)
	}
}
