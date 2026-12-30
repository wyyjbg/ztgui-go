package trend

// minute_settled_test.go —— 板块分时的「当日已定盘」判据与那层进程内缓存
// （docs/扫尾清单.md §1.3-5：收盘后同一份分时是终值，闸门不能再只看 date==今天）。
//
// 三条：① 判据本身的钟点线（15:05，与 poolImmutable 同一条；15:04 不算；盘前不算；历史日算）；
//
//	② 已定盘 → 第二次进 BlockMinute **不再发 0x0fb4**（进程内那层），而 `live` 输出字段
//	   与共用文件（block_trend_cache.json）的写入口径都不动；
//	③ 未定盘 → 照旧每次都发（也不吃缓存，盘中那一段绝不能省）。

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/tdx"
)

// minSpyClient 分时按日期给的假客户端，数 0x0fb4 的次数与问的是哪天。
type minSpyClient struct {
	bars     []tdx.Bar
	ptsByDat map[int][]tdx.MinutePoint
	minErr   error
	minCalls int
	minDates []int
}

func (c *minSpyClient) Bars(market int, code string, category, start, count int, index *bool) ([]tdx.Bar, error) {
	if start != 0 {
		return nil, nil
	}
	return c.bars, nil
}

func (c *minSpyClient) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	c.minCalls++
	c.minDates = append(c.minDates, date)
	return c.ptsByDat[date], c.minErr
}

func TestBlockMinuteConnectionFailureIsNotHoliday(t *testing.T) {
	ResetNetBars()
	defer ResetNetBars()
	date, prev := 20260104, 20251231
	data := &blocks.Data{Blocks: map[string]map[string]blocks.BlockMeta{
		"GN": {"甲概念": {Index: "880901"}}}}
	c := &minSpyClient{
		bars:     []tdx.Bar{{D: "20251231", O: 101, C: 100, H: 102, L: 99}},
		ptsByDat: map[int][]tdx.MinutePoint{prev: {{Time: "15:00", Price: 100, Vol: 1}}},
		minErr:   errors.New("连接中断"),
	}
	opts := MinuteOpts{Name: "甲概念", Market: 1, Cli: c, Data: data, Date: &date, Cache: NewCache()}
	if _, ok := BlockMinute(opts); ok || c.minCalls != 1 || c.minDates[0] != date {
		t.Fatalf("网络异常时误判休市并回退：%v", c.minDates)
	}
	c.minErr = nil
	if res, ok := BlockMinute(opts); !ok || res["date"] != prev || c.minCalls != 3 {
		t.Fatalf("正常空响应没有回退到最近交易日：%v，%v", c.minDates, res)
	}
}

func (c *minSpyClient) DayBar(market int, code string, date, maxRows int) (*tdx.BarOHLC, error) {
	return nil, nil
}

// clockAt 墙上今天的某个 HH:MM（只拨时分，保证 `today`/`live` 不分叉）。
func clockAt(t *testing.T, hm string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("20060102 15:04", time.Now().Format("20060102")+" "+hm, time.Local)
	if err != nil {
		t.Fatalf("造钟点失败：%v", err)
	}
	return v
}

func TestMinuteSettledClockLine(t *testing.T) {
	old := MinuteClock
	defer func() { MinuteClock = old }()
	todayInt, _ := strconv.Atoi(time.Now().Format("20060102"))
	prevInt, _ := strconv.Atoi(time.Now().AddDate(0, 0, -7).Format("20060102"))
	nextInt, _ := strconv.Atoi(time.Now().AddDate(0, 0, 3).Format("20060102"))
	cases := []struct {
		hm   string
		date int
		want bool
		why  string
	}{
		{"08:00", 0, false, "盘前：当日没有分时，冻结会把昨天钉一上午"},
		{"09:14", 0, false, "开盘前"},
		{"10:30", 0, false, "盘中"},
		{"12:00", 0, false, "午休"},
		{"15:00", 0, false, "收盘整点仍不算（收盘竞价要几分钟才落地）"},
		{"15:04", 0, false, "15:05 前一分钟不算"},
		{"15:05", 0, true, "与 poolImmutable 同一条线"},
		{"21:30", 0, true, "夜里"},
		{"10:30", prevInt, true, "历史日 / --date 复盘"},
		{"10:30", nextInt, false, "比今天还新：不给永久档"},
		{"10:30", todayInt, false, "显式写今天的日期 = 与 0 同义"},
		{"15:30", todayInt, true, "显式写今天 && 已过线"},
	}
	for _, c := range cases {
		MinuteClock = func() time.Time { return clockAt(t, c.hm) }
		if got := MinuteSettled(c.date); got != c.want {
			t.Errorf("MinuteSettled(%d) @%s = %v，希望 %v（%s）", c.date, c.hm, got, c.want, c.why)
		}
	}
}

func TestBlockMinuteSettledUsesInProcessCache(t *testing.T) {
	ResetNetBars()
	ResetNetMinutes()
	old := MinuteClock
	settledClock := clockAt(t, "15:30")
	MinuteClock = func() time.Time { return settledClock }
	defer func() { MinuteClock = old; ResetNetMinutes() }()

	todayStr := time.Now().Format("20060102")
	todayInt, _ := strconv.Atoi(todayStr)
	prevStr := time.Now().AddDate(0, 0, -1).Format("20060102")
	data := &blocks.Data{Blocks: map[string]map[string]blocks.BlockMeta{
		"GN": {"甲概念": {Index: "880901"}}}}
	cli := &minSpyClient{
		bars: []tdx.Bar{{D: prevStr, O: 1281.15, H: 1290, L: 1275, C: 1281.15, Up: 90, Down: 300},
			{D: todayStr, O: 1281, H: 1376.4, L: 1277.19, C: 1376.4, Up: 210, Down: 120}},
		ptsByDat: map[int][]tdx.MinutePoint{todayInt: {
			{Time: "09:30", Price: 1281.15, Vol: 1}, {Time: "15:00", Price: 1376.40, Vol: 2}}},
	}
	cache := NewCache()
	opts := MinuteOpts{Name: "甲概念", Market: 1, Cli: cli, Cache: cache, Data: data}

	if _, ok := BlockMinute(opts); !ok {
		t.Fatalf("第一次取不到")
	}
	if cli.minCalls != 1 {
		t.Fatalf("第一次应当发一个 0x0fb4，实际 %d", cli.minCalls)
	}
	// 已定盘：第二次吃进程内那层
	got2, ok := BlockMinute(opts)
	if !ok {
		t.Fatalf("第二次取不到（缓存那层不该把结果弄丢）")
	}
	if cli.minCalls != 1 {
		t.Errorf("收盘后第二次又发了 0x0fb4（calls=%d，要 1）", cli.minCalls)
	}
	if p, _ := got2["points"].([]MinutePoint); len(p) != 2 {
		t.Errorf("第二次点数=%d，希望 2", len(p))
	}
	if lv, isB := got2["live"].(bool); !isB || !lv {
		t.Errorf("live=%v：输出字段口径没动（画的就是当天）", got2["live"])
	}
	if got2["prev"] == nil {
		t.Errorf("prev 应当还是前一交易日那根的收盘")
	}
	// 共用文件口径不动：当日那一格不写进 block_trend_cache.json 的 kline
	if _, has := cache.Kline["min:880901:"+todayStr]; has {
		t.Errorf("当日分时被写进了与 Python 共用的缓存（键 min:880901:%s）", todayStr)
	}
	if _, has := netMinuteGet("880901", todayInt); !has {
		t.Errorf("终值没进进程内那层（netMinutes）")
	}
	ResetNetMinutes()
	if _, has := netMinuteGet("880901", todayInt); has {
		t.Errorf("ResetNetMinutes 没清干净")
	}
}

func TestBlockMinuteUnsettledAlwaysFetches(t *testing.T) {
	ResetNetBars()
	ResetNetMinutes()
	old := MinuteClock
	intraday := clockAt(t, "10:30")
	MinuteClock = func() time.Time { return intraday }
	defer func() { MinuteClock = old; ResetNetMinutes() }()

	todayStr := time.Now().Format("20060102")
	todayInt, _ := strconv.Atoi(todayStr)
	data := &blocks.Data{Blocks: map[string]map[string]blocks.BlockMeta{
		"GN": {"甲概念": {Index: "880902"}}}}
	cli := &minSpyClient{
		bars: []tdx.Bar{{D: time.Now().AddDate(0, 0, -1).Format("20060102"), C: 900},
			{D: todayStr, C: 910}},
		ptsByDat: map[int][]tdx.MinutePoint{todayInt: {{Time: "09:30", Price: 900, Vol: 1},
			{Time: "10:29", Price: 910, Vol: 2}}},
	}
	cache := NewCache()
	opts := MinuteOpts{Name: "甲概念", Market: 1, Cli: cli, Cache: cache, Data: data}

	for i := 0; i < 3; i++ {
		if _, ok := BlockMinute(opts); !ok {
			t.Fatalf("第 %d 次取不到", i+1)
		}
	}
	if cli.minCalls != 3 {
		t.Errorf("盘中请求数=%d，希望 3（未定盘一律现取）", cli.minCalls)
	}
	if _, has := netMinuteGet("880902", todayInt); has {
		t.Errorf("盘中的分时被当成终值缓存了")
	}
	if _, has := cache.Kline["min:880902:"+todayStr]; has {
		t.Errorf("当日那一格写进了共用缓存")
	}
}
