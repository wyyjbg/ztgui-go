package engine

// 今天这一根的判定必须优先用**当日 quote 的 现价/日高**，不能用内存里那根旧 K 线。
//
// 现场 2026-12-01：fill_lianban 只在「首次/状态变了/每 N 轮」才重取日K，中间那些轮吃的是
// 缓存里那根旧根 ⇒ 600340 缓存收盘 1.17、现价早已 1.18（=涨停价），于是同一行
// 「状态=封板」而连板写着「7709日线(今日未封)」。

import "testing"

// ① 不吃请求，也不能用旧价：非 force 那条路照样把今天那根刷成五档的现价/日高。
func TestBarsForPatchesTodayWithoutRefetch(t *testing.T) {
	m := newTestEngine(t, "20261113")
	src := newFakeSrc()
	m.Src = src
	today := m.todayInt()
	key := barKey{m.Opts.Date, "600001"}
	seeded := []Bar{
		{D: today - 2, O: 10.0, H: 10.0, L: 9.9, C: 10.0},
		{D: today - 1, O: 10.0, H: 11.0, L: 10.0, C: 11.0}, // 昨天封死
		{D: today, O: 11.0, H: 12.0, L: 11.0, C: 12.0}}     // 缓存里停在 12.00
	m.barsMem[key] = seeded
	m.barsTS[key] = 12345.0
	q := &Quote{Code: "600001", Price: 12.10, High: 12.10, Low: 11.05, Open: 11.0,
		LimitUp: 12.10, PrevClose: 11.0}

	got := m.BarsFor("600001", 1, BarsOpts{Quote: q}) // 不 Force
	if src.calls["bars"] != 0 {
		t.Errorf("非 force 那条路发了 %d 次 K 线请求（省的是请求，不是新价）", src.calls["bars"])
	}
	last := got[len(got)-1]
	if last.C != 12.10 || last.H != 12.10 {
		t.Errorf("今天那根没跟着五档走：收 %.2f 高 %.2f，要 12.10/12.10", last.C, last.H)
	}
	if seeded[len(seeded)-1].C != 12.0 {
		t.Errorf("原地改了调用方手里那份切片（会串台）：%+v", seeded)
	}
	if m.barsTS[key] != 12345.0 {
		t.Errorf("非重取那条路挪了 barsTS，MaxAge 那条判据会被刷新的时间骗过")
	}
	// 日高只增不减：回包把高报小了，不能把已经印出来的高擦掉。
	q2 := &Quote{Code: "600001", Price: 12.10, High: 11.90, Low: 11.20}
	again := m.BarsFor("600001", 1, BarsOpts{Quote: q2})
	if l2 := again[len(again)-1]; l2.H != 12.10 {
		t.Errorf("日高被小值刷掉了：%+.2f，要保持 12.10", l2.H)
	}
}

// ② 端到端：缓存说「今日未封」而五档说正封死 ⇒ 连板按五档给，来源不带「今日未封」。
func TestLianbanTodayUsesQuotePriceNotStaleBar(t *testing.T) {
	m := newTestEngine(t, "20261113")
	src := newFakeSrc()
	m.Src = src
	today := m.todayInt()
	m.barsMem[barKey{m.Opts.Date, "600001"}] = []Bar{
		{D: today - 2, O: 10.0, H: 10.0, L: 9.9, C: 10.0},
		{D: today - 1, O: 10.0, H: 11.0, L: 10.0, C: 11.0},
		{D: today, O: 11.0, H: 12.0, L: 11.0, C: 12.0}} // 旧缓存：没够 12.10

	// 同一条行情，现价 12.10（正封死）
	r := &Row{Code: "600001", Name: "甲股", Market: "SH", Status: "sealed",
		LimitUp: 12.10, Price: 12.10}
	m.State["600001"] = r
	q := &Quote{Code: "600001", Price: 12.10, High: 12.10, Low: 11.05,
		LimitUp: 12.10, PrevClose: 11.0}
	m.FillLianban([]*Row{r}, map[string]*Quote{"600001": q})
	t.Logf("现价在涨停价上：连板=%d N天M板=%q 来源=%q", r.Lianban, r.NDayNBoard, r.LianbanSrc)
	if r.Lianban != 2 {
		t.Errorf("连板 = %d，要 2（昨封+今封；旧缓存那根 12.00 不该否决五档的 12.10）", r.Lianban)
	}
	if r.NDayNBoard != "2天2板" {
		t.Errorf("N天M板 = %q，要 2天2板", r.NDayNBoard)
	}
	if r.LianbanSrc != "7709日线" {
		t.Errorf("来源 = %q，要 7709日线（不该带「今日未封」）", r.LianbanSrc)
	}

	// 反过来：现价跌回 12.00（真炸了）⇒ 「今日未封」照旧，连板退回昨日数。
	r2 := &Row{Code: "600001", Name: "甲股", Market: "SH", Status: "fall",
		LimitUp: 12.10, Price: 12.00}
	m.State["600001"] = r2
	q2 := &Quote{Code: "600001", Price: 12.00, High: 12.10, Low: 11.90,
		LimitUp: 12.10, PrevClose: 11.0}
	m.FillLianban([]*Row{r2}, map[string]*Quote{"600001": q2})
	t.Logf("现价跌回：连板=%d 来源=%q", r2.Lianban, r2.LianbanSrc)
	if r2.Lianban != 1 || r2.LianbanSrc != "7709日线(今日未封)" {
		t.Errorf("跌回应当照实标未封：连板=%d 来源=%q", r2.Lianban, r2.LianbanSrc)
	}
}

// ③ 档位证据不能把「今天」数两遍：五档刷出来的那根和当日这笔成交是同一条证据。
func TestBandEvidenceDoesNotCountTodayTwice(t *testing.T) {
	m := newTestEngine(t, "20261113")
	today := m.todayInt()
	// 往日那根规规矩矩在 ±5% 里；只有今天这根越界（就是本轮五档刷出来的）。
	m.barsMem[barKey{m.Opts.Date, "600002"}] = []Bar{
		{D: today - 2, O: 3.20, H: 3.30, L: 3.18, C: 3.25},
		{D: today - 1, O: 3.25, H: 3.40, L: 3.24, C: 3.35},
		{D: today, O: 3.35, H: 3.58, L: 3.35, C: 3.58}} // +7%：越出 5% 档
	q := &Quote{Code: "600002", Name: "*ST乙", Mkt: 1, PrevClose: 3.35,
		Price: 3.58, Open: 3.35, High: 3.58, Low: 3.35, Qtime: "14:57:00"}
	up, _, _ := m.DeriveLimits("600002", q)
	if up != 3.52 || q.LimitSrc != "name" {
		t.Errorf("只有一条（当日）证据不该改档：涨停价 %.2f src=%q，要 3.52/name", up, q.LimitSrc)
	}
	// 往日凑够两条才改。
	m.barsMem[barKey{m.Opts.Date, "600002"}] = []Bar{
		{D: today - 3, O: 3.00, H: 3.31, L: 2.99, C: 3.30}, // 对 3.00 的 +10%
		{D: today - 2, O: 3.30, H: 3.63, L: 3.29, C: 3.63}, // 对 3.30 的 +10%
		{D: today - 1, O: 3.63, H: 3.65, L: 3.25, C: 3.35}, // 对 3.63 的 -7.7%
		{D: today, O: 3.35, H: 3.58, L: 3.35, C: 3.58}}
	if up2, _, _ := m.DeriveLimits("600002", q); up2 != 3.69 || q.LimitSrc != "price-over-name" {
		t.Errorf("往日已有越界证据时该改档：涨停价 %.2f src=%q，要 3.69/price-over-name", up2, q.LimitSrc)
	}
}
