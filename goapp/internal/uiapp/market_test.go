package uiapp

// market_test.go —— 选中行的**市场号**怎么来（2026-12-01 现场：603306 分时/日K 读不到）。
// 41 列契约里 `market` 是字符串 "SH"/"SZ"/"BJ"（不是数字）。写 `intOf(row["market"])`
// 会让**每一行**都得到 0：深市碰巧对，沪市整片取不到，而且空结论还会被引擎缓存住。

import (
	"strings"
	"testing"
	"time"

	"dingpan/internal/present"
)

func TestChartMarketFromRow(t *testing.T) {
	cases := []struct {
		name string
		row  map[string]any
		want int
	}{
		{"沪市字符串", map[string]any{"code": "603306", "market": "SH"}, 1},
		{"深市字符串", map[string]any{"code": "000158", "market": "SZ"}, 0},
		{"北交所字符串", map[string]any{"code": "837789", "market": "BJ"}, 2},
		{"小写", map[string]any{"code": "603306", "market": "sh"}, 1},
		{"带空格", map[string]any{"code": "603306", "market": " SH "}, 1},
		{"字段缺失按代码推", map[string]any{"code": "603306"}, 1},
		{"创业板按代码推", map[string]any{"code": "300006"}, 0},
		{"空串按代码推", map[string]any{"code": "000158", "market": ""}, 0},
		{"给成数字也不串位", map[string]any{"code": "603306", "market": 1}, 1},
		{"认不得的写法按代码推", map[string]any{"code": "601138", "market": "上海"}, 1},
	}
	for _, tc := range cases {
		if got := chartMarket(tc.row); got != tc.want {
			t.Errorf("%s：%v → %d，要 %d", tc.name, tc.row, got, tc.want)
		}
	}
	// 这条是那次回归的直接反证：老写法 intOf("SH")=0，沪市必然错。
	if got := intOf(map[string]any{"market": "SH"}["market"]); got != 0 {
		t.Fatalf("intOf 对字符串应当给 0（这条测试的意义就在那），得到 %d", got)
	}
}

// TestSelectPrefPicksThatRow --select 的行为：要看的这一行必须真的被选中（右侧两张图跟着它），
// 找不到时**不许**退回首行（那样「这只读得到吗」就答错了）。
func TestSelectPrefPicksThatRow(t *testing.T) {
	rows := []map[string]any{
		{"code": "000158", "name": "常山北明", "market": "SZ"},
		{"code": "603306", "name": "华懋科技", "market": "SH"},
	}
	m := newModel(nil, nil)
	m.grid.SetAll(rows)
	m.selectPref = "603306"
	m.autoSelectFirst()
	if m.grid.SelKey() != "603306" {
		t.Fatalf("没选中要看的行：SelKey=%q", m.grid.SelKey())
	}
	if p := m.buildPlan(time.Now()); p.chartCode != "603306" || p.chartMkt != 1 {
		t.Errorf("这一拍取的是 %s 市场 %d，要 603306 市场 1", p.chartCode, p.chartMkt)
	}
	if m.sideInfo == "" {
		t.Errorf("详情句没跟上（选中的行应当喂给侧栏）")
	}

	m2 := newModel(nil, nil)
	m2.grid.SetAll(rows)
	m2.selectPref = "999999" // 不在表里
	m2.autoSelectFirst()
	if m2.grid.SelKey() != "" {
		t.Errorf("--select 找不到却选了 %q：宁可空着，不能拿别的行的曲线冒充", m2.grid.SelKey())
	}

	m3 := newModel(nil, nil)
	m3.grid.SetAll(rows)
	m3.autoSelectFirst() // 没给偏好：照旧口选显示首行
	if m3.grid.SelKey() != "000158" {
		t.Errorf("默认自动选中坏了：SelKey=%q", m3.grid.SelKey())
	}
}

// TestPlanTakesChartsWithRowMarket 光测函数不够：要钉住**界面真的**把行上的市场号带进取数计划。
// 603306 那次坏就坏在 buildPlan 里一处 `intOf(row["market"])`。
func TestPlanTakesChartsWithRowMarket(t *testing.T) {
	for _, tc := range []struct {
		code, mktStr string
		want         int
	}{
		{"603306", "SH", 1},
		{"000158", "SZ", 0},
		{"920016", "BJ", 2},
		{"601138", "", 1}, // 字段缺失也要按代码推出来，不能退回 0
	} {
		m := newModel(nil, nil)
		m.grid.SetAll([]map[string]any{{"code": tc.code, "name": "测试行", "market": tc.mktStr, "prev_close": 10.0}})
		m.autoSelectFirst()
		p := m.buildPlan(time.Now())
		if p.chartKind != "stock" || p.chartCode != tc.code {
			t.Fatalf("%s：这一拍没安排取个股图表（kind=%q code=%q）", tc.code, p.chartKind, p.chartCode)
		}
		if p.chartMkt != tc.want {
			t.Errorf("%s（market=%q）取数市场=%d，要 %d", tc.code, tc.mktStr, p.chartMkt, tc.want)
		}
	}
}

// TestTrendPlanChartsFollowTheConcept 钉 2026-12-01 那个现场：「概念100日走势」页右侧那张日K
// 跟选中的概念不联通。根因是一处键名——走势行的指数代码在契约里叫 **`code`**
// （present.TrendColumns 那 13 列：Key "code" / Title 指数；行上没有 `index` 这个键），
// 而 buildPlan 读的是 `row["index"]` ⇒ 每行都算出空代码 ⇒ `p.chartDay` 恒假 ⇒
// 日K 一次都没为选中的概念请求过（界面只能显示「没有日K」或上一行留下的旧图）。
func TestTrendPlanChartsFollowTheConcept(t *testing.T) {
	m := newModel(nil, nil)
	if !m.setTabByName(tabTrend) {
		t.Fatalf("切不到 %q 页（tabsOn=%v）", tabTrend, m.tabsOn)
	}
	m.trendGrid.SetAll([]map[string]any{
		{"name": "芯片", "cnt": 12, "src": "通达信", "code": "880492"},
		{"name": "某东财概念", "cnt": 3, "src": "东财", "code": ""},
	})
	m.trendGrid.Select("芯片")

	// 先坐实契约：行上确实没有 index 这个键（旧写法读的就是它）。
	if got := present.Str(m.trendGrid.Selected()["index"]); got != "" {
		t.Fatalf("走势行上不该有 index 键，却有 %q（这条测试的前提变了）", got)
	}

	p := m.buildPlan(time.Now())
	if p.chartKind != "block" || p.chartBlock != "芯片" {
		t.Fatalf("这一拍没安排板块图表（kind=%q block=%q）", p.chartKind, p.chartBlock)
	}
	if !p.chartDay || p.chartIdx != "880492" {
		t.Errorf("日K 没跟着选中的概念走：chartDay=%v 指数代码=%q，要 880492", p.chartDay, p.chartIdx)
	}
	if p.chartBars != m.trendDays {
		t.Errorf("根数要跟着页上那个「回看」下拉（%d），得 %d", m.trendDays, p.chartBars)
	}

	// 换到没有指数代码的那一行（来源东财）：**不请求**，但必须清掉上一行的日K，
	// 并把原因交给空态那句话 —— 拿着「芯片」的蜡烛图冒充「某东财概念」是最坏的一种错。
	m.trendGrid.Select("某东财概念")
	p2 := m.buildPlan(time.Now())
	if p2.chartDay {
		t.Errorf("这一行没有指数代码，不该安排日K 请求")
	}
	if !p2.chartDayClear {
		t.Errorf("要清掉上一行留下的日K（chartDayClear 没置上）")
	}
	if !strings.Contains(m.chartSkip, "没有板块指数代码") {
		t.Errorf("空态要说清为什么没有，得 %q", m.chartSkip)
	}
	if p2.chartBlock != "某东财概念" {
		t.Errorf("分时仍要跟着这一行走，得 %q", p2.chartBlock)
	}
}
