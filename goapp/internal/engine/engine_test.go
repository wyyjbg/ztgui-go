package engine

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"dingpan/internal/tdx"
)

// 这些单测是把 test_engine.py 里与引擎相关的断言搬成 Go（表驱动）。
// 每条都注明「Python 侧曾出过的 bug」，防止移植时把老毛病又写回来。

func clock(t time.Time) func() time.Time { return func() time.Time { return t } }

func newTestEngine(t *testing.T, date string) *Engine {
	t.Helper()
	o := DefaultOptions()
	o.Date = date
	m := New(o)
	m.Mode = "live"
	m.Now = clock(fixedTime)
	SetClock(func() float64 { return float64(fixedTime.UnixNano()) / 1e9 })
	t.Cleanup(func() {
		// 不让上一用例的异步池扫描跨过全局时钟的复位。
		m.CancelPool()
		m.WaitPool()
		SetClock(nil)
	})
	return m
}

func mustQ(t *testing.T, s string) *Quote {
	t.Helper()
	var q Quote
	if err := json.Unmarshal([]byte(s), &q); err != nil {
		t.Fatalf("解析行情: %v", err)
	}
	return &q
}

// 1) 时间归一。Python 坑：涨停列表里首封时间「有的带秒有的不带」，CSV/GUI 显示乱。
func TestNormHHMMSS(t *testing.T) {
	cases := map[string]string{
		"14:31": "14:31:00", "09:25:00": "09:25:00", "0925": "09:25:00",
		"20261112161453": "16:14:53", "161453": "16:14:53", "-": "-", "": "-",
		"  0925  ": "09:25:00", "9:5": "09:05:00", "16:14:": "16:14:00",
		"abc": "abc", "20261112": "20261112",
	}
	for in, want := range cases {
		if got := NormHHMMSS(in); got != want {
			t.Errorf("norm_hhmmss(%q) = %q，want %q", in, got, want)
		}
	}
}

// 2) 时间夹取。Python 坑：夜间跑批时 qtime=22:13 被写进 last_seal → 「晚上 10 点封板」脏数据。
func TestClampSessionHMS(t *testing.T) {
	cases := map[string]string{
		"09:00:00": "09:15:00", "09:14:59": "09:15:00", "09:15:00": "09:15:00",
		"11:45:00": "11:30:00", "12:59:59": "11:30:00", "11:30:00": "11:30:00",
		"13:00:00": "13:00:00", "22:13": "15:00:00", "15:00:01": "15:00:00",
		"-": "-", "": "-",
	}
	for in, want := range cases {
		if got := ClampSessionHMS(in); got != want {
			t.Errorf("clamp_session_hms(%q) = %q，want %q", in, got, want)
		}
	}
}

// 3) 涨停价取整。Python 坑：用 round() 是半偶舍入，交易所是「+0.5 截断」，会差一分。
func TestLimitPriceRounding(t *testing.T) {
	cases := []struct {
		prev, ratio, want float64
	}{
		{10.53, 0.10, 11.58}, {12.34, 0.10, 13.57}, {11.55, 0.20, 13.86},
		{10.0, 0.05, 10.50}, {3.0, 0.05, 3.15}, {10.0, 0.30, 13.0},
		{0.37, 0.10, 0.41}, {0, 0.10, 0}, {-1, 0.10, 0},
	}
	for _, c := range cases {
		if got := LimitPrice(c.prev, c.ratio); got != c.want {
			t.Errorf("limit_price(%v,%v) = %v，want %v", c.prev, c.ratio, got, c.want)
		}
	}
}

//  4. 板块涨跌停档位。Python 坑：北交所按 30%（代码段 43/83/87/92 + market=2），
//     ST 只有拿到名称才按 5%，创业板/科创板 20% 不受 ST 影响。
func TestLimitRatioBoards(t *testing.T) {
	cases := []struct {
		code  string
		mkt   int
		isST  bool
		ratio float64
	}{
		{"600000", 1, false, 0.10}, {"000001", 0, false, 0.10},
		{"300750", 0, false, 0.20}, {"688981", 1, false, 0.20},
		{"920157", 2, false, 0.30}, {"832004", 0, false, 0.30},
		{"600000", 1, true, 0.05}, {"300001", 0, true, 0.20},
	}
	for _, c := range cases {
		if got := LimitRatio(c.code, c.mkt, c.isST); got != c.ratio {
			t.Errorf("limit_ratio(%s,%d,%v) = %v，want %v", c.code, c.mkt, c.isST, got, c.ratio)
		}
	}
}

// 5) 状态机：封板 → 涨停价上有卖单(开板) → 回封 → 跌破。
// Python 坑：开板次数只在「跌破」时计数会漏掉「涨停价上挂着卖单」这一种炸板。
func TestStateMachineSealOpenResealFall(t *testing.T) {
	m := newTestEngine(t, "20260101")
	steps := []struct {
		q          string
		status     string
		openTimes  int
		firstSeal  string
		lastSeal   string
		lastOpen   string
		sealAmount float64
		board      string
	}{
		{`{"code":"300001","name":"300001","price":11.0,"prev_close":10.0,"open":10.0,
		   "bid":[[11.0,200000],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		   "qtime":"09:35:00","limit_up":11.0,"high":11.0,"low":10.0}`,
			"sealed", 0, "09:35:00", "09:35:00", "-", 11.0 * 200000 * 100, "早盘板"},
		{`{"code":"300001","name":"300001","price":11.0,"prev_close":10.0,"open":10.0,
		   "bid":[[11.0,150000],[0,0],[0,0],[0,0],[0,0]],"ask":[[11.0,3000],[0,0],[0,0],[0,0],[0,0]],
		   "qtime":"09:41:00","limit_up":11.0,"high":11.0,"low":10.0}`,
			"touch", 1, "09:35:00", "09:35:00", "09:41:00", 0, "早盘板"},
		{`{"code":"300001","name":"300001","price":11.0,"prev_close":10.0,"open":10.0,
		   "bid":[[11.0,180000],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		   "qtime":"09:46:00","limit_up":11.0,"high":11.0,"low":10.0}`,
			"sealed", 1, "09:35:00", "09:46:00", "09:41:00", 11.0 * 180000 * 100, "早盘板"},
		{`{"code":"300001","name":"300001","price":10.8,"prev_close":10.0,"open":10.0,
		   "bid":[[0,0],[0,0],[0,0],[0,0],[0,0]],"ask":[[10.8,5000],[0,0],[0,0],[0,0],[0,0]],
		   "qtime":"10:02:00","limit_up":11.0,"high":11.0,"low":10.0}`,
			"fall", 2, "09:35:00", "09:46:00", "10:02:00", 0, "早盘板"},
	}
	var row *Row
	for i, s := range steps {
		q := mustQ(t, s.q)
		row = m.UpdateFromQuote(q, 0, false)
		if row.Status != s.status {
			t.Errorf("第%d步 status=%s，want %s", i+1, row.Status, s.status)
		}
		if row.OpenTimes != s.openTimes {
			t.Errorf("第%d步 open_times=%d，want %d", i+1, row.OpenTimes, s.openTimes)
		}
		if row.FirstSeal != s.firstSeal {
			t.Errorf("第%d步 first_seal=%s，want %s（首封必须保持最早一次）",
				i+1, row.FirstSeal, s.firstSeal)
		}
		if row.LastSeal != s.lastSeal {
			t.Errorf("第%d步 last_seal=%s，want %s", i+1, row.LastSeal, s.lastSeal)
		}
		if row.LastOpen != s.lastOpen {
			t.Errorf("第%d步 last_open=%s，want %s", i+1, row.LastOpen, s.lastOpen)
		}
		if row.SealAmount != s.sealAmount {
			t.Errorf("第%d步 seal_amount=%v，want %v（=涨停价×买一量×100）",
				i+1, row.SealAmount, s.sealAmount)
		}
		if row.BoardTypeV != s.board {
			t.Errorf("第%d步 board_type=%s，want %s", i+1, row.BoardTypeV, s.board)
		}
	}
	if got := m.State["300001"]; got != row {
		t.Errorf("fall 行也必须留在状态里（不然下一轮回封接不上）")
	}
}

// 6) 一字板识别。Python 坑：今开=涨停价时 open_times=0 才叫「一字板」，开过板叫「开板一字」。
func TestOneWordBoard(t *testing.T) {
	q := mustQ(t, `{"code":"300002","price":5.5,"prev_close":5.0,"open":5.5,
		"bid":[[5.5,90000],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		"qtime":"09:25:00","limit_up":5.5}`)
	m := newTestEngine(t, "20260101")
	r := m.UpdateFromQuote(q, 0, false)
	if r.BoardTypeV != "一字板" {
		t.Errorf("一字板识别失败：%s", r.BoardTypeV)
	}
	if r.ObsTime != "09:25:00" {
		t.Errorf("obs_time=%s，want 09:25:00", r.ObsTime)
	}
}

//  7. 首封回补必须缓存「结果」。Python 坑：只记「算过了」的标记，第二次返回 None，
//     首封永远退化成 poll（= 软件打开时间）。
func TestBackfillCachesResult(t *testing.T) {
	src := newFakeSrc()
	src.mins = map[string][]tdx.MinutePoint{"600001": {
		{Time: "09:31", Price: 10.0, Vol: 1}, {Time: "09:32", Price: 11.0, Vol: 1},
		{Time: "09:33", Price: 11.0, Vol: 1}}}
	m := newTestEngine(t, "20260105")
	m.Src = src
	t1, s1 := m.BackfillFirstSeal("600001", 1, 11.0, 0.0)
	t2, s2 := m.BackfillFirstSeal("600001", 1, 11.0, 0.0)
	if t1 != "09:32:00" || s1 != "minute7709" {
		t.Errorf("回补结果 = (%v,%v)，want (09:32:00,minute7709)", t1, s1)
	}
	if t2 != t1 || s2 != s1 {
		t.Errorf("第二次回补必须吃到同一结果，got (%v,%v)", t2, s2)
	}
	if src.calls["minute"] != 1 {
		t.Errorf("分时只该请求一次，实际 %d 次", src.calls["minute"])
	}
}

// 8) 今开即涨停 → 首封 09:25:00（集合竞价），一个请求都不发。
func TestBackfillOpenAtLimit(t *testing.T) {
	src := newFakeSrc()
	m := newTestEngine(t, "20260105")
	m.Src = src
	t1, s1 := m.BackfillFirstSeal("600002", 1, 11.0, 11.0)
	if t1 != "09:25:00" || s1 != "open" {
		t.Errorf("今开即涨停应给 09:25:00/open，got (%v,%v)", t1, s1)
	}
	if src.calls["minute"] != 0 {
		t.Errorf("这一支不该发分时请求，实际 %d 次", src.calls["minute"])
	}
}

// dateSpySrc 记下每次分时请求问的是**哪一天**，并且只承认 want 那天有分时
// （复刻 7709 的真实行为：非交易日/周末问 0x0fb4 返回空）。
type dateSpySrc struct {
	inner *fakeSrc
	got   []int
	want  int
}

func (s *dateSpySrc) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	return s.inner.Bars(market, code, category, start, count)
}
func (s *dateSpySrc) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	s.got = append(s.got, date)
	if date != s.want {
		return nil, nil
	}
	return s.inner.MinuteAt(market, code, date)
}
func (s *dateSpySrc) HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error) {
	return s.inner.HistoryTicks(market, code, date, maxRows)
}
func (s *dateSpySrc) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) { return s.inner.Quotes(pairs) }

// 8b) 回补问的必须是 **Opts.Date** 那天，不是墙上时钟那天。
//
// 2026-11-28 实测坑：周末跑 `--date 20261127`，BackfillFirstSeal 原来用 todayInt()=20261128
// 去问分时 → 空 → 判成「7709 没分时」并把 HTTP 兜底熔断 900 秒 → 全天首触/首封一律补不出来
// → 「炸板未回封」的行 first_touch 恒 '-' → rows_for_output 把它们整行丢掉
// （Python 476 行 vs Go 441 行，三页签热度榜连带 11/150 格不同）。
// Python 的 minutes_for 用的是 `date or self.date`（zt_monitor.py:1963）→ 恒等于 --date。
func TestBackfillAsksOptsDate(t *testing.T) {
	inner := newFakeSrc()
	inner.mins["600003"] = []tdx.MinutePoint{
		{Time: "13:27", Price: 10.9, Vol: 1}, {Time: "13:28", Price: 11.0, Vol: 1},
		{Time: "13:29", Price: 11.0, Vol: 1}}
	spy := &dateSpySrc{inner: inner, want: 20261127}
	m := newTestEngine(t, "20261127")
	m.Now = clock(time.Date(2026, 11, 28, 10, 0, 0, 0, time.Local)) // 周六复盘
	m.Src = spy
	tt, srcv := m.BackfillFirstSeal("600003", 1, 11.0, 0.0)
	if tt != "13:28:00" || srcv != "minute7709" {
		t.Errorf("回补=(%q,%q)，want (13:28:00,minute7709)；问过的日期=%v", tt, srcv, spy.got)
	}
	for _, d := range spy.got {
		if d != 20261127 {
			t.Errorf("回补问了 %d，应当只问 Opts.Date=20261127", d)
		}
	}
}

// 8c) 炸板未回封的行只有回补出 first_touch 才活下来 —— 这就是那个 bug 的用户可见后果。
func TestFallRowNeedsBackfillToSurvive(t *testing.T) {
	q := mustQ(t, `{"code":"600004","name":"乙股","price":10.9,"prev_close":10.0,"open":10.2,
		"limit_up":11.0,"bid":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		"ask":[[10.9,100],[0,0],[0,0],[0,0],[0,0]],"qtime":"15:00:00"}`)
	run := func(backfill bool) (int, string) {
		inner := newFakeSrc()
		inner.mins["600004"] = []tdx.MinutePoint{{Time: "13:28", Price: 11.0, Vol: 1}}
		m := newTestEngine(t, "20261127")
		m.Now = clock(time.Date(2026, 11, 28, 10, 0, 0, 0, time.Local))
		m.Src = &dateSpySrc{inner: inner, want: 20261127}
		r := m.UpdateFromQuote(q, 1, backfill)
		return len(m.RowsForOutput()), r.FirstTouch
	}
	n1, ft1 := run(true)
	if ft1 == "-" || n1 != 1 {
		t.Errorf("backfill=true 应当留下这一行：first_touch=%q 行数=%d", ft1, n1)
	}
	n0, ft0 := run(false)
	if n0 != 0 {
		t.Errorf("backfill=false 时这行应被 rows_for_output 丢掉，got 行数=%d first_touch=%q", n0, ft0)
	}
}

// 9) src=poll 的首封要被回补纠正（含上次运行留下的状态）。
func TestPollFirstSealCorrected(t *testing.T) {
	src := newFakeSrc()
	src.mins = map[string][]tdx.MinutePoint{"600006": {
		{Time: "09:31", Price: 10.0, Vol: 1}, {Time: "09:32", Price: 11.0, Vol: 1}}}
	m := newTestEngine(t, "20260105")
	m.Src = src
	q := mustQ(t, `{"code":"600006","name":"甲股","price":11.0,"prev_close":10.0,"open":10.5,
		"bid":[[11.0,100],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		"qtime":"14:50:00","limit_up":11.0,"float_mv_yi":10}`)
	r := m.UpdateFromQuote(q, 1, true)
	if r.FirstSeal != "09:32:00" || r.FirstSealSrc != "minute7709" {
		t.Errorf("首封应取回补值，got %s/%s", r.FirstSeal, r.FirstSealSrc)
	}
	r.FirstSeal, r.FirstSealSrc = "14:50:00", "poll"
	r2 := m.UpdateFromQuote(q, 1, true)
	if r2.FirstSeal != "09:32:00" {
		t.Errorf("被 poll 污染的首封没被纠正：%s", r2.FirstSeal)
	}
}

//  10. 炸板未回封（fall）也要进输出行。Python 坑：只留 sealed/touch，
//     「炸板未回封」永远 0 只（2026-11-12 用户反馈「炸板的数据不对」）。
func TestRowsForOutputKeepsFallRows(t *testing.T) {
	m := newTestEngine(t, "20260105")
	seed := func(code, status, firstTouch string, amt float64) {
		r := m.Blank(code, code, 1)
		r.Status, r.FirstTouch, r.SealAmount = status, firstTouch, amt
		m.State[code] = r
		m.stateOrder = append(m.stateOrder, code)
	}
	seed("600001", "sealed", "09:30:00", 1.0)
	seed("600002", "touch", "09:40:00", 0.0)
	seed("600003", "fall", "10:20", 0.0) // 摸过板又掉下来：必须留
	seed("600004", "fall", "-", 0.0)     // 从没摸板：必须丢
	rows := m.RowsForOutput()
	if len(rows) != 3 {
		t.Fatalf("行数 = %d，want 3（fall 但今天触及过涨停的要留着）", len(rows))
	}
	want := []string{"600001", "600002", "600003"}
	got := []string{}
	for _, r := range rows {
		got = append(got, r.Code)
	}
	if fmtSlices(want) != fmtSlices(got) {
		t.Errorf("排序 got=%v want=%v（sealed→touch→fall，同级按封单金额降序）", got, want)
	}
	// 时间列统一补秒（Python 坑：10:20 这种不带秒的会一路带到 CSV）
	if rows[2].FirstTouch != "10:20:00" {
		t.Errorf("first_touch 没归一：%s", rows[2].FirstTouch)
	}
}

func fmtSlices(xs []string) string {
	out := "["
	for i, x := range xs {
		if i > 0 {
			out += " "
		}
		out += x
	}
	return out + "]"
}

// 11) pool_bars(wait=True) 必须把「已缓存日期」和「这次新算的日期」一起返回。
// Python 坑：直接 return got，把缓存日期丢了 → 板块周期历史日 zt_n 全 0。
func TestPoolBarsWaitMergesCache(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.SetPoolCache(map[string]map[string]*LianbanInfo{
		"20260101": {"600001": {Lianban: 1}}})
	m.poolTS = map[string]float64{"20260101": 0}
	m.RunPool = func(dates []string, w int, wall float64, count int) map[string]map[string]*LianbanInfo {
		return map[string]map[string]*LianbanInfo{"20260102": {"600002": {Lianban: 2}}}
	}
	got := m.PoolBars(PoolQuery{Dates: []string{"20260101", "20260102"}, Wait: true})
	if len(got) != 2 {
		t.Fatalf("pool_bars(wait=True) 只给了 %d 天，want 2", len(got))
	}
	if _, ok := got["20260101"]; !ok {
		t.Errorf("缓存的日期被丢了")
	}
}

//  12. 「今天」的池新鲜度。2026-12-01 改过一次口径，三条都要钉住：
//     盘中 30 分钟内 → 吃缓存；盘中超 30 分钟 → **不硬等**：先给旧池、后台重扫；
//     收盘以后（过了 15:05）→ 当日池已定盘，永久吃缓存，一次都不扫。
//
// 原来这条钉的是「超 30 分钟就同步重扫」，而那正是三页每次重启白等 47.6 秒的来源
// （见 pool_fresh_test.go 与 GO_迁移结果 §18.2）。
func TestPoolBarsTodayFreshness(t *testing.T) {
	m := newTestEngine(t, "20261113") // fixedTime = 2026-11-13 15:30 → 今天就是它
	today := m.todayStr()
	var runMu sync.Mutex
	ran := 0
	noteRan := func() { runMu.Lock(); ran++; runMu.Unlock() }
	ranCount := func() int { runMu.Lock(); defer runMu.Unlock(); return ran }

	m.SetPoolCache(map[string]map[string]*LianbanInfo{today: {"600001": {Lianban: 1}}})
	m.poolTS = map[string]float64{today: m.now() - 60}
	m.RunPool = func(dates []string, w int, wall float64, count int) map[string]map[string]*LianbanInfo {
		noteRan()
		return nil
	}
	if got := m.PoolBars(PoolQuery{Dates: []string{today}, Wait: true}); len(got) != 1 || ranCount() != 0 {
		t.Errorf("30 分钟内该吃缓存：got=%d ran=%d", len(got), ranCount())
	}

	// 盘中超 30 分钟：调用方不等，先吃旧池（后台那一遍照跑）。
	m.Now = clock(time.Date(2026, 11, 13, 10, 0, 0, 0, time.Local))
	m.poolTS[today] = m.now() - 3600
	m.RunPool = func(dates []string, w int, wall float64, count int) map[string]map[string]*LianbanInfo {
		noteRan()
		return map[string]map[string]*LianbanInfo{today: {"600001": {Lianban: 3}}}
	}
	got := m.PoolBars(PoolQuery{Dates: []string{today}, Wait: true})
	if got[today]["600001"].Lianban != 1 {
		t.Errorf("这一轮该先给旧池（连板 1），实际 %v", got[today]["600001"].Lianban)
	}
	deadline := time.Now().Add(2 * time.Second)
	for ranCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond) // 后台那一遍得起得来，否则旧池会永远旧下去
	}
	if ranCount() == 0 {
		t.Errorf("超 30 分钟没把重扫丢到后台")
	}

	// 收盘后：定盘，永久吃缓存。
	m.Now = clock(time.Date(2026, 11, 13, 15, 30, 0, 0, time.Local))
	m.poolTS[today] = m.now() - 7200
	before := ranCount()
	if got2 := m.PoolBars(PoolQuery{Dates: []string{today}, Wait: true}); got2[today]["600001"].Lianban != 1 ||
		ranCount() != before {
		t.Errorf("收盘后当日池已定盘，不该再扫：ran=%d→%d", before, ranCount())
	}
}

// 13) 五档够用时不该再发 K 线请求：直接更新最后一根的 开/高/低/现价。
// Python 坑：fill_lianban 每轮把全部行重取一遍（46 行 = 0.50 秒）。
func TestBarsForQuoteUpdatesLastBar(t *testing.T) {
	m := newTestEngine(t, "20260105")
	today := atoiQuick(m.todayStr())
	src := newFakeSrc()
	m.Src = src
	m.barsMem[barKey{"20260105", "600001"}] = []Bar{
		{D: today - 1, O: 9.5, H: 10.0, L: 9.4, C: 9.9, V: 100, A: 990},
		{D: today, O: 10.0, H: 10.5, L: 9.8, C: 10.2, V: 200, A: 2040}}
	m.barsTS[barKey{"20260105", "600001"}] = m.now()
	q := &Quote{Open: 10.1, High: 11.0, Low: 9.9, Price: 11.0, Vol: 500, Amount: 5500}
	bars := m.BarsFor("600001", 1, BarsOpts{Force: true, Quote: q})
	if src.calls["bars"] != 0 {
		t.Errorf("五档够用时还发了 %d 次 K 线请求", src.calls["bars"])
	}
	last := bars[len(bars)-1]
	if last.C != 11.0 || last.H != 11.0 || last.V != 500 || last.O != 10.1 {
		t.Errorf("最后一根没被五档更新：%+v", last)
	}
	if len(bars) != 2 || bars[0].D != today-1 {
		t.Errorf("历史根被动了：%+v", bars)
	}
}

// 14) 状态不变不重取日K，状态变了（封板→炸板）才重取。
// Python 坑：连板数不会因为股价抖动而变，每轮重取纯属浪费（46 行 0.50s→0.02s）。
func TestFillLianbanRefetchOnlyOnStateChange(t *testing.T) {
	m := newTestEngine(t, "20260105")
	src := newFakeSrc()
	today := atoiQuick(m.todayStr())
	src.bars = map[string][]tdx.Bar{"600001": {
		{D: itoa(today - 2), O: 9, H: 9, L: 9, C: 9},
		{D: itoa(today - 1), O: 9, H: 9.9, L: 9, C: 9.9},
		{D: itoa(today), O: 9.95, H: 10.89, L: 9.95, C: 10.89}}}
	m.Src = src
	rows := []*Row{{Code: "600001", Name: "甲股", Market: "SH", Status: "sealed"}}
	m.State["600001"] = rows[0]
	m.FillLianban(rows, nil)
	n1 := src.calls["bars"]
	m.RoundNo++
	m.FillLianban(rows, nil)
	n2 := src.calls["bars"]
	m.RoundNo++
	rows[0].Status = "touch"
	m.FillLianban(rows, nil)
	n3 := src.calls["bars"]
	if n1 != 1 || n2 != 1 || n3 != 2 {
		t.Errorf("日K请求数 %d/%d/%d，want 1/1/2", n1, n2, n3)
	}
}

// 15) 炸板未回封：连板已经断了，显示「昨日连板数」并标来源。
// Python 坑：直接把今天那根的连板数（0）显示出来，用户以为「连板丢了」。
func TestFillLianbanBrokenStreakShowsPrev(t *testing.T) {
	m := newTestEngine(t, "20260207")
	src := newFakeSrc()
	src.bars = map[string][]tdx.Bar{"000012": {
		{D: "20260205", O: 10, H: 10, L: 10, C: 10},
		{D: "20260206", O: 10.05, H: 11, L: 10.05, C: 11},
		{D: "20260207", O: 11.1, H: 11.6, L: 11, C: 11.3}}}
	m.Src = src
	rows := []*Row{{Code: "000012", Name: "乙股", Market: "SZ", Status: "touch", LimitUp: 12.10}}
	m.FillLianban(rows, nil)
	if rows[0].Lianban != 1 {
		t.Errorf("炸板行连板数 = %v，want 1（昨日连板）", rows[0].Lianban)
	}
	if rows[0].NDayNBoard != "" {
		t.Errorf("炸板行不该有 N天M板：%s", rows[0].NDayNBoard)
	}
	if rows[0].LianbanSrc != "7709日线(今日未封)" {
		t.Errorf("来源标签没标今日未封：%s", rows[0].LianbanSrc)
	}
}

// 16) 开盘前还没有当天那根 K 线 → 退回昨收口径，连板数不能被清空。
// Python 坑：asof=今天 拿不到 K 线就整行没连板数。
func TestFillLianbanBeforeOpenFallsBackToPrevDay(t *testing.T) {
	m := newTestEngine(t, "20260208")
	src := newFakeSrc()
	src.bars = map[string][]tdx.Bar{"600011": {
		{D: "20260205", O: 9, H: 9, L: 9, C: 9},
		{D: "20260206", O: 9.05, H: 9.9, L: 9.05, C: 9.9},
		{D: "20260207", O: 9.95, H: 10.89, L: 9.95, C: 10.89}}}
	m.Src = src
	rows := []*Row{{Code: "600011", Name: "甲股", Market: "SH", Status: "sealed", LimitUp: 11.98}}
	m.FillLianban(rows, nil)
	if rows[0].Lianban != 2 {
		t.Errorf("开盘前连板数被清空了：%v", rows[0].Lianban)
	}
	if !strings.Contains(rows[0].LianbanSrc, "昨收20260207") {
		t.Errorf("来源没标昨收口径：%s", rows[0].LianbanSrc)
	}
}

// 17) 没有 7709 时不能覆盖已有连板数，只把来源标清楚。
// Python 坑：无脑重算把东财池给的连板数清成 0。
func TestFillLianbanWithoutSrcKeepsValue(t *testing.T) {
	m := newTestEngine(t, "20260207")
	m.Src = nil
	rows := []*Row{{Code: "600011", Market: "SH", Status: "sealed", Lianban: 7}}
	m.FillLianban(rows, nil)
	if rows[0].Lianban != 7 {
		t.Errorf("没 7709 时连板数被改了：%v", rows[0].Lianban)
	}
	if !strings.Contains(rows[0].LianbanSrc, "东财池") {
		t.Errorf("来源没标东财池：%s", rows[0].LianbanSrc)
	}
}

// 18) 逐笔口径：炸板未回封的票「最后一段结束」本身就是一次开板。
// Python 坑：只数「段与段之间」，炸板次数恒为 0。
func TestApplyPreciseLastSegmentCountsAsOpen(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.Opts.Precise = true
	src := newFakeSrc()
	src.ticks = map[string][]tdx.Tick{"600011": {
		{Time: "10:19", Price: 10.89, Vol: 5}, {Time: "10:20", Price: 10.89, Vol: 5},
		{Time: "13:05", Price: 10.20, Vol: 5}, {Time: "13:06", Price: 10.10, Vol: 5}}}
	m.Src = src
	r := m.Blank("600011", "丁股", 1)
	r.Status, r.LimitUp, r.FirstTouch, r.FirstSeal = "fall", 10.89, "10:19:00", "10:19:00"
	m.State["600011"] = r
	m.stateOrder = append(m.stateOrder, "600011")
	rows := m.ApplyPrecise([]*Row{r})
	if rows[0].OpenTimes != 1 {
		t.Errorf("炸板未回封开板次数 = %d，want 1", rows[0].OpenTimes)
	}
	if rows[0].OpenTimesSrc != "tick" {
		t.Errorf("open_times_src = %s，want tick", rows[0].OpenTimesSrc)
	}
	if rows[0].TickFirstSeal != "10:19:00" {
		t.Errorf("tick_first_seal 没补秒：%s", rows[0].TickFirstSeal)
	}
}

// 19) 竞价一字板：逐笔把 vol=0 的竞价段过滤掉了，要用开盘价把首封校正到 09:25:00。
func TestApplyPreciseAuctionOneWord(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.Opts.Precise = true
	src := newFakeSrc()
	src.ticks = map[string][]tdx.Tick{"300001": {
		{Time: "10:00", Price: 11.0, Vol: 3}, {Time: "10:01", Price: 11.0, Vol: 3}}}
	m.Src = src
	r := m.Blank("300001", "乙股", 0)
	r.Status, r.LimitUp, r.FirstTouch, r.FirstSeal, r.OpenPrice =
		"sealed", 11.0, "09:25:00", "09:25:00", 11.0
	rows := m.ApplyPrecise([]*Row{r})
	if rows[0].FirstSeal != "09:25:00" || rows[0].FirstSealSrc != "tick" {
		t.Errorf("竞价一字首封 = %s/%s，want 09:25:00/tick",
			rows[0].FirstSeal, rows[0].FirstSealSrc)
	}
	if rows[0].BoardTypeV != "一字板" {
		t.Errorf("板型 = %s，want 一字板", rows[0].BoardTypeV)
	}
}

// 20) 集合竞价：7709 现价字段是 0，必须用五档竞价价顶上。
// Python 坑：不顶上就整轮候选为空、开盘前涨停列表 0 行。
func TestTdxQuotesAuctionPriceFallback(t *testing.T) {
	m := newTestEngine(t, "20260105")
	src := newFakeSrc()
	src.quotes = []tdx.Quote{{Market: 1, Code: "600011", Price: 0, LastClose: 9.90,
		Bid1: 10.89, BidVol1: 5000}}
	m.Src = src
	got, meta := m.TdxQuotes([]CodeMkt{{Code: "600011", Mkt: 1}}, "09:20:00")
	q := got["600011"]
	if q == nil || q.Price != 10.89 || !q.PreOpen {
		t.Errorf("竞价价没顶上：%+v", q)
	}
	if meta.Got != 1 {
		t.Errorf("竞价记录没计入 got：%+v", meta)
	}
}

// 21) 回显代码校验：北交所一类代码服务器会回「张冠李戴」的记录，不等就丢。
// Python 坑：请求 832004 回的是 600839 的全零记录，串了数据。
func TestTdxQuotesRejectsMismatchedCode(t *testing.T) {
	m := newTestEngine(t, "20260105")
	src := newFakeSrc()
	src.passThru = true // 让「张冠李戴」的回显记录真的回到引擎手里
	src.quotes = []tdx.Quote{{Market: 0, Code: "600839", Price: 0, LastClose: 0}}
	m.Src = src
	got, meta := m.TdxQuotes([]CodeMkt{{Code: "832004", Mkt: 0}}, "09:30:00")
	if len(got) != 0 || meta.Mismatch != 1 {
		t.Errorf("张冠李戴的记录没丢掉：got=%d mismatch=%d", len(got), meta.Mismatch)
	}
}

// 22) 静态字段缺失时用 7709 昨收推算涨停价（HTTP 全挂也能判涨停）。
func TestDeriveLimitsFromPrevClose(t *testing.T) {
	m := newTestEngine(t, "20260105")
	q := &Quote{PrevClose: 10.53, Name: "某某"}
	up, dn, ok := m.DeriveLimits("000530", q)
	if !ok || up != 11.58 || dn != 9.48 {
		t.Errorf("推算涨跌停 = %v/%v，want 11.58/9.48", up, dn)
	}
	qs := &Quote{PrevClose: 3.0, Name: "*ST某某"}
	if up, _, _ := m.DeriveLimits("000010", qs); up != 3.15 {
		t.Errorf("ST 涨停价 = %v，want 3.15", up)
	}
}

// 23) merge_rt：7709 的动态字段盖到静态快照上，缺的用 HTTP 值。
func TestMergeRTOverlay(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.SetStaticQuote("000530", &Quote{Name: "某某", LimitUp: 11.58, LimitDown: 9.48,
		FloatMvYi: 20, Turnover: 6, Src: "tx-static"}, false)
	q77 := map[string]*Quote{"000530": {Code: "000530", Price: 11.58, PrevClose: 10.53,
		Open: 10.60, High: 11.58, Low: 10.5,
		Bid: [5]PriceVol{{11.58, 500}}, Ask: [5]PriceVol{{0, 0}}}}
	merged, srcs := m.MergeRT(q77, nil)
	q := merged["000530"]
	if q == nil || q.LimitUp != 11.58 || q.Name != "某某" || srcs["000530"] != "tdx" {
		t.Errorf("合并结果不对：%+v srcs=%v", q, srcs)
	}
	if !IsSealed(q) {
		t.Errorf("合并后的行情判不出封板（静态涨停价 + 7709 五档）")
	}
}

// 24) 旧状态里的东财池字段要清空重算。
// Python 坑：断点续跑把上次从池子抄来的首封/炸板次数一直显示出来（「炸板数据不对」）。
func TestLoadStateClearsPoolSourcedFields(t *testing.T) {
	dir := t.TempDir()
	doc := `{"date":"20260106","saved":"2026-01-06T15:00:00","stocks":{
	 "600001":{"code":"600001","name":"甲股","status":"sealed","first_seal":"09:31:00",
	   "first_seal_src":"pool","open_times":4,"open_times_src":"pool","first_touch":"09:30:00"},
	 "600002":{"code":"600002","name":"乙股","status":"fall","first_seal":"10:00:00",
	   "first_seal_src":"东财池(7709缺分笔)","open_times":2,"open_times_src":"东财池",
	   "first_touch":"10:00:00"},
	 "600003":{"code":"600003","name":"丙股","status":"sealed","first_seal":"09:40:00",
	   "first_seal_src":"tick","open_times":1,"open_times_src":"tick"}}}`
	if err := writeFile(dir+"/state_20260106.json", []byte(doc)); err != nil {
		t.Fatalf("写状态: %v", err)
	}
	m := newTestEngine(t, "20260106")
	m.Opts.OutDir = dir
	m.Opts.Fresh = false
	if err := m.LoadState(); err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	a := m.State["600001"]
	if a.FirstSeal != "-" || a.FirstSealSrc != "-" || a.OpenTimes != 0 || a.OpenTimesSrc != "-" {
		t.Errorf("pool 来源的字段没清空：%+v", a)
	}
	if a.TOld != "09:30:00" {
		t.Errorf("first_touch 没留底（_t_old=%q）", a.TOld)
	}
	b := m.State["600002"]
	if b.FirstSeal != "-" || b.OpenTimes != 0 {
		t.Errorf("「东财池(...)」前缀也要清（startswith 语义）：%+v", b)
	}
	if c := m.State["600003"]; c.FirstSeal != "09:40:00" || c.OpenTimes != 1 {
		t.Errorf("tick 来源的字段不该被清：%+v", c)
	}
}

// 25) 日线涨停判定：分级别取整、除权断链、假板防护。
func TestLUFlagsGuards(t *testing.T) {
	cases := []struct {
		name  string
		bars  []Bar
		code  string
		mkt   int
		st    bool
		wantL int
		susp  bool
	}{
		{"主板二连板+一字", []Bar{{D: 20260105, O: 10, H: 10.99, L: 10, C: 10.99},
			{D: 20260106, O: 11, H: 12.09, L: 11, C: 12.09},
			{D: 20260107, O: 13.30, H: 13.30, L: 13.30, C: 13.30}}, "600001", 1, false, 2, false},
		{"ST 单日 +9.97% 必不是涨停", []Bar{{D: 20260105, O: 10, H: 10.99, L: 10, C: 10.99},
			{D: 20260106, O: 10.99, H: 11.54, L: 10.99, C: 11.54},
			{D: 20260107, O: 11.54, H: 12.69, L: 11.54, C: 12.69}}, "600001", 1, true, 0, true},
		{"除权跳空断链", []Bar{{D: 20260105, O: 10, H: 10, L: 10, C: 10},
			{D: 20260106, O: 8.2, H: 9.02, L: 8.2, C: 9.02},
			{D: 20260107, O: 9.02, H: 9.92, L: 9.02, C: 9.92}}, "600002", 1, false, 1, false},
	}
	for _, c := range cases {
		name := c.code
		if c.st {
			name = "*ST" + name
		}
		info := LianbanFromBars(c.bars, c.code, c.mkt, name, 20260107, PoolGap, PoolWindow)
		if info == nil {
			t.Errorf("%s: 没算出连板", c.name)
			continue
		}
		if info.Lianban != c.wantL {
			t.Errorf("%s: 连板 = %d，want %d", c.name, info.Lianban, c.wantL)
		}
		if info.Suspect != c.susp {
			t.Errorf("%s: suspect = %v，want %v", c.name, info.Suspect, c.susp)
		}
	}
	// 假板防护：无名主板，窗口里出现过 +10% ⇒ 必是 10% 档，恰好 +5.00% 不算涨停
	fake := []Bar{{D: 20260105, O: 10, H: 10, L: 10, C: 10},
		{D: 20260106, O: 10.2, H: 11, L: 10.2, C: 11},
		{D: 20260107, O: 11, H: 11.55, L: 11, C: 11.55}}
	info := LianbanFromBars(fake, "600003", 1, "", 20260107, PoolGap, PoolWindow)
	if info.Ratio != 0.10 || info.RatioSrc != "bars" || info.Lianban != 0 {
		t.Errorf("假板防护失效：ratio=%v src=%v lb=%v", info.Ratio, info.RatioSrc, info.Lianban)
	}
	// 无名 + 窗口内波动都 ≤5.5% ⇒ 按 ST 5% 试，来源必须标 bars5?（fill_lianban 会加 ?ST）
	quiet := []Bar{{D: 20260105, O: 10, H: 10, L: 10, C: 10},
		{D: 20260106, O: 10.05, H: 10.5, L: 10, C: 10.5},
		{D: 20260107, O: 10.5, H: 10.5, L: 10.4, C: 10.45}}
	if r, src := BoardRatio("600004", 1, quiet, ""); r != 0.05 || src != "bars5?" {
		t.Errorf("无名quiet 反推档位 = %v/%v，want 0.05/bars5?", r, src)
	}
}

// 26) N天M板 波段口径：gap=4 是跟东财逐只对拍标定出来的，window 上限要生效。
func TestWaveGapAndWindow(t *testing.T) {
	bars := []Bar{{D: 20260129, O: 9, H: 9, L: 9, C: 9},
		{D: 20260130, O: 9.05, H: 9.9, L: 9.05, C: 9.9},
		{D: 20260202, O: 9.95, H: 10.5, L: 9.9, C: 10.5},
		{D: 20260203, O: 10.4, H: 11.2, L: 10.3, C: 11.2},
		{D: 20260204, O: 11.3, H: 12.32, L: 11.3, C: 12.32},
		{D: 20260205, O: 12.4, H: 13.55, L: 12.4, C: 13.55},
		{D: 20260206, O: 13.6, H: 14.91, L: 13.6, C: 14.91}}
	got4 := LianbanFromBars(bars, "600005", 1, "某股", 20260206, 4, 30)
	if got4.NDay != [2]int{6, 4} || got4.NDayNBoard != "6天4板" {
		t.Errorf("gap=4 波段 = %v/%s，want [6 4]/6天4板", got4.NDay, got4.NDayNBoard)
	}
	got2 := LianbanFromBars(bars, "600005", 1, "某股", 20260206, 2, 30)
	if got2.NDay != [2]int{3, 3} {
		t.Errorf("gap=2 应断段：%v", got2.NDay)
	}
	gotW := LianbanFromBars(bars, "600005", 1, "某股", 20260206, 4, 3)
	if gotW.NDay != [2]int{3, 3} {
		t.Errorf("window=3 上限没生效：%v", gotW.NDay)
	}
	if gotW.Boards == nil || len(gotW.Boards) != 3 {
		t.Errorf("波段涨停日不对：%v", gotW.Boards)
	}
}

// 27) 概念/风格按当日共现热度排序 + 「…(+N)」截断。
func TestRankHotBlocksOrderAndTruncate(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.Opts.ConceptMax = 3
	m.Opts.StyleMax = 2
	m.Bl = mapBlocks{m: map[string]Blocks{
		"A": {ConceptAll: []string{"热", "冷", "中", "A", "B", "C"},
			StyleAll: []string{"S1", "S2", "S3"}},
		"B": {ConceptAll: []string{"热", "中"}, StyleAll: []string{"S1"}},
		"C": {ConceptAll: []string{"热"}, StyleAll: []string{"S2"}}}}
	for _, c := range []string{"A", "B", "C"} {
		r := m.Blank(c, c, 1)
		r.Status = "sealed"
		m.State[c] = r
		m.stateOrder = append(m.stateOrder, c)
	}
	rows := m.RowsForOutput()
	if rows[0].ConceptBlocks != "热、中、A…(+3)" {
		t.Errorf("概念列 = %q，want 热、中、A…(+3)", rows[0].ConceptBlocks)
	}
	if rows[0].ConceptHot != "热(3)、中(2)、A(1)" {
		t.Errorf("热度列 = %q，want 热(3)、中(2)、A(1)", rows[0].ConceptHot)
	}
	if rows[0].StyleBlocks != "S1、S2…(+1)" {
		t.Errorf("风格列 = %q，want S1、S2…(+1)", rows[0].StyleBlocks)
	}
	if rows[0].ConceptFull != "热、中、A、B、C、冷" || rows[0].StyleFull != "S1、S2、S3" {
		t.Errorf("full 列没按热度重排：%q / %q", rows[0].ConceptFull, rows[0].StyleFull)
	}
	// style_count 只在 _fill_blocks 里写（rank_hot_blocks 不写），保持 Python 口径
	if rows[0].StyleCount != 0 {
		t.Errorf("style_count 不该被 rank_hot_blocks 改写：%d", rows[0].StyleCount)
	}
}

// 28) 情绪温度分档文案逐字照搬。
func TestTempLabelBands(t *testing.T) {
	cases := []struct {
		v    float64
		want string
	}{
		{0, "冰点（只做超跌修复）"}, {19.9, "冰点（只做超跌修复）"},
		{20, "退潮（轻仓/观望）"}, {39.9, "退潮（轻仓/观望）"},
		{40, "温和（可正常做修复）"}, {59.9, "温和（可正常做修复）"},
		{60, "亢奋（做龙头、控回撤）"}, {79.9, "亢奋（做龙头、控回撤）"},
		{80, "过热（只减不加）"}, {100, "过热（只减不加）"},
	}
	for _, c := range cases {
		if got := TempLabel(c.v); got != c.want {
			t.Errorf("temp_label(%v) = %q，want %q", c.v, got, c.want)
		}
	}
}

// 29) 时段/交易时间判定：午休不算盘中，收盘竞价算盘中。
// Python 侧只有 market_phase（没有 is_trading_time），Go 这层是从 phase 推的。
func TestMarketPhaseAndTradingTime(t *testing.T) {
	day := time.Date(2026, 11, 13, 0, 0, 0, 0, time.Local)
	cases := []struct {
		hh, mm  int
		phase   string
		trading bool
	}{
		{8, 59, "pre", false}, {9, 10, "auction", true}, {9, 25, "auction", true},
		{9, 26, "open", true}, {11, 30, "open", true}, {11, 31, "break", false},
		{12, 59, "break", false}, {13, 0, "open", true}, {14, 57, "closed_auction", true},
		{15, 5, "closed_auction", true}, {15, 6, "after", false}, {22, 13, "after", false},
	}
	for _, c := range cases {
		tm := day.Add(time.Duration(c.hh)*time.Hour + time.Duration(c.mm)*time.Minute)
		if got := MarketPhase(tm); got != c.phase {
			t.Errorf("market_phase(%02d:%02d) = %s，want %s", c.hh, c.mm, got, c.phase)
		}
		if got := IsTradingTime(tm); got != c.trading {
			t.Errorf("is_trading_time(%02d:%02d) = %v，want %v", c.hh, c.mm, got, c.trading)
		}
	}
	if ph := MarketPhase(time.Date(2026, 11, 14, 10, 0, 0, 0, time.Local)); ph != "weekend" {
		t.Errorf("周六应判 weekend，got %s", ph)
	}
}

// 30) 交易日历 + 上一交易日（不再逐日回找东财）。
func TestTradeCalendarAndPrevDay(t *testing.T) {
	m := newTestEngine(t, "20260209")
	src := newFakeSrc()
	src.bars = map[string][]tdx.Bar{"000001": {
		{D: "20260205", O: 1, H: 1, L: 1, C: 1}, {D: "20260206", O: 1, H: 1, L: 1, C: 1},
		{D: "20260207", O: 1, H: 1, L: 1, C: 1}, {D: "20260208 09:30", O: 1, H: 1, L: 1, C: 1}}}
	m.Src = src
	cal := m.TradeCalendar(true, 60)
	if len(cal) != 4 {
		t.Fatalf("日历根数 = %d，want 4（带时间的分钟线根要被过滤掉）", len(cal))
	}
	if got := m.PrevTradeDay("20260209"); got != "20260208" {
		t.Errorf("上一交易日 = %s，want 20260208", got)
	}
	if got := m.PrevTradeDay("20260205"); got != "" {
		t.Errorf("日历头之前该给空串，got %s", got)
	}
}

// 31) 逐笔结论缓存：limit 变了要作废；同 limit 且 5 分钟内吃上次结论。
func TestTickSummaryCache(t *testing.T) {
	m := newTestEngine(t, "20260105")
	src := newFakeSrc()
	src.ticks = map[string][]tdx.Tick{"600001": {
		{Time: "10:00", Price: 11, Vol: 3}, {Time: "10:01", Price: 11, Vol: 3}}}
	m.Src = src
	if _, ok := m.TickSummary("600001", 1, 11.0, false); !ok {
		t.Fatalf("第一次该出结论")
	}
	if _, ok := m.TickSummary("600001", 1, 11.0, false); !ok {
		t.Errorf("第二次该吃缓存")
	}
	if src.calls["ticks"] != 1 {
		t.Errorf("分笔请求 %d 次，want 1", src.calls["ticks"])
	}
	res2, ok := m.TickSummary("600001", 1, 12.0, false)
	if !ok || res2.FirstSeal != "" {
		t.Errorf("limit 变了要按新价重算（got ok=%v fs=%q）", ok, res2.FirstSeal)
	}
	if src.calls["ticks"] != 1 {
		t.Errorf("分笔明细该吃 ticks_of 缓存（只请求一次），实际 %d 次", src.calls["ticks"])
	}
}

// 32) 分笔全空要熔断 15 分钟（盘中 7709 不提供当天 0x0fb5）。
func TestTickSummaryCircuitBreaker(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.Src = newFakeSrc()
	for i := 0; i < 3; i++ {
		if _, ok := m.TickSummary("60000"+itoa(i), 1, 11.0, false); ok {
			t.Errorf("第%d次不该有结论", i+1)
		}
	}
	if m.tickOffUntil <= m.now() {
		t.Errorf("连续 3 只空分笔后该熔断 15 分钟")
	}
	before := m.Src.(*fakeSrc).calls["ticks"]
	if _, ok := m.TickSummary("600009", 1, 11.0, false); ok {
		t.Errorf("熔断期内不该出结论")
	}
	if m.Src.(*fakeSrc).calls["ticks"] != before {
		t.Errorf("熔断期内还去请求分笔（白等）")
	}
}

// 33) Rows()/Status() 是给 api 层的出口：字段名必须和 Python 行字典一致。
func TestAPIContractFields(t *testing.T) {
	m := newTestEngine(t, "20260105")
	r := m.Blank("600001", "甲股", 1)
	r.Status = "sealed"
	m.State["600001"] = r
	m.stateOrder = append(m.stateOrder, "600001")
	rows := m.Rows()
	if len(rows) != 1 {
		t.Fatalf("Rows() 行数 = %d", len(rows))
	}
	for _, k := range FIELDS {
		if _, ok := rows[0][k]; !ok {
			t.Errorf("行里缺列 %s", k)
		}
	}
	if len(rows[0]) != len(FIELDS) {
		t.Errorf("列数 = %d，want %d", len(rows[0]), len(FIELDS))
	}
	st := m.Status()
	for _, k := range []string{"date", "mode", "phase", "round_no", "watch", "rows",
		"sealed", "touch", "fall", "pool_src", "tdx_dead", "precise"} {
		if _, ok := st[k]; !ok {
			t.Errorf("Status() 缺字段 %s", k)
		}
	}
	b, err := json.Marshal(RowsJSON(m.RowsForOutput()))
	if err != nil {
		t.Fatalf("行序列化失败: %v", err)
	}
	for _, k := range []string{`"first_seal"`, `"first_touch"`, `"last_seal"`, `"last_open"`,
		`"tick_first_seal"`, `"tick_first_touch"`, `"status"`, `"seal_amount"`,
		`"lianban"`, `"n_day_n_board"`, `"open_times"`, `"concept_blocks"`,
		`"first_seal_src"`, `"open_times_src"`, `"obs_time"`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("JSON 里缺字段名 %s：%s", k, string(b))
		}
	}
}

// 34) 表驱动：封单金额口径 = 涨停价 × 买一量(手) × 100（与东财涨停池一致）。
func TestSealAmountFormula(t *testing.T) {
	q := mustQ(t, `{"code":"300001","price":11.0,"limit_up":11.0,
		"bid":[[11.0,200000],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]]}`)
	if got := SealAmount(q); got != 220000000 {
		t.Errorf("seal_amount = %v，want 2.2 亿", got)
	}
}

// 35) 盘后/周末「五档队列全空」的闸门（跨语言对拍 tools/go_parity.py 抓到的）。
// 现象：15:01 之后（以及次日凌晨）7709 不回盘口，Go 把当日已封板的 38 行全刷成 fall、
// 封单清零。Python 侧 has_book() 就是为这个场景写的（收盘后五档全 0 的记录不参与判定级对拍），
// 所以 Go 里判定级字段也必须吃同一个闸门：无盘口只更新价格类字段，不动 status/seal_amount/开板。
func TestNoBookGateKeepsSealedState(t *testing.T) {
	m := newTestEngine(t, "20261113")
	sealed := mustQ(t, `{"code":"600410","name":"甲股","price":14.70,"prev_close":14.52,
		"open":14.50,"high":14.70,"low":14.40,"vol_hand":1000,
		"bid":[[14.70,30000],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		"qtime":"14:55:00","amount_wan":1000,"turnover":5,"float_mv_yi":10,"limit_up":14.70}`)
	r := m.UpdateFromQuote(sealed, 1, false)
	if r.Status != "sealed" || r.SealAmount == 0 {
		t.Fatalf("先要有一行当日封板：%s / %v", r.Status, r.SealAmount)
	}
	beforeAmt, beforeOpen, beforeStatus := r.SealAmount, r.OpenTimes, r.Status

	empty := mustQ(t, `{"code":"600410","name":"甲股","price":14.70,"prev_close":14.52,
		"open":14.50,"high":14.70,"low":14.40,"vol_hand":1000,
		"bid":[[0,0],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		"qtime":"15:20:00","amount_wan":1000,"turnover":5,"float_mv_yi":10,"limit_up":14.70}`)
	if HasBook(empty) {
		t.Fatalf("这条记录本该没有盘口（has_book=false）")
	}
	r2 := m.UpdateFromQuote(empty, 1, false)
	if r2.Status != beforeStatus {
		t.Errorf("无盘口把 status 从 %s 改成了 %s", beforeStatus, r2.Status)
	}
	if r2.SealAmount != beforeAmt {
		t.Errorf("无盘口把 seal_amount 从 %v 清成 %v", beforeAmt, r2.SealAmount)
	}
	if r2.OpenTimes != beforeOpen {
		t.Errorf("无盘口凭空多算了一次炸板：%d → %d", beforeOpen, r2.OpenTimes)
	}
	if r2.LastSeal != r.LastSeal {
		t.Errorf("无盘口不该改 last_seal：%s → %s", r.LastSeal, r2.LastSeal)
	}
	// 价格类字段照常更新（obs_time 被 clamp_session_hms 夹到 15:00:00，正是「晚上十点封板」
	// 那种脏数据的防线），并留一条 reason 标注给前端
	if r2.Price != 14.70 || r2.ObsTime != "15:00:00" {
		t.Errorf("价格类字段没更新：price=%v obs=%s", r2.Price, r2.ObsTime)
	}
	if r2.Reason != NoBookNote {
		t.Errorf("reason 没标注：%q", r2.Reason)
	}
	if rows := m.RowsForOutput(); len(rows) != 1 || rows[0].Status != "sealed" {
		t.Errorf("输出行被刷掉了：%+v", rows)
	}
}

// 36) 有盘口时该正常降级：从涨停价上掉下来 → fall、封单清零、开板 +1。
func TestNoBookGateDoesNotBlockRealFall(t *testing.T) {
	m := newTestEngine(t, "20261113")
	sealed := mustQ(t, `{"code":"600410","price":14.70,"prev_close":14.52,"open":14.50,
		"bid":[[14.70,30000],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		"qtime":"14:55:00","limit_up":14.70,"float_mv_yi":10}`)
	r := m.UpdateFromQuote(sealed, 1, false)
	if r.Status != "sealed" {
		t.Fatalf("第一步该是封板，got %s", r.Status)
	}
	down := mustQ(t, `{"code":"600410","price":14.10,"prev_close":14.52,"open":14.50,
		"bid":[[14.09,200],[0,0],[0,0],[0,0],[0,0]],"ask":[[14.10,300],[0,0],[0,0],[0,0],[0,0]],
		"qtime":"14:57:00","limit_up":14.70,"float_mv_yi":10}`)
	r2 := m.UpdateFromQuote(down, 1, false)
	if r2.Status != "fall" {
		t.Errorf("有盘口且跌破涨停该转 fall，got %s", r2.Status)
	}
	if r2.SealAmount != 0 {
		t.Errorf("fall 行封单该清零，got %v", r2.SealAmount)
	}
	if r2.OpenTimes != 1 {
		t.Errorf("封板→跌破该计一次开板，got %d", r2.OpenTimes)
	}
	if r2.Reason != "" {
		t.Errorf("正常判定路径不该写 reason：%q", r2.Reason)
	}
}

// 38) 空盘口的**新行**不能凭空进涨停列表（_blank 默认 status='touch'）。
// 没有「当日最后已知状态」可保留时，按价格本身判：在涨停价上→touch，否则→fall。
func TestNoBookGateOnNewRowDoesNotCreatePhantom(t *testing.T) {
	m := newTestEngine(t, "20261113")
	// 一只从没摸板的票，盘后空盘口记录
	q := mustQ(t, `{"code":"600900","price":9.20,"prev_close":9.10,"open":9.10,
		"bid":[[0,0],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		"qtime":"15:20:00","limit_up":10.01}`)
	r := m.UpdateFromQuote(q, 1, false)
	if r.Status != "fall" {
		t.Errorf("新行 + 空盘口 + 不在涨停价上，status=%s，want fall", r.Status)
	}
	if rows := m.RowsForOutput(); len(rows) != 0 {
		t.Errorf(" phantom 行进了输出：%+v", rows)
	}
	// 同一只票若现价就在涨停价上（收盘价=涨停价），空盘口也给 touch（与 Python 一致）
	m2 := newTestEngine(t, "20261113")
	q2 := mustQ(t, `{"code":"600901","price":10.01,"prev_close":9.10,"open":9.10,
		"bid":[[0,0],[0,0],[0,0],[0,0],[0,0]],"ask":[[0,0],[0,0],[0,0],[0,0],[0,0]],
		"qtime":"15:20:00","limit_up":10.01}`)
	if r2 := m2.UpdateFromQuote(q2, 1, false); r2.Status != "touch" {
		t.Errorf("新行 + 空盘口 + 在涨停价上，status=%s，want touch", r2.Status)
	}
}

// 39) 指数 K 线要按「带涨跌家数」解，否则日期会解成 94045021 这种垃圾（交易日历废掉）。
func TestIsIndexBarCode(t *testing.T) {
	cases := []struct {
		mkt  int
		code string
		want bool
	}{
		{1, "000001", true},  // 上证指数（沪市 000xxx 全是指数）
		{0, "000001", false}, // 平安银行（深市同码是个股）
		{1, "000300", true}, {1, "000905", true}, {1, "000688", true},
		{0, "399001", true}, {0, "399006", true},
		{1, "880904", true}, {0, "880904", true},
		{1, "600519", false}, {1, "688981", false}, {0, "300750", false},
		{0, "002102", false}, {1, "510300", false}, {2, "920157", false},
	}
	for _, c := range cases {
		if got := IsIndexBarCode(c.mkt, c.code); got != c.want {
			t.Errorf("IsIndexBarCode(%d,%s) = %v，want %v", c.mkt, c.code, got, c.want)
		}
	}
}
