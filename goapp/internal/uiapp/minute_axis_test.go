package uiapp

// minute_axis_test.go —— 分时这两条轴口径的**像素级**自证（2026-12-01 按用户要求补的）：
//   ① 横轴 = 整个交易时间这条固定尺子（午休不占位），盘中不随点数伸缩；
//   ② 纵轴 = 以昨收为 0 轴、上下区间均衡。
// 纯函数那层在 chart_paint_test.go（栅格数字、对称值域、五档刻度）；这里证明的是「真的画成这样」——
// 只测函数不测像素，就会出「算对了但画的时候还是按点数铺开」那种事。

import (
	"image"
	"math"
	"testing"

	s "github.com/egoist/mygo/style"
)

// minuteCanvas 只画分时那一格，尺寸固定，方便按 DIP 断言（padL=44/padR=54 → 绘图区 [44,466]）。
func minuteCanvas(t *testing.T, res map[string]any) (*image.RGBA, int) {
	t.Helper()
	u := newChartRuntime()
	u.m.minute = res
	tt := oneChartTester(u, true, 240)
	tt.Frame()
	return tt.Image(), 240
}

// inkRows 某个竖直条带里，某种色「有墨的行」聚成段，返回每段的中心 y（找刻度文字用）。
// 为什么用它而不是找网格线：分时面积是半透明填充，画在它下面的网格线颜色会被改掉，
// 按颜色找线会漏（实测只找到 5 条里的 2 条）；刻度文字在 margin 里，不会被盖。
func inkRows(img *image.RGBA, want s.Color, x0, x1, y0, y1, tol int) []int {
	var out []int
	start, prev := -1, -100
	for y := y0; y < y1; y++ {
		hit := false
		for x := x0; x <= x1; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if absNear(int(r>>8), int(want.R), tol) && absNear(int(g>>8), int(want.G), tol) && absNear(int(b>>8), int(want.B), tol) {
				hit = true
				break
			}
		}
		switch {
		case hit && start < 0:
			start, prev = y, y
		case hit:
			prev = y
		case !hit && start >= 0 && y-prev > 10:
			// 10px 的字内部常有 3~5 行没有「够暗」的像素（抗锯齿），段内不能按 2 行断；
			// 相邻两档刻度之间隔 ~38 行，所以断段阈值取 10 行既不会把一个字切成两段，也不会把两档并成一段。
			out = append(out, (start+prev)/2)
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, (start+prev)/2)
	}
	return out
}

// rightmostCol 某色最右出现在哪个 x（-1 = 没有）。
func rightmostCol(img *image.RGBA, want s.Color, x0, x1, y0, y1 int) int {
	best := -1
	for y := y0; y < y1; y++ {
		for x := x0; x <= x1; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if absNear(int(r>>8), int(want.R), 30) && absNear(int(g>>8), int(want.G), 30) && absNear(int(b>>8), int(want.B), 30) {
				if x > best {
					best = x
				}
			}
		}
	}
	return best
}

// TestMinuteAxisFixedWhileSessionRuns 「盘中固定」：只有 30 分钟数据时，分时线只走到
// 栅格的第 29 格（≈12% 宽），**不会**被拉伸铺满整个绘图区。
func TestMinuteAxisFixedWhileSessionRuns(t *testing.T) {
	// 绘图区 x ∈ [44, 466]（520 - 54），w=422；一格 = 422/240 = 1.758 DIP。
	full, _ := minuteCanvas(t, fixtureMinute(240, 1430))
	endFull := rightmostCol(full, ColInfo, 0, 519, 20, 190)
	t.Logf("满一天 240 点：分时线最右到 x=%d（绘图区右边 466）", endFull)
	if endFull < 450 || endFull > 470 {
		t.Errorf("满日数据的线没走到栅格右端：最右 x=%d", endFull)
	}

	part, _ := minuteCanvas(t, fixtureMinute(30, 1430))
	endPart := rightmostCol(part, ColInfo, 0, 519, 20, 190)
	want := 44 + 422*29.0/240.0 // 第 29 格（09:30 起第 30 个点）
	t.Logf("只有 30 点：分时线最右到 x=%d，要 ≈%.1f", endPart, want)
	if math.Abs(float64(endPart)-want) > 6 {
		t.Errorf("只有 30 个点时线画到 x=%d（要 ≈%.1f）：轴跟着点数缩放了，不是「整个交易时间」这条固定轴", endPart, want)
	}
}

// TestMinuteLunchTakesNoRoom 「午休不占位」：只有 11:29 和 13:01 两个点时，
// 这两点在栅格上只差 2 格（≈3.5 DIP），整条线就待在正中那一小段里。
// 按点数均匀铺开的旧画法会把这两个点拉到绘图区两端 —— 那样测试立刻红。
func TestMinuteLunchTakesNoRoom(t *testing.T) {
	res := map[string]any{
		"prev": 10.0,
		"points": []map[string]any{
			{"t": "11:29", "p": 10.2, "v": 100},
			{"t": "13:01", "p": 10.4, "v": 120},
		},
	}
	img, _ := minuteCanvas(t, res)
	mid := 44 + 422*0.5 // 栅格正中 = 11:30/13:00
	right := rightmostCol(img, ColInfo, 0, 519, 20, 190)
	left := 1 << 30
	for y := 20; y < 190; y++ {
		for x := 0; x <= 519; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if absNear(int(r>>8), int(ColInfo.R), 30) && absNear(int(g>>8), int(ColInfo.G), 30) && absNear(int(b>>8), int(ColInfo.B), 30) {
				if x < left {
					left = x
				}
				break
			}
		}
	}
	t.Logf("11:29+13:01 两点：线从 x=%d 到 x=%d（栅格正中 %.1f）", left, right, mid)
	if right-left > 14 {
		t.Errorf("两个跨午休的点被拉开了 %d DIP（要 ≤14 ≈ 2 格）：午休占位了", right-left)
	}
	if math.Abs(float64((left+right)/2)-mid) > 8 {
		t.Errorf("这一小段的中点不在栅格正中：x=%d，要 ≈%.1f", (left+right)/2, mid)
	}
}

// TestMinutePrevIsMiddleAxis 「以昨收为 0 轴、上下均衡」：0 轴（昨收）在价格区正中，
// 上下两沿离它一样远。
// 判据用**右margin 那五个价格刻度文字的行位置**，不用网格线：网格线画在分时面积（半透明）底下，
// 被染色之后按颜色找不到它们（第一版这样数只找到 2 条，就是这么来的）。
func TestMinutePrevIsMiddleAxis(t *testing.T) {
	// 涨 2%、跌 0.5%：数据不对称，轴必须对称。
	pts := make([]map[string]any, 0, 240)
	for i := 0; i < 240; i++ {
		p := 10.0 + 0.001*float64(i%7)
		switch i {
		case 60:
			p = 10.2 // 盘中最高
		case 120:
			p = 9.95 // 盘中最低
		}
		pts = append(pts, map[string]any{"t": sessLabelAt(i), "p": p, "v": 100 + i})
	}
	img, _ := minuteCanvas(t, map[string]any{"prev": 10.0, "points": pts})

	bands := inkRows(img, ColDim, 468, 518, 10, 210, 40)
	t.Logf("右margin 五档价格刻度的行中心 y=%v", bands)
	if len(bands) != 5 {
		t.Fatalf("该有 5 档价格刻度，找到 %d 档：%v", len(bands), bands)
	}
	top, mid, bot := bands[0], bands[2], bands[4]
	if up, dn := mid-top, bot-mid; up != dn {
		t.Errorf("0 轴不均衡：上沿离它 %d DIP、下沿离它 %d DIP（昨收没在正中）", up, dn)
	}
	if math.Abs(math.Abs(float64(bands[1]-mid))-float64(bot-top)/4) > 2 {
		t.Errorf("±半量程/2 那档不在四分之一处：|bands[1]-mid|=%.1f，要 %.1f（bands=%v）",
			math.Abs(float64(bands[1]-mid)), float64(bot-top)/4, bands)
	}
	// 画布 240 高、padT=20、padB=18、量占 16%、中间留 15 → 价格区 [20,≈175]，正中 ≈97。
	if math.Abs(float64(mid)-97) > 6 {
		t.Errorf("0 轴刻度在 y=%d，要 ≈97（价格区正中）", mid)
	}
}

// TestMinutePercentLabelsOnLeft 左margin要有涨跌幅刻度、右margin要有价格刻度（两侧都有才算「以昨收为 0 轴」）。
func TestMinutePercentLabelsOnLeft(t *testing.T) {
	img, _ := minuteCanvas(t, fixtureMinute(240, 1430))
	leftInk := 0
	for y := 18; y < 200; y++ {
		for x := 4; x < 42; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if absNear(int(r>>8), int(ColDim.R), 40) && absNear(int(g>>8), int(ColDim.G), 40) && absNear(int(b>>8), int(ColDim.B), 40) {
				leftInk++
			}
		}
	}
	rightInk := 0
	for y := 18; y < 200; y++ {
		for x := 468; x < 518; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if absNear(int(r>>8), int(ColDim.R), 40) && absNear(int(g>>8), int(ColDim.G), 40) && absNear(int(b>>8), int(ColDim.B), 40) {
				rightInk++
			}
		}
	}
	t.Logf("左margin（涨跌幅）文字像素=%d，右margin（价格）=%d", leftInk, rightInk)
	if leftInk < 60 {
		t.Errorf("左margin 几乎没有文字（%d 像素）：涨跌幅刻度没画出来", leftInk)
	}
	if rightInk < 60 {
		t.Errorf("右margin 几乎没有文字（%d 像素）：价格刻度没画出来", rightInk)
	}
}

// TestMinutePrevFallbackFromRow 站点不给昨收时从**选中行**补（旧口就是拿选中行的 prev_close 喂图表，
// app.js:866-868）。现场实拍：2026-12-01 盘中 7709 的 0x0fb4 分时不带 prev，图上一句「昨收未知」，
// 而左边表里那行明明写着「昨收 14.86」——第二条要求（昨收为 0 轴）就是被这个卡住的。
func TestMinutePrevFallbackFromRow(t *testing.T) {
	m := newModel(nil, nil)
	m.raw = []map[string]any{{"code": "600000", "prev_close": 14.86}, {"code": "000001", "prev_close": "10.00"}}

	in := map[string]any{"points": []any{}}
	got := m.minuteWithPrev(in, "600000")
	if p, ok := anyNum(got["prev"]); !ok || p != 14.86 {
		t.Errorf("没补上昨收：prev=%v", got["prev"])
	}
	if got["prev_src"] != "选中行" {
		t.Errorf("补的来源要写清楚，prev_src=%v", got["prev_src"])
	}
	if _, bad := in["prev"]; bad {
		t.Errorf("原 map 被改了：夹具/缓存路径交出来的是同一张 map，改它就是改数据源")
	}

	// 字符串数字也要认（行里的字段类型不统一，表头排序那儿也得自己 ParseFloat）。
	if got := m.minuteWithPrev(map[string]any{}, "000001"); !anyNumOK(got["prev"]) {
		t.Errorf(`prev_close 是 "10.00" 时没补上：prev=%v`, got["prev"])
	}
	// 站点自己给了就不覆盖。
	if got := m.minuteWithPrev(map[string]any{"prev": 12.0}, "600000"); anyNumOr0(got["prev"]) != 12.0 || got["prev_src"] != nil {
		t.Errorf("站点给的 prev 被改了：%v / prev_src=%v", got["prev"], got["prev_src"])
	}
	// prev=0（站点给了但没值）算没给，要补。
	if got := m.minuteWithPrev(map[string]any{"prev": 0}, "600000"); anyNumOr0(got["prev"]) != 14.86 {
		t.Errorf("prev=0 时没补：%v", got["prev"])
	}
	// 找不到的行 / 行里没 prev_close / 没有代码（板块分时）：原样返回，不编一个昨收出来。
	for _, tc := range []struct {
		in   map[string]any
		code string
	}{
		{map[string]any{}, "301999"},
		{map[string]any{}, "000002"},
		{map[string]any{}, ""},
	} {
		if got := m.minuteWithPrev(tc.in, tc.code); got["prev"] != nil {
			t.Errorf("code=%q 不该补昨收，却补成 %v", tc.code, got["prev"])
		}
	}
	// nil 结果原样 nil（取不到图表时别造出一张空 map 让界面以为有数据）。
	if m.minuteWithPrev(nil, "600000") != nil {
		t.Errorf("nil 结果不该变成非 nil")
	}
}

func anyNumOK(v any) bool     { _, ok := anyNum(v); return ok }
func anyNumOr0(v any) float64 { f, _ := anyNum(v); return f }

// TestMinutePrevFromRowReachesAxis 补上的昨收必须**真的落到轴上**：
// 同一个不带 prev 的载荷，补之前是「按当日高低」（左边没有涨跌幅刻度），补之后 0 轴在正中、两边对称。
func TestMinutePrevFromRowReachesAxis(t *testing.T) {
	pts := make([]map[string]any, 0, 240)
	for i := 0; i < 240; i++ {
		p := 10.0 + 0.001*float64(i%7)
		switch i {
		case 60:
			p = 10.2 // 盘中最高 +2%
		case 120:
			p = 9.95 // 盘中最低 −0.5%
		}
		pts = append(pts, map[string]any{"t": sessLabelAt(i), "p": p, "v": 100 + i})
	}
	res := map[string]any{"points": pts} // 站点没给 prev

	u := newChartRuntime()
	u.m.raw = []map[string]any{{"code": "600000", "prev_close": "10.00"}}
	u.m.minute = u.m.minuteWithPrev(res, "600000")
	tt := oneChartTester(u, true, 240)
	tt.Frame()
	img := tt.Image()

	bands := inkRows(img, ColDim, 468, 518, 10, 210, 40)
	t.Logf("补昨收后右margin 五档刻度 y=%v", bands)
	if len(bands) != 5 {
		t.Fatalf("该有 5 档刻度，找到 %d 档：%v", len(bands), bands)
	}
	mid := bands[2]
	if up, dn := mid-bands[0], bands[4]-mid; up != dn {
		t.Errorf("0 轴不均衡：上 %d、下 %d", up, dn)
	}
	leftInk := 0
	for y := 18; y < 200; y++ {
		for x := 4; x < 42; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if absNear(int(r>>8), int(ColDim.R), 40) && absNear(int(g>>8), int(ColDim.G), 40) && absNear(int(b>>8), int(ColDim.B), 40) {
				leftInk++
			}
		}
	}
	t.Logf("左margin（涨跌幅）像素=%d", leftInk)
	if leftInk < 60 {
		t.Errorf("补上的昨收没生效：左边没有涨跌幅刻度（%d 像素）——没 0 轴就等于第二条要求没做", leftInk)
	}
}
