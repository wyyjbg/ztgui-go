package api

// 2026-11-30 复盘 §7-D2 的接线用例：轮次必须成对推进（本源 + 引擎）。
// 当年 Bug 的形状就是「s.round++ 有人加、Engine.RoundNo 没人加」，
// 于是 FillLianban 的「每 N 轮兜底重取日K」保险丝从未跳过（只有测试里手写过 RoundNo）。

import (
	"testing"

	"dingpan/internal/engine"
)

func TestAdvanceRoundKeepsEngineAligned(t *testing.T) {
	s := &EngineSource{status: map[string]any{}, eng: engine.New(engine.DefaultOptions())}
	for i := 1; i <= 12; i++ {
		s.advanceRound()
		if s.round != uint64(i) {
			t.Fatalf("round=%d，want %d", s.round, i)
		}
		if got := s.eng.RoundNo; got != i {
			t.Fatalf("eng.RoundNo=%d，want %d（轮次没对齐 ⇒ 日K 保险丝永远不跳）", got, i)
		}
	}
	if st := s.Status(); st["rounds"] != 12 {
		t.Errorf("status.rounds=%v，want 12（原来恒 0）", st["rounds"])
	}

	// 引擎重建（换站/失败重连）：RoundNo 归零后重新对齐，不会拿旧基准产生假 force。
	eng2 := engine.New(engine.DefaultOptions())
	s.mu.Lock()
	s.eng = eng2
	s.mu.Unlock()
	s.bumpRound()
	if eng2.RoundNo != 12 {
		t.Errorf("新引擎的 RoundNo=%d，want 12", eng2.RoundNo)
	}
	s.advanceRound()
	if eng2.RoundNo != 13 || s.round != 13 {
		t.Errorf("重建后推进不同步：eng=%d src=%d", eng2.RoundNo, s.round)
	}
}
