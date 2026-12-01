package present

// 与前端自检 **同一组桩数据、同一串期望文字**。
//
// 来源：tools_test/frontend_check.mjs:477-503（桩数据）与 :712-740（期望句子）。
// 那份自检跑的是浏览器里真正执行的 app.js；这里跑的是搬过来的 Go 版。
// 两边输入输出完全一样，所以这条测试就是「UI 逻辑下沉后口径没变」的证据。
// 改文案时必须同时改两处 —— 有一处忘了改，这条就会红。

import (
	"fmt"
	"strings"
	"testing"
)

func gridMinutes() []int {
	var out []int
	for m := 9*60 + 30; m <= 11*60+30; m++ {
		out = append(out, m)
	}
	for m := 13 * 60; m <= 15*60; m++ {
		out = append(out, m)
	}
	return out
}

func hhmm(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }

func okOf(i int) float64 {
	switch {
	case i < 60:
		return 9
	case i == 60:
		return 12
	case i < 120:
		return 10
	}
	return 7
}

func TestParityWithFrontendCheck(t *testing.T) {
	grid := gridMinutes()
	if len(grid) != 242 {
		t.Fatalf("栅格应为 242 点，得 %d", len(grid))
	}

	promo := Row{
		"prev_date": "20261112", "y_total": 37,
		// lines 是命令行口径（GUI 不该用它）：带进来就是为了断言它没漏进显示
		"lines": []any{"1进2 4/26=15.4%", "2进3 2/5=40.0%", "3进4 0/2=0.0%"},
		"groups": map[string]any{
			"1": map[string]any{"total": 26, "ok": 4, "fails": []any{[]any{"甲", 0}}},
			"2": map[string]any{"total": 5, "ok": 2, "fails": []any{}},
			"3": map[string]any{"total": 2, "ok": 0, "fails": []any{}},
		},
		"ok": 7, "total": 37, "rate": 100.0 * 7 / 37, "ladder_now": 7,
		"orphans": []any{[]any{"600000", "某股份", 3}},
		"tier_of": map[string]any{"002593": 2},
		"src":     "7709日线",
	}

	wantSummary := "晋级率（昨日 20261112 涨停 37 只）：1进2 4/26=15%  2进3 2/5=40%  3进4 0/2=0%" +
		" ｜ 连板总晋级 7/37=18.9% ｜ 今日连板 7 只"
	if got := PromoSummaryText(promo); got != wantSummary {
		t.Errorf("摘要文案与前端自检不一致：\n得  %s\n应为 %s", got, wantSummary)
	}
	if strings.Contains(PromoSummaryText(promo), "15.4%") {
		t.Error("GUI 不该用后端的 lines（那是保留一位小数的另一套口径）")
	}
	wantNote := "口径差异：600000 某股份(3板) 不在昨日池"
	if got := PromoNoteText(promo); got != wantNote {
		t.Errorf("口径差异文案：\n得  %s\n应为 %s", got, wantNote)
	}
	if got := PromoSummaryText(Row{"prev_date": "", "total": 0}); got != "晋级率：取不到上一交易日涨停池" {
		t.Errorf("无池分支 = %q", got)
	}
	if got := PromoNoteText(Row{"orphans": []any{}}); got != "" {
		t.Errorf("orphans 为空应置空，得 %q", got)
	}

	curve := make([]Row, 0, len(grid))
	for i, m := range grid {
		zt := float64(20)
		switch {
		case i < 3:
			zt = 0
		case i == 120:
			zt = 26
		}
		curve = append(curve, Row{
			"t": hhmm(m), "zt": zt, "ok": okOf(i),
			"tiers": map[string]any{"1": okOf(i) - 2, "2": min2(okOf(i)), "3": 0},
		})
	}

	wantCurve := "读数：连板晋级 峰值 10:30 12/37=32.4% ｜ 末点 15:00 7/37=18.9% ｜ 全天退潮（9→7）" +
		"  ‖  尾盘回落：10:30 的 12 只到收盘只剩 7 只（高位股开始松）" +
		"  ‖  涨停家数 峰值 26 只 @ 11:30，末点 20 只" +
		"  ‖  午后仍上行＝情绪未退潮；拐头向下＝高位股开始出货" +
		"  ‖  分子按逐笔「价格在涨停价上」统计，炸板未回封的个股段尾截到 14:56（避开收盘集合竞价），故末点与列表晋级率一致"
	if got := CurveNoteText(promo, curve); got != wantCurve {
		t.Errorf("曲线读数与前端自检不一致：\n得  %s\n应为 %s", got, wantCurve)
	}
	if got := CurveNoteText(nil, curve); got != "晋级率曲线：需要上一交易日涨停池做分母（引擎每轮自动取）" {
		t.Errorf("无池分支 = %q", got)
	}
	if got := CurveNoteText(promo, nil); got != "晋级率曲线：需要上一交易日涨停池做分母（引擎每轮自动取）" {
		t.Errorf("无点位分支 = %q", got)
	}
	if strings.Contains(CurveNoteText(promo, []Row{{"t": "09:30", "zt": 1, "ok": 9}, {"t": "15:00", "zt": 1, "ok": 8}}), "尾盘回落") {
		t.Error("峰值-末点差 <2 时不该出现「尾盘回落」")
	}
	// first = 第一个 zt>0 的点（不是 pts[0]）：前三个点 zt=0，所以是 09:33 的 9 → 「9→7」
	if !strings.Contains(CurveNoteText(promo, curve), "全天退潮（9→7）") {
		t.Error("first 应当是第一个 zt>0 的点")
	}
}

func min2(f float64) float64 {
	if f > 2 {
		return 2
	}
	return f
}

// TestParityStatusAndTrend 抄 frontend_check.mjs 的状态文案与状态条断言（:694-708）。
func TestParityStatusAndTrend(t *testing.T) {
	// 002614 那次的文案口径（前端自检里同一段断言）
	for _, tc := range []struct {
		r    Row
		want string
	}{
		{Row{"status": "sealed"}, "封板"},
		{Row{"status": "touch", "first_seal": "-", "open_times": 0, "tick_opens": 0}, "触板"},
		{Row{"status": "touch", "first_seal": "09:31:00"}, "炸板"},
		{Row{"status": "fall", "first_seal": "09:31:00", "tick_opens": 2}, "跌回"},
		{Row{"status": "fall", "first_seal": "-", "open_times": 0, "tick_opens": 0}, "触板回落"},
	} {
		if got := StatusLabel(tc.r); got != tc.want {
			t.Errorf("状态文案 = %q, 应为 %q（输入 %v）", got, tc.want, tc.r)
		}
	}
}
