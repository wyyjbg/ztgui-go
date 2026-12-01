package api

// panes_snapshot.go —— 三个页签的数据「每轮算一次」的挂载点（对应 Python 的 publish()）。
//
// 为什么要快照，而不是让绑定直接读引擎：
//   `Engine` 自己**不是并发安全**的（`internal/engine/monitor.go:111` 的注释），而 `doRound`
//   是在扫描 goroutine 里**不持锁**地改 `State/Events/池缓存`；前端按需拉 Promotion/PromoCurve/
//   HotBlocks 一旦直接调 `eng.PromotionStats()/RowsForOutput()`，就和盯盘循环并发改同一张 map ——
//   这正是以前 `NameMap` 那次 `fatal error: concurrent map read and map write`（不可 recover、
//   整个进程没）的同款形状。
//   Python 那边天然没这个问题：`zt_gui.py:289-317` 每轮 `publish()` 里算好
//   `promo/curve/hot_c/hot_s`，界面只读队列里那份快照。这里做同样的事。
//
// 挂载方式用「注册表」而不是直接调用：各 wire 文件在自己的 init() 里
// `RegisterPanesSnapshot(fn)`，谁没注册就谁不跑，编译期互不牵连（两个同事并行改同一包不会撞符号）。

import (
	"sync"

	"dingpan/internal/engine"
)

type panesSnapshotFn func(s *EngineSource, eng *engine.Engine)

var (
	panesSnapMu  sync.Mutex
	panesSnapFns []panesSnapshotFn
)

// RegisterPanesSnapshot 注册一个「每轮末尾跑一次」的快照函数（幂等由实现方自己保证）。
func RegisterPanesSnapshot(fn panesSnapshotFn) {
	panesSnapMu.Lock()
	panesSnapFns = append(panesSnapFns, fn)
	panesSnapMu.Unlock()
}

// runPanesSnapshots 在 doRound 末尾（**扫描 goroutine 内**，与引擎其它写操作同线程）依次跑快照。
// 任何一个快照函数 panic 都不能把盯盘循环带走 —— 这里兜住并记日志。
func (s *EngineSource) runPanesSnapshots(eng *engine.Engine) {
	if eng == nil {
		return
	}
	panesSnapMu.Lock()
	fns := append([]panesSnapshotFn(nil), panesSnapFns...)
	panesSnapMu.Unlock()
	for _, fn := range fns {
		func() {
			defer func() {
				if r := recover(); r != nil {
					s.logf("页签快照失败（不影响盯盘）：%v", r)
				}
			}()
			fn(s, eng)
		}()
	}
}
