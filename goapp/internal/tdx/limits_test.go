package tdx

import (
	"encoding/json"
	"testing"

	"dingpan/internal/goldcmp"
)

// TestLimitTicksGolden 用 Python analyze_limit_ticks 的结果对拍（含真实分笔 + 合成边界）。
func TestLimitTicksGolden(t *testing.T) {
	for _, c := range goldcmp.Cases(t, "limits.json") {
		var ticks []Tick
		b, _ := json.Marshal(c.Sub("ticks"))
		if err := json.Unmarshal(b, &ticks); err != nil {
			t.Fatalf("%s: ticks 解码失败 %v", c.Name, err)
		}
		pyLimit, _ := c.Sub("limit").(json.Number)
		limit := 0.0
		if pyLimit != "" {
			f, _ := pyLimit.Float64()
			limit = f
		}
		opts := DefaultLimitOpts()
		if v, ok := c.Raw["hold_cnt"].(json.Number); ok {
			n, _ := v.Int64()
			opts.HoldCnt = int(n)
		}
		if v, ok := c.Raw["break_cnt"].(json.Number); ok {
			n, _ := v.Int64()
			opts.BreakCnt = int(n)
		}
		if v, ok := c.Raw["eps"].(json.Number); ok {
			f, _ := v.Float64()
			opts.Eps = f
		}
		got := AnalyzeLimitTicksOpts(ticks, limit, opts)
		goldcmp.RequireEqual(t, c.Name, c.Sub("result"), goldcmp.Marshal(got))
	}
}

// TestLimitTicksExtra 覆盖 Python 版踩过的坑：09:25 竞价虚拟报价、盘后固定价格交易、
// 只摸一下就走（hold_cnt）、以及「最后一段结束也算一次开板」的口径。
func TestLimitTicksExtra(t *testing.T) {
	ticks := []Tick{
		{Time: "09:25", Price: 11.00, Vol: 0, BS: 0}, // 竞价：vol=0，必须忽略
		{Time: "09:30", Price: 10.50, Vol: 100, BS: 0},
		{Time: "09:31", Price: 11.00, Vol: 10, BS: 1}, // 只一笔 → 不算封住
		{Time: "09:35", Price: 11.00, Vol: 10, BS: 1},
		{Time: "15:10", Price: 11.00, Vol: 500, BS: 1}, // 盘后固定价格：cutoff 之后
	}
	r := AnalyzeLimitTicks(ticks, 11.00)
	if r.FirstTouch != "09:31" || r.FirstSeal != "09:31" {
		t.Errorf("首触/首封 = %s/%s，希望 09:31/09:31", r.FirstTouch, r.FirstSeal)
	}
	if r.Opens != 0 {
		t.Errorf("开板次数 = %d，希望 0", r.Opens)
	}
	if r.Minutes != 5 {
		t.Errorf("封板分钟数 = %d，希望 5（09:31..09:35）", r.Minutes)
	}
	// 只摸一下就走：一段，opens=0，但 hold_cnt=2 且同分钟 → 不算封住
	one := []Tick{{Time: "09:31", Price: 11.00, Vol: 10, BS: 1}}
	r2 := AnalyzeLimitTicks(one, 11.00)
	if r2.FirstTouch != "09:31" || r2.FirstSeal != "" {
		t.Errorf("单笔摸板: firstTouch=%q firstSeal=%q", r2.FirstTouch, r2.FirstSeal)
	}
	// 全程不涨停
	r3 := AnalyzeLimitTicks([]Tick{{Time: "09:31", Price: 10.0, Vol: 1}}, 11.00)
	if r3.FirstTouch != "" || r3.Opens != 0 || r3.Minutes != 0 || len(r3.Segs) != 0 {
		t.Errorf("无涨停应全空，得到 %+v", r3)
	}
	// eps 边界：10.9965 距涨停 0.0035，默认 eps 0.004 内算封住
	r4 := AnalyzeLimitTicks([]Tick{{Time: "09:31", Price: 10.9965, Vol: 5, BS: 1},
		{Time: "09:32", Price: 10.9965, Vol: 5, BS: 1}}, 11.00)
	if r4.FirstSeal != "09:31" {
		t.Errorf("eps 内应算封住，got %+v", r4)
	}
	// 开板：连续 breakCnt 笔低于涨停才算真开板
	seq := []Tick{
		{Time: "09:31", Price: 11.0, Vol: 5}, {Time: "09:32", Price: 11.0, Vol: 5},
		{Time: "09:33", Price: 10.9, Vol: 5}, {Time: "09:34", Price: 10.9, Vol: 5},
		{Time: "09:35", Price: 10.9, Vol: 5}, {Time: "09:36", Price: 10.9, Vol: 5},
		{Time: "09:37", Price: 11.0, Vol: 5}, {Time: "09:38", Price: 11.0, Vol: 5},
	}
	r5 := AnalyzeLimitTicks(seq, 11.0)
	if r5.Opens != 1 {
		t.Errorf("开板次数 = %d，希望 1（连续 4 笔低于涨停）", r5.Opens)
	}
	if len(r5.Segs) != 2 {
		t.Errorf("段数 = %d，希望 2", len(r5.Segs))
	}
}
