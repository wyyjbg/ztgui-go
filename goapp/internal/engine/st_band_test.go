package engine

// st_band_test.go —— 2026-12-01 用户报「涨停列表里一些 ST/*ST 数据异常，既无首封又无末封」。
//
// 现场证据（`output\state_20261201.json` + 探针 `goapp\debug\stprobe`，站点 116.128.203.70）：
//
//	603378 *ST亚士  名字含 ST ⇒ 按 5% 档 ⇒ 涨停价 3.41。可它当日 昨收 3.25、最高 3.58、收 3.58
//	                （+10.15%，正好 = 3.25×1.1），分时 240 个点：09:32 起站上 3.58，全天没掉回。
//	                行上却是：状态 触板、首封 '-'、末封 '-'、开板 0，而 封板段 09:30-14:59（自相矛盾）。
//	002856 *ST美芝  同样按 5% 档（15.94），当日 最高 16.30、收 16.09（+5.5%）⇒ 全天没封过涨停，
//	                却被数出「开板 17 次」——那是按**假涨停价**量出来的假板。
//	日K 130 根（603378）：最大 +10.15%、最大 -10.00%、>9.5% 的有 3 根 ⇒ 5% 档必错。
//
// 三处修，各钉一条：
//	①  档位：名字里的 ST 只是先验，**当日成交**能推翻它（`BandRefutedByPrint`；
//	    界面那条 `Engine.bandFor`/`DeriveLimits` 与连板那条 `BoardRatio` 共用同一判据）。
//	②  换档之后，把按旧档量出来的 首封/末封/开板/封板段 清掉（`rebandRow`），别混着看。
//	③  「现价在涨停价上但卖一有量」（触板）那一支以前只补首触、不补首封 —— 算出来的 tt 直接丢掉，
//	    于是这类行永远没有首封，界面上就是「既无首封又无末封」。

import (
	"testing"

	"dingpan/internal/tdx"
)

// ① 判据本身：什么时候算"成交推翻了名字给的窄档"。
func TestBandRefutedByPrint(t *testing.T) {
	for _, tc := range []struct {
		why                       string
		prev, hi, lo, narrow, wid float64
		want                      bool
	}{
		{"现场 603378：收在 10% 档的涨停价上", 3.25, 3.58, 3.52, 0.05, 0.10, true},
		{"现场 002856：最高 16.30 越出 5% 档、还在 10% 档之内", 15.18, 16.30, 14.85, 0.05, 0.10, true},
		{"真 5% 的 ST 封死在 3.41：不许误改档", 3.25, 3.41, 3.30, 0.05, 0.10, false},
		{"+20% 那种缺口不是档位证据（留给 suspect 疑除权）", 3.25, 3.90, 3.20, 0.05, 0.10, false},
		{"跌停侧同理：-8.3% 说明不是 5% 档", 4.80, 4.85, 4.40, 0.05, 0.10, true},
		{"跌停侧 -10.4% 仍在 10% 档余地之内，算推翻", 4.80, 4.85, 4.30, 0.05, 0.10, true},
		{"跌停侧 -16.7% 明显不是档位问题（除权/复牌缺口）", 4.80, 4.85, 4.00, 0.05, 0.10, false},
		{"没有昨收就不改判", 0, 3.58, 3.52, 0.05, 0.10, false},
		{"板块档比窄档还低（不可能的输入）不动手", 3.25, 3.58, 3.52, 0.10, 0.05, false},
	} {
		if got := BandRefutedByPrint(tc.prev, tc.hi, tc.lo, tc.narrow, tc.wid); got != tc.want {
			t.Errorf("%s：BandRefutedByPrint(%v,%v,%v,%v,%v)=%v 要 %v",
				tc.why, tc.prev, tc.hi, tc.lo, tc.narrow, tc.wid, got, tc.want)
		}
	}
}

// ① 界面那条：ST 名字 + 成交证据够 ⇒ 涨停价按板块档给，并标出依据。
func TestDeriveLimitsFollowsPriceOverSTName(t *testing.T) {
	m := newTestEngine(t, "20261201")
	// 现场 603378 的 130 根窗口里有 42 根越出 ±5.6%；这里放三根代表（真实数量由 stprobe 量的）。
	m.barsMem[barKey{date: "20261201", code: "603378"}] = []Bar{
		{D: 20261126, O: 2.99, H: 3.29, L: 2.98, C: 3.25}, // +10%
		{D: 20261127, O: 3.25, H: 3.58, L: 3.24, C: 3.58}, // +10.15%
		{D: 20261130, O: 3.58, H: 3.60, L: 3.24, C: 3.25}, // -9.2%（越出 -5.6%）
	}
	q := &Quote{Code: "603378", Name: "*ST亚士", Mkt: 1, PrevClose: 3.25,
		Price: 3.58, Open: 3.33, High: 3.58, Low: 3.33, Qtime: "14:57:00"}
	up, dn, ok := m.DeriveLimits("603378", q)
	if !ok {
		t.Fatal("DeriveLimits 说取不到（昨收 3.25 是有的）")
	}
	if !near(up, 3.58) || !near(dn, 2.93) {
		t.Errorf("涨停/跌停价 = %.4f/%.4f，要 3.58/2.93（10%% 档，跌停价是 +0.5 截断）", up, dn)
	}
	if q.LimitSrc != "price-over-name" {
		t.Errorf("limit_src = %q，要 price-over-name（现场能看见是谁被改了档）", q.LimitSrc)
	}
	// 事件流里要有一条「档位改判」，而且同一只只报一次（别每轮刷屏）。
	n1 := len(m.Events)
	m.DeriveLimits("603378", q)
	if len(m.Events) != n1 {
		t.Errorf("同一只票的档位改判报了第二次：事件 %d → %d", n1, len(m.Events))
	}
	found := false
	for _, e := range m.Events {
		if e.Event == "档位改判" && e.Code == "603378" {
			found = true
		}
	}
	if !found {
		t.Errorf("事件流里没有「档位改判」：%v", m.Events)
	}

	// 冷启动第一轮：日K 还没进内存，只有当日这一条证据 ⇒ 先按名字走（下一轮自愈）。
	m0 := newTestEngine(t, "20261201")
	q0 := &Quote{Code: "603378", Name: "*ST亚士", Mkt: 1, PrevClose: 3.25,
		Price: 3.58, Open: 3.33, High: 3.58, Low: 3.33, Qtime: "09:40:00"}
	if up0, _, _ := m0.DeriveLimits("603378", q0); up0 != 3.41 || q0.LimitSrc != "name" {
		t.Errorf("证据不够两条时不该改档：涨停价 %.2f src=%q，要 3.41/name", up0, q0.LimitSrc)
	}

	// 真按 5% 走的 ST 不许被误改：成交就在 3.41 上，窗口里也没有越界的根。
	m2 := newTestEngine(t, "20261201")
	m2.barsMem[barKey{date: "20261201", code: "600001"}] = []Bar{
		{D: 20261127, O: 3.14, H: 3.25, L: 3.13, C: 3.25},
		{D: 20261130, O: 3.25, H: 3.41, L: 3.24, C: 3.41},
	}
	q2 := &Quote{Code: "600001", Name: "ST测试", Mkt: 1, PrevClose: 3.25,
		Price: 3.41, Open: 3.30, High: 3.41, Low: 3.30, Qtime: "14:57:00"}
	if up2, _, _ := m2.DeriveLimits("600001", q2); up2 != 3.41 || q2.LimitSrc != "name" {
		t.Errorf("真 5%% 档的 ST 被改了：涨停价 %.2f src=%q", up2, q2.LimitSrc)
	}
	// 创业板 ST 是 20% 档，ST 不收窄，本来就没有可推翻的东西。
	m3 := newTestEngine(t, "20261201")
	q3 := &Quote{Code: "300010", Name: "ST豆神", Mkt: 0, PrevClose: 3.99,
		Price: 4.30, Open: 4.05, High: 4.35, Low: 4.02, Qtime: "14:57:00"}
	if up3, _, _ := m3.DeriveLimits("300010", q3); !near(up3, 4.79) || q3.LimitSrc != "board" {
		t.Errorf("创业板 ST 应当按 20%% 档：涨停价 %.2f src=%q", up3, q3.LimitSrc)
	}
}

// ① 连板那条：窗口里够两条越界成交 ⇒ BoardRatio 也改按板块档（与界面同一口径）。
func TestBoardRatioBarsRefuteSTName(t *testing.T) {
	// 603378 那类：交易史全是 ±10%（两根就是两条证据：一根冲高 +10.15%，一根砸到 -10%）
	wide := []Bar{{D: 20261125, O: 3.15, H: 3.26, L: 3.14, C: 3.25},
		{D: 20261126, O: 3.26, H: 3.58, L: 3.25, C: 3.58}, // 前收 3.25 → 冲 3.58（+10.15%，越出 5% 档）
		{D: 20261127, O: 3.58, H: 3.60, L: 3.22, C: 3.30}} // 前收 3.58 → 砸到 3.22（-10%）
	if r, src := BoardRatio("603378", 1, wide, "*ST亚士"); r != 0.10 || src != "price-over-name" {
		t.Errorf("窗口有两条以上越界成交：BoardRatio = %.2f/%q，要 0.10/price-over-name", r, src)
	}
	// **只有一根**越界：那是 TestLUFlagsGuards 钉着的「单日 +9.97%」形状 —— 可能除权/脏数据，
	// 不许改档，让 LUFlags 标 suspect（疑除权）。
	one := []Bar{{D: 20260105, O: 10, H: 10.99, L: 10, C: 10.99},
		{D: 20260106, O: 10.99, H: 11.54, L: 10.99, C: 11.54},
		{D: 20260107, O: 11.54, H: 12.69, L: 11.54, C: 12.69}}
	if r, src := BoardRatio("600001", 1, one, "*ST甲"); r != 0.05 || src != "name" {
		t.Errorf("单根越界不该改档：BoardRatio = %.2f/%q，要 0.05/name", r, src)
	}
	// 老实封在 5% 的 ST：仍按名字给 5%（不能反过来把真 ST 放宽）。
	quiet := []Bar{{D: 20261130, O: 3.20, H: 3.30, L: 3.18, C: 3.25},
		{D: 20261201, O: 3.30, H: 3.41, L: 3.29, C: 3.41}}
	if r, src := BoardRatio("600002", 1, quiet, "ST测试"); r != 0.05 || src != "name" {
		t.Errorf("真 5%% 档被改了：BoardRatio = %.2f/%q，要 0.05/name", r, src)
	}
	// 创业板的 ST 不受影响（代码先定死 20%）。
	if r, src := BoardRatio("300010", 0, wide, "ST豆神"); r != 0.20 || src != "board" {
		t.Errorf("创业板 ST = %.2f/%q，要 0.20/board", r, src)
	}
}

// ③ 触板那一支以前把算出来的 tt 丢掉：这类行必须也拿到首封。
func TestTouchedRowAlsoGetsFirstSeal(t *testing.T) {
	src := newFakeSrc()
	src.mins["603378"] = sealSeries("09:30", "14:59", map[string][2]string{
		"a": {"09:32", "09:33"}, "b": {"09:36", "14:59"}})
	m := newTestEngine(t, "20261201")
	m.Src = src
	// 现价就在涨停价上，但卖一还挂着量 ⇒ IsSealed=false，走 touched 那一支
	q := &Quote{Code: "603378", Name: "*ST亚士", Mkt: 1, PrevClose: 3.25, LimitUp: 3.58,
		Price: 3.58, Open: 3.33, High: 3.58, Low: 3.33, Qtime: "10:00:00",
		Bid: [5]PriceVol{{P: 3.58, V: 1200}}, Ask: [5]PriceVol{{P: 3.58, V: 30}}}
	r := m.UpdateFromQuote(q, 1, true)
	if r.Status != "touch" {
		t.Fatalf("这条夹具应当判成触板（卖一有量），got %q", r.Status)
	}
	if r.FirstSeal != "09:32:00" || r.FirstSealSrc != "minute7709" {
		t.Errorf("触板行没拿到首封：%q/%q，要 09:32:00/minute7709", r.FirstSeal, r.FirstSealSrc)
	}
	if r.FirstTouch != "09:32:00" {
		t.Errorf("首触 = %q，要 09:32:00", r.FirstTouch)
	}
}

// ② 换档：按旧档量出来的东西必须清空，并且同一轮里按新档重新数出来。
func TestRebandClearsThenRefillsFromNewLimit(t *testing.T) {
	src := newFakeSrc()
	src.mins["603378"] = sealSeries("09:30", "14:59", map[string][2]string{
		"a": {"09:32", "09:33"}, "b": {"09:36", "14:59"}})
	m := newTestEngine(t, "20261201")
	m.Src = src
	// 第一轮：还是那个按名字给的假 5% 档（3.41），行上留下了按它量出来的东西
	old := &Quote{Code: "603378", Name: "*ST亚士", Mkt: 1, PrevClose: 3.25, LimitUp: 3.41,
		Price: 3.58, Open: 3.33, High: 3.58, Low: 3.33, Qtime: "09:50:00",
		Bid: [5]PriceVol{{P: 3.57, V: 900}}, Ask: [5]PriceVol{{P: 3.58, V: 10}}}
	r := m.UpdateFromQuote(old, 1, true)
	if r.FirstSeal == "-" || r.FirstSeal == "" {
		t.Fatalf("第一轮应当先拿到（错的）首封，好用来验证清空：got %q", r.FirstSeal)
	}
	m.bfDone["603378"] = true // 首封回补已经"数过"，不带 limit ⇒ 换档时必须手动作废
	m.bfCache["603378"] = &SealHit{Time: r.FirstSeal, Src: "minute7709"}
	wasSeal, wasLimit := r.FirstSeal, r.LimitUp

	// 第二轮：档位被成交推翻，涨停价变成 3.58
	nw := &Quote{Code: "603378", Name: "*ST亚士", Mkt: 1, PrevClose: 3.25, LimitUp: 3.58,
		Price: 3.58, Open: 3.33, High: 3.58, Low: 3.33, Qtime: "10:00:00",
		Bid: [5]PriceVol{{P: 3.58, V: 1200}}, Ask: [5]PriceVol{{P: 3.58, V: 30}}}
	r2 := m.UpdateFromQuote(nw, 1, true)
	if r2.LimitUp != 3.58 {
		t.Fatalf("涨停价没换过来：%v → %v", wasLimit, r2.LimitUp)
	}
	// 清空 → 按新档重算：09:32 才站上 3.58（09:30/09:31 只有 3.52，按旧档 3.41 是"开盘就封"）
	if r2.FirstSeal != "09:32:00" {
		t.Errorf("换档后首封 = %q，要按新档重算成 09:32:00（旧值 %q 是按 3.41 量出来的）", r2.FirstSeal, wasSeal)
	}
	if n := len(m.rebandNoted); n != 1 {
		t.Errorf("换档只应当报一次，rebandNoted=%d", n)
	}
}

// ②′ 换档发生在**盘后**（五档全空、状态机整支不跑）时，首封不能被清成 '-' 就没人管了。
// 这正是用户看界面的时间点（15:5x 收盘后），所以这一条必须单独钉。
func TestRebandAfterCloseStillFillsFirstSeal(t *testing.T) {
	src := newFakeSrc()
	src.mins["603378"] = sealSeries("09:30", "14:59", map[string][2]string{
		"a": {"09:32", "09:33"}, "b": {"09:36", "14:59"}})
	m := newTestEngine(t, "20261201")
	m.Src = src
	// 第一轮：还是按名字的 5% 档（3.41），有盘口 ⇒ 首封被填成"开盘就封"（错的那个数）
	withBook := &Quote{Code: "603378", Name: "*ST亚士", Mkt: 1, PrevClose: 3.25, LimitUp: 3.41,
		Price: 3.58, Open: 3.33, High: 3.58, Low: 3.33, Qtime: "14:55:00",
		Bid: [5]PriceVol{{P: 3.57, V: 900}}, Ask: [5]PriceVol{{P: 3.58, V: 10}}}
	r := m.UpdateFromQuote(withBook, 1, true)
	if r.FirstSeal != "09:30:00" {
		t.Fatalf("按旧档 3.41 量出来的首封应当是 09:30:00（全天都在 3.41 之上），got %q", r.FirstSeal)
	}
	// 第二轮：收盘后（五档全空）档位被推翻，涨停价变成 3.58
	afterClose := &Quote{Code: "603378", Name: "*ST亚士", Mkt: 1, PrevClose: 3.25, LimitUp: 3.58,
		Price: 3.58, Open: 3.33, High: 3.58, Low: 3.33, Qtime: "15:20:00"}
	r2 := m.UpdateFromQuote(afterClose, 1, true)
	if r2.FirstSeal != "09:32:00" {
		t.Errorf("盘后换档后首封 = %q，要按新档立刻补成 09:32:00（清成 '-' 界面上就是「无首封」）", r2.FirstSeal)
	}
	if r2.FirstSealSrc != "minute7709" {
		t.Errorf("首封来源 = %q，要 minute7709", r2.FirstSealSrc)
	}
}

// near 价格比较（分级别的浮点别用 ==）。
func near(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 0.004
}

// sealSeries 造一条全天分时：区间外 3.52（在 5% 档之上、10% 档之下），区间里 3.58。
// 这正是 603378 的形状：按 3.41 量是"全天封死"，按 3.58 量是 09:32 起封、中间掉过一次。
func sealSeries(from, to string, atLimit map[string][2]string) []tdx.MinutePoint {
	var pts []tdx.MinutePoint
	for v := hmMin(from); v <= hmMin(to); v++ {
		hh, mm := v/60, v%60
		if (hh == 11 && mm > 30) || hh == 12 {
			continue // 午休没有分时点
		}
		label := itoa2(hh) + ":" + itoa2(mm)
		p := 3.52
		for _, rng := range atLimit {
			if v >= hmMin(rng[0]) && v <= hmMin(rng[1]) {
				p = 3.58
			}
		}
		pts = append(pts, tdx.MinutePoint{Time: label, Price: p, Vol: 100})
	}
	return pts
}
