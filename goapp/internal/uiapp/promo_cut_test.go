package uiapp

// 晋级率曲线的「时间轴 + 当前时刻之后不画线」用例（2026-12-01 用户要求：
// 横坐标是整条交易时间轴、盘中折线实时往前长、现在之后的那段不许画）。
//
// 分两层：
//   - curveCutIdx 纯函数：把「现在几点」翻成「画到栅格第几个点」，含午休与盘后；
//   - 真帧像素：把时钟钉在 10:30，量出主线（ColPromo）最右一列落在哪儿，
//     再跟钉在 15:30 那一帧对比 —— 不裁的话右半边一定被填满。

import (
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestCurveCutIdxStopsAtTheClock(t *testing.T) {
	grid := minuteGrid(242)
	pts := make([]promoCurveSeriesPoint, len(grid))
	for i, g := range grid {
		pts[i] = promoCurveSeriesPoint{T: g, Ok: 6, ZT: 20}
	}
	at := func(label string) int {
		for i, p := range pts {
			if p.T == label {
				return i
			}
		}
		t.Fatalf("栅格里没有 %q", label)
		return -1
	}
	cases := []struct {
		now  string
		want int
		why  string
	}{
		{"09:00", -1, "盘前：一条都不画"},
		{"09:30", at("09:30"), "开盘第一分钟：只到 09:30"},
		{"10:30", at("10:30"), "盘中"},
		{"11:29", at("11:29"), "上午最后一格"},
		{"12:15", at("11:30"), "午休：停在上午那一格，不跳到 13:00"},
		{"13:00", at("13:00"), "下午开盘"},
		{"15:00", at("15:00"), "收盘那格算在内"},
		{"15:30", len(pts) - 1, "盘后：整条都画"},
	}
	for _, c := range cases {
		if got := curveCutIdx(pts, c.now, false); got != c.want {
			t.Errorf("现在 %s：%s，要画到第 %d 点，得 %d", c.now, c.why, c.want, got)
		}
	}
	// 复盘/历史日期：不管几点，整条都要在（不能因为「现在才 10:30」就把历史日子裁一半）。
	if got := curveCutIdx(pts, "10:30", true); got != len(pts)-1 {
		t.Errorf("历史日期要整条画完（%d），得 %d", len(pts)-1, got)
	}
	// 空点列不能 panic
	if got := curveCutIdx(nil, "10:30", false); got != -1 {
		t.Errorf("空点列要 -1，得 %d", got)
	}
}

func TestCurveCutIdxIgnoresPointsWithoutTimeLabel(t *testing.T) {
	// 站点偶尔给不出 t：这种点照旧口「跳过」，不能把「现在到哪」的判断带偏。
	pts := []promoCurveSeriesPoint{{T: ""}, {T: "09:31", Ok: 1}, {T: "09:32", Ok: 1}, {T: "09:34", Ok: 1}}
	if got := curveCutIdx(pts, "09:32", false); got != 2 {
		t.Errorf("要画到下标 2（09:32），得 %d", got)
	}
}

// promoCurveSeriesPoint 是 parseCurveSeries 出来的点（字段名钉一下，防漂移）。
func TestPromoCurvePointKeepsTimeField(t *testing.T) {
	s := parseCurveSeries([]map[string]any{
		{"t": "09:30", "zt": float64(12), "ok": float64(3)},
		{"t": "09:31", "zt": float64(13), "ok": float64(4)},
	}, nil)
	if len(s.Pts) != 2 || s.Pts[0].T != "09:30" || s.Pts[1].T != "09:31" {
		t.Fatalf("解析没把 t 读进来：%+v", s.Pts)
	}
}

// countNearBox 只数矩形区里的像素（x/y 都是图像坐标，右/下不开口）。
func countNearBox(img *image.RGBA, want style.Color, tol, x0, y0, x1, y1 int) int {
	n := 0
	for y := y0; y < y1 && y < img.Rect.Dy(); y++ {
		if y < 0 {
			continue
		}
		for x := x0; x < x1 && x < img.Rect.Dx(); x++ {
			if x < 0 {
				continue
			}
			r, g, b, _ := img.At(x, y).RGBA()
			if absi(int(r>>8)-int(want.R)) <= tol && absi(int(g>>8)-int(want.G)) <= tol && absi(int(b>>8)-int(want.B)) <= tol {
				n++
			}
		}
	}
	return n
}

// lastColNear 矩形区里「还有这个颜色」的最右一列（没有则 -1）。
func lastColNear(img *image.RGBA, want style.Color, tol, x0, y0, x1, y1 int) int {
	last := -1
	for x := x0; x < x1 && x < img.Rect.Dx(); x++ {
		if countNearBox(img, want, tol, x, y0, x+1, y1) > 0 {
			last = x
		}
	}
	return last
}

func curveRuntimeAt(t *testing.T, clock string) *uiRuntime {
	t.Helper()
	u := newCurveRuntime()
	if clock == "" {
		return u
	}
	h, m := 0, 0
	if _, err := fmt.Sscanf(clock, "%d:%d", &h, &m); err != nil {
		t.Fatalf("时钟写法 %q 读不出来：%v", clock, err)
	}
	u.nowFn = func() time.Time {
		return time.Date(2026, 12, 1, h, m, 0, 0, time.Local)
	}
	// 状态里的盯盘日期留空 = 今天（Opts.Date 的写法），所以按「盘中」裁。
	u.m.status = map[string]any{"date": "20261201"}
	return u
}

func TestHeadlessCurveStopsDrawingAtNow(t *testing.T) {
	const w, h = 1400, 620
	u := curveRuntimeAt(t, "10:30")
	img := curveOnlyTester(u, w, h).Image()

	// 绘图区：paintCurve 收到的 r 是 (0,140)-(1400,480)（curveOnlyTester 顶上留 140）。
	g := curveLayout(ui.Rect{X: 0, Y: 140, W: w, H: h - 140})
	lay := g.Plot
	grid := minuteGrid(242)
	cut := curveCutIdx(mustSeriesPoints(grid), "10:30", false)
	if cut < 0 {
		t.Fatalf("栅格/时钟对不上：cut=%d", cut)
	}
	wantX := int(scaleX(cut, len(grid), float32(lay.X), float32(lay.W)))
	topBand := int(lay.Y) + 2
	botBand := int(lay.Y+lay.H) - 1

	// 现在之后不能有主线：留 12 DIP 余量避开「现在」那条竖线本身。
	after := countNearBox(img, ColPromo, 20, wantX+12, topBand, int(lay.X+lay.W), botBand)
	if after > 0 {
		t.Errorf("10:30 之后（x>%d）还画了 %d 个主线像素：当前时刻之后的线没裁掉", wantX+12, after)
	}
	// 现在之前照旧要有线（不能反过来把整条裁没了）
	before := countNearBox(img, ColPromo, 20, int(lay.X), topBand, wantX-6, botBand)
	if before < 300 {
		t.Errorf("10:30 之前主线只有 %d 个像素：该画的那段也没画", before)
	}
	// 最右一列主线应当就在「现在」那一格附近（±12 DIP）
	last := lastColNear(img, ColPromo, 20, int(lay.X), topBand, int(lay.X+lay.W), botBand)
	if last < wantX-12 || last > wantX+12 {
		t.Errorf("主线最右一列在 x=%d，现在那格在 x=%d（±12 内才算贴到当前时刻）", last, wantX)
	}
	// 轴还是**整条交易日**：最右边那一格（15:00）的刻度/网格要在，只是上面没线。
	if n := countNearBox(img, ColLine, 10, int(lay.X+lay.W)-3, topBand, int(lay.X+lay.W)+2, botBand); n < 20 {
		t.Errorf("画布右边界（整条时间轴还在不在）只数到 %d 个网格像素", n)
	}
}

func TestHeadlessCurveDrawsWholeDayAfterClose(t *testing.T) {
	const w, h = 1400, 620
	u := curveRuntimeAt(t, "15:30")
	img := curveOnlyTester(u, w, h).Image()
	g := curveLayout(ui.Rect{X: 0, Y: 140, W: w, H: h - 140})
	lay := g.Plot
	// 盘后：最右 40 DIP 里要有主线
	n := countNearBox(img, ColPromo, 20, int(lay.X+lay.W)-40, int(lay.Y)+2, int(lay.X+lay.W), int(lay.Y+lay.H)-1)
	if n < 20 {
		t.Errorf("15:30 收盘后右边 40 DIP 只有 %d 个主线像素：整条该画完", n)
	}
}

func TestHeadlessCurveHistoricalDateDrawsWholeDay(t *testing.T) {
	const w, h = 1400, 620
	u := curveRuntimeAt(t, "10:30")
	u.m.status = map[string]any{"date": "20261120"} // 盯的是别的日子
	img := curveOnlyTester(u, w, h).Image()
	g := curveLayout(ui.Rect{X: 0, Y: 140, W: w, H: h - 140})
	lay := g.Plot
	n := countNearBox(img, ColPromo, 20, int(lay.X+lay.W)-40, int(lay.Y)+2, int(lay.X+lay.W), int(lay.Y+lay.H)-1)
	if n < 20 {
		t.Errorf("历史日期（20261120）盘中看也要画完整条，右边 40 DIP 只有 %d 个像素", n)
	}
}

// TestPromoGateRefetchesWhileRowsLand 取数闸门：晋级率必须**反复**取，不能只取第一拍。
//
// 现场形状（2026-12-01 13:3x）：取数泵 1 秒一拍，每拍落地都会刷 `m.lastFetch`；
// 而当年那条闸门比的就是 `now - m.lastFetch >= 2s` ⇒ 永远不成立 ⇒ 除了第一拍
// （promo 还是 nil）再也没取过晋级率：引擎那边 13:41 就发布了分母 226，界面一直显示
// 「取不到上一交易日涨停池」；另一个窗口 13:11 取到过一次，曲线就一直冻在 13:11 那份。
func TestPromoGateRefetchesWhileRowsLand(t *testing.T) {
	m := newModel(nil, nil)
	t0 := time.Date(2026, 12, 1, 13, 40, 0, 0, time.Local)
	fetched := 0
	for i := 0; i < 30; i++ { // 30 秒、每秒一拍
		now := t0.Add(time.Duration(i) * time.Second)
		p := m.buildPlan(now)
		m.lastFetch = now // 落地段每拍都刷（这就是那个坑）
		if p.promo {
			fetched++
			m.promo = map[string]any{"prev_date": "20261130"} // 取到了（非 nil），闸门此后靠 TTL
		}
	}
	if fetched < 12 {
		t.Errorf("30 秒里只取了 %d 次晋级率（2 秒一档该有 ~15 次）：曲线不会实时动", fetched)
	}
	if fetched > 20 {
		t.Errorf("30 秒里取了 %d 次，比 2 秒一档还密：闸门没起作用", fetched)
	}
	// 第一拍必须取（没有这一条，「开机 2 秒内出曲线」就没了）
	m2 := newModel(nil, nil)
	if !m2.buildPlan(t0).promo {
		t.Error("第一拍就该取晋级率（promo 还是 nil）")
	}
	m2.promo = map[string]any{"prev_date": "20261130"} // 取到了
	if m2.buildPlan(t0.Add(time.Second)).promo {
		t.Error("1 秒就重取：TTL 没生效")
	}
	if !m2.buildPlan(t0.Add(3 * time.Second)).promo {
		t.Error("过了 3 秒还不重取：曲线就不会随分钟往前走")
	}
}

// mustSeriesPoints 把栅格标签变成 curveCutIdx 吃的点列。
func mustSeriesPoints(grid []string) []promoCurveSeriesPoint {
	out := make([]promoCurveSeriesPoint, len(grid))
	for i, g := range grid {
		out[i] = promoCurveSeriesPoint{T: g, Ok: 6, ZT: 20}
	}
	return out
}

// TestCurveNoteSaysWhereTheLineStops 读数句子：旧口原文不动，盘中补一句「画到哪儿」。
func TestCurveNoteSaysWhereTheLineStops(t *testing.T) {
	curve := fixtureCurveMaps(242)

	note := func(clock, date string) string {
		u := curveRuntimeAt(t, clock)
		if date != "" {
			u.m.status = map[string]any{"date": date}
		}
		return fmt.Sprint(u.presentPromoText(fixturePromo(), curve)["curve_note"])
	}
	got := note("10:30", "")
	for _, want := range []string{"读数：连板晋级 峰值", "末点 15:00", "现在 10:30：线画到 10:30，之后还没走到"} {
		if !strings.Contains(got, want) {
			t.Errorf("盘中读数缺一段 %q：\n%s", want, got)
		}
	}
	if g := note("12:15", ""); !strings.Contains(g, "线画到 11:30") {
		t.Errorf("午休要说画到上午最后一格：\n%s", g)
	}
	if g := note("09:05", ""); !strings.Contains(g, "还没开盘") {
		t.Errorf("盘前要说还没有线：\n%s", g)
	}
	for _, c := range []struct{ clock, date string }{{"15:30", ""}, {"10:30", "20261120"}} {
		g := note(c.clock, c.date)
		if strings.Contains(g, "之后还没走到") || strings.Contains(g, "还没开盘") {
			t.Errorf("时钟 %s、盯盘日期 %q：不该补句：\n%s", c.clock, c.date, g)
		}
	}
}
