package uiapp

// promo_temp_test.go —— 「晋级率曲线」与「情绪温度」两页的测试：
//   1. **纯计算**（解析三种取数形状、量程、刻度、档位可见性、峰值、日期对齐、格式化）——
//      断言全是具体数字，算错就能看出差在哪；
//   2. **headless 像素**：用 ui.NewTester 的 CPU 渲染器真画一帧再数像素，
//      判据是「某颜色的像素数量级」，能把「画了」与「空盒子」分开（上一版这两页就是空盒子，
//      编译过、跑起来不报错，只有看像素才知道它没画）；
//   3. **两个勾选必须真的改画法**：小样本档位 = 那条 ColDown 的线在不在；右轴 = 那条虚线在不在。
//
// 夹具的形状是照真出口写的（不是随手编的 map）：
//   - 曲线点 = engine.PromoPoint（T/ZT/Ok/Tiers，无 json tag，promo.go:606-612）；
//   - 温度行 = cycle.Row（包着 map + Map()，row.go:24-73）；
//   - 880003 日K = cycle_wire.go:292-309 的 map（d/o/h/l/c/a/v）。

import (
	"image"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ---------- 夹具 ----------

// promoPointLike 形状照 engine.PromoPoint（字段名 T/ZT/Ok/Tiers）。
type promoPointLike struct {
	T     string
	ZT    int
	Ok    int
	Tiers map[string]int
}

// cycleRowLike 形状照 cycle.Row：**包着 map**，靠 Map() 取值（不是靠字段名）。
type cycleRowLike struct{ F map[string]any }

func (r *cycleRowLike) Map() map[string]any { return r.F }

// minuteGrid 交易分钟栅格：09:30..11:30（121 个）+ 13:00..15:00（121 个）= 242 点。
// 旧口的 X 就是按这个栅格的**下标**等分（draw_curve:1909），所以夹具也得按它造。
func minuteGrid(count int) []string {
	out := make([]string, 0, count)
	for m := 9*60 + 30; m <= 11*60+30; m++ {
		out = append(out, hms(m))
		if len(out) >= count {
			return out
		}
	}
	for m := 13 * 60; m <= 15*60; m++ {
		out = append(out, hms(m))
		if len(out) >= count {
			return out
		}
	}
	return out
}

// curveOkAt 曲线的分子（连板晋级只数）：6..10 循环，**最大值 10 第一次出现在下标 4**（峰值用例）。
func curveOkAt(i int) int { return 6 + i%5 }

// fixtureCurvePoints np 个曲线点（结构体形态，照 App.PromoCurve 真回的 []engine.PromoPoint）。
func fixtureCurvePoints(np int) []promoPointLike {
	grid := minuteGrid(np)
	pts := make([]promoPointLike, 0, np)
	for i := 0; i < np; i++ {
		ok := curveOkAt(i)
		pts = append(pts, promoPointLike{
			T:     grid[i],
			ZT:    20 + i%17, // 20..36 → 右轴 ztop 应为 40
			Ok:    ok,
			Tiers: map[string]int{"1": ok - 2, "2": ok / 2, "3": ok / 4},
		})
	}
	return pts
}

// fixturePromo 晋级率摘要（wireMap 过之后的形态：groups 的键是字符串、值是 map）。
// 档位 3 的分母只有 2 → **默认不画**（旧口 groups[n].total>=3 那条）。
func fixturePromo() map[string]any {
	return map[string]any{
		"prev_date":  "20261112",
		"y_total":    float64(80),
		"total":      float64(30),
		"ok":         float64(7),
		"rate":       float64(23.3),
		"ladder_now": float64(9),
		"groups": map[string]any{
			"1": map[string]any{"total": float64(18), "ok": float64(6), "fails": []any{}},
			"2": map[string]any{"total": float64(6), "ok": float64(3), "fails": []any{}},
			"3": map[string]any{"total": float64(2), "ok": float64(1), "fails": []any{}},
		},
	}
}

// fixtureCurveMaps 同一份数据的 **map 形态**（present.CurvePoint 那种），用来证明两种形状都认。
func fixtureCurveMaps(np int) []map[string]any {
	grid := minuteGrid(np)
	out := make([]map[string]any, 0, np)
	for i := 0; i < np; i++ {
		ok := curveOkAt(i)
		out = append(out, map[string]any{
			"t": grid[i], "zt": float64(20 + i%17), "ok": float64(ok),
			"tiers": map[string]any{"1": float64(ok - 2), "2": float64(ok / 2), "3": float64(ok / 4)},
		})
	}
	return out
}

// tempDates n 个「像样的交易日」字符串（cycle 的 temp.date 就是**字符串**日期，data.go:268）。
func tempDates(n int) []string {
	out := make([]string, 0, n)
	for day := 5; len(out) < n && day <= 28; day++ {
		out = append(out, "202610"+two(day))
	}
	return out
}

func two(v int) string {
	if v < 10 {
		return "0" + string(rune('0'+v))
	}
	return string(rune('0'+v/10)) + string(rune('0'+v%10))
}

// tempFixture n 个交易日的温度行：跨全部五个分档，字段名照 cycle 的行。
func tempFixture(n int) []map[string]any {
	tm := []float64{12.4, 38.0, 45.3, 55.0, 62.5, 71.0, 79.9, 85.5, 90.2, 45.3}
	ds := tempDates(n)
	rows := make([]map[string]any, 0, len(ds))
	for i, d := range ds {
		rows = append(rows, map[string]any{
			"date":   d,
			"zt_n":   int64(20 + i*2),
			"lb_max": int64(2 + i%5),
			"broken": 100.0 - float64(i)*3,
			"temp":   tm[i%len(tm)],
			"label":  "温和（可正常做修复）",
		})
	}
	return rows
}

// typedTempRows map 形态 → []*cycleRowLike（真出口的形状）。
func typedTempRows(rows []map[string]any) []*cycleRowLike {
	out := make([]*cycleRowLike, 0, len(rows))
	for _, r := range rows {
		out = append(out, &cycleRowLike{F: r})
	}
	return out
}

// avgFixture 880003 的日K（d 是 int；与 cycle_wire.go:305-306 的形态一致）。
func avgFixture(dates []string) []map[string]any {
	out := make([]map[string]any, 0, len(dates))
	for i, k := range dates {
		d, _ := strconv.Atoi(k)
		c := 1000 + float64(i%7)*12
		o := c - 6
		if i%2 == 1 {
			o = c + 6 // 阴线
		}
		out = append(out, map[string]any{
			"d": d, "o": o, "h": c + 9, "l": o - 7, "c": c,
			"a": float64(1e8 + i), "v": float64(1000 + i*37),
		})
	}
	return out
}

// ---------- 纯计算：曲线 ----------

func TestParseCurveFromStructPoints(t *testing.T) {
	s := parseCurveSeries(fixtureCurvePoints(242), fixturePromo())
	if s.Rows != 242 || len(s.Pts) != 242 {
		t.Fatalf("242 个点没解析出来：rows=%d pts=%d", s.Rows, len(s.Pts))
	}
	if s.Pts[0].T != "09:30" || s.Pts[121].T != "13:00" {
		t.Errorf("时间戳不对：首点 %q、第 122 点 %q", s.Pts[0].T, s.Pts[121].T)
	}
	if s.Pts[3].Ok != 9 || s.Pts[3].ZT != 23 {
		t.Errorf("结构体字段取错：ok=%v zt=%v（要 9 / 23）", s.Pts[3].Ok, s.Pts[3].ZT)
	}
	if got := s.Pts[3].tier(1); got != 7 {
		t.Errorf("tiers[\"1\"] 要 7，得 %v", got)
	}
	if !s.HasPromo || s.TotalAll != 30 {
		t.Errorf("分母没取到：total=%v has=%v", s.TotalAll, s.HasPromo)
	}
	if s.PrevDate != "20261112" {
		t.Errorf("prev_date 要 20261112，得 %q", s.PrevDate)
	}
	if len(s.Tiers) != 3 || s.Tiers[0] != 1 || s.Tiers[2] != 3 {
		t.Errorf("档位升序要 [1 2 3]，得 %v", s.Tiers)
	}
	if s.Denom[1] != 18 || s.Denom[2] != 6 || s.Denom[3] != 2 {
		t.Errorf("档位分母不对：%v", s.Denom)
	}
}

func TestParseCurveMapRowsMatchStructs(t *testing.T) {
	a := parseCurveSeries(fixtureCurvePoints(242), fixturePromo())
	b := parseCurveSeries(fixtureCurveMaps(242), fixturePromo())
	if len(a.Pts) != len(b.Pts) {
		t.Fatalf("两种形状点数不同：%d vs %d", len(a.Pts), len(b.Pts))
	}
	for _, i := range []int{0, 42, 121, 241} {
		if a.Pts[i].T != b.Pts[i].T || a.Pts[i].Ok != b.Pts[i].Ok || a.Pts[i].ZT != b.Pts[i].ZT {
			t.Errorf("下标 %d 两种形状不一致：%+v vs %+v", i, a.Pts[i], b.Pts[i])
		}
		if a.Pts[i].tier(2) != b.Pts[i].tier(2) {
			t.Errorf("下标 %d 档位值不一致：%v vs %v", i, a.Pts[i].tier(2), b.Pts[i].tier(2))
		}
	}
}

func TestCurveTierVisibilityFollowsCheckbox(t *testing.T) {
	s := parseCurveSeries(fixtureCurvePoints(10), fixturePromo())
	if got := curveVisibleTiers(s.Tiers, s.Denom, false); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Errorf("不勾小样本：档位 3（昨日只 2 只）要被挡掉，得 %v", got)
	}
	got := curveVisibleTiers(s.Tiers, s.Denom, true)
	if len(got) != 3 || got[2] != 3 {
		t.Errorf("勾了小样本：三档都要画出来，得 %v", got)
	}
}

func TestCurveAxisLimits(t *testing.T) {
	// 左轴：max(20, min(100, ceil(max/10)*10))
	if got := curveYMax([]float64{12.5, 33.9}); got != 40 {
		t.Errorf("max=33.9 → 40，得 %v", got)
	}
	if got := curveYMax([]float64{5}); got != 20 {
		t.Errorf("max=5 → 20（下限 20），得 %v", got)
	}
	if got := curveYMax([]float64{140}); got != 100 {
		t.Errorf("max=140 → 100（封顶 100），得 %v", got)
	}
	if got := curveYMax(nil); got != 20 {
		t.Errorf("没有值 → 20，得 %v", got)
	}
	// 右轴：max(10, ceil(max/10)*10)，**不封顶**（涨停家数能到两三百）
	if got := curveZTop(0); got != 10 {
		t.Errorf("maxZt=0 → 10，得 %v", got)
	}
	if got := curveZTop(36); got != 40 {
		t.Errorf("maxZt=36 → 40，得 %v", got)
	}
	if got := curveZTop(205); got != 210 {
		t.Errorf("maxZt=205 → 210（不该被 100 封掉），得 %v", got)
	}
	// 分母为 0 不除零
	if got := curvePct(5, 0); got != 0 {
		t.Errorf("分母 0 → 0，得 %v", got)
	}
	if got := curvePct(9, 18); got != 50 {
		t.Errorf("9/18 → 50，得 %v", got)
	}
}

func TestCurveTimeTicksAndPeak(t *testing.T) {
	s := parseCurveSeries(fixtureCurvePoints(242), fixturePromo())
	idx := curveTimeIdx(s.Pts, 30)
	// 09:30..11:30 里 30 分钟整点：09:30/10:00/10:30/11:00/11:30 = 5；下午同样 5 → 共 10
	if len(idx) != 10 {
		t.Errorf("242 点栅格里每 30 分钟一条竖网格应有 10 条，得 %d（%v）", len(idx), idx)
	}
	if len(idx) > 0 && (idx[0] != 0 || s.Pts[idx[0]].T != "09:30") {
		t.Errorf("第一条竖网格应是首点 09:30，得 %v", idx[0])
	}
	if len(idx) > 5 && s.Pts[idx[5]].T != "13:00" {
		t.Errorf("第 6 条应是 13:00（午休不占位），得 %q", s.Pts[idx[5]].T)
	}
	// 认不出时间的点不参与猜（按「每隔 N 个下标」猜就是这条要挡的）
	junk := []promoCurveSeriesPoint{{T: ""}, {T: "xx:yy"}, {T: "10:00"}}
	only := curveTimeIdx(junk, 30)
	if len(only) != 1 || only[0] != 2 {
		t.Errorf("只有 10:00 那个点该有竖网格，得 %v", only)
	}
	// 峰值：**并列取最早**那个（okOf 里 10 首现于下标 4）
	if got := curvePeakIdx(s.Pts); got != 4 {
		t.Errorf("峰值下标要 4，得 %v", got)
	}
	if got := curvePeakIdx(nil); got != 0 {
		t.Errorf("空点列的峰值下标应退回 0（调用方按点数判），得 %v", got)
	}
}

func TestCurveTickFormattingMatchesPython(t *testing.T) {
	// Python '%.0f' 是半偶舍入：2.5→2、7.5→8、22.5→22（Go 的 'f' 会给 3，差一个数就是刻度跟旧口对不上）
	for _, tc := range []struct {
		in   float64
		want string
	}{{2.5, "2%"}, {7.5, "8%"}, {22.5, "22%"}, {0, "0%"}, {40, "40%"}} {
		if got := curvePctTick(tc.in); got != tc.want {
			t.Errorf("curvePctTick(%v) 要 %q，得 %q", tc.in, tc.want, got)
		}
	}
	// Python '%d' 是**截断**：7.9→7、-7.9→-7
	for _, tc := range []struct {
		in   float64
		want string
	}{{7.9, "7"}, {0.9, "0"}, {30, "30"}, {-7.9, "-7"}} {
		if got := curveCountTick(tc.in); got != tc.want {
			t.Errorf("curveCountTick(%v) 要 %q，得 %q", tc.in, tc.want, got)
		}
	}
	if got := curveRateText(44.444); got != "44.4" {
		t.Errorf("峰值读数要 44.4，得 %q", got)
	}
	// hm2min 只认零补齐的 HH:MM（'9:30' 在旧口 JS 里会算成 09:00，这里按「认不出」跳过更安全）
	if v, ok := hm2Min("14:30"); !ok || v != 870 {
		t.Errorf("hm2Min(14:30) 要 870，得 %v ok=%v", v, ok)
	}
	if v, ok := hm2Min("13:00:12"); !ok || v != 780 {
		t.Errorf("hm2Min(13:00:12) 要 780，得 %v ok=%v", v, ok)
	}
	if _, ok := hm2Min("9:30"); ok {
		t.Error("'9:30' 这种不补齐的写法应当认不出（否则会算成 09:00）")
	}
	if _, ok := hm2Min(""); ok {
		t.Error("空串应当认不出")
	}
}

func TestCurveLegendAndEmptyCopy(t *testing.T) {
	s := parseCurveSeries(fixtureCurvePoints(242), fixturePromo())
	vis := curveVisibleTiers(s.Tiers, s.Denom, false)
	items := curveLegendItems(s, vis, true)
	// 主线 1 段 + 可见档位 2 段 + 右轴 1 段
	if len(items) != 4 {
		t.Fatalf("图例段数要 4，得 %d（%v）", len(items), items)
	}
	if items[0].Text != "连板总晋级 7/30" {
		t.Errorf("主线图例取**末点**的只数：要 「连板总晋级 7/30」，得 %q", items[0].Text)
	}
	if items[1].Text != "1进2 5/18" {
		t.Errorf("档 1 图例要 「1进2 5/18」，得 %q", items[1].Text)
	}
	if items[3].Text != "涨停家数(右轴)" {
		t.Errorf("右轴图例要 「涨停家数(右轴)」，得 %q", items[3].Text)
	}
	// 右轴勾掉 → 少一段（勾选真的影响画法）
	if got := len(curveLegendItems(s, vis, false)); got != 3 {
		t.Errorf("勾掉右轴图例该只剩 3 段，得 %d", got)
	}
	// 小样本勾上 → 多一段，且颜色稳定（同一档每次同色）
	withSmall := curveLegendItems(s, curveVisibleTiers(s.Tiers, s.Denom, true), false)
	if len(withSmall) != 4 || withSmall[3].Text != "3进4 1/2" {
		t.Errorf("勾小样本该多出 「3进4 1/2」，得 %d 段：%v", len(withSmall), textsOfCurveLegend(withSmall))
	}
	if withSmall[3].Col != curveTierColor(2) || curveTierColor(2) != curveTierColor(8) {
		t.Error("档位颜色要么取错、要么没按档位序号稳定轮换")
	}
	// 空态句子照旧口（charts.js:1028）
	msg := "暂无晋级率曲线（取不到昨日涨停池，或今日尚无连板数据）"
	if got := curveEmptyMsg(parseCurveSeries(nil, map[string]any{"prev_date": "", "total": float64(0)})); got != msg {
		t.Errorf("没有分母时空态要旧口那句，得 %q", got)
	}
	if got := curveEmptyMsg(parseCurveSeries(nil, fixturePromo())); got != msg {
		t.Errorf("有分母但没点时空态要旧口那句，得 %q", got)
	}
	if got := curveEmptyMsg(s); got != "" {
		t.Errorf("有数据就不该有空态句，得 %q", got)
	}
}

func textsOfCurveLegend(items []curveLegendItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Text)
	}
	return out
}

func TestCurveLayoutRejectsTinyBoxes(t *testing.T) {
	if !curveLayout(imageRect(0, 0, 120, 100)).TooBig {
		t.Error("120×100 的画布该判「太小」（旧口 W<160||H<130 直接不画）")
	}
	g := curveLayout(imageRect(0, 0, 1400, 700))
	if g.TooBig {
		t.Fatal("1400×700 不该判太小")
	}
	// 旧口 draw_curve:1908 的边距：(56,46)-(W-58,H-44)
	if g.Plot.X != 56 || g.Plot.Y != 46 || g.Plot.W != 1400-56-58 || g.Plot.H != 700-46-44 {
		t.Errorf("绘图区要对齐旧口 (56,46)-(W-58,H-44)，得 %+v", g.Plot)
	}
}

// ---------- 纯计算：情绪温度 ----------

func TestParseTempFromTypedRows(t *testing.T) {
	rows := typedTempRows(tempFixture(6))
	s := parseTempSeries(rows)
	if s.Rows != 6 || len(s.P) != 6 {
		t.Fatalf("*cycle.Row 这种形状没解析出来：rows=%d pts=%d", s.Rows, len(s.P))
	}
	p := s.P[0]
	if p.Key != "20261005" || p.Temp != 12.4 {
		t.Errorf("第一行取错：%+v", p)
	}
	if !p.HasZT || p.ZT != 20 || p.LB != 2 {
		t.Errorf("zt_n/lb_max 取错：zt=%v lb=%v", p.ZT, p.LB)
	}
	if !p.HasBr || p.Broken != 100 {
		t.Errorf("broken 取错：%v", p.Broken)
	}
	if p.Label != "温和（可正常做修复）" {
		t.Errorf("label 取错：%q", p.Label)
	}
	// 没有日期的行只能丢掉，但要能数出来
	bad := parseTempSeries([]map[string]any{{"temp": 50.0}, {"date": "20261009", "temp": 40.0}})
	if len(bad.P) != 1 || bad.Dropped != 1 {
		t.Errorf("缺日期的行该丢掉并计数：pts=%d dropped=%d", len(bad.P), bad.Dropped)
	}
}

func TestParseTempMapRowsMatchTyped(t *testing.T) {
	maps := tempFixture(8)
	a := parseTempSeries(maps)
	b := parseTempSeries(typedTempRows(maps))
	if len(a.P) != len(b.P) {
		t.Fatalf("map 行与类型化行点数不同：%d vs %d", len(a.P), len(b.P))
	}
	for i := range a.P {
		if a.P[i].Key != b.P[i].Key || a.P[i].Temp != b.P[i].Temp || a.P[i].ZT != b.P[i].ZT {
			t.Errorf("第 %d 行两种形状不一致：%+v vs %+v", i, a.P[i], b.P[i])
		}
	}
}

func TestTempAxisAlignsDates(t *testing.T) {
	// 乱序 + 重复：旧口是「去重 + 升序」（charts.js:1338-1341）
	s := parseTempSeries([]map[string]any{
		{"date": "20261009", "temp": 30.0},
		{"date": "20261005", "temp": 20.0},
		{"date": "2026-10-07", "temp": 25.0},
		{"date": 20261007, "temp": 26.0}, // 同一天以数字形态再来一次 → 去重
	})
	got := tempAxisDates(s.P)
	want := []string{"20261005", "20261007", "20261009"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("日期轴要 %v，得 %v", want, got)
	}
	by := tempByDate(s.P)
	if at := by["20261007"]; s.P[at].Temp != 26 {
		t.Errorf("同一天重复时取**最后**一条（旧口 tBy[d] 覆盖）：得 %v", s.P[at].Temp)
	}
	// 日期归一化
	for _, tc := range []struct {
		in   any
		want string
	}{{"20261113", "20261113"}, {"2026-11-13", "20261113"}, {20261113, "20261113"},
		{"202611130", "20261113"}, {nil, ""}} {
		if got := dayKey(tc.in); got != tc.want {
			t.Errorf("dayKey(%v) 要 %q，得 %q", tc.in, tc.want, got)
		}
	}
}

func TestTempAvgIndexAlignsWithTempDates(t *testing.T) {
	dates := []string{"20261005", "20261006", "20261007"}
	b := parseBarSeries(map[string]any{"bars": avgFixture([]string{"20261005", "20261007"})})
	if len(b.C) != 2 {
		t.Fatalf("avg 日K 解析不对：%+v", b.D)
	}
	idx := tempAvgIndex(b, dates)
	if idx[0] != 0 || idx[1] != -1 || idx[2] != 1 {
		t.Errorf("缺的根必须是 -1（留空，不补值），得 %v", idx)
	}
	if at, ok := avgAt(b, "20261007"); !ok || at != 1 {
		t.Errorf("avgAt(20261007) 要 1，得 %d ok=%v", at, ok)
	}
	if _, ok := avgAt(b, "20261006"); ok {
		t.Error("avg 里没有这天，avgAt 该返回 false")
	}
	// cycleAvgBars 走的是同一套反射适配
	bars, n := cycleAvgBars(map[string]any{"avg": avgFixture([]string{"20261005"})})
	if n != 1 || len(bars.C) != 1 {
		t.Errorf("cycleAvgBars 没取到 avg：%d / %+v", n, bars.C)
	}
	if _, n2 := cycleAvgBars(nil); n2 != 0 {
		t.Error("没有周期快照时 avg 应为 0")
	}
}

func TestTempPureHelpers(t *testing.T) {
	if got := tempClamp(120); got != 100 {
		t.Errorf("120 要钳到 100，得 %v", got)
	}
	if got := tempClamp(-3); got != 0 {
		t.Errorf("-3 要钳到 0，得 %v", got)
	}
	// 量程固定 [0,100]：45 度在 200 DIP 高上图里的高度 = 45%（scaleY 与旧口 YT 同一条式子）
	if got := scaleY(tempClamp(45), 0, 100, 0, 200); got != 110 {
		t.Errorf("45 度该落在 y=110（顶起 90 DIP），得 %v", got)
	}
	for _, tc := range []struct {
		in   float64
		want string
	}{{85, "亢奋"}, {65, "温和偏热"}, {45, "温和"}, {25, "退潮"}, {5, "冰点"}} {
		if got := tempBandName(tc.in); got != tc.want {
			t.Errorf("tempBandName(%v) 要 %q，得 %q", tc.in, tc.want, got)
		}
	}
	if tempColorOf(85) != ColUp || tempColorOf(50) != ColPromo || tempColorOf(20) != ColInfo {
		t.Error("分档色映射漂了（80+ 热 / 40~80 中 / <40 冷）")
	}
	if got := tempLabelEvery(40); got != 1 {
		t.Errorf("点距 40 DIP 每个都写，得 %d", got)
	}
	if got := tempLabelEvery(10); got != 3 {
		t.Errorf("点距 10 DIP → round(34/10)=3，得 %d", got)
	}
	if got := tempLabelEvery(0); got != 1 {
		t.Errorf("点距 0 也不能除零，得 %d", got)
	}
	for _, tc := range []struct{ n, want int }{{5, 1}, {20, 2}, {60, 7}, {8, 1}} {
		if got := tempDateEvery(tc.n); got != tc.want {
			t.Errorf("tempDateEvery(%d) 要 %d，得 %d", tc.n, tc.want, got)
		}
	}
	if got := tempPriceDigits(0, 3000); got != 0 {
		t.Errorf("量程 3000 → 0 位小数，得 %d", got)
	}
	if got := tempPriceDigits(0, 300); got != 1 {
		t.Errorf("量程 300 → 1 位，得 %d", got)
	}
	if got := tempPriceDigits(0, 30); got != 2 {
		t.Errorf("量程 30 → 2 位，得 %d", got)
	}
	if got := tempDayShort("20261113"); got != "11-13" {
		t.Errorf("tempDayShort 要 11-13，得 %q", got)
	}
	if got := tempDayFull("20261113"); got != "2026-11-13" {
		t.Errorf("tempDayFull 要 2026-11-13，得 %q", got)
	}
	if got := tempDayShort("x"); got != "x" {
		t.Errorf("认不出的日期原样印，得 %q", got)
	}
	if got := numOrDash(0, false); got != "-" {
		t.Errorf("后端没给的数要写 -，得 %q", got)
	}
}

func TestTempHeadAndFooterCopy(t *testing.T) {
	s := parseTempSeries([]map[string]any{
		{"date": "20261005", "temp": 12.4, "label": "", "zt_n": int64(60), "lb_max": int64(5), "broken": 33.3},
		{"date": "20261006", "temp": 45.3, "label": "温和（可正常做修复）", "zt_n": int64(60), "lb_max": int64(5), "broken": 33.3},
	})
	want := "当前温度 45（温和（可正常做修复））  涨停 60 只  最高 5板  炸板率 33%"
	if got := tempHeadRight(s.P); got != want {
		t.Errorf("头部读数要跟旧口逐字对齐：\n 要 %q\n 得 %q", want, got)
	}
	// 没 label 时用分档文案兜底（旧口 t.label || tempBand(v)）
	s2 := parseTempSeries([]map[string]any{{"date": "20261006", "temp": 85.0}})
	if got := tempHeadRight(s2.P); got != "当前温度 85（亢奋）" {
		t.Errorf("缺 label 要退到分档文案，得 %q", got)
	}
	if got := tempHeadRight(nil); got != "" {
		t.Errorf("没有行就不写头部读数，得 %q", got)
	}
	foot := tempFooterNote()
	for _, want := range []string{"X 轴按交易日对齐", "880003 缺的根直接留空", "20 冰点 / 40 退潮 / 60 温和 / 80 亢奋"} {
		if !strings.Contains(foot, want) {
			t.Errorf("页底口径句缺了 %q：%q", want, foot)
		}
	}
}

func TestTempRowMapsFallsBackToCycleSnapshot(t *testing.T) {
	// 这一条钉住「m.tempRows 那条断言认不出来时，温度页仍然有数据」这条兜底
	m := newModel(nil, nil)
	if got := tempRowMaps(m); got != nil {
		t.Errorf("没有周期快照就该是空，得 %v", got)
	}
	m.cycle = map[string]any{"temp": typedTempRows(tempFixture(4))}
	if got := tempRowMaps(m); len(got) != 4 {
		t.Fatalf("读 m.cycle[\"temp\"]（[]*cycle.Row）没兜住：得 %d 行", len(got))
	}
	// 接上了 m.tempRows 就优先用它
	m.tempRows = tempFixture(2)
	if got := tempRowMaps(m); len(got) != 2 {
		t.Errorf("m.tempRows 有值时该优先：得 %d 行", len(got))
	}
	if got := cycleErr(map[string]any{"error": "引擎未启动"}); got != "引擎未启动" {
		t.Errorf("周期快照的 error 句要原样打出来，得 %q", got)
	}
}

// ---------- headless 像素：这两张图**真的画出来了** ----------

// curveOnlyTester 只画曲线画布（不带页签上的文字控件），断言的颜色就不会被别处污染。
// 上面那条 140 DIP 的**空白带**是故意的：Draw 里的 r 是窗口坐标，画布不在原点，
// 任何按「画布局部坐标」写死的 y（旧口 gText(...,18,...) 那种）都会跑到空白带里去 → 下面的
// TestHeadless* 用 countNearBand 钉住「空白带里一个图元都没有」。
func curveOnlyTester(u *uiRuntime, w, h int) *ui.Tester {
	return ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Box().Style(style.Height(140))
			ui.Box().Style(style.Grow(1)).Draw(func(p *ui.Painter, r ui.Rect) { u.paintCurve(p, r) })
		})
	}, float32(w), float32(h))
}

func tempOnlyTester(u *uiRuntime, w, h int) *ui.Tester {
	return ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Box().Style(style.Height(140))
			box := ui.Box().Style(style.Grow(1))

			trackChart(box, u.paintTemp)
		})
	}, float32(w), float32(h))
}

// countNearBand 只数 y∈[y0,y1) 这条横带里的像素（用来证明画布没有把图元画到自己上边去）。
func countNearBand(img *image.RGBA, want style.Color, tol, y0, y1 int) int {
	n := 0
	for y := y0; y < y1 && y < img.Rect.Dy(); y++ {
		for x := 0; x < img.Rect.Dx(); x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if absi(int(r>>8)-int(want.R)) <= tol && absi(int(g>>8)-int(want.G)) <= tol && absi(int(b>>8)-int(want.B)) <= tol {
				n++
			}
		}
	}
	return n
}

func newCurveRuntime() *uiRuntime {
	u := newChartRuntime()
	u.m.promo = fixturePromo()
	u.m.curve = fixtureCurveMaps(242)
	u.m.promoRightAxis = true
	// 这批用例看的是**整条曲线**的画法（量程、图例、勾选改画），把钟钉在盘后，
	// 免得大清早跑测试时被「当前时刻之后不画线」这条裁掉一大截（见 promo_cut_test.go）。
	u.nowFn = func() time.Time { return time.Date(2026, 12, 1, 15, 30, 0, 0, time.Local) }
	return u
}

func newTempRuntime() *uiRuntime {
	u := newChartRuntime()
	rows := tempFixture(20)
	// 走真出口的形状（[]*cycle.Row），顺手把 model.applyCycle 那条断言的兜底也测了
	u.m.cycle = map[string]any{
		"date": "20261024",
		"temp": typedTempRows(rows),
		"avg":  avgFixture(tempAxisDates(parseTempSeries(rows).P)),
	}
	return u
}

func TestHeadlessCurveActuallyPaints(t *testing.T) {
	u := newCurveRuntime()
	img := curveOnlyTester(u, 1400, 620).Image()
	main := countNear(img, ColPromo, 20) // 主线 2.4 + 峰值点 + 峰值读数 + 图例那段
	tiers := countNear(img, ColInfo, 16) + countNear(img, ColAcc, 16)
	grid := countNear(img, ColLine, 10) // 网格色与画布底（ColBG2 #171b22）只差 20/23/30，必须用**小容差**数
	axis := countNear(img, ColDim, 20)
	if main < 1000 {
		t.Errorf("连板总晋级主线（ColPromo）只落到 %d 个像素：根本没画出来", main)
	}
	if tiers < 3000 {
		t.Errorf("档位线（ColInfo+ColAcc）只落到 %d 个像素", tiers)
	}
	if grid < 5000 {
		t.Errorf("网格线（ColLine）只落到 %d 个像素：轴没画出来", grid)
	}
	if axis < 400 {
		t.Errorf("刻度/图例文字（ColDim）只落到 %d 个像素：DirectWrite 这条路没走通", axis)
	}
	// 图元绝不能跑到画布上面那条空白带里（= 用错了局部坐标）
	for _, probe := range []struct {
		name string
		col  style.Color
		tol  int
	}{{"主线", ColPromo, 20}, {"档位线", ColInfo, 16}, {"网格", ColLine, 10}, {"文字", ColDim, 20}} {
		if got := countNearBand(img, probe.col, probe.tol, 0, 139); got != 0 {
			t.Errorf("画布上方的空白带里出现了 %d 个 %s 像素：绘制用了画布局部坐标而不是窗口坐标", got, probe.name)
		}
	}
	t.Logf("曲线帧：主线=%d 档位线=%d 网格=%d 文字/右轴线=%d", main, tiers, grid, axis)
}

// TestHeadlessCurveCheckboxesChangePaint 两个勾选**必须改画法**（不生效的控件比不装更坏）：
//   - 显示小样本档位：档位 3（昨日只 2 只）那条线出现与否；
//   - 右轴：当日涨停家数那条虚线出现与否。
func TestHeadlessCurveCheckboxesChangePaint(t *testing.T) {
	u := newCurveRuntime()
	// 档位 3 的颜色是 curveTierCols[2]=ColDown，画布里别处不用 ColDown → 它就成了这条线的探针。
	// 容差取 8：别挡着档位线的抗锯齿边缘也算 ColDown（tol 30 时会多出个位数的假像素）。
	off := countNear(curveOnlyTester(u, 1400, 620).Image(), ColDown, 8)
	if off != 0 {
		t.Errorf("默认不勾小样本，档位 3 那条线（ColDown）却有 %d 个像素：勾选没生效", off)
	}
	u.m.promoShowSmall = true
	on := countNear(curveOnlyTester(u, 1400, 620).Image(), ColDown, 8)
	if on < 1000 {
		t.Errorf("勾了小样本，档位 3 那条线只落到 %d 个像素：勾选没生效", on)
	}

	// 右轴：勾掉 → 少一条虚线折线 + 少 5 个刻度文字 + 少一段图例
	u.m.promoShowSmall = false
	u.m.promoRightAxis = false
	noZt := countNear(curveOnlyTester(u, 1400, 620).Image(), ColDim, 20)
	u.m.promoRightAxis = true
	withZt := countNear(curveOnlyTester(u, 1400, 620).Image(), ColDim, 20)
	if withZt-noZt < 300 {
		t.Errorf("右轴勾选只让画面多了 %d 个像素（勾掉=%d 勾上=%d）：那条虚线没跟着开关",
			withZt-noZt, noZt, withZt)
	}
	t.Logf("勾选自证：小样本档位线 ColDown %d→%d；右轴 ColDim %d→%d", off, on, noZt, withZt)
}

// TestHeadlessCurveEmptySaysWhy 没有分母/没有点时必须写旧口那句空态，且一条线都不画。
func TestHeadlessCurveEmptySaysWhy(t *testing.T) {
	u := newChartRuntime()
	u.m.promo = map[string]any{"prev_date": "", "total": float64(0)}
	u.m.curve = nil
	img := curveOnlyTester(u, 1400, 620).Image()
	if got := countNear(img, ColPromo, 20); got != 0 {
		t.Errorf("空态不该有主线，却有 %d 个 ColPromo 像素", got)
	}
	if got := countNear(img, ColLine, 10); got != 0 {
		t.Errorf("空态不该有网格，却有 %d 个 ColLine 像素", got)
	}
	if got := countNear(img, ColDim, 20); got < 200 {
		t.Errorf("空态的句子（ColDim）只落到 %d 个像素：等于没写为什么是空的", got)
	}
}

func TestHeadlessCurveTooSmallSaysSo(t *testing.T) {
	// 140 DIP 的空白带 + 120 DIP 的画布 → 画布本身 150×120，低于旧口 draw_curve 的 160×130 门槛
	img := curveOnlyTester(newCurveRuntime(), 150, 260).Image()
	if got := countNear(img, ColWarn, 30); got < 100 {
		t.Errorf("画布只剩 150×120 时要写「窗口太小」，只落到 %d 个 ColWarn 像素", got)
	}
	if got := countNear(img, ColPromo, 30); got != 0 {
		t.Errorf("太小了就不该硬画，却有 %d 个 ColPromo 像素", got)
	}
}

func TestHeadlessTempActuallyPaints(t *testing.T) {
	u := newTempRuntime()
	img := tempOnlyTester(u, 1400, 700).Image()
	line := countNear(img, ColPromo, 20)
	up := countNear(img, ColUp, 16)     // 阳线 + 80 度以上那两天的读数色
	down := countNear(img, ColDown, 16) // **只有** 880003 的阴线用它（分档色里没有 ColDown）
	grid := countNear(img, ColLine, 10) // 网格与画布底色只差 20~30，必须小容差
	txt := countNear(img, ColDim, 20)
	if line < 500 {
		t.Errorf("温度折线/读数（ColPromo）只落到 %d 个像素：这条线没画出来", line)
	}
	if up < 300 || down < 300 {
		t.Errorf("880003 蜡烛只落到 阳=%d 阴=%d：阴阳两面都得有", up, down)
	}
	if grid < 5000 {
		t.Errorf("分档刻度线/网格（ColLine）只落到 %d 个像素", grid)
	}
	if txt < 500 {
		t.Errorf("轴标签与页底口径句（ColDim）只落到 %d 个像素", txt)
	}
	for _, probe := range []struct {
		name string
		col  style.Color
		tol  int
	}{{"温度线", ColPromo, 20}, {"蜡烛阳", ColUp, 16}, {"蜡烛阴", ColDown, 16}, {"网格", ColLine, 10}, {"文字", ColDim, 20}} {
		if got := countNearBand(img, probe.col, probe.tol, 0, 139); got != 0 {
			t.Errorf("画布上方的空白带里出现了 %d 个 %s 像素：绘制用了画布局部坐标而不是窗口坐标", got, probe.name)
		}
	}
	t.Logf("温度帧：温度线=%d 阳=%d 阴=%d 网格=%d 文字=%d", line, up, down, grid, txt)
}

// TestHeadlessTempFromTypedCycleRows 周期快照真出口是 **[]*cycle.Row**（不是 []map[string]any），
// 反射/鸭子类型一退化，这张图就变成「有数据但什么都没画」。
func TestHeadlessTempFromTypedCycleRows(t *testing.T) {
	u := newTempRuntime()
	if len(u.m.tempRows) != 0 {
		t.Fatal("这条测的是兜底路径：m.tempRows 必须是空的")
	}
	img := tempOnlyTester(u, 1400, 700).Image()
	if got := countNear(img, ColPromo, 20); got < 500 {
		t.Errorf("类型化行画出来只有 %d 个像素：取数适配退化了", got)
	}
}

func TestHeadlessTempEmptySaysWhy(t *testing.T) {
	u := newChartRuntime()
	u.m.cycle = map[string]any{"error": "周期引擎还没接入（internal/engine）"}
	img := tempOnlyTester(u, 1400, 700).Image()
	if got := countNear(img, ColPromo, 20); got != 0 {
		t.Errorf("空态不该有温度线，却有 %d 个 ColPromo 像素", got)
	}
	if got := countNear(img, ColDim, 20); got < 200 {
		t.Errorf("空态「无数据 / 还没有温度数据」只落到 %d 个像素：等于没写原因", got)
	}
	if got := countNear(img, ColWarn, 20); got < 100 {
		t.Errorf("周期快照带来的 error 句要写出来，只落到 %d 个 ColWarn 像素", got)
	}
}

func TestHeadlessTempMissingAvgSaysSo(t *testing.T) {
	u := newTempRuntime()
	u.m.cycle["avg"] = []map[string]any{} // 温度有、880003 没有
	img := tempOnlyTester(u, 1400, 700).Image()
	// ColDown 在这张图里**只**给 880003 的阴线用（温度分档色是 ColUp/ColPromo/ColInfo）
	if got := countNear(img, ColDown, 16); got != 0 {
		t.Errorf("avg 空了就不该有阴线，却有 %d 个 ColDown 像素", got)
	}
	if got := countNear(img, ColDim, 20); got < 300 {
		t.Errorf("要写出「无数据（880003 平均股价暂时取不到）」，只落到 %d 个 ColDim 像素", got)
	}
	// 温度那条线仍在（缺 avg 不影响上图）
	if got := countNear(img, ColPromo, 20); got < 500 {
		t.Errorf("缺 avg 也要把温度折线画出来，只落到 %d 个 ColPromo 像素", got)
	}
}

// TestHeadlessTempHoverReadoutFollowsPointer 旧口的温度图**有**悬停读数（charts.js:1445-1466），
// 这里走 headless 的指针事件，确认 PointerPosition → 下一帧真多出像素（不是只有命中函数能算）。
func TestHeadlessTempHoverReadoutFollowsPointer(t *testing.T) {
	u := newTempRuntime()
	tt := tempOnlyTester(u, 1400, 700)
	before := tt.Image()
	tt.MoveTo(ui.Point{X: 700, Y: 300}) // 上图（温度）绘图区里（画布从 y=140 起，上图 y∈[174,381]）
	tt.Frame()
	after := tt.Image()
	if n := diffPixels(before, after); n < 200 {
		t.Errorf("指针移进去只变了 %d 个像素：悬停读数根本没接上", n)
	} else {
		t.Logf("悬停帧与静止帧相差 %d 个像素（竖线 + 读数框）", n)
	}
	tt.MoveTo(ui.Point{X: 10, Y: 695}) // 画布外（画布只到 y=700 且左边距之外）
	tt.Frame()
	if n := diffPixels(tt.Image(), after); n < 200 {
		t.Errorf("指针移出后只差 %d 个像素：读数框没撤掉", n)
	}
}

// TestHeadlessPromoAndTempViewsWiredCanvas 走**页函数**（promoView/tempView）而不是只调 painter：
// 证明 ui.Box(...).Draw 真的挂进了 view 树（占位盒子那版这里会是 0）。
func TestHeadlessPromoAndTempViewsWiredCanvas(t *testing.T) {
	u := newCurveRuntime()
	promoImg := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { u.promoView() })
	}, 1520, 920).Image()
	promoMain := countNear(promoImg, ColPromo, 20)
	promoGrid := countNear(promoImg, ColLine, 10)
	if promoMain < 800 {
		t.Errorf("promoView 里的曲线只落到 %d 个 ColPromo 像素：画布没接进 view", promoMain)
	}
	if promoGrid < 5000 {
		t.Errorf("promoView 的网格只落到 %d 个 ColLine 像素：画布没接进 view", promoGrid)
	}

	v := newTempRuntime()
	tempImg := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { v.tempView() })
	}, 1520, 920).Image()
	tempGrid := countNear(tempImg, ColLine, 10)
	tempDown := countNear(tempImg, ColDown, 16)
	if tempGrid < 3000 {
		t.Errorf("tempView 的网格只落到 %d 个 ColLine 像素：画布没接进 view", tempGrid)
	}
	if tempDown < 300 {
		t.Errorf("tempView 的 880003 阴线只落到 %d 个像素：画布没接进 view", tempDown)
	}
	t.Logf("页级帧：promo 主线=%d 网格=%d；temp 阴线=%d 网格=%d",
		promoMain, promoGrid, tempDown, tempGrid)
}

// imageRect 测试里顺手造个 ui.Rect（不引 image/draw 的其它东西）。
func imageRect(x, y, w, h int) ui.Rect {
	return ui.Rect{X: float32(x), Y: float32(y), W: float32(w), H: float32(h)}
}
