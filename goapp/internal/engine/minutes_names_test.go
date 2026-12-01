package engine

import (
	"errors"
	"testing"
	"time"

	"dingpan/internal/tdx"
)

// fakeSrc2 只把分时/日K造出来：模拟「周日拿 20261115 去问 0x0fb4 → 0 点，
// 而 20261113 → 240 点」这个真实站点行为（2026-11-15 实测）。
// err 非空 = 站点**报错**（连接断/响应不完整），与「答了但没给行」是两回事：
// 前者是抖动、要重试，后者是结论、别重试（复盘 §7-A4）。
type fakeSrc2 struct {
	mins  map[int][]tdx.MinutePoint
	bars  []tdx.Bar
	err   error
	calls map[int]int // 按日期数 0x0fb4 的问数（诊断「白问」用）
}

func (f *fakeSrc2) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	return f.bars, nil
}
func (f *fakeSrc2) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	if f.calls == nil {
		f.calls = map[int]int{}
	}
	f.calls[date]++
	if f.err != nil {
		return nil, f.err
	}
	return f.mins[date], nil
}
func (f *fakeSrc2) HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error) {
	return nil, nil
}
func (f *fakeSrc2) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) { return nil, nil }

func minutePts(n int) []tdx.MinutePoint {
	out := make([]tdx.MinutePoint, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, tdx.MinutePoint{Time: "09:30", Price: 10 + float64(i)/100, Vol: int64(i)})
	}
	return out
}

// TestMinutesForAtWalksBackToTradeDay 界面分时的修复：日期落在非交易日时必须按交易日历
// 回退到最近的交易日，并把实际日期回报出去（前端要标出来，不能悄悄换一天）。
func TestMinutesForAtWalksBackToTradeDay(t *testing.T) {
	e := New(DefaultOptions())
	e.Src = &fakeSrc2{mins: map[int][]tdx.MinutePoint{20261113: minutePts(240)}}
	e.Cal = []int{20261110, 20261111, 20261112, 20261113} // 升序交易日

	got, src, used := e.MinutesForAt("600519", 1, MinutesOpts{Date: 20261115, UseSrc: true})
	if len(got) != 240 {
		t.Fatalf("应回退到 20261113 拿到 240 点，得到 %d 点", len(got))
	}
	if used != 20261113 {
		t.Fatalf("实际交易日没回报对：used=%d", used)
	}
	if src != "7709 0x0fb4" {
		t.Fatalf("来源标签不对：%q", src)
	}
	// 缓存里也得记着实际日期，否则第二次命中缓存后前端拿不到日期
	pts2, src2, used2 := e.MinutesForAt("600519", 1, MinutesOpts{Date: 20261115, UseSrc: true})
	if len(pts2) != 240 || used2 != 20261113 || src2 != src {
		t.Fatalf("缓存命中后日期/来源丢了：n=%d used=%d src=%q", len(pts2), used2, src2)
	}
}

// TestMinutesForNoWalkBack 判定路径（首封/逐笔精确定位）必须**不**回退：
// Python 就是拿墙上时钟日期去问，空就是空。Go 擅自回退会让跨语言对拍出现假差异。
func TestMinutesForNoWalkBack(t *testing.T) {
	e := New(DefaultOptions())
	e.Src = &fakeSrc2{mins: map[int][]tdx.MinutePoint{20261113: minutePts(240)}}
	e.Cal = []int{20261110, 20261111, 20261112, 20261113}

	pts, src := e.MinutesFor("600519", 1, MinutesOpts{Date: 20261115, UseSrc: true})
	if len(pts) != 0 {
		t.Fatalf("判定路径不该回退到上一个交易日，却拿到 %d 点", len(pts))
	}
	if src != "" {
		t.Fatalf("空结果来源应为空串，得到 %q", src)
	}
}

// TestMinutesForAtLoadsCalendar 复现真机踩过的坑：引擎刚启动、交易日历还没取过，
// 分时回退就没有候选日 → 图表白屏（实测 21:59 那次 pts=0）。现在回退前先把日历取出来。
func TestMinutesForAtLoadsCalendar(t *testing.T) {
	e := New(DefaultOptions())
	e.Src = &fakeSrc2{
		mins: map[int][]tdx.MinutePoint{20261113: minutePts(240)},
		bars: []tdx.Bar{{D: "20261112"}, {D: "20261113"}},
	}
	e.Cal = nil // 关键：日历还没取过
	got, _, used := e.MinutesForAt("600519", 1, MinutesOpts{Date: 20261115, UseSrc: true})
	if len(got) != 240 || used != 20261113 {
		t.Fatalf("日历没取过时也必须回退：n=%d used=%d", len(got), used)
	}
}

// TestMinutesEmptyNotCachedLong **站点报错**那一路：空结果不能按「有数据」的 TTL 缓存住，
// 否则一次偶发失败（日历没取、站点抖动）会让分时白屏好几分钟。
//
// 2026-11-30 拆细（复盘 §7-A4）：这条只钉「报错 → 10 秒后重试」；
// 「站点答了、但这天确实没有」不再算抖动，见 TestMinutesEmptyIsConclusion。
func TestMinutesEmptyNotCachedLong(t *testing.T) {
	e := New(DefaultOptions())
	src := &fakeSrc2{mins: map[int][]tdx.MinutePoint{}, err: errors.New("响应不完整")}
	e.Src = src
	e.Cal = []int{20261112, 20261113}
	base := time.Date(2026, 11, 15, 21, 0, 0, 0, time.Local)
	clock := base
	e.Now = func() time.Time { return clock }

	if pts, _, _ := e.MinutesForAt("600519", 1, MinutesOpts{Date: 20261115, UseSrc: true}); len(pts) != 0 {
		t.Fatalf("第一轮应为空，得到 %d 点", len(pts))
	}
	src.err, src.mins[20261113] = nil, minutePts(240)
	clock = base.Add(11 * time.Second) // 报错的空结果 TTL 必须 ≤10s
	pts2, _, used2 := e.MinutesForAt("600519", 1, MinutesOpts{Date: 20261115, UseSrc: true})
	if len(pts2) != 240 || used2 != 20261113 {
		t.Fatalf("站点报错后的空结果被缓存太久（应 10s 内重试）：n=%d used=%d", len(pts2), used2)
	}
}

// TestMinutesEmptyIsConclusion 站点答了、但这天就是没有分时（停牌 / 复盘历史日）：
// 这是**结论**，不是抖动。以前空结果一律压到 10 秒（§6 修「分时白屏」时一刀切），
// 于是这类 code 变成永久每 10 秒白问一次（复盘 §7-A4）。
//
//	历史日（不是盯的「今天」）→ 永久不再问
//	就是今天              → 120 秒后才问第二次（盘中临时停牌复牌要能跟上）
func TestMinutesEmptyIsConclusion(t *testing.T) {
	t.Run("历史日永久", func(t *testing.T) {
		e := New(DefaultOptions())
		src := &fakeSrc2{mins: map[int][]tdx.MinutePoint{}}
		e.Src = src
		e.Cal = []int{20261112, 20261113}
		base := time.Date(2026, 11, 15, 21, 0, 0, 0, time.Local) // 今天=20261115
		clock := base
		e.Now = func() time.Time { return clock }

		e.MinutesFor("600519", 1, MinutesOpts{Date: 20261113, UseSrc: true})
		if got := src.calls[20261113]; got != 1 {
			t.Fatalf("第一次应问 1 次，实际 %d", got)
		}
		for _, d := range []time.Duration{10 * time.Second, time.Hour, 24 * time.Hour} {
			clock = base.Add(d)
			e.MinutesFor("600519", 1, MinutesOpts{Date: 20261113, UseSrc: true})
		}
		if got := src.calls[20261113]; got != 1 {
			t.Errorf("历史日的「没有分时」被反复白问：%d 次，want 1", got)
		}
	})
	t.Run("今天120秒", func(t *testing.T) {
		e := New(DefaultOptions())
		src := &fakeSrc2{mins: map[int][]tdx.MinutePoint{}}
		e.Src = src
		e.Cal = []int{20261112, 20261113, 20261116}
		base := time.Date(2026, 11, 13, 10, 0, 0, 0, time.Local) // 盘中，今天=20261113
		clock := base
		e.Now = func() time.Time { return clock }

		e.MinutesFor("000001", 0, MinutesOpts{Date: 20261113, UseSrc: true})
		clock = base.Add(11 * time.Second)
		e.MinutesFor("000001", 0, MinutesOpts{Date: 20261113, UseSrc: true})
		if got := src.calls[20261113]; got != 1 {
			t.Errorf("11 秒就重试，还是老毛病：问 %d 次，want 1", got)
		}
		clock = base.Add(121 * time.Second)
		e.MinutesFor("000001", 0, MinutesOpts{Date: 20261113, UseSrc: true})
		if got := src.calls[20261113]; got != 2 {
			t.Errorf("120 秒后应再问一次（停牌复牌要能跟上）：问 %d 次，want 2", got)
		}
	})
}

// TestMinutesNonTradeDayAsksZeroTimes 日历判定「这天不是交易日」→ 一次都不问 0x0fb4。
// 图表路径（WalkBack）照样回退到最近交易日 —— 回退**只问交易日**，不再先白问周末那天。
func TestMinutesNonTradeDayAsksZeroTimes(t *testing.T) {
	e := New(DefaultOptions())
	src := &fakeSrc2{mins: map[int][]tdx.MinutePoint{20261113: minutePts(240)}}
	e.Src = src
	e.Cal = []int{20261111, 20261112, 20261113, 20261116} // 20261115 在区间内、且不是交易日

	pts, _, used := e.MinutesForAt("600519", 1, MinutesOpts{Date: 20261115, UseSrc: true})
	if src.calls[20261115] != 0 {
		t.Errorf("非交易日还去白问 0x0fb4：%d 次，want 0", src.calls[20261115])
	}
	if len(pts) != 240 || used != 20261113 {
		t.Fatalf("回退没拿到 20261113 的 240 点：n=%d used=%d", len(pts), used)
	}
	// 判定路径（不回退）：空、且一次都不问
	pts2, srcTag := e.MinutesFor("600519", 1, MinutesOpts{Date: 20261114, UseSrc: true})
	if len(pts2) != 0 || srcTag != "" {
		t.Errorf("判定路径应给空+空来源：n=%d src=%q", len(pts2), srcTag)
	}
	if src.calls[20261114] != 0 {
		t.Errorf("非交易日判定路径白问：%d 次，want 0", src.calls[20261114])
	}
}

// TestMergeRTNameFromLocalTable 名称列的修复：7709 五档没有名称，Python 靠 HTTP 静态快照带名称，
// Go 版不走 HTTP → 必须从本地名称表（证券列表 0x0450 + tdxhy.cfg）补，否则界面「有代码没名字」。
// 顺带钉住连带口径：DeriveLimits 要靠名称里的 ST 判 5%，名称空着会把 ST 股推成 10%。
func TestMergeRTNameFromLocalTable(t *testing.T) {
	e := New(DefaultOptions())
	e.Names = NewNameMap()
	e.Names.Set(0, "002574", "ST新里程")
	e.Names.SetCode("002574", "ST新里程")
	e.CodeTable = map[string]int{"002574": 0}

	q77 := map[string]*Quote{"002574": {Code: "002574", Mkt: 0, PrevClose: 3.0, Price: 3.15}}
	merged, srcs := e.MergeRT(q77, nil)
	q := merged["002574"]
	if q == nil {
		t.Fatal("MergeRT 没返回这一只")
	}
	if q.Name != "ST新里程" {
		t.Fatalf("名称应从本地名称表补上，得到 %q", q.Name)
	}
	if q.LimitUp != 3.15 {
		t.Fatalf("ST 股涨停价应按 5%% 推算=3.15，得到 %v（名称没填时这里会错）", q.LimitUp)
	}
	if srcs["002574"] != "tdx" {
		t.Fatalf("来源不对：%q", srcs["002574"])
	}
}

// TestRoundQuoteNilSafe 本轮没取到行情时不能 panic（真机崩过一次：RoundQuote(nil) →
// nil 解引用，整个进程没了，现场就是「界面数据全没」）。
func TestRoundQuoteNilSafe(t *testing.T) {
	e := New(DefaultOptions())
	if r := e.RoundQuote(nil, 1, false, ""); r != nil {
		t.Fatal("nil quote 必须直接返回 nil")
	}
	e.RoundQuote(&Quote{Code: "600519", Mkt: 1, Price: 10, LimitUp: 11, PrevClose: 10}, 1, false, "")
	if _, ok := e.State["600519"]; !ok {
		t.Fatal("正常 quote 应落到状态里")
	}
}

// TestNameOfUsesCodeTable 市场号给错时要用代码表兜底。
func TestNameOfUsesCodeTable(t *testing.T) {
	e := New(DefaultOptions())
	e.Names = NewNameMap()
	e.Names.Set(1, "600519", "贵州茅台")
	e.CodeTable = map[string]int{"600519": 1}
	if got := e.NameOf("600519", 0); got != "贵州茅台" {
		t.Fatalf("市场号传错时应查代码表兜底，得到 %q", got)
	}
	if got := e.NameOf("不存在", 1); got != "" {
		t.Fatalf("查不到应返回空串，得到 %q", got)
	}
}
