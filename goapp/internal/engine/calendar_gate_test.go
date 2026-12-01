package engine

// 2026-11-30 复盘 §7-A5 / §7-D2 的用例：
//   A5：`--date`/盯盘日落在非交易日时，涨停池**不再拿全市场日线去换空池**；
//   D2：日K「每 N 轮兜底重取」这条保险丝真的会跳（两条原因分别钉住）。
// 都不依赖 testdata/golden 夹具，纯进程内假源，离线可跑。

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"dingpan/internal/tdx"
)

//  1. A5：日历判定不是交易日的池日期 → 0 请求、空池照给、以后每次都不再扫（Force 也不扫）。
//     以前的代价：每 1800 秒 5,578 个 0x052d（单线程 60~150 秒）换回一个空池。
func TestPoolBarsSkipsNonTradeDay(t *testing.T) {
	m := newTestEngine(t, "20261113") // fixedTime = 2026-11-13 15:30
	m.Cal = []int{20261111, 20261112, 20261113, 20261116}
	var asked [][]string
	var notes []string
	m.Note = func(text string) { notes = append(notes, text) }
	m.RunPool = func(dates []string, workers int, wall float64, count int) map[string]map[string]*LianbanInfo {
		asked = append(asked, append([]string(nil), dates...))
		return map[string]map[string]*LianbanInfo{"20261113": {"600001": {Lianban: 1}}}
	}

	got := m.PoolBars(PoolQuery{Dates: []string{"20261115"}, Wait: true})
	if len(asked) != 0 {
		t.Fatalf("20261115（周日）还去扫全市场：%v", asked)
	}
	pool, ok := got["20261115"]
	if !ok {
		t.Fatalf("空池没给出去（调用方会当成「日期缺失」）：%v", got)
	}
	if len(pool) != 0 {
		t.Errorf("判死的池该是空的，得到 %d 条", len(pool))
	}
	if d := m.DeadPoolDates(); len(d) != 1 || d[0] != "20261115" {
		t.Errorf("DeadPoolDates = %v，want [20261115]", d)
	}
	if meta, ok := m.PoolMetaFor("20261115"); !ok || meta.Partial || !strings.Contains(meta.Err, "非交易日") {
		t.Errorf("PoolMeta 没写清判定原因：%+v ok=%v", meta, ok)
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "跳过全市场日线扫描") {
		t.Errorf("没往 Note 出口打说明：%v", notes)
	}

	// Force 也不重扫非交易日；同一批里的交易日照扫，且只扫它。
	got = m.PoolBars(PoolQuery{Dates: []string{"20261115", "20261113"}, Wait: true, Force: true})
	if len(asked) != 1 || len(asked[0]) != 1 || asked[0][0] != "20261113" {
		t.Errorf("该只扫交易日那一天，实际扫了 %v", asked)
	}
	if len(got["20261113"]) != 1 || len(got["20261115"]) != 0 {
		t.Errorf("返回不对：13=%d 条、15=%d 条", len(got["20261113"]), len(got["20261115"]))
	}
	// 判死只记一次日志，别每轮刷
	if len(notes) != 1 {
		t.Errorf("判死说明打了 %d 遍，want 1：%v", len(notes), notes)
	}
}

//  2. A5 的反面：日历没取到 / 日期落在日历区间之外 → **不判死**，照旧扫。
//     不能拿「我不知道」当「确定不是」——这是当初定这条规则时的硬条件。
func TestPoolBarsUnknownCalendarStillScans(t *testing.T) {
	cases := []struct {
		name string
		cal  []int
	}{
		{"日历没取到", nil},
		{"日期落在日历区间之外", []int{20261111, 20261112, 20261113}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newTestEngine(t, "20261113")
			m.Cal = c.cal
			ran := 0
			m.RunPool = func(dates []string, workers int, wall float64, count int) map[string]map[string]*LianbanInfo {
				ran++
				return map[string]map[string]*LianbanInfo{}
			}
			m.PoolBars(PoolQuery{Dates: []string{"20261115"}, Wait: true})
			if ran != 1 {
				t.Errorf("%s：应照旧扫一遍，ran=%d", c.name, ran)
			}
			if d := m.DeadPoolDates(); len(d) != 0 {
				t.Errorf("%s：不该判死：%v", c.name, d)
			}
		})
	}
}

//  3. 判死的空池不落盘：zt_pool_bars_cache.json 是与 Python 共用的，
//     别把「Go 侧按日历推断出来的空」写成两侧的取数结果。
func TestDeadPoolNotPersisted(t *testing.T) {
	dir := t.TempDir()
	m := newTestEngine(t, "20261113")
	m.Opts.CacheDir = dir
	m.Opts.OutDir = dir
	m.Cal = []int{20261111, 20261112, 20261113, 20261116}
	m.RunPool = func(dates []string, workers int, wall float64, count int) map[string]map[string]*LianbanInfo {
		return map[string]map[string]*LianbanInfo{}
	}
	m.PoolBars(PoolQuery{Dates: []string{"20261115"}, Wait: true}) // 打上判死标记
	// 真交易日的池照常有一份（落盘走的是这条，与判死无关）
	m.poolCache["20261113"] = map[string]*LianbanInfo{"600001": {Lianban: 2}}
	if err := m.SavePoolCache(); err != nil {
		t.Fatalf("落盘失败：%v", err)
	}

	b, err := readFile(m.poolCachePath())
	if err != nil {
		t.Fatalf("读池缓存失败：%v", err)
	}
	if strings.Contains(string(b), "20261115") {
		t.Errorf("判死的日期被写进共享缓存了：%s", string(b))
	}
	if !strings.Contains(string(b), "20261113") {
		t.Errorf("真交易日的池没写进去：%s", string(b))
	}
	// 内存里照样有（本进程不再重扫），只是不外泄给共用的缓存文件
	if _, ok := m.poolCache["20261115"]; !ok {
		t.Errorf("判死的空池应该还在内存里给出去，却不在 poolCache")
	}
}

//  4. D2 保险丝：状态不变也要每 N 轮重取一次日K。
//     三条都钉住：① 轮次基准只在「真的重取过」时才挪（否则 RoundNo-基准 恒 0/1）；
//     ② --bars-refresh 负数 = 明确关掉这条兜底；
//     ③ **当日已定盘**（收盘后 / 不是今天）也不跳——日线已经是终值，
//     再每 10 轮问一遍 0x052d 换回来的是同一份（2026-12-01 扫尾 §1.3-1 的收尾问答）。
func TestFillLianbanRoundFuseBaseline(t *testing.T) {
	run := func(every, rounds int, hour, minute int) []int {
		m := newTestEngine(t, "20260105")
		m.Now = clock(time.Date(2026, 11, 13, hour, minute, 0, 0, time.Local))
		m.Opts.Date = m.todayStr() // 保险丝的定盘判据比的是「这一天」，日期要对齐时钟
		m.Opts.BarsRefresh = every
		src := newFakeSrc()
		today := atoiQuick(m.todayStr())
		src.bars["600001"] = []tdx.Bar{
			{D: itoa(today - 1), O: 9, H: 9.9, L: 9, C: 9.9},
			{D: itoa(today), O: 9.95, H: 10.89, L: 9.95, C: 10.89},
		}
		m.Src = src
		rows := []*Row{{Code: "600001", Name: "甲股", Market: "SH", Status: "sealed"}}
		m.State["600001"] = rows[0]
		per := make([]int, 0, rounds)
		for i := 0; i < rounds; i++ {
			m.FillLianban(rows, nil) // 生产里每轮都喂全部输出行（engine_source.doRound）
			per = append(per, src.calls["bars"])
			m.RoundNo++
		}
		return per
	}
	cases := []struct {
		name        string
		every       int
		rounds      int
		hour, min   int
		want        []int
		description string
	}{
		{"每2轮兜底", 2, 6, 10, 30, []int{1, 1, 2, 2, 3, 3}, "首轮取一次，之后每 2 轮重取一次"},
		{"默认10轮", 10, 12, 10, 30, []int{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2}, "前 10 轮只取一次，第 11 轮跳保险丝"},
		{"关掉兜底", -1, 6, 10, 30, []int{1, 1, 1, 1, 1, 1}, "负数=只在首次/状态变时取"},
		{"收盘后不跳", 2, 6, 15, 30, []int{1, 1, 1, 1, 1, 1}, "当日已定盘：日线是终值，保险丝不该再打站点"},
	}
	for _, c := range cases {
		if got := run(c.every, c.rounds, c.hour, c.min); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s（--bars-refresh=%d，钟点 %02d:%02d）：%v，want %v（%s）",
				c.name, c.every, c.hour, c.min, got, c.want, c.description)
		}
	}
}
