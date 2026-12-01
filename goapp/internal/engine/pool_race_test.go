package engine

// ---------------------------------------------------------------------------
// pool_race_test.go —— 后台那一遍**真发布**时，盯盘循环同时在读（2026-12-01）
//
// 现场：改完并行+续扫之后，界面进程跑到中途悄无声息地没了（日志没有退出行、没有 panic）。
// 形状就是 `fatal error: concurrent map read and map write`：
//   - `PoolBars(Wait=false)` 把全市场日线扫描丢到后台 goroutine，扫完那一遍写 poolCache；
//   - 盯盘循环每轮（`YesterdayPool` → `PoolBars`）都读 poolCache/poolTS/poolDead。
// 以前后台那一遍**从来没扫完过**（partial 一律丢掉），这条写实际上没发生过，所以没人撞上；
// 一旦并行+续扫真把池子贴出来，就是当场 fatal。跑 `-race` 时这条用例会红；
// 不加 -race 它至少保证不死锁（锁的取放都在同一处）。
// ---------------------------------------------------------------------------

import (
	"testing"
	"time"
)

func TestPoolPublishDoesNotRaceTheLoop(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	m.Opts.CacheDir = t.TempDir()       // 落盘那份不许溅到仓库里
	src := newSlowSrc(time.Millisecond) // 200 只 × 1ms ≈ 0.2 秒：够循环读好几轮
	m.Src = src
	m.Opts.PoolWall = 30 // 一遍扫得完 ⇒ 会真发布（这才是会撞车的那一步）
	m.CodeTable = map[string]int{}
	for _, p := range poolCodes(200) {
		m.CodeTable[p.Code] = p.Mkt // runPool 从这里取要扫的那一 universe
	}

	done := make(chan struct{})
	go func() {
		// 直接开扫描这一侧（跳过 PoolBars 的闸门，专门测「发布 vs 读」这一对）。
		m.runPool([]string{"20261112"}, PoolQuery{})
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	reads := 0
	for time.Now().Before(deadline) {
		select {
		case <-done:
			time.Sleep(2 * time.Millisecond)
			reads++
			continue
		default:
		}
		m.PoolBars(PoolQuery{Dates: []string{"20261112"}}) // 读 poolCache/poolTS/poolDead
		_ = m.PoolCache()
		_, _ = m.PoolMetaFor("20261112")
		_ = m.DeadPoolDates()
		_ = m.savePoolCache() // 遍历那份缓存落盘（也要在锁内）
		reads++
	}
	<-done
	if reads < 5 {
		t.Fatalf("读得太少（%d 次），这条测试就没意义", reads)
	}
	if got := len(m.PoolCache()["20261112"]); got == 0 {
		t.Errorf("后台那一遍应当把池子发布出来，读到 0 只")
	}
}
