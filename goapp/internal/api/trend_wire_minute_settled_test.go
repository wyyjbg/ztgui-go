package api

// trend_wire_minute_settled_test.go —— 板块分时的 memo/live 判据改成「date==当日 && 未收盘」
// （docs/扫尾清单.md §1.3-5）。三条钉子：
//   ① 当日已定盘（过了 15:05）：进走势页取一次之后，每 30 秒那一刷**不再发 0x0fb4**，
//      切票到别的概念只发该概念自己那一个，切回来 0 个；
//   ② 盘中（未收盘）：照旧每刷都发（这一条不许省，盘中分时每分钟都在变）；
//   ③ `--date` 复盘（历史日）：只发一次、且发的是**复盘那天**的日期（日期口径不许动），
//      历史分时照旧落进 block_trend_cache.json 的 `min:<code>:<date>`（与 Python 共用那层不变）。
//
// 钟点没法冻：判据走 `trend.MinuteClock`（同一个钟，api 的 memo 与 trend 的缓存闸门共用），
// 用例把它拨到 15:05 两侧。日期一律用墙上今天，`live`/`dStr` 才不会分叉。

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/tdx"
	"dingpan/internal/trend"
)

// minuteFakeNow 墙上今天 HH:MM（只拨时分，不动日期）。
func minuteFakeNow(t *testing.T, hm string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("20060102 15:04", time.Now().Format("20060102")+" "+hm, time.Local)
	if err != nil {
		t.Fatalf("造钟点失败：%v", err)
	}
	return v
}

// yesterdayStr 昨天（YYYYMMDD）：给假日K 当「前一交易日」用（测请求次数不需要真交易日历）。
func yesterdayStr() string { return time.Now().AddDate(0, 0, -1).Format("20060102") }

// minuteSpyClient 分时按 code 给的假客户端，把 0x0fb4 / 0x052d 各数一遍。
type minuteSpyClient struct {
	bars     map[string][]tdx.Bar
	mins     map[string][]tdx.MinutePoint
	minCalls int
	minDates []int
	barCalls int
}

func (c *minuteSpyClient) Bars(market int, code string, category, start, count int, index *bool) ([]tdx.Bar, error) {
	c.barCalls++
	if start != 0 {
		return nil, nil
	}
	return c.bars[code], nil
}

func (c *minuteSpyClient) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	c.minCalls++
	c.minDates = append(c.minDates, date)
	return c.mins[code], nil
}

func (c *minuteSpyClient) DayBar(market int, code string, date, maxRows int) (*tdx.BarOHLC, error) {
	return nil, fmt.Errorf("夹具不提供逐笔")
}

// minuteBlocksData 两个概念 → 两个 880xxx（trend 与 api 两边都只查这份）。
func minuteBlocksData() *blocks.Data {
	return &blocks.Data{
		Order: map[string][]string{"GN": {"甲概念", "乙概念"}},
		Blocks: map[string]map[string]blocks.BlockMeta{"GN": {
			"甲概念": {Index: "880901"},
			"乙概念": {Index: "880902"},
		}},
	}
}

// minuteSpec 一个接好假客户端的 trendSpec（Cache 每次新造，与生产每请求 loadTrendCache 同形）。
func minuteSpec(cli *minuteSpyClient) trendSpec {
	return trendSpec{Data: minuteBlocksData(), Cli: cli, Cache: &trendCache{c: trend.NewCache()}}
}

// ageMinuteMemo 把分时那几条 memo 的取数时刻拨旧（不拨就只能测到 30 秒窗内，测不到判据）。
func ageMinuteMemo(d time.Duration) {
	trendMemoMu.Lock()
	defer trendMemoMu.Unlock()
	for k, rec := range trendMemo {
		if len(k) < 4 || k[:4] != "min|" {
			continue
		}
		rec.at = rec.at.Add(-d)
		trendMemo[k] = rec
	}
}

func resetMinuteCaches() {
	resetTrendMemo()
	trend.ResetNetBars()
	trend.DropFallbackConn()
	trend.ResetNetMinutes()
}

// ① 收盘后：memo 过期了也不再发 0x0fb4；切票只发新概念那一个；共用文件不写当日那一格。
func TestBlockMinuteSettledAfterCloseStopsFetching(t *testing.T) {
	resetMinuteCaches()
	old := trend.MinuteClock
	trend.MinuteClock = func() time.Time { return minuteFakeNow(t, "15:30") }
	defer func() { trend.MinuteClock = old; trend.ResetNetMinutes() }()

	todayStr := time.Now().Format("20060102")
	todayInt, _ := strconv.Atoi(todayStr)
	cli := &minuteSpyClient{
		bars: map[string][]tdx.Bar{
			"880901": {{D: yesterdayStr(), C: 1281.15}, {D: todayStr, C: 1376.40}},
			"880902": {{D: yesterdayStr(), C: 900}, {D: todayStr, C: 910}},
		},
		mins: map[string][]tdx.MinutePoint{
			"880901": {{Time: "09:30", Price: 1281.15, Vol: 1}, {Time: "15:00", Price: 1376.40, Vol: 2}},
			"880902": {{Time: "09:30", Price: 900, Vol: 1}, {Time: "15:00", Price: 910, Vol: 2}},
		},
	}
	sp := minuteSpec(cli)

	got := buildBlockMinute("甲概念", 0, "", sp) // 进走势页那一下
	if got == nil {
		t.Fatalf("收盘后第一次分时取不到")
	}
	if cli.minCalls != 1 {
		t.Fatalf("第一次应当发一个 0x0fb4，实际 %d", cli.minCalls)
	}
	if got["date"] != todayInt {
		t.Errorf("date=%v，希望当日 %d", got["date"], todayInt)
	}
	if lv, ok := got["live"].(bool); !ok || !lv {
		t.Errorf("live=%v：输出字段口径不许动（画的就是当天）", got["live"])
	}
	if pts, _ := got["points"].([]trend.MinutePoint); len(pts) != 2 {
		t.Errorf("点数=%d，希望 2", len(pts))
	}

	// 界面上每 30 秒一刷：memo 到期 ⇒ 已定盘就该 0 请求
	for i := 0; i < 10; i++ {
		ageMinuteMemo(60 * time.Second)
		if buildBlockMinute("甲概念", 0, "", sp) == nil {
			t.Fatalf("收盘后第 %d 刷取不到", i+2)
		}
	}
	if cli.minCalls != 1 {
		t.Errorf("收盘后不降级：多发了 %d 个 0x0fb4（要 0）", cli.minCalls-1)
	}

	// 切票到另一个概念：它自己那一个请求（该发）
	if buildBlockMinute("乙概念", 0, "", sp) == nil {
		t.Fatalf("乙概念分时取不到")
	}
	if cli.minCalls != 2 {
		t.Errorf("切票发了 %d 个请求，希望 1（只发新代码那一个）", cli.minCalls-1)
	}
	// 切回来：0 个
	ageMinuteMemo(60 * time.Second)
	if buildBlockMinute("甲概念", 0, "", sp) == nil {
		t.Fatalf("切回甲概念取不到")
	}
	if cli.minCalls != 2 {
		t.Errorf("切回来又发 %d 个请求，希望 0", cli.minCalls-2)
	}

	// 共用文件口径不动：当日那一格**不**写进 block_trend_cache.json 的 kline
	// （Python 的写入口径是 `if not live and pts`，当日它从不写）
	if _, has := sp.Cache.c.Kline["min:880901:"+todayStr]; has {
		t.Errorf("当日分时被写进了与 Python 共用的缓存文件（键 min:880901:%s）", todayStr)
	}
	if sp.Cache.dirty {
		t.Errorf("当日这一格还标了脏（会把共用文件重写一遍）")
	}
}

// ② 盘中（未收盘）：判据不许把「当天」一律当定盘 —— 每刷照发。
func TestBlockMinuteIntradayStillFetches(t *testing.T) {
	resetMinuteCaches()
	old := trend.MinuteClock
	trend.MinuteClock = func() time.Time { return minuteFakeNow(t, "10:30") }
	defer func() { trend.MinuteClock = old; trend.ResetNetMinutes() }()

	cli := &minuteSpyClient{
		bars: map[string][]tdx.Bar{"880901": {{D: yesterdayStr(), C: 1281.15},
			{D: time.Now().Format("20060102"), C: 1300}}},
		mins: map[string][]tdx.MinutePoint{"880901": {{Time: "09:30", Price: 1281.15, Vol: 1},
			{Time: "10:29", Price: 1300, Vol: 2}}},
	}
	sp := minuteSpec(cli)
	if buildBlockMinute("甲概念", 0, "", sp) == nil {
		t.Fatalf("盘中第一次分时取不到")
	}
	if cli.minCalls != 1 {
		t.Fatalf("第一次应当发一个 0x0fb4，实际 %d", cli.minCalls)
	}
	// 30 秒窗过了必须重取（盘中每分钟都在变）
	for i := 0; i < 3; i++ {
		ageMinuteMemo(60 * time.Second)
		if buildBlockMinute("甲概念", 0, "", sp) == nil {
			t.Fatalf("盘中第 %d 刷取不到", i+2)
		}
	}
	if cli.minCalls != 4 {
		t.Errorf("盘中请求数=%d，希望 4（30 秒一刷照发；被判成定盘就会只剩 1）", cli.minCalls)
	}
	// 15:04 那一分钟仍未定盘（与 poolImmutable 同一条线：15:05 才算）
	trend.MinuteClock = func() time.Time { return minuteFakeNow(t, "15:04") }
	resetMinuteCaches()
	cli2 := &minuteSpyClient{ // 复用同一份夹具：只换个客户端数请求
		bars: cli.bars, mins: cli.mins}
	sp2 := minuteSpec(cli2)
	if buildBlockMinute("甲概念", 0, "", sp2) == nil {
		t.Fatalf("15:04 第一次取不到")
	}
	ageMinuteMemo(60 * time.Second)
	if buildBlockMinute("甲概念", 0, "", sp2) == nil {
		t.Fatalf("15:04 第二次取不到")
	}
	if cli2.minCalls != 2 {
		t.Errorf("15:00–15:05 被当成定盘了：请求数=%d，希望 2", cli2.minCalls)
	}
}

// ③ `--date` 复盘（历史日）：只发一次，且发的是复盘那天的日期；照旧落进共用缓存文件。
func TestBlockMinuteReviewDateNoRefetch(t *testing.T) {
	resetMinuteCaches()
	old := trend.MinuteClock
	trend.MinuteClock = func() time.Time { return minuteFakeNow(t, "10:30") } // 故意还在盘中
	defer func() { trend.MinuteClock = old; trend.ResetNetMinutes() }()

	prev := time.Now().AddDate(0, 0, -7)
	prevInt, _ := strconv.Atoi(prev.Format("20060102"))
	cli := &minuteSpyClient{
		bars: map[string][]tdx.Bar{"880901": {
			{D: prev.AddDate(0, 0, -1).Format("20060102"), C: 1281.15},
			{D: prev.Format("20060102"), C: 1300},
			{D: time.Now().Format("20060102"), C: 1376.40},
		}},
		mins: map[string][]tdx.MinutePoint{"880901": {{Time: "09:30", Price: 1281.15, Vol: 1},
			{Time: "15:00", Price: 1300, Vol: 2}}},
	}
	sp := minuteSpec(cli)
	got := buildBlockMinute("甲概念", prevInt, "", sp)
	if got == nil {
		t.Fatalf("复盘日分时取不到")
	}
	if cli.minCalls != 1 {
		t.Fatalf("复盘日第一次应当发一个请求，实际 %d", cli.minCalls)
	}
	if len(cli.minDates) != 1 || cli.minDates[0] != prevInt {
		t.Errorf("0x0fb4 问的是 %v，希望只有复盘那天 %d（日期口径不许改）", cli.minDates, prevInt)
	}
	if got["date"] != prevInt {
		t.Errorf("date=%v，希望 %d", got["date"], prevInt)
	}
	if lv, ok := got["live"].(bool); !ok || lv {
		t.Errorf("live=%v：复盘日应当是 false（不是当天）", got["live"])
	}
	// 历史日 = 永久档：memo 过期也不重取
	for i := 0; i < 5; i++ {
		ageMinuteMemo(90 * time.Second)
		if buildBlockMinute("甲概念", prevInt, "", sp) == nil {
			t.Fatalf("复盘日第 %d 次取不到", i+2)
		}
	}
	if cli.minCalls != 1 {
		t.Errorf("复盘日重取了 %d 次，希望 0", cli.minCalls-1)
	}
	// 与 Python 共用的那层落盘口径不动：历史分时写 `min:<code>:<date>`
	if _, has := sp.Cache.c.Kline[fmt.Sprintf("min:880901:%d", prevInt)]; !has {
		t.Errorf("历史分时没写进共用缓存（键 min:880901:%d），现有=%d 条", prevInt, len(sp.Cache.c.Kline))
	}
	if !sp.Cache.dirty {
		t.Errorf("历史分时应当把共用缓存标脏（改前就是这样）")
	}
}
