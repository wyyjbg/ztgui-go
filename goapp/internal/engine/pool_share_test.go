package engine

// 一遍进程两遍全市场（2026-12-01 扫尾清单 §1.3-3）：
// cycle 要 60 个日期（每只 74 根）、promo 只要 `[prev]`（每只 45 根），
// 续扫账本按「日期集字符串」分键 ⇒ 两个请求各扫一遍 5,593 只。
// 现在的规矩：**另一遍已经会把这些天带出来，就不再起第二遍** —— 但只有
// 「日期被覆盖」且「两边根数都够把那天的 N天M板 回看窗装满」时才成立，
// 否则两份结果不保证相同，那就宁可多扫一遍（半份/错口径的分母比空白更坏）。
//
// 断言的是「这一遍有没有被起起来」（`poolLoading` 在 kickPool 里同步置位），
// 不是"发过几个请求"——后台那一遍是 goroutine，数请求会有时序差。

import (
	"testing"

	"dingpan/internal/tdx"
)

func shareEngine(t *testing.T) (*Engine, *fakeSrc) {
	t.Helper()
	m := newTestEngine(t, "20261113") // 今天=20261113（fixedTime 15:30 ⇒ 当日已定盘）
	src := newFakeSrc()
	src.bars["600001"] = []tdx.Bar{
		{D: "20261112", O: 10, H: 10, L: 10, C: 10},
		{D: "20261113", O: 10, H: 11, L: 10, C: 11}}
	m.Src = src
	m.CodeTable = map[string]int{"600001": 1}
	m.Cal = []int{20261020}
	for d := 20261026; d <= 20261113; d++ { // 19 个交易日 ⇒ dist(20261020→20261113)=19
		m.Cal = append(m.Cal, d)
	}
	return m, src
}

// poolKicked 这一遍全市场扫描起起来了没有（kickPool 在派 goroutine **之前**同步置位）。
func poolKicked(m *Engine) bool {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	return m.poolLoading
}

// ① 覆盖 + 回看窗装满 ⇒ 不起第二遍（`prev` 那天，45 根与 74 根都装得下 30 个交易日的窗）。
func TestPoolScanSharedByWiderSweep(t *testing.T) {
	m, src := shareEngine(t)
	m.regPoolInflight(newPoolInflight([]string{"20261110", "20261111", "20261112", "20261113"}, 74))
	got := m.PoolBars(PoolQuery{Dates: []string{"20261112"}, Count: 45}) // promo 那一趟
	if poolKicked(m) {
		t.Errorf("还是起了一遍全市场扫描（另一遍 74 根的已经在扫，这两天它一定带出来）")
	}
	if src.calls["bars"] != 0 {
		t.Errorf("发了 %d 个 0x052d，应当 0 个", src.calls["bars"])
	}
	if _, has := got["20261112"]; has {
		t.Errorf("没扫过却把池子当结论给出去了：%v", got["20261112"])
	}
	if !m.poolShareNoted["20261112"] {
		t.Errorf("省掉第二遍这件事没记账（现场必须分得清「没扫」与「扫过了」）")
	}
}

// ② 回看窗没装满 ⇒ 照样扫：那一天在 45 根里回看不满 30 个交易日，
// 拿 74 根的结果顶替就是改口径（`PoolCount=45` 与 cycle 的 74 都是 Python 口径）。
func TestPoolScanNotSharedWhenWindowUnfilled(t *testing.T) {
	m, _ := shareEngine(t)
	m.regPoolInflight(newPoolInflight([]string{"20261020", "20261113"}, 45))
	m.PoolBars(PoolQuery{Dates: []string{"20261020"}, Count: 45})
	if !poolKicked(m) {
		t.Errorf("回看窗没装满却没扫（dist=4，45 < 4+30+1 ⇒ 两份结果不保证相同，必须自己扫）")
	}
}

// ③ 日历取不到 ⇒ 不省（判不了距离就当不覆盖，宁可多扫一遍）。
func TestPoolScanNoShareWithoutCalendar(t *testing.T) {
	m, _ := shareEngine(t)
	m.Cal = nil
	m.regPoolInflight(newPoolInflight([]string{"20261112", "20261113"}, 74))
	m.PoolBars(PoolQuery{Dates: []string{"20261112"}, Count: 45})
	if !poolKicked(m) {
		t.Errorf("日历都取不到还省掉扫描")
	}
}

// ④ 「日期不在那遍的范围里」不算覆盖。
func TestPoolScanNotSharedWhenDateMissing(t *testing.T) {
	m, _ := shareEngine(t)
	m.regPoolInflight(newPoolInflight([]string{"20261113"}, 74))
	m.PoolBars(PoolQuery{Dates: []string{"20261112"}, Count: 45})
	if !poolKicked(m) {
		t.Errorf("另一遍只扫 20261113，却把 20261112 也算成已覆盖")
	}
}

// ⑤ 扫完登记要销账：否则第二天会以为永远"有人替我扫过了"。
func TestPoolScanInflightClearedAfterSweep(t *testing.T) {
	m, src := shareEngine(t)
	m.PoolBars(PoolQuery{Dates: []string{"20261112"}, Count: 45, Wait: true}) // 同步扫一遍
	m.poolMu.Lock()
	n := len(m.poolInflight)
	m.poolMu.Unlock()
	if n != 0 {
		t.Errorf("扫完了还留着 %d 条在跑登记（下一遍会被误判成已覆盖）", n)
	}
	if src.calls["bars"] == 0 {
		t.Errorf("这一趟本来就该扫，结果一个请求都没发")
	}
}
