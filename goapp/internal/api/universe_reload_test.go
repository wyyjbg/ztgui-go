package api

// 扫尾清单 §1.3-9：板块宇宙以前只有 `boot()` 取一次，长跑进程跨日就永远用旧宇宙
// （新开板块进不了热度/相位，"269 个概念"一整天不动）。
// 现在按目标日期变化重载一次；**同一天内不刷**（换宇宙会改行集，正是 §10.14/§12.5 那批假红的来源）。
// 全程离线：`blocksFetch`/`blocksLoad` 两个注入口，一个站点请求都不发。

import (
	"errors"
	"testing"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/engine"
)

func universeHarness(t *testing.T) (*EngineSource, func()) {
	t.Helper()
	today := time.Now().Format("20060102")
	s, _, dir := cycleSrcForTest(t, today)
	s.eng.Names = engine.NewNameMap() // 换日重载会顺带刷名称表（按日缓存那层）
	s.cli = nil                       // 没有会话 ⇒ fetchSecurityNames 回空 ⇒ 不写盘、不影响本次断言
	loads := 0
	s.blocksFetch = func() (blocks.Files, int) { return blocks.Files{}, 1 }
	s.blocksLoad = func(blocks.Files) (*blocks.Data, error) {
		loads++
		return &blocks.Data{
			Order:  map[string][]string{"GN": {"测试概念", "新概念"}},
			Blocks: map[string]map[string]blocks.BlockMeta{"GN": {"新概念": {Index: "880998"}}},
			Mkt:    map[string]int{"600001": 1},
		}, nil
	}
	return s, func() { _ = dir }
}

// ① 跨日 ⇒ 重载一次；同日再调用不再重载。
func TestUniverseReloadsOnceOnDateChange(t *testing.T) {
	s, done := universeHarness(t)
	defer done()
	old := s.universe()
	s.universeDate = "20261130" // 昨天 boot 的那份

	s.maybeUniverse()
	if s.universe() == old {
		t.Errorf("跨日没换宇宙（还是 boot 那份）")
	}
	if got := s.universe().Order["GN"]; len(got) != 2 {
		t.Errorf("新宇宙没接上：Order[GN]=%v", got)
	}
	if s.universeDate != time.Now().Format("20060102") {
		t.Errorf("重载记账没更新：universeDate=%s", s.universeDate)
	}
	if s.eng.Bl == nil {
		t.Errorf("引擎的板块适配层还指着旧宇宙（热度/相位会读不到新板块）")
	}
	before := s.universe()
	s.maybeUniverse()
	if s.universe() != before {
		t.Errorf("同一天内又刷了一次宇宙（会改行集，正是对拍假红的来源）")
	}
}

// ② 重载失败 ⇒ 沿用旧那份、记账不更新，下一轮还有机会（不能把失败当换好了）。
func TestUniverseReloadFailureKeepsOld(t *testing.T) {
	s, done := universeHarness(t)
	defer done()
	old := s.universe()
	s.universeDate = "20261130"
	s.blocksLoad = func(blocks.Files) (*blocks.Data, error) { return nil, errors.New("站点不给板块文件") }

	s.maybeUniverse()
	if s.universe() != old {
		t.Errorf("重载失败却换了宇宙")
	}
	if s.universeDate != "20261130" {
		t.Errorf("失败也把 universeDate 推进了（下一轮就不会再试）：%s", s.universeDate)
	}
	ok := false
	s.blocksLoad = func(blocks.Files) (*blocks.Data, error) {
		ok = true
		return &blocks.Data{Mkt: map[string]int{"600001": 1}}, nil
	}
	s.maybeUniverse()
	if !ok {
		t.Errorf("下一轮没重试")
	}
}

// ③ 日期没变就一个字节都不动（每轮都会调 maybeUniverse，这里必须便宜）。
func TestUniverseNoReloadSameDate(t *testing.T) {
	s, done := universeHarness(t)
	defer done()
	s.universeDate = time.Now().Format("20060102")
	old := s.universe()
	called := false
	s.blocksFetch = func() (blocks.Files, int) { called = true; return blocks.Files{}, 1 }
	s.maybeUniverse()
	if called || s.universe() != old {
		t.Errorf("同日也去重取了（called=%v）", called)
	}
}
