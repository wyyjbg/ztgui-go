package tdx

import (
	"os"
	"testing"
	"time"
)

// TestProbeSecurityNames 只在显式打开 TDX_NET=1 时跑（要真站点）。
// 用途：名称表(0x0450)是涨停列表「名字」列的唯一权威来源，站点/翻页一旦出问题，
// 界面就会出现「有代码没名字」或名字变成行业名，所以留一条能一键复核的探针。
//
//	run:  set TDX_NET=1 && go test ./internal/tdx -run TestProbeSecurityNames -v
func TestProbeSecurityNames(t *testing.T) {
	if os.Getenv("TDX_NET") == "" {
		t.Skip("设 TDX_NET=1 才连真站点")
	}
	c := ConnectBest(nil, 5*time.Second, true, 8)
	if c == nil {
		t.Fatal("没有可用的 7709 站点")
	}
	t.Logf("站点 %s:%d", c.Host, c.Port)
	for _, mkt := range []int{0, 1} {
		t0 := time.Now()
		nm := c.SecurityNames(mkt, 40, 40000)
		t.Logf("market=%d 名称 %d 条 用时 %.2fs 样本：600715=%q 002148=%q 600410=%q 001358=%q",
			mkt, len(nm), time.Since(t0).Seconds(), nm["600715"], nm["002148"], nm["600410"], nm["001358"])
		if len(nm) == 0 {
			t.Errorf("market=%d 名称表为空（0x0450 有问题）", mkt)
		}
	}
}
