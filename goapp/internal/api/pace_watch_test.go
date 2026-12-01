package api

// 时段闸门与盯盘清单瘦身（复盘 §7-A1/A2）+ 概念日K 跨快照缓存的 TTL 规则（§7-B5）。

import (
	"testing"
	"time"

	"dingpan/internal/cycle"
	"dingpan/internal/engine"
)

func TestKeepTrackedPrunesHistoryFalls(t *testing.T) {
	cases := []struct {
		name string
		row  *engine.Row
		want bool
	}{
		{"仍封着", &engine.Row{Status: "sealed", FirstTouch: "09:31:00"}, true},
		{"还触着", &engine.Row{Status: "touch"}, true},
		{"炸板但摸过板", &engine.Row{Status: "fall", FirstTouch: "10:02:00", FirstSeal: "10:02:00"}, true},
		{"开过板", &engine.Row{Status: "fall", OpenTimes: 2}, true},
		{"逐笔开过板", &engine.Row{Status: "fall", TickOpens: 1}, true},
		{"有逐笔段", &engine.Row{Status: "fall", Segs: []engine.LimitSeg{{A: "09:40", B: "10:00"}}}, true},
		{"涨过 5% 但从没碰板", &engine.Row{Status: "fall", FirstTouch: "-", FirstSeal: "-"}, false},
		{"空行", nil, false},
	}
	for _, c := range cases {
		if got := keepTracked(c.row); got != c.want {
			t.Errorf("%s: keepTracked=%v，希望 %v", c.name, got, c.want)
		}
	}
}

func newPaceSource(t *testing.T, at time.Time, cal []int) *EngineSource {
	t.Helper()
	o := EngineOptions()
	o.CacheDir = t.TempDir()
	s := &EngineSource{cfg: Config{Mode: "off"}, opts: o} // 不 boot：只验时段判断
	s.nowOverride = func() time.Time { return at }
	if cal != nil {
		eng := engine.New(EngineOptions())
		eng.Cal = cal
		s.mu.Lock()
		s.eng = eng
		s.mu.Unlock()
	}
	return s
}

func TestPaceNowBySession(t *testing.T) {
	// 周六（休市）：日历里也没有 20261128 → 降速
	sat := newPaceSource(t, time.Date(2026, 11, 28, 23, 0, 0, 0, time.Local), []int{20261125, 20261126, 20261127})
	if p := sat.paceNow(); p.note != "休市" || p.idle != 60*time.Second || p.candEvery != 10*time.Minute {
		t.Errorf("周六：%+v，希望 休市/60s/10min", p)
	}

	// 交易日盘中（周三 10:30，日历里有这天）：照配置，不降速
	noon := newPaceSource(t, time.Date(2026, 11, 25, 10, 30, 0, 0, time.Local), []int{20261124, 20261125})
	if p := noon.paceNow(); p.note != "" || p.idle != 0 || p.candEvery != 0 {
		t.Errorf("盘中：%+v，希望不降速", p)
	}

	// 交易日但日历里没有那天（节假日）→ 也降速
	holiday := newPaceSource(t, time.Date(2026, 11, 25, 10, 30, 0, 0, time.Local), []int{20261124, 20261126})
	if p := holiday.paceNow(); p.note != "休市" {
		t.Errorf("节假日：%+v，希望 休市", p)
	}

	// 午休 / 盘后
	lunch := newPaceSource(t, time.Date(2026, 11, 25, 12, 0, 0, 0, time.Local), []int{20261124, 20261125})
	if p := lunch.paceNow(); p.note != "午休" || p.idle != 30*time.Second {
		t.Errorf("午休：%+v", p)
	}
	after := newPaceSource(t, time.Date(2026, 11, 25, 16, 0, 0, 0, time.Local), []int{20261124, 20261125})
	if p := after.paceNow(); p.note != "盘后" || p.idle != 60*time.Second || p.candEvery != 10*time.Minute {
		t.Errorf("盘后：%+v", p)
	}

	// 日历还没取到：宁可不降速（别把盯盘冻住）
	nocal := newPaceSource(t, time.Date(2026, 11, 25, 10, 30, 0, 0, time.Local), []int{})
	if p := nocal.paceNow(); p.note != "" {
		t.Errorf("日历为空时：%+v，希望不降速", p)
	}
}

func TestPaceNowKeepsCadenceForReplay(t *testing.T) {
	// 用户显式 --date 20261127：主动要数据，不降速
	s := newPaceSource(t, time.Date(2026, 11, 28, 23, 0, 0, 0, time.Local), []int{20261125, 20261126, 20261127})
	s.datePinned = true
	s.opts.Date = "20261127"
	if p := s.paceNow(); p.note != "" {
		t.Errorf("复盘历史日：%+v，希望不降速", p)
	}

	// 没给 --date：boot 会自动把日期对齐到最近交易日，这**仍然算休市**，必须降速
	// （现场就是周六夜里 2.9 秒一轮 × 49 个五档请求）。
	s2 := newPaceSource(t, time.Date(2026, 11, 28, 23, 0, 0, 0, time.Local), []int{20261125, 20261126, 20261127})
	s2.opts.Date = "20261127" // 自动对齐后的结果
	if p := s2.paceNow(); p.note != "休市" || p.idle != 60*time.Second {
		t.Errorf("自动对齐到最近交易日却没降速：%+v", p)
	}
}

func TestCycleKlineCacheTTLRules(t *testing.T) {
	o := EngineOptions()
	o.CacheDir = t.TempDir()
	s := &EngineSource{cfg: Config{Mode: "off"}, opts: o}
	past := []cycle.Bar{{D: jsonNum("20261111")}, {D: jsonNum("20261112")}, {D: jsonNum("20261113")}}
	s.cycleKlinePut("新能源车|85", past)
	// 手工把时间推旧，模拟「上一轮快照留下的」
	s.cycleKMu.Lock()
	rec := s.cycleKline["新能源车|85"]
	rec.at = time.Now().Add(-time.Hour)
	s.cycleKline["新能源车|85"] = rec
	s.cycleKMu.Unlock()

	if bars, fresh := s.cycleKlineGet("新能源车|85", "20261113"); !fresh || len(bars) != 3 {
		t.Errorf("历史日（末根已到目标日）应永久复用：fresh=%v bars=%d", fresh, len(bars))
	}
	if _, fresh := s.cycleKlineGet("新能源车|85", time.Now().Format("20060102")); fresh {
		t.Errorf("目标日是今天且缓存一小时前，应该判定为过期")
	}
	if _, fresh := s.cycleKlineGet("没有这个概念|85", "20261113"); fresh {
		t.Errorf("没有缓存时也报 fresh")
	}
	s.ResetCycleKline()
	if _, fresh := s.cycleKlineGet("新能源车|85", "20261113"); fresh {
		t.Errorf("ResetCycleKline 没清干净")
	}
}
