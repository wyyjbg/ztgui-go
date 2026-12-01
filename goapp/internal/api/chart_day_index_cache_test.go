package api

// chart_day_index_cache_test.go —— `ChartDay` 的 88 前缀（板块/指数日K）那层进程内缓存
// （docs/扫尾清单.md §1.3-4）。四条钉子：
//   ① 命中/未命中、count 与市场号进键、盘中 TTL 过就重取；
//   ② 已定盘（当日过了 15:05 且末根就是当日）→ **0 请求**；末根没追平当日、或还在
//      15:00–15:05 尾段 → 不许冻结；
//   ③ 取失败 / 回空不写缓存，也不吞掉旧值（调用点照旧回落 eng.BarsFor）；
//   ④ 解包口径与改前那个循环逐字段相同（9 个键、d 是字符串、带 up/down）。

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// fakeIndexChartSrc 只答 0x052d 的假会话，记下每次要了几根。
type fakeIndexChartSrc struct {
	calls   int
	counts  []int
	markets []int
	err     error
	series  func(market int, code string, count int) []tdx.Bar
}

func (f *fakeIndexChartSrc) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	f.calls++
	f.counts = append(f.counts, count)
	f.markets = append(f.markets, market)
	if f.err != nil {
		return nil, f.err
	}
	if f.series == nil {
		return nil, nil
	}
	return f.series(market, code, count), nil
}
func (f *fakeIndexChartSrc) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return nil, nil
}
func (f *fakeIndexChartSrc) HistoryTicks(market int, code string, date, maxRows int) ([]tdx.Tick, error) {
	return nil, nil
}
func (f *fakeIndexChartSrc) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) { return nil, nil }

// indexChartFakeNow 把「现在」钉在指定钟点（同一天的某个 HH:MM），日期仍取墙上今天 ⇒
// 界面上的 today 与判据里的 today 不会分叉。
func indexChartFakeNow(hm string) time.Time {
	v, err := time.ParseInLocation("20060102 15:04", time.Now().Format("20060102")+" "+hm, time.Local)
	if err != nil {
		panic(err)
	}
	return v
}

// indexChartHarness 一个只接了假会话的 EngineSource + 假站点；nowOverride 让钟点可控。
func indexChartHarness(t *testing.T, at time.Time) (*EngineSource, *fakeIndexChartSrc, string) {
	t.Helper()
	dir := t.TempDir()
	f := &fakeIndexChartSrc{}
	eng := engine.New(engine.Options{CacheDir: dir})
	eng.Src = f
	s := &EngineSource{
		opts:   engine.Options{CacheDir: dir, PoolCount: 45},
		eng:    eng,
		status: map[string]any{}, sig: map[string]string{},
	}
	s.nowOverride = func() time.Time { return at }
	ResetChartDayIndexCache() // 这层是包级的，用例之间必须隔离
	return s, f, dir
}

// tailSeries 末根 = base 那天、往前共 n 根（够不到就当连续日，测请求次数不需要真交易日历）。
func tailSeries(base time.Time, n int) []tdx.Bar {
	out := make([]tdx.Bar, 0, n)
	for i := n - 1; i >= 0; i-- {
		d := base.AddDate(0, 0, -i).Format("20060102")
		out = append(out, tdx.Bar{D: d, O: 1000 + float64(i), H: 1010, L: 990, C: 1005,
			Vol: 1234.5, Amount: 6.78e8, Up: int64(100 + i), Down: int64(200 + i)})
	}
	return out
}

// expireChartIndexEntry 把某条缓存的取数时刻拨旧（不冻时钟没法测 TTL 过期）。
func expireChartIndexEntry(market int, code string, count int, at time.Time) {
	k := chartIndexKey(market, code, count)
	chartIdxMu.Lock()
	if rec, ok := chartIdxMap[k]; ok {
		rec.at = at
		chartIdxMap[k] = rec
	}
	chartIdxMu.Unlock()
}

func TestChartDayIndexCacheHitMissAndCountKey(t *testing.T) {
	now := indexChartFakeNow("10:30") // 盘中：未定盘
	s, f, dir := indexChartHarness(t, now)
	f.series = func(market int, code string, count int) []tdx.Bar {
		return tailSeries(now, count)
	}

	out, ok := s.chartDayIndexBars(1, "880999", 100)
	if !ok || len(out) != 100 {
		t.Fatalf("第一次就该取到 100 根，得 ok=%v n=%d", ok, len(out))
	}
	if f.calls != 1 || f.counts[0] != 100 {
		t.Fatalf("冷缓存应当发一个 count=100 的请求，calls=%d counts=%v", f.calls, f.counts)
	}
	// 命中：同一键不再发请求
	if out2, ok2 := s.chartDayIndexBars(1, "880999", 100); !ok2 || len(out2) != 100 {
		t.Fatalf("第二次应当命中：%v", ok2)
	}
	if f.calls != 1 {
		t.Errorf("盘中 300 秒内没命中：又发了 %d 个请求", f.calls-1)
	}
	// count 进键：界面「回看」换根数必须重取
	if _, ok := s.chartDayIndexBars(1, "880999", 120); !ok {
		t.Fatalf("count=120 应当重新取到")
	}
	if f.calls != 2 || f.counts[1] != 120 {
		t.Errorf("count 没进键：calls=%d counts=%v", f.calls, f.counts)
	}
	// market 进键（88 在沪深两侧不是一回事，这条路不落盘所以可以带市场号）
	if _, ok := s.chartDayIndexBars(0, "880999", 100); !ok {
		t.Fatalf("market=0 应当重新取到")
	}
	if f.calls != 3 || f.markets[2] != 0 {
		t.Errorf("market 没进键：calls=%d markets=%v", f.calls, f.markets)
	}
	// code 进键
	if _, ok := s.chartDayIndexBars(1, "880998", 100); !ok {
		t.Fatalf("换个代码应当重新取到")
	}
	if f.calls != 4 {
		t.Errorf("code 没进键：calls=%d", f.calls)
	}
	// 盘中 TTL 过了要重取（不能因为「有缓存」就一直旧着）
	expireChartIndexEntry(1, "880999", 100, now.Add(-10*time.Minute))
	if _, ok := s.chartDayIndexBars(1, "880999", 100); !ok {
		t.Fatalf("过期后应当重取")
	}
	if f.calls != 5 {
		t.Errorf("盘中 TTL 过了没重取：calls=%d", f.calls)
	}
	// 非 88 前缀不接这条路（个股走 eng.BarsFor 那层，本来就有缓存）
	if _, ok := s.chartDayIndexBars(1, "600519", 100); ok {
		t.Errorf("600519 不该走 88 这条路")
	}
	if f.calls != 5 {
		t.Errorf("非 88 代码还打了站点：calls=%d", f.calls)
	}
	// **不许落盘**：`bars_cache_<date>.json` 的键故意不带市场号、要与 Python 互读，
	// 88 指数绝不能混进去（扫尾清单 §7-4）。这层只有内存，缓存目录里应该一个文件都没多。
	if files, err := filepath.Glob(filepath.Join(dir, "*.json")); err == nil && len(files) > 0 {
		t.Errorf("这条路写了盘上文件（%v）——本次只做进程内缓存", files)
	}
}

func TestChartDayIndexPermanentAfterClose(t *testing.T) {
	// ① 收盘后、末根就是当日 → 永久命中，TTL 拨旧也不重取
	now := indexChartFakeNow("15:30")
	s, f, _ := indexChartHarness(t, now)
	f.series = func(market int, code string, count int) []tdx.Bar { return tailSeries(now, count) }
	if _, ok := s.chartDayIndexBars(1, "880901", 100); !ok {
		t.Fatalf("第一次没取到")
	}
	if f.calls != 1 {
		t.Fatalf("第一次应当发一个请求，calls=%d", f.calls)
	}
	for i := 0; i < 20; i++ { // 界面上连点 20 次（>10 分钟）
		if out, ok := s.chartDayIndexBars(1, "880901", 100); !ok || len(out) != 100 {
			t.Fatalf("收盘后第 %d 次没命中", i)
		}
	}
	if f.calls != 1 {
		t.Errorf("收盘后不降级：又发了 %d 个 0x052d（要 0）", f.calls-1)
	}
	expireChartIndexEntry(1, "880901", 100, now.Add(-6*time.Hour))
	if _, ok := s.chartDayIndexBars(1, "880901", 100); !ok {
		t.Fatalf("永久档返回 false 不对")
	}
	if f.calls != 1 {
		t.Errorf("已定盘还按 TTL 重取（calls=%d，要 1）", f.calls)
	}

	// ② 末根还没追平当日（站点当日那根没落下来）→ 不许冻结
	nowB := indexChartFakeNow("15:30")
	sb, fb, _ := indexChartHarness(t, nowB)
	yester := nowB.AddDate(0, 0, -1)
	fb.series = func(market int, code string, count int) []tdx.Bar { return tailSeries(yester, count) }
	if _, ok := sb.chartDayIndexBars(1, "880902", 100); !ok {
		t.Fatalf("第一次没取到")
	}
	expireChartIndexEntry(1, "880902", 100, nowB.Add(-6*time.Hour))
	if _, ok := sb.chartDayIndexBars(1, "880902", 100); !ok {
		t.Fatalf("末根不是当日时该按 TTL 再试")
	}
	if fb.calls != 2 {
		t.Errorf("缺当日那根就冻结了：calls=%d，要 2（宁可在休市日每 300 秒再问一次）", fb.calls)
	}

	// ③ 15:00–15:05 收盘竞价尾段不算定盘（与 poolImmutable 同一条线）
	nowC := indexChartFakeNow("15:02")
	sc, fc, _ := indexChartHarness(t, nowC)
	sc.opts.PoolCount = 45
	fc.series = func(market int, code string, count int) []tdx.Bar { return tailSeries(nowC, count) }
	if _, ok := sc.chartDayIndexBars(1, "880903", 100); !ok {
		t.Fatalf("第一次没取到")
	}
	expireChartIndexEntry(1, "880903", 100, nowC.Add(-10*time.Minute))
	if _, ok := sc.chartDayIndexBars(1, "880903", 100); !ok {
		t.Fatalf("15:02 还在尾段，该重取")
	}
	if fc.calls != 2 {
		t.Errorf("15:00–15:05 被当成定盘了：calls=%d，要 2", fc.calls)
	}

	// ④ 盘前（<09:15）算定盘：今天这根还不可能存在，序列不会变
	nowD := indexChartFakeNow("08:00")
	sd, fd, _ := indexChartHarness(t, nowD)
	fh := nowD.AddDate(0, 0, -1)
	fd.series = func(market int, code string, count int) []tdx.Bar { return tailSeries(fh, count) }
	if _, ok := sd.chartDayIndexBars(1, "880904", 100); !ok {
		t.Fatalf("第一次没取到")
	}
	if _, ok := sd.chartDayIndexBars(1, "880904", 100); !ok {
		t.Errorf("盘前第二次没命中")
	}
	if fd.calls != 1 {
		t.Errorf("盘前重取了：calls=%d，要 1（开盘后 09:15 一律按 TTL 过期重取）", fd.calls)
	}
}

func TestChartDayIndexFailureNotCached(t *testing.T) {
	now := indexChartFakeNow("10:30")
	s, f, _ := indexChartHarness(t, now)

	// ① 站点报错：ok=false（调用点据此回落 eng.BarsFor），而且不写缓存
	f.err = errors.New("tdx: 响应体不完整")
	if _, ok := s.chartDayIndexBars(1, "880905", 100); ok {
		t.Errorf("取失败还返回 ok=true")
	}
	chartIdxMu.Lock()
	n := len(chartIdxMap)
	chartIdxMu.Unlock()
	if n != 0 {
		t.Errorf("失败结果进了缓存（%d 条）", n)
	}

	// ② 回空（0 根）：同样不算结论，不写缓存
	f.err = nil
	f.series = func(market int, code string, count int) []tdx.Bar { return nil }
	if _, ok := s.chartDayIndexBars(1, "880905", 100); ok {
		t.Errorf("回空还返回 ok=true")
	}
	chartIdxMu.Lock()
	n = len(chartIdxMap)
	chartIdxMu.Unlock()
	if n != 0 {
		t.Errorf("空结果进了缓存（%d 条）——下次就该白等 300 秒", n)
	}

	// ③ 站点恢复：立刻取得到并这才入缓存
	f.series = func(market int, code string, count int) []tdx.Bar { return tailSeries(now, count) }
	callsBefore := f.calls
	if out, ok := s.chartDayIndexBars(1, "880905", 100); !ok || len(out) != 100 {
		t.Fatalf("恢复后取不到（calls=%d）", f.calls)
	}
	if f.calls != callsBefore+1 {
		t.Errorf("恢复后没重新发请求：calls=%d", f.calls)
	}
	if _, ok := s.chartDayIndexBars(1, "880905", 100); !ok {
		t.Fatalf("这次应当命中缓存")
	}
	if f.calls != callsBefore+1 {
		t.Errorf("恢复后没建缓存：又发了 %d 个", f.calls-callsBefore-1)
	}

	// ④ 有旧缓存但 TTL 过了又取失败：**不**退回旧值，照旧让调用点走 eng.BarsFor
	//    （与改前那个分支同一形状：88 取失败 → eng.BarsFor）
	f.err = errors.New("站点超时")
	expireChartIndexEntry(1, "880905", 100, now.Add(-10*time.Minute))
	callsBefore = f.calls
	if _, ok := s.chartDayIndexBars(1, "880905", 100); ok {
		t.Errorf("取失败时不该把旧缓存当命中端出去")
	}
	if f.calls != callsBefore+1 {
		t.Errorf("过期后没尝试重取：calls=%d", f.calls)
	}
}

func TestChartDayIndexUnpackSameAsLegacyBranch(t *testing.T) {
	// 站点原始记录：d 是 8 位字符串、Vol/Amount 是 float、Up/Down 是 int64（指数解包那 4 个字节）
	raw := []tdx.Bar{
		{D: "20261130", O: 1281.15, H: 1310, L: 1275, C: 1290.5, Vol: 1000.5, Amount: 1.5e8, Up: 90, Down: 300},
		{D: "20261201", O: 1281, H: 1376.4, L: 1277.19, C: 1376.4, Vol: 3179.64, Amount: 4.32e8, Up: 210, Down: 120},
	}
	// 期望值 = engine_source.go 那个 88 分支的写法逐字段抄一遍，一个键不多一个不少
	want := []map[string]any{
		{"d": "20261130", "o": 1281.15, "h": 1310.0, "l": 1275.0, "c": 1290.5,
			"v": 1000.5, "a": 1.5e8, "up": int64(90), "down": int64(300)},
		{"d": "20261201", "o": 1281.0, "h": 1376.4, "l": 1277.19, "c": 1376.4,
			"v": 3179.64, "a": 4.32e8, "up": int64(210), "down": int64(120)},
	}
	if got := indexChartBars(raw); !reflect.DeepEqual(got, want) {
		t.Errorf("解包与改前那个循环不一致：\n got=%#v\nwant=%#v", got, want)
	}
	// d 必须是**字符串**（`eng.BarsFor` 回落那支是整数，两条支各自口径不许混）
	if got := indexChartBars(raw); len(got) == 2 {
		if _, isStr := got[1]["d"].(string); !isStr {
			t.Errorf("d 不是字符串：%T", got[1]["d"])
		}
		if len(got[1]) != 9 {
			t.Errorf("键集合应当正好 9 个（d/o/h/l/c/v/a/up/down），得 %d：%v", len(got[1]), got[1])
		}
	}
	// 走缓存这条路端出去的字段与直连那次一模一样（命中/未命中不许有差异）
	now := indexChartFakeNow("10:30")
	s, f, _ := indexChartHarness(t, now)
	f.series = func(market int, code string, count int) []tdx.Bar { return raw }
	miss, ok := s.chartDayIndexBars(1, "880906", 2)
	if !ok {
		t.Fatalf("没取到")
	}
	s.nowOverride = func() time.Time { return now.Add(time.Minute) }
	hit, ok := s.chartDayIndexBars(1, "880906", 2)
	if !ok {
		t.Fatalf("命中那次没取到")
	}
	if f.calls != 1 {
		t.Errorf("第二次应当命中，calls=%d", f.calls)
	}
	if !reflect.DeepEqual(miss, hit) {
		t.Errorf("命中与未命中的解包不一致：\n miss=%#v\n hit=%#v", miss, hit)
	}
}
