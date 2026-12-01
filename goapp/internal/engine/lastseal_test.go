package engine

import (
	"testing"

	"dingpan/internal/tdx"
)

// 末封（last_seal）的口径（**有意偏离 Python**）：
//   ① 当天没开过板 → 首封就是末封；
//   ② 开过板 → 最后一次封板动作的时刻（逐笔段优先，其次当日分时）；
//   ③ 只有「从来没封住过」（首封 `-` 且此刻不封着）才留空 `-`。
//      （2026-11-28 那条「开过板没回封就留空」已被 2026-12-01 用户重定义取代。）

func sealedRow() *Row {
	return &Row{
		Code: "600010", Name: "甲股", Market: "SH", Mkt: 1, Status: "sealed",
		Price: 11.0, LimitUp: 11.0, PrevClose: 10.0,
		FirstTouch: "09:31:00", FirstSeal: "09:31:00", LastSeal: "14:57:00", // 旧口径的 poll 值，应被改写
	}
}

// ③ 只有「从来没封过」才留空；开过板没回封（fall）照样有末封 = 最后一次封板。
func TestLastSealOnlyBlankWhenNeverSealed(t *testing.T) {
	m := newTestEngine(t, "20261127")
	// 触板未封：首封是 '-'，现在也不封 → 没有「最后一次封板」可说，留空。
	r := sealedRow()
	r.Status, r.FirstSeal, r.FirstTouch = "touch", "-", "09:40:00"
	r.OpenTimes, r.TickOpens = 0, 0
	if got := m.lastSealOf(r); got != "-" {
		t.Errorf("从来没封住过的行应为 '-'，得 %q", got)
	}
	// 炸板没回封：封过（首封 09:31），后来开板再没回封 → 末封 = 那一次封板 = 首封。
	f := sealedRow()
	f.Status = "fall"
	f.OpenTimes, f.TickOpens = 2, 2
	f.Segs = nil
	if got := m.lastSealOf(f); got != "09:31:00" {
		t.Errorf("开过板没回封：末封应=最后一次封板（这里就是首封）09:31:00，得 %q", got)
	}
	if n := m.DeriveLastSeals([]*Row{sealedRow()}); n < 1 {
		t.Errorf("DeriveLastSeals 应当报告改动行数，got %d", n)
	}
}

// ② 开过板、一直没回封（fall）：按当日分时就该说出最后一次封板那一刻。
func TestLastSealFallFromMinuteSeries(t *testing.T) {
	src := newFakeSrc()
	pts := []tdx.MinutePoint{}
	add := func(hh, mm int, at bool) {
		p := 10.9
		if at {
			p = 11.0
		}
		pts = append(pts, tdx.MinutePoint{Time: itoa2(hh) + ":" + itoa2(mm), Price: p, Vol: 1})
	}
	for i := 30; i <= 59; i++ {
		add(9, i, false) // 开盘后一直没封
	}
	for i := 0; i <= 29; i++ {
		add(10, i, false)
	}
	for i := 30; i <= 44; i++ {
		add(10, i, true) // 10:30-10:44 封着
	}
	for i := 45; i <= 59; i++ {
		add(10, i, false) // 10:45 开板，之后再没回封
	}
	for i := 0; i <= 59; i++ {
		add(11, i, false)
	}
	src.mins["600010"] = pts
	m := newTestEngine(t, "20261127")
	m.Src = src
	r := sealedRow()
	r.Status = "fall"
	r.OpenTimes, r.TickOpens = 1, 1
	r.Segs = nil
	if got := m.lastSealOf(r); got != "10:30:00" {
		t.Errorf("炸板没回封：末封应=最后一次封板起点 10:30:00，得 %q", got)
	}
}

// 状态机每轮会把 `last_seal` 覆盖成轮询时刻（monitor.go:497，Python 老口径）。
// memo 命中时**必须把结论写回行上**，否则界面看到的就是「刚才那一轮的时刻」，每轮跟着跳 ——
// 2026-12-01 用户报「末封的逻辑不对」就是这个形状。写回不该再打一次 0x0fb4。
func TestLastSealSurvivesPollClobber(t *testing.T) {
	src := newFakeSrc()
	pts := []tdx.MinutePoint{}
	for i := 30; i <= 59; i++ {
		pts = append(pts, tdx.MinutePoint{Time: "09:" + itoa2(i), Price: 10.9, Vol: 1})
	}
	for i := 0; i <= 29; i++ {
		pts = append(pts, tdx.MinutePoint{Time: "10:" + itoa2(i), Price: 10.9, Vol: 1})
	}
	for i := 30; i <= 44; i++ {
		pts = append(pts, tdx.MinutePoint{Time: "10:" + itoa2(i), Price: 11.0, Vol: 1})
	}
	for i := 45; i <= 59; i++ {
		pts = append(pts, tdx.MinutePoint{Time: "10:" + itoa2(i), Price: 10.9, Vol: 1})
	}
	src.mins["600010"] = pts
	m := newTestEngine(t, "20261127")
	m.Src = src
	r := sealedRow()
	r.OpenTimes, r.TickOpens = 1, 1
	r.Segs = nil

	if n := m.DeriveLastSeals([]*Row{r}); n != 1 {
		t.Fatalf("第一次应当改写（改动 %d 行）", n)
	}
	if r.LastSeal != "10:30:00" {
		t.Fatalf("第一次推导应得 10:30:00，得 %q", r.LastSeal)
	}
	firstCalls := src.calls["minute"]

	// 模拟下一轮：状态机把末封覆盖成轮询时刻，输入指纹没变。
	r.LastSeal = "13:41:07"
	if n := m.DeriveLastSeals([]*Row{r}); n != 1 {
		t.Errorf("memo 命中也要把结论写回（改动数应为 1），得 %d", n)
	}
	if r.LastSeal != "10:30:00" {
		t.Errorf("末封又被 poll 顶掉了：%q", r.LastSeal)
	}
	if src.calls["minute"] != firstCalls {
		t.Errorf("写回结论不该再打一次分时：请求从 %d 涨到 %d", firstCalls, src.calls["minute"])
	}
}

// 当天没开过板 → 首封即末封（不看逐笔段/分时）。
func TestLastSealNoOpenMeansFirstSeal(t *testing.T) {
	m := newTestEngine(t, "20261127")
	r := sealedRow()
	r.OpenTimes, r.TickOpens = 0, 0
	r.FirstSeal = "09:31:00"
	if got := m.lastSealOf(r); got != "09:31:00" {
		t.Errorf("没开过板：末封应=首封 09:31:00，得 %q", got)
	}
}

// 逐笔段优先：最后一段的起点就是「最后一次封板」。
func TestLastSealFromTicksSegments(t *testing.T) {
	m := newTestEngine(t, "20261127")
	r := sealedRow()
	r.OpenTimes, r.TickOpens = 1, 1
	r.Segs = []LimitSeg{{A: "09:31", B: "10:02", N: 40}, {A: "10:15", B: "14:59", N: 90}}
	if got := m.lastSealOf(r); got != "10:15:00" {
		t.Errorf("两段（开过一次板又回封）：末封应=10:15:00，得 %q", got)
	}
	// 只有一段 = 从首封连续封到收盘 → 仍按首封
	r2 := sealedRow()
	r2.OpenTimes, r2.TickOpens = 0, 1
	r2.Segs = []LimitSeg{{A: "09:31", B: "14:59", N: 200}}
	if got := m.lastSealOf(r2); got != "09:31:00" {
		t.Errorf("单段：末封应=首封 09:31:00，得 %q", got)
	}
}

// 没有逐笔段时用当日分时：从后往前找最后一个「站在涨停价上」的连续段的起点。
func TestLastSealFromMinuteSeries(t *testing.T) {
	src := newFakeSrc()
	pts := []tdx.MinutePoint{} // 13:20-13:35 站住；13:36-14:01 破；14:02 起回封到 14:59
	add := func(hh, mmi int, at bool) {
		p := 10.9
		if at {
			p = 11.0
		}
		pts = append(pts, tdx.MinutePoint{Time: itoa2(hh) + ":" + itoa2(mmi), Price: p, Vol: 1})
	}
	for i := 20; i <= 35; i++ {
		add(13, i, true)
	}
	for i := 36; i <= 59; i++ {
		add(13, i, false)
	}
	for i := 0; i <= 1; i++ {
		add(14, i, false)
	}
	for i := 2; i <= 59; i++ {
		add(14, i, true)
	}
	src.mins["600010"] = pts
	m := newTestEngine(t, "20261127")
	m.Src = src
	r := sealedRow()
	r.OpenTimes, r.TickOpens = 1, 1 // 开过板，且现在又封着
	r.Segs = nil
	if got := m.lastSealOf(r); got != "14:02:00" {
		t.Errorf("按分时：末封应=回封起点 14:02:00，得 %q", got)
	}
}

// 分时也拿不到（收盘后接口空）→ 宁可退回首封，也不留一个被 poll 污染的旧值。
func TestLastSealFallbackWhenNoMinutes(t *testing.T) {
	m := newTestEngine(t, "20261127")
	m.Src = newFakeSrc() // mins 为空
	r := sealedRow()
	r.OpenTimes, r.TickOpens = 2, 2
	r.Segs = nil
	if got := m.lastSealOf(r); got != "09:31:00" {
		t.Errorf("无段无分时：末封应兜回首封 09:31:00，得 %q", got)
	}
	r.FirstSeal = "-"
	if got := m.lastSealOf(r); got != "-" {
		t.Errorf("连首封都没有：应给 '-'，得 %q", got)
	}
}

// itoa2 两位补零（测试造分时标签用）。
func itoa2(v int) string {
	if v < 10 {
		return "0" + itoa(v)
	}
	return itoa(v)
}
