package api

// 用例收尾要等**后台协程收手**（2026-12-01 现场抓到的抖动，写进扫尾清单 §4）。
//
// 症状：多包并发跑时偶发
//
//	--- FAIL: TestKnownNonTradeDayStopsAskingSite
//	    testing.go:1619: TempDir RemoveAll cleanup: unlinkat ...: The directory is not empty.
//
// 单独跑六次全绿、单包全跑也全绿 —— 因为**不是判定错**：`kickPool` 把一遍全市场扫描丢到后台，
// 那一遍结束时才写 `zt_pool_scan_state.json`（续扫账本，本轮 §1.3-3 加的落盘）。
// 测试函数返回时协程还在写夹具的 `t.TempDir()`，清理就撞在"目录非空"上。
//
// 治法：夹具注册一个"等它收手"的收尾。`t.Cleanup` 是 LIFO，而 `t.TempDir()` 的清理在
// 夹具开头就注册了 ⇒ 后注册的这个**先跑**，TempDir 删除时已经没有尾巴。
// 生产里这条协程本就该异步（不能拿站点时间换界面卡顿），所以补的是用例纪律，不是产品行为。

import (
	"testing"
	"time"

	"dingpan/internal/engine"
)

// quiesceAsyncWriters 让引擎的后台扫描在测试结束前收手。
// 只等 `Engine.PoolBusy()` 这一条（池扫描/账本落盘）；其余落盘都在 doRound 里同步完成。
func quiesceAsyncWriters(t *testing.T, eng *engine.Engine) {
	t.Helper()
	if eng == nil {
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	t.Cleanup(func() {
		for eng.PoolBusy() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		// 协程自己不再跑，但最后一次 write/rename 可能还在路上：给一点落地余量。
		time.Sleep(40 * time.Millisecond)
		if eng.PoolBusy() {
			t.Errorf("后台全市场扫描 5 秒还没收手（用例之间会互相写夹具目录，别加新的 kick）")
		}
	})
}
