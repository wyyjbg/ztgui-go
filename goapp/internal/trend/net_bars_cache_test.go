package trend

// 日K 共享缓存 + 备用连接复用（复盘 §7-B1/B3、§7-C3）：
//   B1：`BlockKline`（100 根）与 `BlockMinute`（12 根定昨收）以前各发各的 110 根；
//   B3：当天过期后只补最近 30 根，而不是整条 110 根重取；
//   C3：换站重试以前**每个 stale 的 code 各拨一批连接**（25 个概念 = 25 次 ConnectBest），
//       现在一次池化：5 分钟内共用一条备用连接，用坏了才丢。

import (
	"strconv"
	"testing"
	"time"

	"dingpan/internal/tdx"
)

// countingClient 记下每次请求的 count，并返回「以 target 结尾、count 根」的合成日K。
type countingClient struct {
	counts []int
	calls  int
}

func (c *countingClient) Bars(market int, code string, category, start, count int, index *bool) ([]tdx.Bar, error) {
	c.calls++
	c.counts = append(c.counts, count)
	if start != 0 {
		return nil, nil
	}
	n := count
	if n > 100 {
		n = 100 // 少给几根，让翻页循环自己停（len(raw) < step）
	}
	out := make([]tdx.Bar, 0, n)
	base, _ := strconv.Atoi(curTarget)
	for i := 0; i < n; i++ {
		d := base - (n - 1 - i)
		out = append(out, tdx.Bar{D: strconv.Itoa(d), O: 10, H: 10, L: 10, C: 10})
	}
	return out, nil
}

func (c *countingClient) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return nil, nil
}
func (c *countingClient) DayBar(market int, code string, date, maxRows int) (*tdx.BarOHLC, error) {
	return nil, nil
}

// curTarget 让合成日K 的末根正好落在请求的目标日（TdxBars 会按 target 截断）。
var curTarget = "20261127"

func resetNetBarsForTest() {
	ResetNetBars()
	ResetBarsDisk() // 落盘那层的种子是进程级的：用例之间必须隔离，否则上一条写的会被这一条吃到
	fallbackMu.Lock()
	fallbackTried = map[string]time.Time{}
	dropFallbackLocked()
	fallbackMu.Unlock()
}

// pinIntradayClock 把「当日已定盘」那把尺（`MinuteClock` → `MinuteSettled`）钉到墙上今天的盘中。
// 不钉就只能看跑测试的那一刻是盘中还是收盘后 —— 15:05 之后「当日 && 末根就是当日」是
// **永久命中**（`netBarsImmutable`），那条路由 `bars_disk_cache_test.go` 单独钉。
func pinIntradayClock(t *testing.T) {
	t.Helper()
	old := MinuteClock
	MinuteClock = func() time.Time { return clockAt(t, "10:30") }
	t.Cleanup(func() { MinuteClock = old })
}

func TestNetBarsSharedByKlineAndMinute(t *testing.T) {
	resetNetBarsForTest()
	curTarget = "20261127"
	cli := &countingClient{}
	big := TdxBars("880711", 100, cli, 1, boolPtr(true), 20261127, 8)
	if len(big) != 100 {
		t.Fatalf("第一次取到 %d 根，希望 100", len(big))
	}
	if cli.calls != 1 {
		t.Errorf("第一次发了 %d 个请求，希望 1", cli.calls)
	}
	small := TdxBars("880711", 12, cli, 1, boolPtr(true), 20261127, 8)
	if cli.calls != 1 {
		t.Errorf("12 根的请求又发了 %d 个请求（应该吃 100 根的缓存尾部）；counts=%v", cli.calls, cli.counts)
	}
	if len(small) != 12 {
		t.Errorf("尾部切片 %d 根，希望 12", len(small))
	}
	if small[len(small)-1].D != big[len(big)-1].D {
		t.Errorf("尾部末根 %d 与长序列末根 %d 不一致", small[len(small)-1].D, big[len(big)-1].D)
	}
}

func TestNetBarsPatchesOnlyTailWhenTodayExpired(t *testing.T) {
	resetNetBarsForTest()
	pinIntradayClock(t) // 盘中：当日那一格还没定盘，过期后必须走「只补尾」而不是永久命中
	today, _ := strconv.Atoi(time.Now().Format("20060102"))
	curTarget = strconv.Itoa(today)
	cli := &countingClient{}
	if got := TdxBars("880715", 100, cli, 1, boolPtr(true), today, 8); len(got) != 100 {
		t.Fatalf("首轮 %d 根", len(got))
	}
	// 让缓存过期（当天 TTL 300 秒）
	netBarsMu.Lock()
	if rec, ok := netBars[netBarsKey("880715", 1, true, today)]; ok {
		rec.at = time.Now().Add(-10 * time.Minute)
		netBars[netBarsKey("880715", 1, true, today)] = rec
	} else {
		netBarsMu.Unlock()
		t.Fatalf("缓存里没有这条")
	}
	netBarsMu.Unlock()

	got := TdxBars("880715", 100, cli, 1, boolPtr(true), today, 8)
	if len(cli.counts) != 2 {
		t.Fatalf("过期后请求次数=%v，希望再来一次", cli.counts)
	}
	if cli.counts[1] != netBarsPatchWin+10 {
		t.Errorf("过期后请求了 %d 根，希望只补尾（%d）", cli.counts[1], netBarsPatchWin+10)
	}
	if len(got) < 100 {
		t.Errorf("补尾后只剩 %d 根，希望合并回 100 根", len(got))
	}
	if barsLastDay(got) != today {
		t.Errorf("补尾后末根=%d，希望 %d", barsLastDay(got), today)
	}
}

func TestFallbackConnPooledAcrossCodes(t *testing.T) {
	resetNetBarsForTest()
	curTarget = "20261127"
	dials, closes := 0, 0
	old := FallbackDial
	defer func() { FallbackDial = old; DropFallbackConn() }()
	fresh := &stubBarsClient{bars: dayBars(20261120, 20261127, 11)}
	FallbackDial = func() (BarsClient, func()) {
		dials++
		return fresh, func() { closes++ }
	}
	// 三个 code 的日K 都只到 20261026（stale）→ 只该拨一条备用连接
	slow := &stubBarsClient{bars: dayBars(20261020, 20261026, 10)}
	for _, code := range []string{"880721", "880722", "880723"} {
		got := TdxBars(code, 100, slow, 1, boolPtr(true), 20261127, 8)
		if len(got) == 0 || barsLastDay(got) != 20261127 {
			t.Errorf("%s 没拿到换站后的日K（末根=%d）", code, barsLastDay(got))
		}
	}
	if dials != 1 {
		t.Errorf("拨了 %d 条备用连接，希望池化成 1 条", dials)
	}
	DropFallbackConn()
	if closes != 1 {
		t.Errorf("DropFallbackConn 没关掉池里的连接（closes=%d）", closes)
	}
	if got := TdxBars("880724", 100, slow, 1, boolPtr(true), 20261127, 8); barsLastDay(got) != 20261127 {
		t.Errorf("释放后应该能再拨一条")
	}
	if dials != 2 {
		t.Errorf("释放后重新拨号次数=%d，希望 2", dials)
	}
}
