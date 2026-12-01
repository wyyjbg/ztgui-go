package uiapp

// 现场（2026-12-01 17:15）：17:15:11 一趟周期取数刚落地，17:15:22（**11 秒后**）
// 界面又发了一趟。「60 秒闸门」写在注释里，但它到底拦没拦，只有把时间线写成用例才看得出来。

import (
	"testing"
	"time"
)

func TestCycleGateHoldsAcrossTabSwitches(t *testing.T) {
	m := newModel(nil, nil)
	base := time.Now()
	// 先让开屏预取跑掉（那一拍是故意的预取，不算闸门失守）
	if p := m.buildPlan(base); !p.cycle {
		t.Fatalf("开屏第一拍没有预取（前置条件不对）")
	}
	m.cycleAt = base
	m.cycleTriedAt = base

	// 在三页之间来回切，每次都在 60 秒闸门内 ⇒ 一次都不许再取。
	for i, label := range []string{tabPhase, tabIdent, tabTemp, tabPhase, tabIdent} {
		at := base.Add(time.Duration(3+i*4) * time.Second) // +3s..+19s
		if !m.setTabByName(label) {
			t.Fatalf("切到 %s 失败（页签表里没有？）", label)
		}
		if p := m.buildPlan(at); p.cycle {
			t.Errorf("切页 +%d 秒就又取一次周期快照（闸门 cycleTTL=60 秒应当拦住）：tab=%s(%d) cycleAt=%s triedAt=%s",
				int(at.Sub(base)/time.Second), label, m.tab,
				m.cycleAt.Format("15:04:05"), m.cycleTriedAt.Format("15:04:05"))
			return
		}
	}
	// 过闸门之后必须放行（别把闸门焊死）。
	m.setTabByName(tabPhase)
	if p := m.buildPlan(base.Add(75 * time.Second)); !p.cycle {
		t.Errorf("75 秒后仍不取（闸门失效）")
	}
}
