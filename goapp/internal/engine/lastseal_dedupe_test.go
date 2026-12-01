package engine

// 末封的重复取数（复盘 §7-B2）：以前盘中每轮都对「开过板仍封着、且没有逐笔段」的行各发一个
// 0x0fb4（分时 TTL 5 秒 < 轮周期 ≈2.9 秒 ⇒ 几乎每轮都发）。现在按输入指纹去重：
// 日期/状态/首封/开板次数/逐笔段/涨停价 没变 → 不重算，也不打网络。

import (
	"testing"

	"dingpan/internal/tdx"
)

func TestDeriveLastSealsSkipsUnchangedRows(t *testing.T) {
	m := newTestEngine(t, "20261127")
	src := newFakeSrc()
	src.mins["000100"] = []tdx.MinutePoint{
		{Time: "09:31", Price: 11.00, Vol: 100},
		{Time: "10:02", Price: 10.90, Vol: 60},
		{Time: "10:05", Price: 11.00, Vol: 80},
	}
	m.Src = src

	newRow := func() *Row {
		return &Row{Code: "000100", Name: "甲股", Market: "SZ", Status: "sealed",
			LimitUp: 11.00, FirstSeal: "09:31:00", OpenTimes: 1, TickOpens: 0}
	}

	r1 := newRow()
	m.DeriveLastSeals([]*Row{r1})
	calls1 := src.calls["minute"]
	rec1 := m.lastSealMem["000100"]
	if calls1 == 0 {
		t.Fatalf("首轮就该取一次分时（这条行走的是分时分支）")
	}
	if r1.LastSeal != "10:05:00" {
		t.Errorf("末封=%q，希望 10:05:00（最后一个站在涨停价上的段的起点）", r1.LastSeal)
	}

	// 输入完全没变：不该再打网络，也不该刷新结论时间
	r2 := newRow()
	m.DeriveLastSeals([]*Row{r2})
	if src.calls["minute"] != calls1 {
		t.Errorf("输入没变却又取了分时（calls %d → %d）", calls1, src.calls["minute"])
	}
	if m.lastSealMem["000100"].at != rec1.at {
		t.Errorf("输入没变却重算了一遍（缓存时间被刷新）")
	}

	// 输入变了（多了一段逐笔封板段）：必须重算，结论应改到最后那段的起点
	r3 := newRow()
	r3.Segs = []LimitSeg{{A: "09:31:00", B: "10:02:00", N: 1}, {A: "10:05:00", B: "13:10:00", N: 1},
		{A: "14:35:00", B: "15:00:00", N: 1}}
	m.DeriveLastSeals([]*Row{r3})
	if m.lastSealMem["000100"].sig == rec1.sig {
		t.Errorf("输入变了但指纹没变：%q", rec1.sig)
	}
	if r3.LastSeal != "14:35:00" {
		t.Errorf("没重算：末封=%q，希望 14:35:00（最后一段的起点）", r3.LastSeal)
	}

	// 状态不是 sealed（炸板没回封）：**也要给末封** = 最后一次封板的时间（2026-12-01 用户重定义，
	// 取代 2026-11-28 的「留空」）。状态在指纹里，所以这条会重算，不会沿用 sealed 那份。
	r4 := newRow()
	r4.Status = "fall"
	m.DeriveLastSeals([]*Row{r4})
	if r4.LastSeal != "10:05:00" {
		t.Errorf("炸板未回封的末封=%q，希望 10:05:00（最后一次封板的时刻）", r4.LastSeal)
	}
}
