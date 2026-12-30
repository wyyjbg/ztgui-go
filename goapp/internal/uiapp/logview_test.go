package uiapp

// logview_test.go —— 钉住日志页「**贴底才跟随**」这条语义。
//
// 为什么要这条：换到 MyGo 之后日志页只是把尾部 400 行铺进 ui.Scroll，滚动位置没人管，
// 现场就是「新日志一来视图跳到最底 / 或者永远停在上次的位置」两种怪样子。
// 旧口那侧的证据（口径来源，别自创）：
//   * app.js:791-796 renderLogs() 把尾部 1500 行挂进 <pre> 后**无条件** `box.scrollTop = box.scrollHeight`（app.js:795）；
//     旧口没有「贴底才跟」的判据，是因为它每秒重挂整个 <pre>，往上翻一秒就被拽回去 —— 这正是要改掉的毛病。
//   * 旧口唯一一处「用户自己滚过就别打扰」的判据在表格那侧：table.js:70-75（滚动事件里记 userScrolled，
//     8 秒内不再自动滚）+ table.js:326-329（`!this.userScrolled` 才跟，且留了 40px 容差）。
// 新口的等价实现照 MyGo 自己给日志页的写法（vendor ui/scroll.go:61-65）：读上一帧的 Y/MaxY，
// 贴底才把偏移推到 math.MaxFloat32（容器自己夹到末尾，vendor ui/layout.go:142-152）。
//
// 两条判据都能证伪：① 纯函数拿具体数字断（离底 3px 跟、离底 200px 不跟）；
// ② headless 真帧：新行进来时贴底的必须跟着走、往上翻的一行都不许动。

import (
	"fmt"
	"math"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// fakeLogs 造 n 条日志（TS/Level/Text 都与 logLine 一致；每 7 条掺一条 warn，顺带过一遍等级着色）。
func fakeLogs(from, n int) []logLine {
	out := make([]logLine, 0, n)
	for i := from; i < from+n; i++ {
		lvl := "info"
		if i%7 == 0 {
			lvl = "warn"
		}
		out = append(out, logLine{
			TS:    fmt.Sprintf("09:%02d:%02d", (i/60)%60, i%60),
			Level: lvl,
			Text:  fmt.Sprintf("日志行 %04d：取数一轮完成（状态条十段都刷了）", i),
		})
	}
	return out
}

// logPageTester 与 view.go 的主区同构：Column(Fill) → Row(Grow(1) + Stretch) → logView。
// 不套这一层，ui.Scroll 的 Grow(1) 拿不到有界高度，视口就等于内容 → 永远不会「离底」。
func logPageTester(u *uiRuntime) *ui.Tester {
	return ui.NewTester(func() {
		applyBrandTheme()
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(0)).Children(func() {
			ui.Row().Style(s.Grow(1), s.Gap(0), s.Align(s.Stretch)).Children(func() {
				u.logView()
			})
		})
	}, 900, 320)
}

// TestLogStickPredicateIsFalsifiable 纯函数：输入 = 滚动位置 / 内容高度 / 视口高度 / 阈值。
// 内容高 1000、视口高 100 → 最大偏移 900（MyGo 的 maxScroll：vendor ui/scroll.go:221-229）。
func TestLogStickPredicateIsFalsifiable(t *testing.T) {
	const contentH, viewH = 1000.0, 100.0

	// 离底 3px → 跟随
	if !logShouldFollow(897, contentH, viewH, 3) {
		t.Errorf("离底 3px 判成不跟随：应该跟")
	}
	// 离底 200px → 不跟（用户往上翻了，别打扰）
	if logShouldFollow(700, contentH, viewH, 3) {
		t.Errorf("离底 200px 判成跟随：不该动他")
	}
	// 恰好贴底，阈值取 0 也该跟
	if !logShouldFollow(900, contentH, viewH, 0) {
		t.Errorf("离底 0px 判成不跟随")
	}
	// 阈值边界（界面上用的就是 logStickGap）：离底 24 跟、25 不跟
	if !logShouldFollow(876, contentH, viewH, logStickGap) {
		t.Errorf("离底 %g 判成不跟随（阈值 %g）", 24.0, logStickGap)
	}
	if logShouldFollow(875, contentH, viewH, logStickGap) {
		t.Errorf("离底 %g 判成跟随（阈值 %g）", 25.0, logStickGap)
	}
	// 阈值必须是**正数容差**才跟得上：负 gap 会把贴底也判成不跟（写反符号就会红在这里）
	if logShouldFollow(900, contentH, viewH, -1) {
		t.Errorf("gap=-1 还判成跟随：符号写反了")
	}
	// 内容比视口矮：没有「底」可跟，跟着也无害（容器会夹到 0）
	if !logShouldFollow(0, 80, 100, logStickGap) {
		t.Errorf("内容比视口矮时判成不跟随")
	}
	// 四输入版与 ScrollState 版（logAtEnd：直接吃 Y/MaxY）必须等价
	for _, tc := range []struct{ top, max float64 }{{897, 900}, {700, 900}, {900, 900}, {0, 0}, {12, 0}} {
		if logAtEnd(tc.top, tc.max, logStickGap) != logShouldFollow(tc.top, tc.max+viewH, viewH, logStickGap) {
			t.Errorf("两个口径不等价：Y=%v MaxY=%v", tc.top, tc.max)
		}
	}
	// logView 里读的是**上一帧**的 MaxY：上一帧贴底（Y==MaxY）时，
	// 这一帧内容涨了 40px（新日志）也必须判成跟随 —— 因为判据问的是「新日志来之前贴不贴底」。
	if !logAtEnd(900, 900, logStickGap) {
		t.Errorf("上一帧贴底却判成不跟随：新日志就永远跟不上")
	}
}

// TestLogViewFollowsEndOnlyWhenStuck 真帧验证（ui.Tester，≥2 帧）：
// 贴底 → 新日志来了继续跟到底；用户往上翻 → 新日志一个字都不许动他；翻回底部 → 恢复跟随。
func TestLogViewFollowsEndOnlyWhenStuck(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)} // 滚动状态在 Model 上：newModel 给的就是干净的零值
	u.m.logs = fakeLogs(0, 120)            // 少于尾部上限 400：内容高度会随新日志**真的长高**，判据才看得出效果

	tt := logPageTester(u)
	tt.Frame()
	tt.Frame() // 一帧只拿到布局，滚动位置要等这一帧夹完；两帧之后读到的才是稳态

	max1 := float64(u.m.logScroll.MaxY())
	y1 := float64(u.m.logScroll.Y())
	if max1 <= 0 {
		t.Fatalf("120 行日志没撑出可滚内容（MaxY=%.1f）：夹具或视口不对", max1)
	}
	if math.Abs(max1-y1) > 0.51 {
		t.Errorf("首帧贴底没跟到底：Y=%.1f MaxY=%.1f", y1, max1)
	}

	// —— 新日志进来，人还贴底 → 必须跟上去 ——
	u.m.logs = append(u.m.logs, fakeLogs(120, 40)...)
	u.m.changed.logs.Notify()
	tt.Frame()
	tt.Frame()
	max2, y2 := float64(u.m.logScroll.MaxY()), float64(u.m.logScroll.Y())
	if max2 <= max1 {
		t.Fatalf("加了 40 行内容却没长高（MaxY %.1f → %.1f）：这条测不出跟随", max1, max2)
	}
	if math.Abs(max2-y2) > 0.51 {
		t.Errorf("贴底时没跟着新日志走：Y=%.1f 期望≈%.1f（上一帧 MaxY=%.1f）", y2, max2, max1)
	}

	// —— 用户往上翻（真走 MyGo 的滚动路：位置由容器写回 ScrollState）——
	tt.MoveTo(ui.Point{X: 450, Y: 160})
	tt.Scroll(ui.Point{X: 450, Y: 160}, 0, -300)
	tt.Advance(2 * time.Second) // 触摸板/滚轮可能有 glide，推进时钟让它落定
	tt.Frame()
	tt.Frame()
	up := float64(u.m.logScroll.Y())
	if up > max2-100 {
		t.Fatalf("上翻后仍停在底部（Y=%.1f MaxY=%.1f）：贴底判据没起作用，后面测不出「不打扰」", up, float64(u.m.logScroll.MaxY()))
	}

	// —— 再来新日志：位置必须**一动不动**（把他拽回去就是这条要防的病）——
	u.m.logs = append(u.m.logs, fakeLogs(160, 40)...)
	u.m.changed.logs.Notify()
	tt.Frame()
	tt.Frame()
	y3, max3 := float64(u.m.logScroll.Y()), float64(u.m.logScroll.MaxY())
	if max3 <= max2 {
		t.Fatalf("又加了 40 行内容却没长高（MaxY %.1f → %.1f）", max2, max3)
	}
	if math.Abs(y3-up) > 0.51 {
		t.Errorf("用户往上翻之后还被新日志拽着走：Y %.1f → %.1f（MaxY 已到 %.1f）", up, y3, max3)
	}
	if y3 > max3-logStickGap {
		t.Errorf("用户没贴底却被按在底部：Y=%.1f MaxY=%.1f", y3, max3)
	}

	// —— 他自己滚回底部 → 跟随恢复 ——
	tt.Scroll(ui.Point{X: 450, Y: 160}, 0, 10000)
	tt.Advance(2 * time.Second)
	tt.Frame()
	tt.Frame()
	back := float64(u.m.logScroll.Y())
	if math.Abs(back-float64(u.m.logScroll.MaxY())) > 0.51 {
		t.Fatalf("滚回底部没落到底：Y=%.1f MaxY=%.1f", back, float64(u.m.logScroll.MaxY()))
	}
	u.m.logs = append(u.m.logs, fakeLogs(200, 30)...)
	u.m.changed.logs.Notify()
	tt.Frame()
	tt.Frame()
	if math.Abs(float64(u.m.logScroll.Y())-float64(u.m.logScroll.MaxY())) > 0.51 {
		t.Errorf("回到贴底后新日志又跟不上：Y=%.1f MaxY=%.1f", float64(u.m.logScroll.Y()), float64(u.m.logScroll.MaxY()))
	}
}

// TestLogViewKeepsUserOffsetAcrossFrames 反向证伪：用户停在中间时**连续多帧**都不能被拽走。
// 如果 logView 里改成无条件 `Y = math.MaxFloat32`（旧口 app.js:795 那种写法），红的就是这条。
func TestLogViewKeepsUserOffsetAcrossFrames(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)} // 同上：Model 自带干净的滚动状态
	u.m.logs = fakeLogs(0, 200)
	tt := logPageTester(u)
	for i := 0; i < 3; i++ {
		tt.Frame()
	}
	tt.MoveTo(ui.Point{X: 450, Y: 160})
	tt.Scroll(ui.Point{X: 450, Y: 160}, 0, -180)
	tt.Advance(2 * time.Second)
	tt.Frame()
	held := float64(u.m.logScroll.Y())
	if held > float64(u.m.logScroll.MaxY())-logStickGap {
		t.Fatalf("上翻后仍停在底部（Y=%.1f MaxY=%.1f）：贴底判据没起作用，这条测不出「不打扰」", held, float64(u.m.logScroll.MaxY()))
	}
	for i := 0; i < 4; i++ {
		u.m.logs = append(u.m.logs, fakeLogs(200+i*5, 5)...)
		u.m.changed.logs.Notify()
		tt.Frame()
		if got := float64(u.m.logScroll.Y()); math.Abs(got-held) > 0.51 {
			t.Errorf("第 %d 帧把用户拽走了：Y %.1f → %.1f", i+1, held, got)
			break
		}
	}
}
