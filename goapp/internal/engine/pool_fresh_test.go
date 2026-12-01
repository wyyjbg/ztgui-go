package engine

// 涨停池的新鲜度（2026-12-01 排「三页要点几秒才出来」时量出来的最大一刀）：
// 周期快照每轮 `PoolBars(wait=true)`，而当日那份 30 分钟就算旧 ⇒
// 每次进程重启都把**整天**重扫一遍（5,593 只日线、实测 47.6 秒，还跟盯盘抢同一把锁）。
// 现在：定盘日的当日池 = 永久复用；盘中过期但**有**旧池 = 先给旧池、后台刷；
// 只有什么都没有的日期才让调用方同步等。

import (
	"testing"
	"time"

	"dingpan/internal/tdx"
)

// ① 收盘之后当日池已经不可能再变：一个日线请求都不该发。
func TestPoolTodayImmutableAfterCloseNoRescan(t *testing.T) {
	m := newTestEngine(t, "20261113") // fixedTime=2026-11-13 15:30 ⇒ 今天=20261113、已过 15:05
	src := newFakeSrc()
	m.Src = src
	old := map[string]*LianbanInfo{"600001": {Code: "600001", Lianban: 3}}
	m.poolCache["20261113"] = old
	m.poolTS["20261113"] = m.now() - 7200 // 两小时前：按老的 30 分钟口径已经"过期"
	got := m.PoolBars(PoolQuery{Dates: []string{"20261113"}, Count: 40, Wait: true})
	if src.calls["bars"] != 0 {
		t.Errorf("收盘后重扫了全市场日线 %d 次（当日池这时候不可能再变）", src.calls["bars"])
	}
	if got["20261113"]["600001"] != old["600001"] {
		t.Errorf("没把缓存那份当日池给出去：%v", got["20261113"])
	}
}

// ② 盘中当日池过期、但有旧值：调用方**不硬等**，先拿旧池（后台那一遍照常跑）。
func TestPoolStaleTodayServesCachedWithoutWaiting(t *testing.T) {
	m := newTestEngine(t, "20261113")
	m.Now = clock(time.Date(2026, 11, 13, 10, 0, 0, 0, time.Local)) // 盘中：当日池不算定盘
	src := newFakeSrc()
	// 假站点会扫出一只连板数=1 的池子：返回的要是它，就说明调用方被同步等到了。
	src.bars["600001"] = []tdx.Bar{
		{D: "20261112", O: 10, H: 10, L: 10, C: 10},
		{D: "20261113", O: 10, H: 11, L: 10, C: 11}}
	m.Src = src
	m.CodeTable = map[string]int{"600001": 1}
	old := map[string]*LianbanInfo{"600001": {Code: "600001", Lianban: 7}}
	m.poolCache["20261113"] = old
	m.poolTS["20261113"] = m.now() - 7200
	got := m.PoolBars(PoolQuery{Dates: []string{"20261113"}, Count: 40, Wait: true})
	if got["20261113"]["600001"] == nil || got["20261113"]["600001"].Lianban != 7 {
		t.Errorf("这一轮应当先吃旧池（连板 7），实际给的是：%v", got["20261113"])
	}
	if m.poolStaleNoted["20261113"] != true {
		t.Errorf("吃旧池这件事没记下来（日志里得看得见，不然现场以为当日数据是新的）")
	}
}

// ③ 什么都没有的日期（历史日缺数）：Wait 语义不能被削掉，照旧同步扫。
func TestPoolMissingDateStillWaits(t *testing.T) {
	m := newTestEngine(t, "20261113")
	src := newFakeSrc()
	src.bars["600001"] = []tdx.Bar{
		{D: "20261111", O: 10, H: 10, L: 10, C: 10},
		{D: "20261112", O: 10, H: 11, L: 10, C: 11}} // 这一天收在涨停价上
	m.Src = src
	m.CodeTable = map[string]int{"600001": 1}
	got := m.PoolBars(PoolQuery{Dates: []string{"20261112"}, Count: 40, Wait: true})
	if src.calls["bars"] == 0 {
		t.Fatal("缺数的历史日没去扫站点（Wait 语义被削掉了）")
	}
	if _, ok := got["20261112"]; !ok {
		t.Fatalf("Wait=true 却没把这一天的池给出来：%v", got)
	}
	if info := got["20261112"]["600001"]; info == nil || info.Lianban < 1 {
		t.Errorf("扫完应当给出一只涨停股，实际：%v", got["20261112"])
	}
}
