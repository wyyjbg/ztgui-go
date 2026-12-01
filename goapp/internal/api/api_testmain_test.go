package api

// TestMain：把「在线 K 线明显不新就换站重试」的工厂换成不联网的桩。
//
// 为什么必须在测试里钉住：`buildBlockTrend`/`buildBlockMinute` 会装 `trend.FallbackDial`，
// 而回放/夹具喂的是**故意残缺**的假客户端（例如「7709 只到 2026-10-26」那类用例），
// 换站重试会去连真站点 —— 用例立刻变成赌网络，还会慢一大截。
// 要验真换站路径：设 `TDX_NET=1` 再跑（见 trend_parity_test.go 的 TestProbeBlockMinuteOnline 同款约定）。

import (
	"os"
	"testing"

	"dingpan/internal/trend"
)

func TestMain(m *testing.M) {
	if os.Getenv("TDX_NET") == "" {
		trend.FallbackDial = func() (trend.BarsClient, func()) { return nil, nil }
	}
	os.Exit(m.Run())
}
