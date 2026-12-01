package uiapp

// chart_paint_test.go —— 图表**纯计算层**的测试（绘图本身不测，测的是会把图算歪的那几件事）：
// 值域→DIP 的映射、MA/VWAP、量能刻度、刻度线、命中下标、布局切分，
// 以及三种真实取数形状（[]map / []any 数组 / **结构体切片**）能不能被认出来。
// 断言的都是具体数字，算错就能直接看出差在哪。

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func approx(a, b float64) bool { return math.Abs(a-b) <= 1e-6 }

func TestScaleYMapsHiTopLoBottom(t *testing.T) {
	// 绘图区 y0=20、高 100；值域 [1400,1500]。
	if got := scaleY(1500, 1400, 1500, 20, 100); got != 20 {
		t.Errorf("hi 应落在顶边 20，得 %v", got)
	}
	if got := scaleY(1400, 1400, 1500, 20, 100); got != 120 {
		t.Errorf("lo 应落在底边 120，得 %v", got)
	}
	if got := scaleY(1450, 1400, 1500, 20, 100); got != 70 {
		t.Errorf("中值应落在 70，得 %v", got)
	}
	// 一字板：值域塌了也不能出 ±Inf/NaN（StrokePolyline 遇 NaN 会断线，等于线凭空消失）。
	if got := scaleY(1439, 1439, 1439, 20, 100); got != 70 {
		t.Errorf("值域塌了应落中线 70，得 %v", got)
	}
}

func TestInvScaleYRoundTrips(t *testing.T) {
	for _, v := range []float64{1400, 1412.5, 1439, 1500} {
		y := scaleY(v, 1400, 1500, 20, 100)
		back := invScaleY(y, 20, 100, 1400, 1500)
		if math.Abs(back-v) > 1e-3 {
			t.Errorf("%v → %v → %v：往返不一致", v, y, back)
		}
	}
	// 指针在绘图区外：钳到端点值，不给 NaN（右侧那颗价签要拿它印字）。
	if got := invScaleY(0, 20, 100, 1400, 1500); got != 1500 {
		t.Errorf("上方越界应钳到 hi=1500，得 %v", got)
	}
	if got := invScaleY(999, 20, 100, 1400, 1500); got != 1400 {
		t.Errorf("下方越界应钳到 lo=1400，得 %v", got)
	}
}

func TestScaleXAndBandX(t *testing.T) {
	if got := scaleX(0, 242, 10, 482); got != 10 {
		t.Errorf("首点应贴左边 10，得 %v", got)
	}
	if got := scaleX(241, 242, 10, 482); got != 492 {
		t.Errorf("末点应贴右边 492，得 %v", got)
	}
	if got := scaleX(7, 1, 10, 482); got != 10 {
		t.Errorf("只有一个点时应落在 x0=10，得 %v", got)
	}
	// K 线是「带宽的槽」：中心在槽中间，最后一根不贴边（贴边实体就被裁一半）。
	if got := bandX(0, 10, 10); got != 15 {
		t.Errorf("第一根中心应 15，得 %v", got)
	}
	if got := bandX(44, 10, 10); got != 455 {
		t.Errorf("第 45 根中心应 455，得 %v", got)
	}
}

func TestBandStepClamps(t *testing.T) {
	step, body := bandStep(45, 450, 0.6)
	if !approx(float64(step), 10) || !approx(float64(body), 6) {
		t.Errorf("45 根/450 DIP：step=10 body=6，得 step=%v body=%v", step, body)
	}
	// 1000 根挤在 400 DIP 里：槽宽只有 0.4，实体按 ratio 收到 0.24，绝不超出槽宽。
	step, body = bandStep(1000, 400, 0.6)
	if !approx(float64(step), 0.4) || !approx(float64(body), 0.24) {
		t.Errorf("窄槽：step=0.4 body=0.24，得 step=%v body=%v", step, body)
	}
	// 槽宽够但 ratio 太小 → 实体至少 1 DIP（否则细到看不见）。
	step, body = bandStep(100, 450, 0.001)
	if !approx(float64(step), 4.5) || body != 1 {
		t.Errorf("body 应被抬到 1 DIP，得 step=%v body=%v", step, body)
	}
	// 非法 ratio 退回默认 0.62。
	step, body = bandStep(3, 450, 9)
	if !approx(float64(step), 150) || !approx(float64(body), 93) {
		t.Errorf("非法 ratio 应退回 0.62：step=150 body=93，得 step=%v body=%v", step, body)
	}
	if step, body = bandStep(0, 450, 0.6); step != 0 || body != 0 {
		t.Errorf("n<=0 应给 0，得 %v/%v", step, body)
	}
}

func TestMaOfLeadsWithNaN(t *testing.T) {
	closes := []float64{1, 2, 3, 4, 5}
	got := maOf(closes, 3)
	want := []float64{math.NaN(), math.NaN(), 2, 3, 4}
	if len(got) != len(want) {
		t.Fatalf("长度应一致：%d vs %d", len(got), len(want))
	}
	for i := range want {
		if math.IsNaN(want[i]) {
			if !math.IsNaN(got[i]) {
				t.Errorf("MA3 第 %d 位窗口不够，应是 NaN（不编数），得 %v", i, got[i])
			}
			continue
		}
		if !approx(got[i], want[i]) {
			t.Errorf("MA3 第 %d 位应 %v，得 %v", i, want[i], got[i])
		}
	}
	if m := maOf(closes, 9); !allNaN(m) {
		t.Errorf("样本比窗口短应全 NaN，得 %v", m)
	}
	if m := maOf(closes, 0); !allNaN(m) {
		t.Errorf("n<=0 应全 NaN，得 %v", m)
	}
}

func allNaN(v []float64) bool {
	for _, x := range v {
		if !math.IsNaN(x) {
			return false
		}
	}
	return true
}

func TestVwapOfVolumeWeighted(t *testing.T) {
	got := vwapOf([]float64{10, 20}, []float64{1, 3})
	if !approx(got[0], 10) || !approx(got[1], 17.5) {
		t.Errorf("Σpv/Σv：10 与 (10+60)/4=17.5，得 %v", got)
	}
	// 零量（集合竞价那种）：退回累计简单均价，不能除零出 NaN。
	got = vwapOf([]float64{10, 20}, []float64{0, 0})
	if !approx(got[0], 10) || !approx(got[1], 15) {
		t.Errorf("零量应退回累计均价 10/15，得 %v", got)
	}
	// 负量按 0 处理（脏数据不能让分子分母打架）。
	got = vwapOf([]float64{10, 20}, []float64{-5, 0})
	if !approx(got[1], 15) {
		t.Errorf("负量应按 0 处理 → 15，得 %v", got)
	}
}

func TestVolBarH(t *testing.T) {
	if got := volBarH(50, 200, 40); got != 10 {
		t.Errorf("50/200×40 应 10，得 %v", got)
	}
	if got := volBarH(200, 200, 40); got != 40 {
		t.Errorf("满量应占满 40，得 %v", got)
	}
	if got := volBarH(50, 0, 40); got != 0 {
		t.Errorf("没有量就一根都不画（除零不得出 NaN），得 %v", got)
	}
	if got := volBarH(-1, 200, 40); got != 0 {
		t.Errorf("负量画 0 高，得 %v", got)
	}
}

func TestNiceTicksAreRound(t *testing.T) {
	got := niceTicks(1400, 1500, 5)
	want := []float64{1400, 1420, 1440, 1460, 1480, 1500}
	if len(got) != len(want) {
		t.Fatalf("刻度数不对：%v", got)
	}
	for i := range want {
		if !approx(got[i], want[i]) {
			t.Errorf("第 %d 条刻度应 %v，得 %v", i, want[i], got[i])
		}
	}
	// 小数量级：二进制累加噪声必须被抹掉（0.1*3 那个 0.30000000000000004 要拿去印字）。
	got = niceTicks(0, 0.35, 4)
	want = []float64{0, 0.1, 0.2, 0.3}
	if len(got) != len(want) {
		t.Fatalf("刻度数不对：%v", got)
	}
	for i := range want {
		if !approx(got[i], want[i]) {
			t.Errorf("第 %d 条刻度应 %v，得 %v", i, want[i], got[i])
		}
	}
	if got = niceTicks(10, 10, 4); got != nil {
		t.Errorf("值域塌了不给刻度，得 %v", got)
	}
}

func TestEvenIdx(t *testing.T) {
	if got := evenIdx(45, 4); !slices.Equal(got, []int{0, 15, 29, 44}) {
		t.Errorf("45 根取 4 个标签应 [0 15 29 44]，得 %v", got)
	}
	if got := evenIdx(1, 4); !slices.Equal(got, []int{0}) {
		t.Errorf("只有 1 个应给 [0]，得 %v", got)
	}
	if got := evenIdx(0, 4); got != nil {
		t.Errorf("空序列应给 nil，得 %v", got)
	}
	if got := evenIdx(3, 10); !slices.Equal(got, []int{0, 1, 2}) {
		t.Errorf("要得比 n 多时必须去重，得 %v", got)
	}
}

func TestNearestIndexAndHit(t *testing.T) {
	// 分时按**固定 240 格栅格**找点：一整天满日 240 个点，fracs[i]=i/240，铺在 [10,492]。
	full := make([]float64, 240)
	for i := range full {
		full[i] = float64(i) / sessSpan
	}
	if i := nearestFracIdx(10, 10, 482, full); i != 0 {
		t.Errorf("左端应命中 0，得 %d", i)
	}
	if i := nearestFracIdx(492, 10, 482, full); i != 239 {
		t.Errorf("右端应命中 239，得 %d", i)
	}
	if i := nearestFracIdx(10+482*0.25, 10, 482, full); i != 60 {
		t.Errorf("1/4 处（10:30 那格）应命中 60，得 %d", i)
	}
	// **轴不跟着点数缩**：只有前 30 分钟时，1/4 处（那是 10:30，还没到）只能命中已有的最后一点。
	// 这条就是「按点数均匀铺开」与「按交易时间」的分水岭——旧写法会命中 7。
	if i := nearestFracIdx(10+482*0.25, 10, 482, full[:30]); i != 29 {
		t.Errorf("只有 30 个点时 1/4 处应钳到第 29 点，得 %d", i)
	}
	// 出界钳到两端，不返回 -1（光标滑出边缘时读数不该突然消失）。
	if i := nearestFracIdx(-100, 10, 482, full); i != 0 {
		t.Errorf("左外侧应钳到 0，得 %d", i)
	}
	if i := nearestFracIdx(1e9, 10, 482, full); i != 239 {
		t.Errorf("右外侧应钳到 239，得 %d", i)
	}
	if i := nearestFracIdx(10, 10, 482, nil); i != -1 {
		t.Errorf("没有点时应返回 -1，得 %d", i)
	}
	if i := nearestIndexBand(25, 0, 10, 45); i != 2 {
		t.Errorf("x=25/槽宽 10 应命中第 2 根，得 %d", i)
	}
	if i := nearestIndexBand(1e9, 0, 10, 45); i != 44 {
		t.Errorf("右外侧应钳到 44，得 %d", i)
	}

	lay := layoutChart(ui.Rect{X: 0, Y: 0, W: 520, H: 230}, 8, 54, 20, 18, 0, 0.16)
	// 绘图区是 [8, 466]：x=100 → (100-8)/458×240 = 48.2 → 48。
	if i, ok := hitMinute(lay, 100, 100, full); !ok || i != 48 {
		t.Errorf("绘图区内 (100,100) 应命中 48，得 %d/%v", i, ok)
	}
	if _, ok := hitMinute(lay, 519, 100, full); ok {
		t.Errorf("右边距里的指针不算命中")
	}
	if _, ok := hitBar(lay, 5, 100, 45, 10); ok {
		t.Errorf("左边距里的指针不算命中")
	}
	// 量能带上也算命中（压在量上要能读数）。
	if i, ok := hitMinute(lay, 100, lay.Vol.Y+4, full); !ok || i != 48 {
		t.Errorf("量能带上应仍能命中 48，得 %d/%v", i, ok)
	}
	if i, ok := hitBar(lay, 100, lay.Price.Y+4, 45, 10); !ok || i != 9 {
		t.Errorf("K 线 (100,·)/槽宽 10 应命中 9，得 %d/%v", i, ok)
	}
}

func TestLayoutChartSplits(t *testing.T) {
	lay := layoutChart(ui.Rect{X: 0, Y: 0, W: 520, H: 230}, 8, 54, 20, 18, 0, 0.16)
	if lay.TooSmall {
		t.Fatalf("520×230 不该被判成太小")
	}
	if lay.Plot.W != 458 || lay.Plot.H != 192 {
		t.Errorf("绘图区应 458×192，得 %v×%v", lay.Plot.W, lay.Plot.H)
	}
	// 量能 = 192×0.16 = 30.72；价格 = 192-30.72-15（空档放「量（手）」那行字）= 146.28；
	// 量区顶 = plot.Y(20)+146.28+15 = 181.28。
	if math.Abs(float64(lay.Price.H-146.28)) > 1e-3 {
		t.Errorf("价格区高应 146.28，得 %v", lay.Price.H)
	}
	if math.Abs(float64(lay.Vol.H-30.72)) > 1e-3 {
		t.Errorf("量能区高应 30.72，得 %v", lay.Vol.H)
	}
	if math.Abs(float64(lay.Vol.Y-181.28)) > 1e-3 {
		t.Errorf("量能区顶应 181.28，得 %v", lay.Vol.Y)
	}
	if lay.Price.Y != 20 || lay.Plot.X != 8 {
		t.Errorf("绘图区原点应是 (8,20)，得 (%v,%v)", lay.Plot.X, lay.Price.Y)
	}
	// 矮窗口：切完价格区不够高 → TooSmall，界面要说明而不是画半张图。
	if small := layoutChart(ui.Rect{X: 0, Y: 0, W: 520, H: 90}, 8, 54, 20, 18, 0, 0.16); !small.TooSmall {
		t.Errorf("90 DIP 高应当判太小（价格区只剩 %v）", small.Price.H)
	}
}

// ---------- 取数形状：三种都是本仓库里真实出现过的 ----------

type minutePointLike struct { // 形状照 trend.MinutePoint（Time/Price/Vol，**无 json tag**）
	Time  string
	Price float64
	Vol   int64
}

type barLike struct { // 形状照 engine.Bar（带 json tag）
	D int     `json:"d"`
	O float64 `json:"o"`
	H float64 `json:"h"`
	L float64 `json:"l"`
	C float64 `json:"c"`
	V float64 `json:"v"`
	A float64 `json:"a"`
}

func TestParseMinuteSeriesAllShapes(t *testing.T) {
	cases := map[string]any{
		"map 形态（EngineSource/StubSource）": []map[string]any{
			{"t": "09:31", "p": 1439.0, "v": int64(12)},
			{"t": "09:32", "p": 1440.5, "v": int64(30)},
		},
		"any 数组形态（JSON 往返后的 [t,p,v]）": []any{
			[]any{"09:31", 1439.0, 12},
			[]any{"09:32", 1440.5, 30},
		},
		"结构体切片（BlockMinute 的 []trend.MinutePoint）": []minutePointLike{
			{"09:31", 1439.0, 12},
			{"09:32", 1440.5, 30},
		},
	}
	for name, pts := range cases {
		s := parseMinuteSeries(map[string]any{"points": pts})
		if len(s.P) != 2 || s.Dropped != 0 {
			t.Errorf("%s：应 2 点不丢，得 %d 点（丢 %d）", name, len(s.P), s.Dropped)
			continue
		}
		if s.T[0] != "09:31" || !approx(s.P[1], 1440.5) || !approx(s.V[1], 30) {
			t.Errorf("%s：取到的值不对 %v/%v/%v", name, s.T, s.P, s.V)
		}
	}

	// prev 是 *float64（trend.go 的口径），state.go 的 floatOf 认不出来 → numVal 必须兜住。
	pv := 1430.0
	s := parseMinuteSeries(map[string]any{
		"points": []map[string]any{{"t": "09:31", "p": 1.0}, {"t": "09:32", "p": 2.0}},
		"prev":   &pv,
	})
	if !approx(s.Prev, 1430) {
		t.Errorf("*float64 的昨收应取到 1430，得 %v", s.Prev)
	}
	if s2 := parseMinuteSeries(map[string]any{"prev": (*float64)(nil)}); s2.Prev != 0 {
		t.Errorf("nil 指针的昨收应是 0（未知），得 %v", s2.Prev)
	}

	// 价取不到 → 整点丢掉并计数（拿 0 当价就是一根插到 0 的针）。
	s = parseMinuteSeries(map[string]any{"points": []any{
		map[string]any{"t": "09:31", "p": "1439"}, // 字符串不是数
		map[string]any{"t": "09:32", "p": 1440.0},
	}})
	if len(s.P) != 1 || s.Dropped != 1 {
		t.Errorf("坏点应丢掉并计数，得 点=%d 丢=%d", len(s.P), s.Dropped)
	}
	if len(s.T) != 1 || s.T[0] != "09:32" {
		t.Errorf("留下的应是好点，得 %v", s.T)
	}
}

func TestParseBarSeriesShapesAndOrder(t *testing.T) {
	// 结构体切片 + 降序日期：必须整体反转成「旧→新」（MA、昨收、十字光标全靠这个顺序）。
	res := map[string]any{"bars": []barLike{
		{D: 20261113, O: 10, H: 12, L: 9, C: 11, V: 100, A: 1e5},
		{D: 20261112, O: 9, H: 10, L: 8, C: 10, V: 200, A: 2e5},
		{D: 20261111, O: 8, H: 9, L: 7, C: 9, V: 300, A: 3e5},
	}}
	b := parseBarSeries(res)
	if !slices.Equal(b.D, []int{20261111, 20261112, 20261113}) {
		t.Fatalf("应反转成旧→新，得 %v", b.D)
	}
	if !approx(b.C[0], 9) || !approx(b.V[2], 100) {
		t.Errorf("反转后各列要跟着反转：C[0]=9 V[2]=100，得 %v/%v", b.C[0], b.V[2])
	}

	// map 形态 + 脏根（h<l）丢掉并计数。
	res = map[string]any{"bars": []map[string]any{
		{"d": 20261111, "o": 1.0, "h": 2.0, "l": 1.5, "c": 1.8, "v": 10},
		{"d": 20261112, "o": 1.0, "h": 1.0, "l": 3.0, "c": 2.0, "v": 10}, // 高低于低
		{"d": 20261113, "o": 2.0, "h": 3.0, "l": 1.0, "c": 2.5, "v": 10},
	}}
	b = parseBarSeries(res)
	if len(b.C) != 2 || b.Dropped != 1 {
		t.Errorf("h<l 的脏根应被丢掉并计数，得 根=%d 丢=%d", len(b.C), b.Dropped)
	}
}

func TestPrevFromBars(t *testing.T) {
	b := parseBarSeries(map[string]any{"bars": []map[string]any{
		{"d": 20261111, "o": 1, "h": 2, "l": 1, "c": 10},
		{"d": 20261112, "o": 1, "h": 2, "l": 1, "c": 11},
		{"d": 20261113, "o": 1, "h": 2, "l": 1, "c": 12},
	}})
	if v, ok := prevFromBars(b, 0); !ok || !approx(v, 11) {
		t.Errorf("最后一根的昨收应是前一根收盘 11，得 %v/%v", v, ok)
	}
	if v, ok := prevFromBars(b, 20261112); !ok || !approx(v, 10) {
		t.Errorf("指定 20261112 时昨收应是 10，得 %v/%v", v, ok)
	}
	if _, ok := prevFromBars(b, 20260101); ok {
		t.Errorf("日期不覆盖时必须说「推不出」")
	}
	one := barSeries{D: []int{20261113}, C: []float64{12}}
	if _, ok := prevFromBars(one, 0); ok {
		t.Errorf("只有一根时推不出昨收")
	}
}

// TestMinuteGridMatchesOldFrontend 分时栅格与旧口 charts.js:85-116 一条一条对（午休不占位）。
// 这些数字不是我们发明的：09:30=0、10:30=0.25、11:30 与 13:00 **同为 0.5**、15:00=1。
func TestMinuteGridMatchesOldFrontend(t *testing.T) {
	for _, want := range []struct {
		label string
		frac  float64
		why   string
	}{
		{"09:30", 0, "开盘"},
		{"10:30", 0.25, "上午中点"},
		{"11:29", 119.0 / 240, "上午最后一格"},
		{"11:30", 0.5, "上午收盘"},
		{"13:00", 0.5, "下午开盘与上午收盘**同一格**（午休不占位）"},
		{"14:00", 0.75, "下午中点"},
		{"14:59", 239.0 / 240, "收盘前一格"},
		{"15:00", 1, "收盘"},
		{"0931", 1.0 / 240, "没冒号的形式（旧口 mmOf 也认）"},
		{"14:13:03", 193.0 / 240, "带秒"},
		{"2026-11-30 09:31:00", 1.0 / 240, "日期打头的时间戳（只认时间那截）"},
		{"09:25", 0, "集合竞价钳到开盘（不钳就画到绘图区外）"},
		{"15:35", 1, "越界钳到收盘"},
	} {
		f, ok := minuteFracOf(want.label)
		if !ok {
			t.Errorf("%q 认不出（%s）", want.label, want.why)
			continue
		}
		if math.Abs(f-want.frac) > 1e-6 {
			t.Errorf("%q → %.6f，要 %.6f（%s）", want.label, f, want.frac, want.why)
		}
	}
	if _, ok := minuteFracOf(""); ok {
		t.Errorf("空时间戳不该「认得出」——它要走按序补那条路，并计入 guessed")
	}
	if _, ok := minuteFracOf("2026-11-30"); ok {
		t.Errorf("只有日期没有时间也应当认不出")
	}

	// 五根刻度线与旧口 SESS_TICKS 同位置。
	for _, tk := range minuteTickLabels {
		if _, ok := minuteFracOf(fmt.Sprintf("%02d:%02d", tk.h, tk.m)); !ok {
			t.Errorf("刻度 %s 的时间戳本身认不出", tk.text)
		}
	}
	if got := minuteGridFrac(11, 30); got != 0.5 {
		t.Errorf("11:30 的刻度不在正中：%v", got)
	}
	if got := minuteGridFrac(13, 0); got != 0.5 {
		t.Errorf("13:00 的刻度不在正中：午休就占位了（%v）", got)
	}

	// 「午休不占位」的实际后果：11:29 与 13:01 只隔 2 格（不是隔半个屏）。
	a, _ := minuteFracOf("11:29")
	b, _ := minuteFracOf("13:01")
	if math.Abs((b-a)*240-2) > 1e-9 {
		t.Errorf("11:29→13:01 相差 %.3f 格，要 2 格", (b-a)*240)
	}

	// 站点没给时间戳：按序补，并且**报出补了几个**（轴的口径是真交易时间，偷偷补就是不诚实）。
	fracs, guessed := minuteFracsOf([]string{"09:30", "", "不是时间", "13:02"})
	if guessed != 2 {
		t.Errorf("guessed=%d，要 2", guessed)
	}
	if math.Abs(fracs[0]) > 1e-9 || math.Abs(fracs[3]-122.0/240) > 1e-9 {
		t.Errorf("认得出的那两个位置不对：%v / %v", fracs[0], fracs[3])
	}
	if math.Abs(fracs[1]-1.0/240) > 1e-9 || math.Abs(fracs[2]-2.0/240) > 1e-9 {
		t.Errorf("补出来的位置不对：%v / %v", fracs[1], fracs[2])
	}

	// 栅格的反函数（站点没给时间时的读数）。注意 0.5 这一格**只对应 11:30**：
	// 13:00 在前向映射里也落到 0.5（午休不占位），反函数取上午那个。
	for _, want := range []struct {
		frac float64
		text string
	}{{0, "09:30"}, {0.25, "10:30"}, {0.5, "11:30"}, {0.5 + 1.0/240, "13:01"}, {1, "15:00"}} {
		if got := sessionLabelOfFrac(want.frac); got != want.text {
			t.Errorf("sessionLabelOfFrac(%v) = %q，要 %q", want.frac, got, want.text)
		}
	}
}

// TestMinuteYSpanSymmetricAroundPrev 纵轴：以昨收为 0 轴、上下均衡（这次的要求）。
func TestMinuteYSpanSymmetricAroundPrev(t *testing.T) {
	// 涨得多：high=110 → 半量程 = 10*1.06 = 10.6，下沿也到 89.4（不是 119.4/100 那种不对称）。
	lo, hi, ok := minuteYSpan(100, 99, 110)
	if !ok {
		t.Fatalf("有昨收就该算得出对称值域")
	}
	if !approx(hi, 110.6) || !approx(lo, 89.4) {
		t.Errorf("值域 [%v,%v]，要 [89.4,110.6]", lo, hi)
	}
	if !approx((hi+lo)/2, 100) {
		t.Errorf("昨收不在正中：中点 %v", (hi+lo)/2)
	}

	// 跌得多：low=88 离昨收更远 → 上下都按 12*1.06 走。
	lo, hi, _ = minuteYSpan(100, 88, 99.5)
	if !approx(hi, 112.72) || !approx(lo, 87.28) {
		t.Errorf("值域 [%v,%v]，要 [87.28,112.72]", lo, hi)
	}

	// 一字板（全天一个价，且 = 涨停价）：半量程不能塌成 0，兜 0.6% 昨收。
	lo, hi, _ = minuteYSpan(11.24, 12.36, 12.36)
	if !(hi-lo > 0) {
		t.Fatalf("一字板时量程退化成 0：[%v,%v]", lo, hi)
	}
	if half := (hi - lo) / 2; !approx(half, math.Max(1.12*1.06, 0.06744)) {
		t.Errorf("一字板半量程 %v，要 max(离昨收×1.06, 0.6%%昨收)=%v", half, math.Max(1.12*1.06, 0.06744))
	}
	if !approx((hi+lo)/2, 11.24) {
		t.Errorf("一字板时昨收也不在正中：%v", (hi+lo)/2)
	}

	// 没有昨收 → ok=false，调用方退回「按当日高低」并把话说出来。
	if _, _, ok := minuteYSpan(0, 9, 11); ok {
		t.Errorf("prev=0 不该算出 0 轴")
	}

	// 五档刻度：±half、±half/2、0（旧口 kk=[1,.5,0,-.5,-1]）。
	tk := minuteTicks(100, 89.4, 110.6)
	want := []float64{110.6, 105.3, 100, 94.7, 89.4}
	if len(tk) != len(want) {
		t.Fatalf("刻度档数 %d，要 %d", len(tk), len(want))
	}
	for i := range want {
		if !approx(tk[i], want[i]) {
			t.Errorf("第 %d 档 = %v，要 %v", i, tk[i], want[i])
		}
	}
}

func hms(min int) string { return fmt.Sprintf("%02d:%02d", min/60, min%60) }

func TestReadoutFormatting(t *testing.T) {
	if got := chartPrice(1439); got != "1439.00" {
		t.Errorf("chartPrice(1439) 应 1439.00，得 %q", got)
	}
	if got := chartPrice(math.NaN()); got != "—" {
		t.Errorf("NaN 价格要印破折号，得 %q", got)
	}
	if got := chartPct(0.63); got != "+0.63%" {
		t.Errorf("chartPct(0.63) 应 +0.63%%，得 %q", got)
	}
	if got := chartPct(pctOf(10, 0)); got != "—" {
		t.Errorf("基准<=0 时涨跌幅必须是 NaN→破折号，不能装成 +0.00%%，得 %q", got)
	}
	if got := chartVol(123456); got != "12.35万" {
		t.Errorf("chartVol(123456) 应 12.35万，得 %q", got)
	}
	if got := chartVol(2.5e8); got != "2.50亿" {
		t.Errorf("chartVol(2.5e8) 应 2.50亿，得 %q", got)
	}
	if got := chartVol(999); got != "999" {
		t.Errorf("chartVol(999) 应 999，得 %q", got)
	}
	if got := chartDayInt(20261113); got != "2026-11-13" {
		t.Errorf("chartDayInt 应 2026-11-13，得 %q", got)
	}
	if got := chartDayInt(0); got != "-" {
		t.Errorf("脏日期要说认不出来，得 %q", got)
	}
	if got := chartDayShort(20261113); got != "11-13" {
		t.Errorf("chartDayShort 应 11-13，得 %q", got)
	}
	if got := pctOf(1439, 1430); !approx(got, 0.6293706293706294) {
		t.Errorf("pctOf(1439,1430) 应 ≈0.6294，得 %v", got)
	}
	if got := barPctAt([]float64{10, 11, 12}, 0); !math.IsNaN(got) {
		t.Errorf("第一根没有昨收，必须 NaN，得 %v", got)
	}
	if got := barPctAt([]float64{10, 11, 12}, 1); !approx(got, 10) {
		t.Errorf("11 相对 10 应 +10%%，得 %v", got)
	}
}

func TestMinuteBarUpColors(t *testing.T) {
	p := []float64{10, 10.5, 10.2}
	if !minuteBarUp(p, 9, 0) {
		t.Errorf("首点高于昨收应算阳")
	}
	if minuteBarUp(p, 11, 0) {
		t.Errorf("首点低于昨收应算阴")
	}
	if !minuteBarUp(p, 0, 1) {
		t.Errorf("第 2 点相对前一分应算阳")
	}
	if minuteBarUp(p, 0, 2) {
		t.Errorf("第 3 点回落应算阴")
	}
}

func TestEmptyMessagesSayWhy(t *testing.T) {
	// 没选中行（res==nil）与「站点不给」是两回事，句子必须分开。
	if got := minuteEmptyMsg(nil, minuteSeries{}); !strings.Contains(got, "没选中行") {
		t.Errorf("nil 结果要说没选中行，得 %q", got)
	}
	if got := klineEmptyMsg(nil, barSeries{}, ""); !strings.Contains(got, "没选中行") {
		t.Errorf("nil 结果要说没选中行，得 %q", got)
	}
	// 这一行压根没有指数代码（走势页上来源是东财的那些概念）：要说的是这个，不是「站点不给」。
	if got := klineEmptyMsg(nil, barSeries{}, "这一行的来源没有板块指数代码（只有通达信 880xxx 才有日K）"); !strings.Contains(got, "没有板块指数代码") {
		t.Errorf("skip 要原样说出来，得 %q", got)
	}
	res := map[string]any{"err": "7709 连接超时", "date": 20261128, "src": "通达信"}
	got := minuteEmptyMsg(res, minuteSeries{})
	if !strings.Contains(got, "7709 连接超时") || !strings.Contains(got, "2026-11-28") {
		t.Errorf("有 err 要把 err 内容与日期原样写出来，得 %q", got)
	}
	res = map[string]any{"points": []map[string]any{{"t": "09:31", "p": "x"}, {"t": "09:32", "p": "y"}}}
	if got := minuteEmptyMsg(res, parseMinuteSeries(res)); !strings.Contains(got, "p 不是数") {
		t.Errorf("点有但价取不到要说清原因，得 %q", got)
	}
	res = map[string]any{"bars": []map[string]any{{"d": 20261113, "o": 1, "h": 2, "l": 1, "c": 2}}}
	if got := klineEmptyMsg(res, parseBarSeries(res), ""); !strings.Contains(got, "至少要 2 根") {
		t.Errorf("只有一根要说「画不出蜡烛」，得 %q", got)
	}
	res = map[string]any{"points": []map[string]any{{"t": "09:31", "p": 10.0}}}
	if got := minuteEmptyMsg(res, parseMinuteSeries(res)); !strings.Contains(got, "只有 1 个分时点") {
		t.Errorf("单点要说画不出折线，得 %q", got)
	}
	if got := resTag(map[string]any{"date": 20261128, "src": "通达信", "points": []map[string]any{{}}}); got != "日期 2026-11-28 · 源 通达信 · 1 条" {
		t.Errorf("resTag 拼错：%q", got)
	}
	if got := resTag(nil); got != "无结果" {
		t.Errorf("nil 结果要写无结果，得 %q", got)
	}
}

func TestEstTextWidth(t *testing.T) {
	if got := estTextWidth("ab", 10); math.Abs(float64(got-11)) > 1e-3 {
		t.Errorf("两个 ASCII 按 0.55em 应 11，得 %v", got)
	}
	if got := estTextWidth("中文", 10); math.Abs(float64(got-20)) > 1e-3 {
		t.Errorf("两个汉字按 1em 应 20，得 %v", got)
	}
}

func TestPadSpanGivesWindow(t *testing.T) {
	lo, hi := padSpan(1439, 1439)
	if !(hi > lo) {
		t.Errorf("一字板也得有个窗口，得 %v..%v", lo, hi)
	}
	if math.Abs(hi-lo-5.756) > 1e-3 {
		t.Errorf("窗口应是 2×(1439×0.002)=5.756，得 %v", hi-lo)
	}
	if lo2, hi2 := padSpan(1400, 1500); lo2 != 1400 || hi2 != 1500 {
		t.Errorf("正常区间不许动，得 %v..%v", lo2, hi2)
	}
}

func TestRowFieldsIgnoresUnexported(t *testing.T) {
	type half struct {
		price float64 // 非导出：反射读不到，登记了也是坑
		Price float64 `json:"p"`
	}
	fs := rowFields(half{price: 1, Price: 2}, []string{"p"})
	if v, ok := numVal(fs[0]); !ok || !approx(v, 2) {
		t.Errorf("应取到导出的 Price=2，得 %v/%v", fs[0], ok)
	}
	// 数组形态按下标取（[t,p,v]）。
	fs = rowFields([]any{"09:31", 1439.0, 12}, minuteKeys)
	if v, ok := numVal(fs[1]); !ok || !approx(v, 1439) {
		t.Errorf("数组形态应按下标取到 p=1439，得 %v", fs[1])
	}
	// map 里缺键 → nil，不 panic。
	fs = rowFields(map[string]any{"d": 20261113}, barKeys)
	if fs[0] == nil || fs[1] != nil {
		t.Errorf("缺的键要是 nil，得 %v", fs)
	}
}
