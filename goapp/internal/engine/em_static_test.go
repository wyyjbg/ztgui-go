package engine

import (
	"math"
	"testing"
)

// TestEMStaticFillsDisplayOnly 证明东财钩子**只补显示列**：
//  1. 只在缺值时填 换手率/流通市值（→ 封成比才有值）；
//  2. 有 static_cache（腾讯同源）时绝不覆盖 —— 与 Python 完全同源，对拍不受影响；
//  3. 涨/跌停价仍然只由 7709 昨收推算，东财给的涨幅/价格不参与判定。
func TestEMStaticFillsDisplayOnly(t *testing.T) {
	m := New(DefaultOptions())
	m.Names = NewNameMap()
	m.Names.Set(0, "000595", "某股份")
	m.Names.SetCode("000595", "某股份")

	if n := m.SetEMRows([]EMQuote{{Code: "000595", Turnover: 5.52, FloatMv: 6.297e9, Industry: "电力"}}); n != 1 {
		t.Fatalf("SetEMRows 应收到 1 条，得到 %d", n)
	}
	if m.EmIndustryOf("000595") != "电力" {
		t.Fatalf("东财行业列没接上：%q", m.EmIndustryOf("000595"))
	}

	q77 := map[string]*Quote{"000595": {Code: "000595", Mkt: 0, PrevClose: 10.0, Price: 11.0, Open: 10.4}}
	merged, _ := m.MergeRT(q77, nil)
	q := merged["000595"]
	if q.Turnover != 5.52 {
		t.Fatalf("换手率应被补齐成 5.52，得到 %v", q.Turnover)
	}
	if math.Abs(q.FloatMvYi-62.97) > 1e-6 {
		t.Fatalf("流通市值(亿)应是 62.97，得到 %v", q.FloatMvYi)
	}
	// 判定：主板 10%，昨收 10 → 涨停 11.0。东财给的价格/涨幅一概不能用在这里。
	if q.LimitUp != 11.0 {
		t.Fatalf("涨停价必须仍由 7709 昨收推算（11.0），得到 %v（来源 %q）", q.LimitUp, q.LimitSrc)
	}
	if q.LimitDown != 9.0 {
		t.Fatalf("跌停价应是 9.0，得到 %v", q.LimitDown)
	}

	// 已有静态快照（腾讯同源）时不能被东财值覆盖
	m.Static = map[string]*Quote{"000595": {Code: "000595", Turnover: 12.5, FloatMvYi: 99.0}}
	m2, _ := m.MergeRT(map[string]*Quote{"000595": {Code: "000595", Mkt: 0, PrevClose: 10.0, Price: 11.0}}, nil)
	if m2["000595"].Turnover != 12.5 || m2["000595"].FloatMvYi != 99.0 {
		t.Fatalf("static 快照必须优先：得到 换手=%v 市值亿=%v", m2["000595"].Turnover, m2["000595"].FloatMvYi)
	}

	// 外网抽风：空快照不能把已经显示出来的列刷成空白
	if n := m.SetEMRows(nil); n != 0 {
		t.Fatalf("空快照不该计数，得到 %d", n)
	}
	if m.EMOf("000595") == nil {
		t.Fatal("空快照把旧数据清了")
	}
	if have, miss := m.EMCoverage([]string{"000595", "600000"}); have != 1 || miss != 1 {
		t.Fatalf("覆盖率统计不对：have=%d miss=%d", have, miss)
	}
}

// TestRoundQuoteKeepsPythonIndustry 钉死「东财行业」列的口径：
// Python 这一列取自**东财涨停池 hybk**（短名「电视广播」），clist 的 f100 是全称（「电视广播Ⅱ」），
// 实测 47 只重叠代码里有 13 只不同。Go 只在行上还没有值时用 f100 兜底，
// 否则对拍就会出现「显示列」差异（20261115 的 go_parity FAIL 就是这个）。
func TestRoundQuoteKeepsPythonIndustry(t *testing.T) {
	m := New(DefaultOptions())
	m.Names = NewNameMap()
	m.Names.Set(0, "000665", "湖北广电")
	m.Names.SetCode("000665", "湖北广电")

	// 模拟 Python 已经写进 state 的短名：先正常跑一轮，再把这一列改成 hybk 短名
	q1 := &Quote{Code: "000665", Mkt: 0, PrevClose: 4.16, Price: 4.58, Open: 4.30}
	m.MergeRT(map[string]*Quote{"000665": q1}, nil)
	seed := m.RoundQuote(q1, 0, false, "")
	seed.EmIndustry = "电视广播"

	row := m.RoundQuote(&Quote{Code: "000665", Mkt: 0, PrevClose: 4.16, Price: 4.58, Open: 4.30},
		0, false, "电视广播Ⅱ") // clist f100 全称
	if row.EmIndustry != "电视广播" {
		t.Fatalf("Python 口径的短名被 f100 覆盖了：得到 %q", row.EmIndustry)
	}

	// 还没有值时才兜底（Go 单跑、state 里这列是「-」的情况）
	q2 := &Quote{Code: "000700", Mkt: 0, PrevClose: 10.0, Price: 10.5, Open: 10.1}
	m.MergeRT(map[string]*Quote{"000700": q2}, nil)
	r2 := m.RoundQuote(q2, 0, false, "汽车零部件")
	if r2.EmIndustry != "汽车零部件" {
		t.Fatalf("这列没值时应当用 f100 兜底，得到 %q", r2.EmIndustry)
	}
}

// TestEMIndustryPoolShortNameWins 钉 em_industry 的供数优先级：
//
//	涨停池 hybk（Python 同源，短名）＞ clist f100（全称、只覆盖涨幅榜前 800）＞ 空
//
// 2026-11-28 实测：476 行里 124 行 clist 没覆盖到 → Go 是 '-'，而 Python 从池里拿到短名。
// 所以接上涨签池这一路；但仍然只在行内缺值时才写（上面那条用例保证），判定列一概不受影响。
func TestEMIndustryPoolShortNameWins(t *testing.T) {
	m := New(DefaultOptions())
	m.SetEMRows([]EMQuote{{Code: "000026", Turnover: 1, FloatMv: 1e9, Industry: "饰品Ⅱ"}})
	if got := m.EmIndustryOf("000026"); got != "饰品Ⅱ" {
		t.Fatalf("没有池时该退回 clist 全称，得到 %q", got)
	}
	if n := m.SetEMIndustries(map[string]string{"000026": "饰品", "000595": "电力", "000099": ""}); n != 2 {
		t.Fatalf("空短名不该收，收了 %d 条", n)
	}
	if got := m.EmIndustryOf("000026"); got != "饰品" {
		t.Fatalf("池里的 hybk 短名必须优先于 clist 全称，得到 %q", got)
	}
	if got := m.EmIndustryOf("000595"); got != "电力" {
		t.Fatalf("池里有的应当直接给，得到 %q", got)
	}
	if got := m.EmIndustryOf("600000"); got != "" {
		t.Fatalf("两边都没有应为空串，得到 %q", got)
	}
	if m.SetEMIndustries(nil) != 0 {
		t.Fatal("空表不该计数")
	}
	if got := m.EmIndustryOf("000026"); got != "饰品" {
		t.Fatal("空表把已经拿到的池短名刷掉了 —— 外网抽风不能影响已显示的列")
	}
	if have, miss := m.EMIndustryCoverage([]string{"000026", "000595", "600000"}); have != 2 || miss != 1 {
		t.Fatalf("覆盖率统计不对：have=%d miss=%d", have, miss)
	}
	if m.EMIndustryStaleSeconds() < 0 {
		t.Fatal("刷新时刻没记下来（节流会失效）")
	}
}
