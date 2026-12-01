package trend

// 在线 K 线的「换站重试」（2026-11-28）：站点之间给同一个 880xxx 的日K 长度不一样
// （880732 在有的站只到 2026-10-26，在 116.128.203.70 上是 120 根到 20261127）。
// 这组用例钉：旧 → 换一条连接再试一次并取更好的那份；五分钟节流；不旧就不换站。

import (
	"fmt"
	"testing"
	"time"

	"dingpan/internal/tdx"
)

type stubBarsClient struct {
	bars  []tdx.Bar
	calls int
	err   error
}

func (s *stubBarsClient) Bars(market int, code string, category, start, count int, index *bool) ([]tdx.Bar, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	if start != 0 {
		return nil, nil
	}
	return s.bars, nil
}

func (s *stubBarsClient) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return nil, fmt.Errorf("不用分时")
}

func (s *stubBarsClient) DayBar(market int, code string, date, maxRows int) (*tdx.BarOHLC, error) {
	return nil, fmt.Errorf("不用逐笔")
}

func dayBars(from, to int, px float64) []tdx.Bar {
	out := []tdx.Bar{}
	for d := from; d <= to; d++ {
		out = append(out, tdx.Bar{D: fmt.Sprintf("%d", d), O: px, H: px, L: px, C: px})
	}
	return out
}

func TestTdxBarsRetriesAnotherHostWhenStale(t *testing.T) {
	code := "880701"
	fallbackMu.Lock()
	delete(fallbackTried, code)
	fallbackMu.Unlock()

	slow := &stubBarsClient{bars: dayBars(20261020, 20261026, 10)} // 只到 10-26
	fast := &stubBarsClient{bars: dayBars(20261120, 20261127, 11)} // 到目标日

	old := FallbackDial
	defer func() { FallbackDial = old }()
	dials := 0
	FallbackDial = func() (BarsClient, func()) {
		dials++
		return fast, nil
	}

	got := TdxBars(code, 100, slow, 1, boolPtr(true), 20261127, 8)
	if len(got) == 0 {
		t.Fatalf("一条都没拿到")
	}
	if last := got[len(got)-1].D; last != 20261127 {
		t.Errorf("末根=%d，希望换站后拿到 20261127（慢站只到 20261026）", last)
	}
	if dials != 1 {
		t.Errorf("换站次数=%d，希望 1", dials)
	}
	if slow.calls == 0 {
		t.Errorf("慢站一次都没问过")
	}

	// 节流：五分钟内同一 code 不再换站
	before := dials
	TdxBars(code, 100, slow, 1, boolPtr(true), 20261127, 8)
	if dials != before {
		t.Errorf("节流失效：又换了一次站（dials=%d）", dials)
	}
}

func TestTdxBarsNoRetryWhenFresh(t *testing.T) {
	code := "880702"
	fallbackMu.Lock()
	delete(fallbackTried, code)
	fallbackMu.Unlock()

	fresh := &stubBarsClient{bars: dayBars(20261120, 20261126, 10)} // 距目标日 1 天（周末）
	old := FallbackDial
	defer func() { FallbackDial = old }()
	dials := 0
	FallbackDial = func() (BarsClient, func()) {
		dials++
		return &stubBarsClient{bars: dayBars(20261120, 20261127, 10)}, nil
	}
	got := TdxBars(code, 100, fresh, 1, boolPtr(true), 20261127, 8)
	if dials != 0 {
		t.Errorf("末根只落后 1 天（周末）却换了站：%d 次；末根=%d", dials, got[len(got)-1].D)
	}
}

func TestBarsStaleForRetry(t *testing.T) {
	if barsStaleForRetry(nil, 0) {
		t.Errorf("target=0 时不该判旧")
	}
	if !barsStaleForRetry(nil, 20261127) {
		t.Errorf("完全没根应该判旧（值得换站）")
	}
	bs := []Bar{{D: 20261026}, {D: 20261126}}
	if barsStaleForRetry(bs, 20261127) {
		t.Errorf("末根 20261126 距目标 1 天，不该判旧")
	}
	if !barsStaleForRetry([]Bar{{D: 20261026}}, 20261127) {
		t.Errorf("末根落后 32 天，必须判旧")
	}
	if !fallbackAllowed("code-a") || fallbackAllowed("code-a") {
		t.Errorf("同一 code 五分钟内只允许换一次站")
	}
	fallbackTried["code-a"] = time.Now().Add(-time.Hour)
	if !fallbackAllowed("code-a") {
		t.Errorf("超过 TTL 后应该允许再试")
	}
}
