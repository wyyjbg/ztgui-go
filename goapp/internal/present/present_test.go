package present

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

// 这一份用例是「P2 下沉」的验收线：断言的全是**逐字符**的显示结果。
// 期望值来源：
//   - PyFix/PySigned/PyInt 的表由 `python3.13` 的 '%.*f' / '%+.*f' / '%d' 现跑出来
//     （见 debug/pyref_fmt.json），也就是与 Python GUI 那一侧同源；
//   - 其余文案与语义抄 frontend/assets/app.js + table.js（文件里都标了行号段）。

// ---------- 数字格式化：界面口径（charts.js 的 pyFix）与 Python 口径的差异 ----------

func TestPyFixMatchesChartsJS(t *testing.T) {
	// 期望值 = charts.js pyFix（先乘 10^d，再半偶取整），逐条与 python3.13 的 '%.*f' 对过；
	// 三个 tie 上两者不同，单独钉在 TestPyFixTieDivergence 里。
	cases := []struct {
		v  float64
		d  int
		wa string
	}{
		{2.5, 0, "2"}, {3.5, 0, "4"}, {-2.5, 0, "-2"}, {6.5, 0, "6"}, {7.5, 0, "8"},
		{-7.5, 0, "-8"}, {0.5, 0, "0"}, {1.5, 0, "2"},
		{0.125, 2, "0.12"}, {0.125, 1, "0.1"},
		{0.35, 1, "0.4"}, {0.35, 2, "0.35"}, // 0.35*10 == 3.5（float64）→ 平局取偶 → 4
		{1.005, 2, "1.00"}, {1.005, 1, "1.0"}, {1.005, 0, "1"},
		{2.675, 2, "2.68"}, {2.675, 1, "2.7"}, {2.675, 0, "3"},
		// -0.005：乘 100 正好落到 0.5 → 平局取偶 → 0，负号因为结果是 0 而丢掉（JS 就是这行为；
		// Python 是 "-0.01"，见 TestPyFixTieDivergence）
		{-0.005, 2, "0.00"}, {-0.005, 1, "0.0"}, {-0.005, 0, "0"},
		{0.0, 0, "0"}, {0.0, 1, "0.0"}, {0.0, 2, "0.00"},
		{123456789.0, 0, "123456789"}, {123456789.0, 2, "123456789.00"},
		{99999999.9, 0, "100000000"}, {99999999.9, 1, "99999999.9"},
		{12345.0, 1, "12345.0"}, {12345.0, 2, "12345.00"},
		{37.5, 0, "38"}, // 晋级率 3/8 那种比率会碰到
		{40.0, 1, "40.0"}, {30.0, 1, "30.0"}, {16.666666666666668, 1, "16.7"},
	}
	for _, c := range cases {
		if got := PyFix(c.v, c.d); got != c.wa {
			t.Errorf("PyFix(%v, %d) = %q, 应为 %q", c.v, c.d, got, c.wa)
		}
	}
	// 已知差异（与 JS 一致、与 Python 不同）：-0.0 在 JS 里 `x < 0` 为假，
	// 所以 Python '%.0f' % -0.0 = "-0"，而界面（charts.js）是 "0"。
	if got := PyFix(math.Copysign(0, -1), 0); got != "0" {
		t.Errorf("-0.0：界面口径应为 \"0\"，得 %q", got)
	}
	// 不可数一律 '-'（pyFix 的 isFinite 守卫）
	for _, bad := range []any{"abc", math.NaN(), math.Inf(1), Undef} {
		if got := PyFix(bad, 1); got != "-" {
			t.Errorf("PyFix(%#v) = %q, 应为 '-'", bad, got)
		}
	}
}

func TestPyFixTieDivergence(t *testing.T) {
	// 这三条是现跑 python3.13 得到的真值；界面（charts.js 的 pyFix）在乘 10^d 之后
	// 把它们抹成了正好 .5，于是与 Python 不同。**故意钉住两边不同的事实**：
	// 谁要改成严格 Python 口径，用的是 PyFixStrict，而且要连 charts.js 一起改。
	if got := PyFixStrict(0.35, 1); got != "0.3" {
		t.Errorf("PyFixStrict(0.35,1) = %q, Python 是 0.3", got)
	}
	if got := PyFixStrict(2.675, 2); got != "2.67" {
		t.Errorf("PyFixStrict(2.675,2) = %q, Python 是 2.67", got)
	}
	if got := PyFixStrict(-0.005, 2); got != "-0.01" {
		t.Errorf("PyFixStrict(-0.005,2) = %q, Python 是 -0.01", got)
	}
	if got := PyFixStrict(math.Copysign(0, -1), 0); got != "-0" {
		t.Errorf("PyFixStrict(-0.0,0) = %q, Python 是 -0", got)
	}
	// 半偶仍然成立：2.5 → 2、3.5 → 4
	if got := PyFixStrict(2.5, 0) + "/" + PyFixStrict(3.5, 0); got != "2/4" {
		t.Errorf("PyFixStrict 半偶 = %q", got)
	}
}

func TestPyFixAcceptsNumericStrings(t *testing.T) {
	// charts.js 先 Number(v)，所以数字字符串会被接受（Python 侧 int(v) 也一样接受）。
	if got := PyInt("7"); got != "7" {
		t.Errorf("PyInt(\"7\") = %q, 应为 7", got)
	}
	if got := PyFix("2.675", 2); got != "2.68" {
		t.Errorf("PyFix(\"2.675\",2) = %q", got) // 字符串走同一条 float64 路径
	}
	if got := PyInt(nil); got != "0" {
		t.Errorf("PyInt(nil) = %q, 应为 0（JS Number(null)===0）", got)
	}
	// 但「字段不存在」不是 null：缺键 → Undef → '-'（这是 Go 里最容易糊掉的一处）
	row := Row{"has": nil}
	if got := PyInt(Get(row, "has")); got != "0" {
		t.Errorf("显式 null 应为 0，得 %q", got)
	}
	if got := PyInt(Get(row, "nope")); got != "-" {
		t.Errorf("缺键应为 '-'，得 %q", got)
	}
	if got := DefFmt(Get(row, "nope"), nil); got != "-" {
		t.Errorf("缺键的单元格应为 '-'，得 %q", got)
	}
}

func TestPySignedAndInt(t *testing.T) {
	if got := PySigned(5.432, 2); got != "+5.43" {
		t.Errorf("PySigned = %q", got)
	}
	if got := PySigned(-2.5, 0); got != "-2" {
		t.Errorf("PySigned(-2.5,0) = %q", got)
	}
	if got := PySigned(0.0, 0); got != "+0" {
		t.Errorf("PySigned(0,0) = %q", got)
	}
	// '%d' 是**截断**：Python '%d' % 7.5 = "7"，-7.5 → "-7"，-0.5 → "0"
	for c, wa := range map[any]string{7.5: "7", -7.5: "-7", 2.999: "2", -0.5: "0", 0.0: "0"} {
		if got := PyInt(c); got != wa {
			t.Errorf("PyInt(%v) = %q, 应为 %q", c, got, wa)
		}
	}
	if got := PyInt("x"); got != "-" {
		t.Errorf("PyInt(\"x\") = %q, 应为 '-'", got)
	}
}

// ---------- 数字格式化：JS 口径（toFixed / Math.round，与上面故意不同） ----------

func TestToFixedIsJSSemantics(t *testing.T) {
	// toFixed 平局取较大：2.5 → "3"，而 PyFix 给 "2"。两者必须不同，
	// 因为界面上 wan/f2/pct 走 toFixed，曲线读数走 PyFix（charts.js 里就是两套）。
	if got := ToFixed(2.5, 0); got != "3" {
		t.Errorf("ToFixed(2.5,0) = %q, 应为 3", got)
	}
	if got := ToFixed(6.5, 0); got != "7" {
		t.Errorf("ToFixed(6.5,0) = %q, 应为 7", got)
	}
	if got := ToFixed(1.005, 2); got != "1.00" {
		t.Errorf("ToFixed(1.005,2) = %q, 应为 1.00", got)
	}
	if got := ToFixed(-0.001, 2); got != "-0.00" {
		t.Errorf("ToFixed(-0.001,2) = %q, 应为 -0.00（JS 保留负号）", got)
	}
	if got := JSRound(-2.5); got != -2 {
		t.Errorf("JSRound(-2.5) = %v, 应为 -2（Math.round 向 +∞）", got)
	}
}

func TestWanF2Pct(t *testing.T) {
	cases := []struct {
		in any
		f2 string
		wa string
	}{
		{123456789, "123456789.00", "1.23亿"},
		{1.2345e8, "123450000.00", "1.23亿"},
		{99999999.9, "99999999.90", "10000万"}, // 边界：|v|<1e8 走万，toFixed(0) 又进位成 10000万
		{12345, "12345.00", "1万"},
		{1234.56, "1234.56", "1235"},
		{-1234.5, "-1234.50", "-1234"}, // Math.round(-1234.5) = -1234
		{0, "0.00", "0"},
		{"3.5", "-", "-"}, // 严格 num()：数字字符串不算数
		{nil, "-", "-"},
		{"-", "-", "-"},
	}
	for _, c := range cases {
		if got := F2(c.in); got != c.f2 {
			t.Errorf("F2(%#v) = %q, 应为 %q", c.in, got, c.f2)
		}
		if got := Wan(c.in); got != c.wa {
			t.Errorf("Wan(%#v) = %q, 应为 %q", c.in, got, c.wa)
		}
	}
	if got := Pct(1.005, true); got != "+1.00%" {
		t.Errorf("Pct = %q", got)
	}
	if got := Pct(-3.1, false); got != "-3.10%" {
		t.Errorf("Pct = %q", got)
	}
	if got := Pct(nil, true); got != "-" {
		t.Errorf("Pct(nil) = %q", got)
	}
}

func TestDefFmtAndGrouping(t *testing.T) {
	cases := []struct {
		in  any
		dec *int
		wa  string
	}{
		{nil, nil, "-"},
		{"", nil, "-"},
		{"算力", nil, "算力"},
		{12345.678, nil, "12,346"},   // |v|≥1e4 → 千分位
		{-12345.678, nil, "-12,346"}, // toLocaleString('en-US') 保号
		{9876.5, nil, "9876.5"},
		{1.005, nil, "1"}, // String(Math.round(v*100)/100)
		{10000, nil, "10,000"},
		{1.005, ptr(3), "1.005"}, // col.dec 走 toFixed
		{true, nil, "true"},      // JS: typeof true !== 'number' → String(true)
	}
	for _, c := range cases {
		if got := DefFmt(c.in, c.dec); got != c.wa {
			t.Errorf("DefFmt(%#v, %v) = %q, 应为 %q", c.in, c.dec, got, c.wa)
		}
	}
	if got := GroupThousands(1234567); got != "1,234,567" {
		t.Errorf("GroupThousands = %q", got)
	}
	if got := RoundIntStr(82.6); got != "83" {
		t.Errorf("RoundIntStr = %q, 应为 83", got)
	}
	if got := JSNumber(1e21); got != "1e+21" {
		t.Errorf("JSNumber(1e21) = %q", got)
	}
}

// ---------- 状态列文案 / 过滤 ----------

func TestStatusLabel(t *testing.T) {
	cases := []struct {
		r  Row
		l  string
		cl string
	}{
		{Row{"status": "sealed"}, "封板", "sealed"},
		{Row{"status": "sealed", "open_times": 0}, "封板", "sealed"},
		{Row{"status": "touch", "open_times": 2}, "炸板", "touch"},
		{Row{"status": "touch", "open_times": 0, "tick_opens": 1}, "炸板", "touch"},
		{Row{"status": "touch", "open_times": 0, "first_seal": "-"}, "触板", "touch"},
		{Row{"status": "touch"}, "触板", "touch"},
		{Row{"status": "fall", "first_seal": "09:35"}, "跌回", "fall"},
		{Row{"status": "fall", "open_times": 0, "first_seal": "-"}, "触板回落", "fall"},
		{Row{"status": "别的"}, "别的", "fall"},
		{Row{}, "-", "fall"},
	}
	for _, c := range cases {
		if got := StatusLabel(c.r); got != c.l {
			t.Errorf("StatusLabel(%v) = %q, 应为 %q", c.r, got, c.l)
		}
		if got := StatusClass(c.r); got != c.cl {
			t.Errorf("StatusClass(%v) = %q, 应为 %q", c.r, got, c.cl)
		}
	}
	if got := RowClass(Row{"status": "touch"}); got != "rk-touch" {
		t.Errorf("RowClass = %q", got)
	}
	if got := MarketOf("002613"); got != 0 {
		t.Errorf("MarketOf(002613) = %d", got)
	}
	if got := MarketOf("600110"); got != 1 {
		t.Errorf("MarketOf(600110) = %d", got)
	}
}

func TestMatchFields(t *testing.T) {
	// matchF：小写包含，命中任一字段即通过；空字段不参与。
	if !MatchFields("cpo", "600110", "北方华创", "CPO,算力") {
		t.Error("大小写混合应命中")
	}
	if MatchFields("cpo", "600110", "北方华创") {
		t.Error("没命中却通过了")
	}
	if !MatchFields("", "任何") {
		t.Error("空过滤一律通过")
	}
	if !MatchFields("", "") {
		t.Error("空过滤一律通过（JS: if (!M.filter) return true）")
	}
	if MatchFields("x", "", "") {
		t.Error("空字段不参与匹配，不该因为空串命中")
	}
	g := NewGrid(RowColumns(), "code")
	g.Filter = RowFilter("算力", "code", "name", "concept_blocks", "style_blocks")
	n := g.SetAll([]Row{
		{"code": "002613", "name": "国星光电", "concept_blocks": "算力,光模块"},
		{"code": "600110", "name": "北方华创", "concept_blocks": "半导体"},
		{"code": "301111", "name": "", "concept_blocks": ""},
	})
	if n != 1 {
		t.Errorf("过滤后应剩 1 行，得 %d", n)
	}
	if got := g.FirstKey(); got != "002613" {
		t.Errorf("FirstKey = %q", got)
	}
}

// ---------- 表格模型（table.js 语义） ----------

func TestGridSigOnlyCountsRealChanges(t *testing.T) {
	g := NewGrid([]Col{{Key: "code"}, {Key: "price"}}, "code")
	g.SetAll([]Row{{"code": "002613", "price": 10.0}})
	if got := g.Upsert([]Row{{"code": "002613", "price": 10.0}}, []string{"002613"}); got != 0 {
		t.Errorf("同样的行不该算变化，得 %d", got)
	}
	if got := g.Upsert([]Row{{"code": "002613", "price": 10.5}}, []string{"002613"}); got != 1 {
		t.Errorf("价格变了应算 1 次变化，得 %d", got)
	}
	// 签名只看**可见列**：不可见字段变化不算（这是增量刷新的核心口径）
	g2 := NewGrid([]Col{{Key: "code"}}, "code")
	g2.SetAll([]Row{{"code": "002613", "price": 10.0}})
	if got := g2.Upsert([]Row{{"code": "002613", "price": 99.0}}, []string{"002613"}); got != 0 {
		t.Errorf("不可见列变化不该触发重写，得 %d", got)
	}
}

func TestGridSortKeepsUserOrderAcrossUpsert(t *testing.T) {
	g := NewGrid(RowColumns(), "code")
	g.SetAll([]Row{
		{"code": "A", "name": "甲", "seal_amount": 100.0},
		{"code": "B", "name": "乙", "seal_amount": 300.0},
		{"code": "C", "name": "丙", "seal_amount": 200.0},
	})
	g.Sort("seal_amount") // 新列默认降序
	if got := keys(g.Rows()); len(got) != 3 || got[0] != "B" || got[1] != "C" || got[2] != "A" {
		t.Fatalf("降序应为 B/C/A，得 %v", got)
	}
	g.Sort("seal_amount") // 同列翻转 → 升序
	if got := keys(g.Rows()); got[0] != "A" {
		t.Fatalf("再点一次应翻转成升序，得 %v", got)
	}
	// 后端又推一轮：用户的排序保住（不被后端的 order 冲掉），新行按当前排序插进去。
	// 注意 order 里**必须带上新行**：table.js 会把本轮 order 没提到的行摘掉（连刚补进来的也摘）。
	g.Upsert([]Row{{"code": "D", "name": "丁", "seal_amount": 50.0}}, []string{"B", "C", "A", "D"})
	if got := keys(g.Rows()); got[0] != "D" || got[1] != "A" || got[2] != "C" || got[3] != "B" {
		t.Errorf("升序下新行 D(50) 应在最前、其余保持用户排序，得 %v", got)
	}
	g.Upsert([]Row{{"code": "E", "name": "戊", "seal_amount": 60.0}}, []string{"B", "C", "A"})
	if got := keys(g.Rows()); len(got) != 3 {
		t.Errorf("order 里没提到的行（含本轮新行）应被摘掉，得 %v", got)
	}
	// 本轮 order 里没有的行要摘掉
	g.Upsert([]Row{{"code": "A", "name": "甲", "seal_amount": 100.0}}, []string{"A"})
	if got := keys(g.Rows()); len(got) != 1 || got[0] != "A" {
		t.Errorf("消失的行应被摘掉，得 %v", got)
	}
	// 排序还在：重排后仍然按 seal_amount
	g.Upsert([]Row{{"code": "Z", "name": "子", "seal_amount": 1.0}, {"code": "A", "name": "甲", "seal_amount": 100.0}},
		[]string{"Z", "A"})
	if got := keys(g.Rows()); got[0] != "Z" {
		t.Errorf("升序下新值应排前面，得 %v", got)
	}
	// 换一列排序（默认降序）。汉字列按**拼音**（2026-11-30 定调，见 collate.go）：
	// 甲 jiǎ < 子 zǐ → 降序时 子 在前。字节序会给出相反结果（甲 U+7532 > 子 U+5B50），
	// 所以这里按当前口径分支：非 Windows 退回字节序时期望跟着变。
	g.Sort("name")
	wantFirst := "Z"
	if CollateKind() != "zh-pinyin-nls" {
		wantFirst = "A"
	}
	if got := keys(g.Rows()); got[0] != wantFirst {
		t.Errorf("按 name 降序：口径 %s，期望 %s 在前，得 %v", CollateKind(), wantFirst, got)
	}
}

func TestGridApplyOrderAppendsUnknown(t *testing.T) {
	g := NewGrid(RowColumns(), "code")
	g.SetAll([]Row{{"code": "A"}, {"code": "B"}})
	g.ApplyOrder([]string{"B", "C", "A"}) // C 不存在；A 在后半段
	if got := keys(g.Rows()); len(got) != 2 || got[0] != "B" || got[1] != "A" {
		t.Errorf("ApplyOrder 应只排已知行，得 %v", got)
	}
	g.ApplyOrder([]string{"A"}) // 没列出的行放末尾，不丢
	if got := keys(g.Rows()); got[0] != "A" || got[1] != "B" {
		t.Errorf("未知行应追加在末尾，得 %v", got)
	}
}

func TestGridCellsAndCSV(t *testing.T) {
	g := NewGrid(RowColumns(), "code")
	r := Row{
		"code": "002613", "name": "国星光电", "status": "touch", "open_times": 2,
		"price": 12.345, "chg_pct": -1.5, "seal_amount": 0.0, "float_mv": 3.2e8,
		"concept_hot": "算力（12家）", "concept_blocks_full": "算力、CPO、数据中心",
	}
	g.SetAll([]Row{r})
	cells := g.Cells(r)
	byKey := map[string]Cell{}
	for i, c := range g.Cols {
		byKey[c.Key] = cells[i]
	}
	if got := byKey["status"]; got.Text != "炸板" || got.Mark != "touch" {
		t.Errorf("status 单元格 = %+v", got)
	}
	if got := byKey["price"]; got.Text != "12.35" || got.Class != "num down" {
		t.Errorf("price 单元格 = %+v（现价着色看的是涨幅）", got)
	}
	if got := byKey["chg_pct"]; got.Text != "-1.50%" || got.Class != "num down" {
		t.Errorf("chg_pct 单元格 = %+v", got)
	}
	if got := byKey["seal_amount"]; got.Text != "0" {
		t.Errorf("封单 0 应显示 0，得 %q", got.Text)
	}
	if got := byKey["float_mv"]; got.Text != "3.20亿" {
		t.Errorf("float_mv = %q", got.Text)
	}
	if got := byKey["concept_hot"]; got.Title != "算力、CPO、数据中心" {
		t.Errorf("最热概念的 title 应是完整清单，得 %q", got.Title)
	}
	// CSV：引号转义 + CRLF + 当前显示顺序
	g2 := NewGrid([]Col{{Key: "name", Title: "名称"}, {Key: "codes", Title: "板块", Sem: "raw"}}, "name")
	g2.SetAll([]Row{{"name": `含"引号`, "codes": "甲,乙"}, {"name": "普通", "codes": nil}})
	want := "\"名称\",\"板块\"\r\n\"含\"\"引号\",\"甲,乙\"\r\n\"普通\",\"\""
	if got := g2.CSV(); got != want {
		t.Errorf("CSV =\n%q\n应为\n%q", got, want)
	}
}

func TestPhaseCellSemantics(t *testing.T) {
	g := NewGrid(PhaseColumns(), "concept")
	r := Row{"concept": "算力", "phase": "S2", "strength": 82.6, "divergent": true,
		"chg": 3.5, "reason": "宽度收窄", "qtext": "涨停 7 家"}
	cells := g.Cells(r)
	byKey := map[string]Cell{}
	for i, c := range g.Cols {
		byKey[c.Key] = cells[i]
	}
	if byKey["phase"].Mark != "S2" {
		t.Errorf("phase 应带 badge，得 %+v", byKey["phase"])
	}
	if byKey["strength"].Text != "83" {
		t.Errorf("strength = %q, 应为 83（String(Math.round(n))）", byKey["strength"].Text)
	}
	if byKey["divergent"].Mark != "!" || byKey["divergent"].Empty {
		t.Errorf("divergent = %+v", byKey["divergent"])
	}
	if byKey["chg"].Text != "+3.50%" || byKey["chg"].Class != "num" {
		t.Errorf("相位表的 chg 只有 pct，没有 up/down 着色：得 %+v", byKey["chg"])
	}
	if byKey["reason"].Title != "宽度收窄 ｜ 涨停 7 家" {
		t.Errorf("reason title = %q", byKey["reason"].Title)
	}
	// divergent=false → 空单元格（JS 返回 ''）
	c2 := g.Cell(PhaseColumns()[9], Row{"divergent": false})
	if !c2.Empty || c2.Text != "" {
		t.Errorf("divergent=false → %+v", c2)
	}
}

func TestHotRawColumnKeepsEmpty(t *testing.T) {
	g := NewGrid(HotColumns(), "name")
	c := g.Cell(HotColumns()[2], Row{"codes": nil})
	if c.Text != "" {
		t.Errorf("hot 的 codes 空值应显示空串（不是 '-'），得 %q", c.Text)
	}
	if c2 := g.Cell(HotColumns()[1], Row{"cnt": nil}); c2.Text != "-" {
		t.Errorf("cnt 缺失走 defFmt → '-'，得 %q", c2.Text)
	}
}

// ---------- 文案 / 读数 ----------

func TestStatusBitsAndFooter(t *testing.T) {
	at := time.Date(2026, 11, 30, 15, 30, 1, 0, time.FixedZone("CST", 8*3600))
	s := Row{"site": "116.128.203.70:7709", "date": "20261130", "round": 0, "round_no": 12,
		"scan_ms": 1240.0, "tracked": 38, "phase": "盘中", "err": "EM 超时"}
	bits := StatusBits(s, 57, "20261130", at, true)
	got := StatusLine(bits)
	want := "站点 116.128.203.70:7709 · 日期 20261130 · 轮 12 · 扫描 1240ms · 行 57 · 跟踪 38 · 时段 盘中 · 周期 20261130 @15:30:01 · 错误 EM 超时 · 通道 Pull"
	if got != want {
		t.Errorf("状态条：\n得  %s\n应为 %s", got, want)
	}
	if cls := bits[len(bits)-2].Class; cls != "err" {
		t.Errorf("错误那段应带 err 类，得 %q", cls)
	}
	if RowsMeta(57) != "57 只" {
		t.Error("RowsMeta")
	}
	if got := FootRight(57, 12, 400, 88); got != "行 57 / 相位 12 / 事件 400 / 日志 88" {
		t.Errorf("FootRight = %q", got)
	}
	if got := PhaseMeta("20261130", 20, 12); got != "周期 20261130（20 个交易日）· 12 个概念" {
		t.Errorf("PhaseMeta = %q", got)
	}
	// 没有周期快照时不带 @时间
	if got := StatusLine(StatusBits(Row{"site": "a"}, 0, "", time.Time{}, false)); got != "站点 a · 轮 0 · 行 0 · 通道 Events" {
		t.Errorf("最小状态条 = %q", got)
	}
}

func TestPromoTexts(t *testing.T) {
	p := Row{
		"prev_date": "20261127", "y_total": 62, "total": 30, "ok": 12, "rate": 40.0, "ladder_now": 15,
		"groups": map[string]any{
			"1": map[string]any{"total": 18, "ok": 7},
			"2": map[string]any{"total": 8, "ok": 3},
			"3": map[string]any{"total": 4, "ok": 2},
		},
		"orphans": []any{[]any{"002613", "国星光电", 3}, []any{"301111", "拓新", 2}},
	}
	want := "晋级率（昨日 20261127 涨停 62 只）：1进2 7/18=39%  2进3 3/8=38%  3进4 2/4=50% ｜ 连板总晋级 12/30=40.0% ｜ 今日连板 15 只"
	if got := PromoSummaryText(p); got != want {
		t.Errorf("摘要：\n得  %s\n应为 %s", got, want)
	}
	wantNote := "口径差异：002613 国星光电(3板)、301111 拓新(2板) 不在昨日池"
	if got := PromoNoteText(p); got != wantNote {
		t.Errorf("口径差异：\n得  %s\n应为 %s", got, wantNote)
	}
	for _, bad := range []Row{nil, {}, Row{"prev_date": "20261127"}, Row{"prev_date": "x", "total": 0},
		Row{"prev_date": "x", "total": "30"}} { // 严格 num()：字符串 total 算取不到
		if got := PromoSummaryText(bad); got != "晋级率：取不到上一交易日涨停池" {
			t.Errorf("取不到池的分支得 %q（输入 %v）", got, bad)
		}
	}
	if got := PromoNoteText(Row{"orphans": []any{}}); got != "" {
		t.Errorf("无 orphans 应为空串，得 %q", got)
	}
}

// TestPromoDenomFallbackSpelledOut 分母是「顶上」的那份（东财）时，句尾必须补一句；
// 而 `src` 是主口径（或没有）时，句子必须与旧口逐字符一致 —— 这条钉的就是这个分界。
func TestPromoDenomFallbackSpelledOut(t *testing.T) {
	base := Row{
		"prev_date": "20261130", "y_total": 226, "total": 226, "ok": 22, "rate": 9.7, "ladder_now": 20,
		"groups": map[string]any{"1": map[string]any{"total": 62, "ok": 6}},
	}
	plain := PromoSummaryText(base)
	if strings.Contains(plain, "顶上") {
		t.Errorf("没有退路标记就别补句子（旧口逐字符对照）：%q", plain)
	}
	fallback := Row{}
	for k, v := range base {
		fallback[k] = v
	}
	fallback["src"] = "东财涨停池(7709池未扫出)"
	got := PromoSummaryText(fallback)
	if !strings.HasPrefix(got, plain) {
		t.Errorf("只能在旧口那句后面补，前面不能动：\n得  %s\n基准 %s", got, plain)
	}
	if !strings.Contains(got, "分母是东财涨停池顶上") {
		t.Errorf("要说出分母是顶上的：%q", got)
	}
	mainSrc := Row{}
	for k, v := range base {
		mainSrc[k] = v
	}
	mainSrc["src"] = "7709日线"
	if got := PromoSummaryText(mainSrc); got != plain {
		t.Errorf("主口径不该有尾巴：%q", got)
	}
}

func TestCurveNoteText(t *testing.T) {
	p := Row{"total": 30}
	pts := []Row{
		{"t": "09:31", "ok": 2, "zt": 20},
		{"t": "10:00", "ok": 9, "zt": 45},
		{"t": "14:56", "ok": 6, "zt": 38},
	}
	want := "读数：连板晋级 峰值 10:00 9/30=30.0% ｜ 末点 14:56 6/30=20.0% ｜ 全天升温（2→6）" +
		"  ‖  尾盘回落：10:00 的 9 只到收盘只剩 6 只（高位股开始松）" +
		"  ‖  涨停家数 峰值 45 只 @ 10:00，末点 38 只" +
		"  ‖  午后仍上行＝情绪未退潮；拐头向下＝高位股开始出货" +
		"  ‖  分子按逐笔「价格在涨停价上」统计，炸板未回封的个股段尾截到 14:56（避开收盘集合竞价），故末点与列表晋级率一致"
	if got := CurveNoteText(p, pts); got != want {
		t.Errorf("曲线读数：\n得  %s\n应为 %s", got, want)
	}
	// 持平：首末 ok 相同 → 不带「尾盘回落」（差 <2）
	flat := []Row{{"t": "09:31", "ok": 5, "zt": 10}, {"t": "15:00", "ok": 5, "zt": 10}}
	got := CurveNoteText(p, flat)
	if want2 := "读数：连板晋级 峰值 09:31 5/30=16.7% ｜ 末点 15:00 5/30=16.7% ｜ 全天持平（5→5）  ‖  涨停家数 峰值 10 只 @ 09:31，末点 10 只"; !strings.Contains(got, want2) {
		t.Errorf("持平分支：\n得 %s\n应包含 %s", got, want2)
	}
	if strings.Contains(got, "尾盘回落") {
		t.Errorf("差 0 不该报尾盘回落：%s", got)
	}
	// 退化输入走另一句文案；注意这里 p.total 用的是 truthy（与摘要的严格 num 不同）
	if got := CurveNoteText(Row{"total": 0}, pts); got != "晋级率曲线：需要上一交易日涨停池做分母（引擎每轮自动取）" {
		t.Errorf("空分母分支 = %q", got)
	}
	if got := CurveNoteText(p, nil); got != "晋级率曲线：需要上一交易日涨停池做分母（引擎每轮自动取）" {
		t.Errorf("无点位分支 = %q", got)
	}
	if got := CurveNoteText(p, []Row{{"t": "09:31"}}); strings.Contains(got, "NaN") {
		t.Errorf("缺 ok/zt 的点不该冒出 NaN：%s", got)
	}
}

func TestTrendView(t *testing.T) {
	raw := []Row{{
		"name": "算力", "cnt": 5, "src": "通达信880552", "code": "880552",
		"kind": "concept", "key": "concept|算力",
		"s": map[string]any{
			"up_today": 12, "down_today": 3, "breadth20": 66.6, "above_ma20": true,
			"range": "20260601-20261130", "chg": 5.432, "chg20": -1.234,
			"chg5": nil, "today": 0.5, "from_hi": -3.14,
		},
	}, {
		"name": "空 s 的行", "cnt": 1,
	}}
	rows := TrendRows(raw)
	if len(rows) != 2 {
		t.Fatalf("行数 %d", len(rows))
	}
	r0 := rows[0]
	for k, wa := range map[string]string{
		"br": "12/3", "bw": "67%", "ma": "上", "rng": "20260601-20261130",
		"chg": "+5.43", "c20": "-1.23", "c5": "+0.00", // null → Number(null)=0，JS 就这么显示
		"td": "+0.50", "hi": "-3.14",
		"kind": "concept", "key": "concept|算力",
	} {
		if got := Str(r0[k]); got != wa {
			t.Errorf("trend %s = %q, 应为 %q", k, got, wa)
		}
	}
	// 没有 kind/key 的行（旧夹具、手工喂进来的行）必须自己兜出身份，并且兜成**概念档**
	// ——与 trend.BlockKline 的默认一致；兜不出来就会和另一档的同名行互相顶掉。
	if got := Str(rows[1]["kind"]); got != "concept" {
		t.Errorf("缺 kind 时应兜成 concept，得 %q", got)
	}
	if got := Str(rows[1]["key"]); got != "concept|空 s 的行" {
		t.Errorf("缺 key 时应拼成 kind|name，得 %q", got)
	}
	r1 := rows[1]
	if got := Str(r1["br"]); got != "-" {
		t.Errorf("缺 s 时 br 应为 '-'，得 %q", got)
	}
	if got := Str(r1["ma"]); got != "-" {
		t.Errorf("缺 s 时 ma 应为 '-'，得 %q", got)
	}

	// 同名跨档必须留成两行两个 key（三级口径下的现场同名：聚氨酯/跨境电商/燃料电池）。
	dup := TrendRows([]Row{{"name": "聚氨酯", "cnt": 2, "kind": "concept"}, {"name": "聚氨酯", "cnt": 1, "kind": "industry"}})
	if dup[0]["key"] == dup[1]["key"] {
		t.Errorf("同名跨档的两行 key 撞了（都是 %v）：Grid 用 map[key] 存行会顶掉一行", dup[0]["key"])
	}

	note := TrendNoteText([]Row{
		{"name": "算力", "src": "通达信880552", "via": "7709"},
		{"name": "机器人", "src": "通达信880923", "via": "7709", "note": "东财近似名"},
		{"name": "光伏", "src": "东财BK1031", "note": "降级"},
		{"name": "消费电子", "src": "东财BK1032"},
	})
	wantNote := "口径：通达信板块指数 880xxx（概念/风格）+ 881xxx（行业）共 2 个（7709 在线K线 2 个：含当天那根、每根带板块涨/跌家数）；东财 BKxxxx（联网，只对概念档有效，是东财自己的概念口径）2 个。同名板块两家的成分股并不完全一致，表里的来源列就是当前用的那家。" +
		"  另有 2 个板块走了降级/近似（7709 当日无数据或东财近似名）：机器人、光伏。"
	if note != wantNote {
		t.Errorf("走势口径：\n得  %s\n应为 %s", note, wantNote)
	}
	if got := TrendHotKey([]Row{{"name": "算力", "cnt": 5}, {"name": "机器人", "cnt": nil}}); got != "算力:5,机器人:null" {
		t.Errorf("TrendHotKey = %q", got)
	}
	if got := TrendHotKey(nil); got != "" {
		t.Errorf("空热度榜应为空串，得 %q", got)
	}
	if got := TrendDoneLog(12, 100, "auto", true); got != "板块日K完成：12 个板块（100 日，源=auto，联网补=true）" {
		t.Errorf("TrendDoneLog = %q", got)
	}
	if got := BlockMinuteLog(9, 12, 20261130); got != "板块分时完成：9/12（7709 0x0fb4，date=20261130）" {
		t.Errorf("BlockMinuteLog = %q", got)
	}
	if got := ChartTitleTrend("880552", "算力"); got != "板块指数 880552 算力" {
		t.Errorf("ChartTitleTrend = %q", got)
	}
}

// TestHotKindNote 热度页页内口径小字：三档放同一张表，最容易犯的错是拿行业的只数
// 去和概念的只数比（行业一对一、概念/风格多对多）。Wails 口 app.js 有同一份文案的副本。
func TestHotKindNote(t *testing.T) {
	for kind, want := range map[string]string{
		"industry": "行业互斥：同一只股票只归一个行业，各组相加=当日封板只数；与概念/风格榜不可横比",
		"concept":  "板块可重叠：一只涨停股会同时算进多个板块，各组相加会超过当日封板只数",
		"style":    "板块可重叠：一只涨停股会同时算进多个板块，各组相加会超过当日封板只数",
		"nope":     "",
	} {
		if got := HotKindNote(kind); got != want {
			t.Errorf("HotKindNote(%q)=%q，应为 %q", kind, got, want)
		}
	}
}

// TestKindLabel 类型列的显示文案（走势表新增的「类型」列吃 Sem="kind"）。
// 未知码原样显示至少说实话；空给 '-'（这一列没值不代表没类型，别画成空白让人以为坏了）。
func TestKindLabel(t *testing.T) {
	for code, want := range map[string]string{
		"concept": "概念", "style": "风格", "industry": "行业", "": "-", "别的": "别的",
	} {
		if got := KindLabel(code); got != want {
			t.Errorf("KindLabel(%q)=%q，应为 %q", code, got, want)
		}
	}
}

func TestSideInfoAndChartTitles(t *testing.T) {
	stock := Row{"limit_up": 12.34, "prev_close": 11.22, "first_seal": "09:35", "first_seal_src": "poll",
		"tick_first_seal": "09:34:12", "tick_opens": 2, "_opens_src": "tick", "seal_minutes": 105,
		"concept_blocks_full": "算力、CPO、数据中心", "concept_blocks": "算力",
		"style_blocks_full": "", "style_blocks": "深股通"}
	want := "涨停价 12.34 · 昨收 11.22 · 首封 09:35（poll） · 逐笔首封 09:34:12 · 开板 2（逐笔） · 封板 105 分钟"
	if got := SideInfoStock(stock); got != want {
		t.Errorf("个股详情：\n得  %s\n应为 %s", got, want)
	}
	// 概念/风格两段 2026-12-01 按要求去掉（完整清单在表格列与 tooltip 里，不在这句里重复）。
	if strings.Contains(SideInfoStock(stock), "概念") || strings.Contains(SideInfoStock(stock), "风格") {
		t.Errorf("详情句里还带着概念/风格：%q", SideInfoStock(stock))
	}
	// 开板那一段必须带来源（2026-12-01）：盘中数它的其实是当日分时，不写清楚就是假装逐笔。
	minute := Row{"_opens_src": "minute", "tick_opens": 4}
	if got := opensSideText(minute); got != "开板 4（当日分时，下限）" {
		t.Errorf("分时来源的写法：%q", got)
	}
	// 负数 = 没数过，印 `-`；没有来源标签就只给数字（别编一个来源）。
	if got := opensSideText(Row{"tick_opens": -1}); got != "开板 -" {
		t.Errorf("没数过的写法：%q（不能印成 -1 或 0）", got)
	}
	if got := opensSideText(Row{"tick_opens": 3}); got != "开板 3" {
		t.Errorf("没标来源时应只给数字：%q", got)
	}
	concept := Row{"phase": "S2", "strength": 82.6, "zt_n": 7, "members": 43, "lb_max": 3,
		"divergent": true, "reason": "宽度收窄"}
	wantC := "相位 S2 · 强度 83 · 涨停 7/43 成分 · 最高 3 板 · 背离! · 理由: 宽度收窄"
	if got := SideInfoConcept(concept); got != wantC {
		t.Errorf("概念详情：\n得  %s\n应为 %s", got, wantC)
	}
	// strength 字段**缺失**才给 '-'（null 会被 Math.round 当 0）
	if got := SideInfoConcept(Row{"strength": nil}); !strings.Contains(got, "强度 0") {
		t.Errorf("strength=null → %q", got)
	}
	if got := SideInfoConcept(Row{"strength": 1.4}); !strings.Contains(got, "强度 1") {
		t.Errorf("strength 取整 → %q", got)
	}
	if got := ChartTitleStock("002613", "国星光电", "20261130"); got != "002613 国星光电 · 分时 2026-11-30" {
		t.Errorf("ChartTitleStock = %q", got)
	}
	if got := ChartTitleStock("002613", "国星光电", ""); got != "002613 国星光电" {
		t.Errorf("没有后端日期时不该自己猜：%q", got)
	}
	if got := ChartMeta("7709", 45); got != "7709 日K 45 根" {
		t.Errorf("ChartMeta = %q", got)
	}
	if got := ChartMeta("7709", 0); got != "7709" {
		t.Errorf("0 根不该写「日K 0 根」：%q", got)
	}
	if got := MinuteEmptyText(""); got != MinuteNoDataCopy {
		t.Errorf("MinuteEmptyText = %q", got)
	}
	if got := MinuteEmptyText("20261129 非交易日"); got != "20261129 非交易日" {
		t.Errorf("后端 err 应优先：%q", got)
	}
}

func TestIdentCards(t *testing.T) {
	ident := Row{
		"算力": map[string]any{
			"leader2": []any{map[string]any{"code": "002613", "name": "国星光电", "score": 3,
				"dims": []any{"3天2板", "首封09:35"}}},
			"newlead": []any{map[string]any{"code": "600110", "name": "", "score": nil, "text": "自主可控"}},
		},
		"机器人": map[string]any{},
	}
	cards := IdentCards(ident)
	if len(cards) != 2 {
		t.Fatalf("卡片数 %d", len(cards))
	}
	// Go 的 map JSON 化本来就是字典序，浏览器看到的也是这个顺序
	if cards[0].Concept != "机器人" || cards[1].Concept != "算力" {
		t.Errorf("卡片顺序 = %v / %v", cards[0].Concept, cards[1].Concept)
	}
	if len(cards[0].Groups) != 2 || len(cards[0].Groups[0].Items) != 0 {
		t.Errorf("空概念应有两组、零候选（前端画「无候选」）")
	}
	c1 := cards[1]
	if c1.Sub != IdentSub {
		t.Errorf("Sub = %q", c1.Sub)
	}
	if c1.Groups[0].Label != "二阶段龙头" || c1.Groups[1].Key != "newlead" {
		t.Errorf("组名/顺序 = %+v", c1.Groups)
	}
	it := c1.Groups[0].Items[0]
	if it.Score != "3" || it.Text != "3天2板、首封09:35" {
		t.Errorf("候选 = %+v（text 缺失应退到 dims 用「、」连）", it)
	}
	if it2 := c1.Groups[1].Items[0]; it2.Score != "-" || it2.Text != "自主可控" {
		t.Errorf("score=null → '-'、text 优先：%+v", it2)
	}
	if IdentCards(nil) != nil {
		t.Error("nil identity 应返回 nil（前端画 IdentEmptyCopy）")
	}
}

func TestEventRowsAndLogs(t *testing.T) {
	evs := []Row{
		{"time": "09:35:01", "code": "002613", "event": "封板", "price": 12.34},
		{"time": "09:35:01", "code": "002613", "event": "封板"}, // 同键事件，必须不合并
	}
	rows := EventRows(evs)
	if len(rows) != 2 {
		t.Fatalf("行数 %d", len(rows))
	}
	if Str(rows[0]["__k"]) == Str(rows[1]["__k"]) {
		t.Error("__k 必须带下标，否则两条同名事件会并成一行")
	}
	if got := Str(rows[0]["__k"]); got != "09:35:01|002613|封板|-798" {
		t.Errorf("__k = %q（JS 的下标口径）", got)
	}
	// 尾部 800：多的要截掉
	for i := 0; i < EventTail+5; i++ {
		evs = append(evs, Row{"time": "x", "code": "y", "event": "z"})
	}
	if got := len(EventRows(evs)); got != EventTail {
		t.Errorf("事件截尾应为 %d，得 %d", EventTail, got)
	}
	logs := []string{"a", "b", "c"}
	if got := LogBoxText(logs); got != "a\nb\nc" {
		t.Errorf("LogBoxText = %q", got)
	}
	if got := len(TailStrings(logs, 2)); got != 2 {
		t.Errorf("TailStrings = %d", got)
	}
	if got := Str(PlaceholderRows([]Row{{"code": "600110", "name": "北方华创", "price": 10.0,
		"chg_pct": 3.2, "obs_time": "15:00:00"}})[0]["first_seal_src"]); got != "涨幅榜占位" {
		t.Errorf("占位行标记 = %q", got)
	}
}

// ---------- 刷新闸门 ----------

func TestPaneGate(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	g := PaneGate{}
	if !g.Due(false, t0, 1, true) {
		t.Error("从没取过应当立刻取（promoSync 的 !PROMO.at 分支）")
	}
	if g.Due(false, t0.Add(time.Second), 1, true) {
		t.Error("同一轮、离上次 1s：不该重取")
	}
	if !g.Due(false, t0.Add(4*time.Second), 2, true) {
		t.Error("轮次变了且 ≥3s：应当提前重取")
	}
	g2 := PaneGate{}
	g2.Due(false, t0, 1, true)
	if g2.Due(false, t0.Add(2*time.Second), 2, true) {
		t.Error("轮次变了但不到 3s：Python 的 20 秒节奏不该被打破")
	}
	if !g2.Due(false, t0.Add(20*time.Second), 2, true) {
		t.Error("满 20 秒应重取")
	}
	if !g2.Due(true, t0.Add(21*time.Second), 2, true) {
		t.Error("force 一律放行")
	}
	// 轮次未知（Status 还没到手）→ 只按时间闸门
	g3 := PaneGate{}
	g3.Due(false, t0, 0, false)
	if g3.Due(false, t0.Add(5*time.Second), 0, false) {
		t.Error("轮次未知时不该因为「变了」提前取")
	}
	if r, ok := RoundOf(Row{"round": 0, "round_no": 7}); !ok || r != 0 {
		t.Errorf("RoundOf 取 round（0 也要，falsy 是 JS 的 || 行为，见 StatusBits）：得 %v %v", r, ok)
	}
	if r, ok := RoundOf(Row{"round_no": 7}); !ok || r != 7 {
		t.Errorf("RoundOf 应退到 round_no，得 %v %v", r, ok)
	}
	if _, ok := RoundOf(Row{}); ok {
		t.Error("两个字段都没有时应 hasRound=false")
	}
}

func TestChartTrendAndFallbackGates(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	c := ChartGate{}
	if !c.NeedMinute(t0, false) {
		t.Error("首次要取分时")
	}
	c.MinuteAt, c.DayAt = t0, t0
	if c.NeedMinute(t0.Add(4*time.Second), false) {
		t.Error("4s < MINUTE_TTL：不该重取")
	}
	if !c.NeedMinute(t0.Add(6*time.Second), false) {
		t.Error("6s > MINUTE_TTL：该重取")
	}
	if c.NeedDay(t0.Add(20*time.Second), false) {
		t.Error("20s < KLINE_TTL：不该重取")
	}
	if !c.NeedDay(t0.Add(31*time.Second), false) {
		t.Error("31s：该重取")
	}
	if !c.NeedMinute(t0, true) {
		t.Error("force（「重取图表」按钮 / 选中行变化）一律放行")
	}

	// CheckAt 为零值时首轮立刻比较（JS 里 TR.hotCheckAt=0，`now - 0` 巨大，效果一样）
	cold := TrendGate{}
	if !cold.Due(t0, "算力:5") {
		t.Error("冷启动首轮应当作变化，去取一次板块日K")
	}
	tr := TrendGate{CheckAt: t0}
	if tr.Due(t0.Add(time.Second), "算力:5") {
		t.Error("没到 60 秒闸门：不比指纹、不重取")
	}
	if !tr.Due(t0.Add(61*time.Second), "算力:5") {
		t.Error("首轮（hotKey 还没记过）应当作变化，JS 初始是 null")
	}
	if tr.Due(t0.Add(125*time.Second), "算力:5") {
		t.Error("指纹没变不该重取")
	}
	if !tr.Due(t0.Add(190*time.Second), "算力:6") {
		t.Error("指纹变了应当重取")
	}
	if CycleFallback(time.Time{}, t0) {
		t.Error("还没快照时不该自己点「刷新周期」")
	}
	if !CycleFallback(t0.Add(-9*time.Minute), t0) {
		t.Error("8 分钟没更新应兜底")
	}
	if CycleFallback(t0.Add(-7*time.Minute), t0) {
		t.Error("7 分钟不到不该兜底")
	}
	if !PullFallback(t0.Add(-3*time.Second), t0, false) {
		t.Error("事件通道 3s 无动静应转 Pull")
	}
	if PullFallback(t0.Add(-2*time.Second), t0, false) {
		t.Error("2s 不该转")
	}
	if !PullFallback(time.Time{}, t0, true) {
		t.Error("转过去就不再回来（JS 的 usePull 不回滚）")
	}
	if !RowsRetry(RowsRetryTries-1) || RowsRetry(RowsRetryTries) {
		t.Error("Rows() 空重试应当正好 8 次")
	}
}

// ---------- 列定义本身也要有个交代 ----------

// TestOpensCellMarksUnknown 「开板」列（2026-12-01 改）：
//   - **没数过**（引擎写 unknownOpens=-1）印 `-`，绝不能印 0 —— 0 的读法是"数过了，一次没开板"；
//   - 非负一切照旧走 defFmt（千分位、0 还是 0），免得顺手把对拍口径带偏；
//   - 列名去掉「(逐笔)」是**有意**的：盘中本站点 0x0fb5 对当天回 0 笔，
//     这一列的数实际来自当日 1 分钟分时（下限），来源写在详情句里。
func TestOpensCellMarksUnknown(t *testing.T) {
	g := NewGrid(RowColumns(), "code")
	col := RowColumns()[5]
	if col.Key != "tick_opens" || col.Title != "开板" || col.Sem != "opens" {
		t.Fatalf("开板列定义漂了：%+v", col)
	}
	if c := g.Cell(col, Row{"tick_opens": -1}); c.Text != "-" {
		t.Errorf("没数过时印 %q，要 `-`", c.Text)
	}
	if c := g.Cell(col, Row{"tick_opens": 0}); c.Text != "0" {
		t.Errorf("真数过 0 次要印 0，得 %q", c.Text)
	}
	if c := g.Cell(col, Row{"tick_opens": 12345}); c.Text != "12,345" {
		t.Errorf("非负要保持 defFmt 千分位：%q", c.Text)
	}
}

func TestColumnSetsAreStable(t *testing.T) {
	// 列数写死在测试里：加列/删列是**界面契约**变化，改测试时要顺手改前端模板。
	for name, cols := range map[string][]Col{
		"row":   RowColumns(),
		"phase": PhaseColumns(),
		"event": EventColumns(),
		"hot":   HotColumns(),
		"trend": TrendColumns(),
	} {
		want := map[string]int{"row": 17, "phase": 19, "event": 7, "hot": 3, "trend": 14}[name] // trend 14：2026-12-02 加「类型」列
		if len(cols) != want {
			t.Errorf("%s 列数 = %d, 应为 %d", name, len(cols), want)
		}
		for _, c := range cols {
			if c.Key == "" || c.Title == "" {
				t.Errorf("%s 有列缺 Key/Title：%+v", name, c)
			}
		}
	}
	if got := RowColumns()[15].TitleOf; got != "concept_blocks_full" {
		t.Errorf("最热概念的 title 字段 = %q", got)
	}
	if b, err := json.Marshal(RowColumns()); err != nil || len(b) < 100 {
		t.Errorf("列定义要能 JSON 化给前端复用：%v", err)
	}
	// 2026-12-02：页签从「概念100日走势」改名「板块走势」+ 三类混排，表头前两列钉死。
	// 列名再写「概念」就是谎话（这一页有风格和行业），而没有「类型」列，用户根本分不出
	// 一个 880xxx 是概念还是风格、881xxx 是哪级行业。
	if tc := TrendColumns(); tc[0].Title != "板块" || tc[1].Key != "kind" || tc[1].Title != "类型" || tc[1].Sem != "kind" {
		t.Errorf("走势表前两列应为「板块」+「类型」(Sem=kind)，实得 %+v / %+v", tc[0], tc[1])
	}
	if hc := HotColumns(); hc[0].Title != "板块" {
		t.Errorf("热度表首列应为「板块」（概念/风格/行业三档共用一份列定义），实得 %q", hc[0].Title)
	}
}

// TestTrendHeatCell 走势表「今日%」（Sem=heat）这一格的口径（2026-12-01 用户要求）：
// 文本**带正负号、不带 %%**（列名里已经有 %%，值里再写一遍就是重复），
// class 给 up/down 让两个口都能上色；非数给 '-' 且不给方向（别把「没数」画成「持平」）。
// 注意这一层只发**意图**：那块深浅随幅度变的底色是界面侧的事（uiapp::heatOf）。
func TestTrendHeatCell(t *testing.T) {
	g := NewGrid(TrendColumns(), "name")
	col := Col{}
	found := false
	for _, c := range g.Cols {
		if c.Key == "td" {
			col, found = c, true
		}
	}
	if !found || col.Sem != "heat" {
		t.Fatalf("走势表应当有一列 Sem=heat 的今日%%，实际 found=%v sem=%q", found, col.Sem)
	}
	for _, tc := range []struct {
		in    any
		text  string
		class string
		why   string
	}{
		{3.914, "+3.91", "num up", "涨要给 '+' 和 up"},
		{-1.63, "-1.63", "num down", "跌要给 down"},
		{"+7.5", "+7.5", "num up", "真数据：TrendRows 已经 PySigned 成串，照原样印、只补方向"},
		{"-", "-", "num", "旧口的缺数占位不站方向"},
		{0, "0.00", "num", "正好持平不站方向"},
		{"", "-", "num", "空值不是 0"},
		{nil, "-", "num", "缺字段不是 0"},
	} {
		cell := g.Cell(col, Row{"name": "甲", "td": tc.in})
		if cell.Text != tc.text || cell.Class != tc.class {
			t.Errorf("td=%v → text=%q class=%q，要 %q/%q（%s）", tc.in, cell.Text, cell.Class, tc.text, tc.class, tc.why)
		}
	}
}

// TestTrendDefaultSort 默认行序的口径在 present（不在界面）：今日% 降序。
// 行上的值用的是**真实形状**：TrendRows 把 today 经过 PySigned，所以是带符号字符串。
func TestTrendDefaultSort(t *testing.T) {
	key, asc := TrendDefaultSort()
	if key != "td" || asc {
		t.Errorf("TrendDefaultSort = (%q,%v)，要 (\"td\",false)=今日%% 降序", key, asc)
	}
	g := NewGrid(TrendColumns(), "name")
	if c, ok := g.colOf(key); !ok || !c.NumSort {
		t.Fatalf("默认排序列 %q 必须开 NumSort，否则带符号数串按字典序排", key)
	}
	g.SortKey, g.SortAsc = TrendDefaultSort()
	g.SetAll([]Row{
		{"name": "弱", "td": "-3.00"},
		{"name": "中", "td": "+1.20"},
		{"name": "强", "td": "+10.50"},
		{"name": "没数", "td": "-"},
	})
	var got []string
	for _, r := range g.Rows() {
		got = append(got, Str(r["name"]))
	}
	// "+10.50" 必须排最前（字典序会说它比 "+1.20" 小）；认不出数的 "-" 退回字典序，落最后。
	want := []string{"强", "中", "弱", "没数"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("默认行序 = %v，要 %v（今日%% 降序）", got, want)
	}
}

// TestCmpNumStrVsCmpVals 只有**开了 NumSort 的列**才认数串；cmpVals 的 JS 口径原样保留
// （钉在 collate_test.go::TestCollateKindIsReported：混合类型按文本比，别顺手"改进"）。
func TestCmpNumStrVsCmpVals(t *testing.T) {
	for _, tc := range []struct {
		a, b  any
		num   int // cmpNumStr 的期望
		plain int // cmpVals 的期望（不该变）
		why   string
	}{
		{"-3.00", "+0.50", -1, 1, "字典序正好反：'-'(0x2D) 排在 '+'(0x2B) 后面"},
		{"+10.50", "+7.00", 1, -1, "字典序会说 10 比 7 小（逐字符 '1'<'7'）"},
		{10, "9", 1, -1, "真数与数串混着来：NumSort 列按数比，别处按文本"},
		{"09:40:00", "09:41:00", -1, -1, "时间不是数 → 两条路都按字符串，行为一致"},
		{"", "0.50", -1, -1, "空串不冒充 0（ParseFloat 不吃空串）"},
		{"1.2亿", "0.5", 1, 1, "带单位的不算数 → 退回 JS 口径，先后由字符决定"},
	} {
		if got := cmpNumStr(tc.a, tc.b); got != tc.num {
			t.Errorf("cmpNumStr(%v,%v)=%d 要 %d（%s）", tc.a, tc.b, got, tc.num, tc.why)
		}
		if got := cmpVals(tc.a, tc.b); got != tc.plain {
			t.Errorf("cmpVals(%v,%v)=%d 要 %d（JS 口径不许动：%s）", tc.a, tc.b, got, tc.plain, tc.why)
		}
	}
}

func keys(rows []Row) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, Str(r["code"]))
	}
	return out
}
