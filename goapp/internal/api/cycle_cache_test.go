package api

// 板块指数日K 的两条加速路径（2026-12-01 实测：一轮周期快照 56.9 s，其中
// 板块日K 269 发 = 8.1 s / 约 700 KB，且与盯盘共用同一条会话同一把锁）：
//   ① 落盘 cycle_bars_cache.json，进程重启不再全量重取；
//   ② 有旧序列时只追尾部（当日那根 count=1、跨几天追 12 根），收盘之后 0 请求。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/cycle"
	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// fakeCycleSrc 只答 0x052d 的假会话，顺便记下每次要了几根。
type fakeCycleSrc struct {
	calls     int
	lastCount int
	series    func(count int) []tdx.Bar
}

func (f *fakeCycleSrc) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	f.calls++
	f.lastCount = count
	if f.series == nil {
		return nil, nil
	}
	return f.series(count), nil
}
func (f *fakeCycleSrc) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return nil, nil
}
func (f *fakeCycleSrc) HistoryTicks(market int, code string, date, maxRows int) ([]tdx.Tick, error) {
	return nil, nil
}
func (f *fakeCycleSrc) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) { return nil, nil }

func cycleSrcForTest(t *testing.T, date string) (*EngineSource, *fakeCycleSrc, string) {
	t.Helper()
	dir := t.TempDir()
	f := &fakeCycleSrc{}
	eng := engine.New(engine.Options{Date: date, CacheDir: dir})
	eng.Src = f
	quiesceAsyncWriters(t, eng) // 后台池扫描要在 TempDir 清理前收手（见 async_quiesce_test.go）
	s := &EngineSource{
		opts:   engine.Options{CacheDir: dir, Date: date},
		eng:    eng,
		cli:    &tdx.Client{}, // BlockKline 只判它是不是 nil
		status: map[string]any{}, sig: map[string]string{},
	}
	// 板块宇宙现在是原子指针（跨日会重载，见 EngineSource.universe）：字面量里塞不进去了。
	s.data.Store(&blocks.Data{
		Order:  map[string][]string{"GN": {"测试概念"}},
		Blocks: map[string]map[string]blocks.BlockMeta{"GN": {"测试概念": {Index: "880999"}}},
	})
	return s, f, dir
}

// ① 冷启动：盘上已有到 11-30 的序列 ⇒ 只追尾部几根，不把 85 根重读一遍。
func TestCycleKlineColdStartTailsOnly(t *testing.T) {
	s, f, dir := cycleSrcForTest(t, "20261201")
	old := []cycle.Bar{
		{D: "20261126", O: "10", H: 10, L: "10", C: 10, V: "1", A: 1},
		{D: "20261127", O: "10", H: 11, L: "10", C: 11, V: "1", A: 1},
		{D: "20261130", O: "11", H: 11, L: "11", C: 11, V: "1", A: 1},
	}
	body, err := json.Marshal(cycleBarsFile{
		Saved: time.Now().Add(-time.Hour).Format(time.RFC3339),
		Bars:  map[string][]cycle.Bar{cycleKlineKey("测试概念", 85): old},
	})
	if err != nil {
		t.Fatalf("造缓存失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, cycleBarsCacheFile), body, 0o644); err != nil {
		t.Fatalf("写缓存失败：%v", err)
	}
	f.series = func(count int) []tdx.Bar { // 站点只回最后一根（start=0 就是尾部）
		return []tdx.Bar{{D: "20261201", O: 11, H: 12, L: 11, C: 12, Vol: 1, Amount: 1}}
	}
	w := s.newWiring()
	got := w.BlockKline("测试概念", 85)
	if f.calls != 1 {
		t.Errorf("发了 %d 次请求，要 1 次（只追尾部）", f.calls)
	}
	if f.lastCount >= 85 {
		t.Errorf("还在按整窗口取（count=%d），应该只追几根", f.lastCount)
	}
	if len(got) != 4 || got[len(got)-1].D.String() != "20261201" {
		t.Errorf("拼接结果不对：%d 根，末根 %v", len(got), got)
	}
	// 落盘：下一趟进程就该看见当日那根
	s.saveCycleKline()
	raw, err := os.ReadFile(filepath.Join(dir, cycleBarsCacheFile))
	if err != nil {
		t.Fatalf("读回落盘失败：%v", err)
	}
	var back cycleBarsFile
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("解析落盘失败：%v", err)
	}
	bars := back.Bars[cycleKlineKey("测试概念", 85)]
	if len(bars) != 4 || bars[len(bars)-1].D.String() != "20261201" {
		t.Errorf("落盘里没带上当日那根：%v", bars)
	}
}

// ② 目标日不是墙上今天（复盘/重启到历史日）：旧序列已覆盖 ⇒ 一个请求都不发。
func TestCycleKlineHistoryTargetNeedsNoRequest(t *testing.T) {
	s, f, _ := cycleSrcForTest(t, "20261130")
	s.cycleKline = map[string]cycleKlineRec{cycleKlineKey("测试概念", 85): {
		bars: []cycle.Bar{{D: "20261127"}, {D: "20261130"}}, at: time.Now().Add(-24 * time.Hour)}}
	s.cycleKLoaded = true
	w := s.newWiring()
	if got := w.BlockKline("测试概念", 85); len(got) != 2 {
		t.Errorf("该直接用缓存，实际 %+v", got)
	}
	if f.calls != 0 {
		t.Errorf("历史日还发了 %d 次请求", f.calls)
	}
}

// ③ 追尾部失败（站点超时/没给）：用旧的那份，不能让这一行整段空掉。
func TestCycleKlineTailFailureKeepsStale(t *testing.T) {
	s, f, _ := cycleSrcForTest(t, "20261201")
	s.cycleKline = map[string]cycleKlineRec{cycleKlineKey("测试概念", 85): {
		bars: []cycle.Bar{{D: "20261130", C: 11}, {D: "20261201", C: 12}},
		at:   time.Now().Add(-time.Hour)}} // TTL 已过 ⇒ 会去追
	s.cycleKLoaded = true
	f.series = nil // 站点回空
	w := s.newWiring()
	got := w.BlockKline("测试概念", 85)
	if len(got) != 2 {
		t.Errorf("追失败后应当退回旧序列，实际 %d 根", len(got))
	}
}

// snapLen 快照里某个切面的条数。`cycle.Row` 是强类型切片（不是 []any），
// 所以不能用 mapSlice 那套数 —— 界面上也正是靠 adapt.go 把这类强类型切片接回去的。
func snapLen(v any) int {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return 0
	}
	if k := rv.Kind(); k == reflect.Slice || k == reflect.Array {
		return rv.Len()
	}
	return 0
}

// ⑤ 60 秒内切页签不重取：第二趟直接复用那份（相位/辨识度/温度是同一份快照喂三个页签）。
func TestCycleSnapshotMemoWithinWindow(t *testing.T) {
	s, f, _ := cycleSrcForTest(t, time.Now().Format("20060102"))
	today := time.Now().Format("20060102")
	yesterday := time.Now().AddDate(0, 0, -1).Format("20060102")
	// 假站点：任何代码都回两根（日历 000001、板块 880999 都靠它）
	f.series = func(count int) []tdx.Bar {
		return []tdx.Bar{
			{D: yesterday, O: 10, H: 11, L: 10, C: 11, Vol: 100, Amount: 1000},
			{D: today, O: 11, H: 12, L: 11, C: 12, Vol: 100, Amount: 1000}}
	}
	// 有行情行 ⇒ 这一趟算过辨识度 ⇒ 才允许被复用。走引擎正常入口造一行（`stateOrder` 是
	// 引擎自己的私有账，测试不能直接塞 State）。
	q := &engine.Quote{Code: "600001", Name: "甲股", Mkt: 1, PrevClose: 10, Price: 11,
		Open: 10, High: 11, Low: 10, Qtime: "15:00:00",
		LimitUp: 11, LimitDown: 9, // 直接喂 RoundQuote 时没人替它推涨停价，夹具自己写死
		Bid: [5]engine.PriceVol{{P: 11, V: 1000}}}
	s.eng.RoundQuote(q, 1, false, "")
	if len(s.Rows()) == 0 {
		t.Fatal("夹具没能造出一行行情，memo 这一路的判据（算过辨识度）测不到")
	}
	first := s.cycleSnapshot(20, 0, false)
	n1 := f.calls
	if n1 == 0 {
		t.Fatalf("第一趟一个请求都没发，夹具不对：%v", first["error"])
	}
	second := s.cycleSnapshot(20, 0, false)
	if f.calls != n1 {
		t.Errorf("60 秒内第二趟又发了 %d 个请求（应该复用上一份）", f.calls-n1)
	}
	if n := snapLen(second["rows"]); n == 0 {
		t.Errorf("复用那份没带回相位行：%v", second["error"])
	}
	// memo 过期之后这一趟**照旧重算**（相位/辨识度都重新过一遍），但**不该再打站点**：
	// 板块日K 有内存+落盘缓存，880003 也有进程内 memo（收盘后永久、盘中 300 秒）。
	// 以前这里期望"请求数再涨"，因为 880003 一趟都不省 —— 12-01 全天 32 趟 = 32 个白请求。
	s.mu.Lock()
	s.lastCycleOutAt = time.Now().Add(-2 * time.Minute)
	s.mu.Unlock()
	again := s.cycleSnapshot(20, 0, false)
	if f.calls != n1 {
		t.Errorf("memo 过期后又发了 %d 个站点请求（板块日K 与 880003 都该有缓存）", f.calls-n1)
	}
	if snapLen(again["rows"]) == 0 {
		t.Errorf("过期重算却没带回相位行：%v", again["error"])
	}
}

// **生产形状**：没传 `--date` 时 `opts.Date` 一直是空串（只有"今天不是交易日"才回退填一次），
// 每轮被 roll 的是 `eng.Opts.Date`。快照 memo 早先比对的是 `s.opts.Date` ⇒ 恒为空 ⇒
// 现场 32 趟快照 **0 次复用**（每趟白重算 + 白打一次 880003）。这条用例就是钉那个回归。
func TestCycleSnapshotMemoWithUnpinnedDate(t *testing.T) {
	today := time.Now().Format("20060102")
	yesterday := time.Now().AddDate(0, 0, -1).Format("20060102")
	s, f, _ := cycleSrcForTest(t, "") // opts.Date 空：与生产一致
	s.eng.Opts.Date = today           // 引擎每轮 roll 出来的"当日"（monitor.go 那处）
	f.series = func(count int) []tdx.Bar {
		return []tdx.Bar{
			{D: yesterday, O: 10, H: 11, L: 10, C: 11, Vol: 100, Amount: 1000},
			{D: today, O: 11, H: 12, L: 11, C: 12, Vol: 100, Amount: 1000}}
	}
	q := &engine.Quote{Code: "600001", Name: "甲股", Mkt: 1, PrevClose: 10, Price: 11,
		Open: 10, High: 11, Low: 10, Qtime: "15:00:00",
		LimitUp: 11, LimitDown: 9,
		Bid: [5]engine.PriceVol{{P: 11, V: 1000}}}
	s.eng.RoundQuote(q, 1, false, "")
	first := s.cycleSnapshot(20, 0, false)
	if strOf(first["date"]) != today {
		t.Fatalf("快照日期不是当日（%q）：这一趟测不到 memo 的交易日比对", strOf(first["date"]))
	}
	n1 := f.calls
	if n1 == 0 {
		t.Fatalf("第一趟一个请求都没发，夹具不对")
	}
	s.cycleSnapshot(20, 0, false)
	if f.calls != n1 {
		t.Errorf("没传 --date 时 memo 没复用：又发了 %d 个请求（比对用的是空串的 opts.Date）", f.calls-n1)
	}
}

// ⑥ 纯函数：追几根、按日期怎么拼。
func TestCycleTailPlanAndMerge(t *testing.T) {
	cached := []cycle.Bar{{D: "20261130"}, {D: "20261201"}}
	if n := cycleTailPlan(cached, "20261201", 85); n != 1 {
		t.Errorf("末根就是当日：只该顶掉最后一根，要 1，给 %d", n)
	}
	if n := cycleTailPlan(cached, "20261210", 85); n != 12 {
		t.Errorf("跨了几天：追 12 根兜住长假，要 12，给 %d", n)
	}
	if n := cycleTailPlan(cached, "20261130", 85); n != 0 {
		t.Errorf("目标日比末根还旧（复盘）：不该发请求，给 %d", n)
	}
	if n := cycleTailPlan(nil, "20261201", 85); n != 0 {
		t.Errorf("没有旧序列时交给全量那条路，给 %d", n)
	}
	merged := mergeCycleBars(
		[]cycle.Bar{{D: "20261130", C: 10}, {D: "20261201", C: 11}},
		[]cycle.Bar{{D: "20261201", C: 12}, {D: "20261202", C: 13}})
	if len(merged) != 3 || merged[1].C != 12 || merged[2].D.String() != "20261202" {
		t.Errorf("合并应当按日期去重、后来的覆盖先来的：%+v", merged)
	}
}
