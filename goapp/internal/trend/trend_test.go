package trend

// trend_test.go —— 与 Python 金标准夹具（testdata/golden/trend.json）的对拍。
//
// 2026-12-01：**本机通达信一律不读**。`ReadDayFile`/`DayPath`/`marketOfDayPath`/`LocalFresh`
// 全删了，所以这份夹具驱动的那两半随之改写：
//   - `day_cases`（逐字节解析 .day）没有对应的 Go 函数了 → 整段删除；
//   - `kline_cases`/`minute_cases` 原来靠 buildTdxDir 造一个带 vipdoc\sh\lday\*.day 的目录，
//     现在板块成分只能由调用方喂进来：夹具里的 `hq_head_b64` 解析成 `*blocks.Data`
//     （走 blocks.LoadBlocksFromFiles，纯内存，不落盘）；
//   - `helper_cases.day_path` 钉的是 `DayPath`（本机 .day 路径），函数没了 → 那段删除。
//
// 在线（7709 回放）那条路的硬钉子在这几处：
//   internal/api/trend_parity_test.go（TestBlockTrendGoldenPromo / TestBlockMinuteReplay）、
//   本包 bars_fallback_test.go（换站重试）、net_bars_cache_test.go（日K 共享缓存）。
//
// 注：testdata/golden/trend.json 在仓库里不存在（known-failing 基线），这条仍旧在
// loadTrendGolden 处失败 —— 和改动前完全同一处、同一个原因。

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"

	"dingpan/internal/blocks"
	"dingpan/internal/goldcmp"
)

func loadTrendGolden(t *testing.T) (map[string]any, *Cache) {
	t.Helper()
	raw, err := os.ReadFile(goldcmp.Path(t, "trend.json"))
	if err != nil {
		t.Fatalf("read trend.json: %v", err)
	}
	var g map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&g); err != nil {
		t.Fatalf("decode trend.json: %v", err)
	}
	var fw struct {
		Fixture Cache `json:"fixture_cache"`
	}
	if err := json.Unmarshal(raw, &fw); err != nil {
		t.Fatalf("decode fixture_cache: %v", err)
	}
	c := fw.Fixture
	if c.Kline == nil {
		c.Kline = map[string]json.RawMessage{}
	}
	return g, &c
}

// fixtureData 把夹具里 `hq_head_b64` 那份 infoharbor_block.dat 头部字节解析成板块数据。
// 取代原来的 buildTdxDir：不再往临时目录写 `T0002\hq_cache\`，更不再写 `vipdoc\sh\lday\*.day`
// （本机 .day 读取已删，2026-12-01）—— trend 只接受调用方给的 `*blocks.Data`。
func fixtureData(t *testing.T, hqB64 string) *blocks.Data {
	t.Helper()
	if hqB64 == "" {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(hqB64)
	if err != nil {
		t.Fatalf("hq_head_b64 不是合法 base64：%v", err)
	}
	d, err := blocks.LoadBlocksFromFiles(blocks.Files{BlockFileName: b}, false, "")
	if err != nil {
		t.Fatalf("夹具板块解析失败：%v", err)
	}
	return d
}

const BlockFileName = "infoharbor_block.dat"

func TestTrendGolden(t *testing.T) {
	g, cache := loadTrendGolden(t)

	// 1) trend_stats
	//    （原第 1 段 `day_cases` 删掉了：它逐字节核对 `read_day_file` 的 32 根布局，
	//     本机 .day 读取已删（2026-12-01），这条随之删除；在线日K 的对拍见
	//     internal/api/trend_parity_test.go 的 TestBlockTrendGoldenPromo。）
	for _, it := range g["stats_cases"].([]any) {
		cm := it.(map[string]any)
		name := cm["name"].(string)
		bars := cm["bars"].([]any)
		goldcmp.RequireEqual(t, "stats:"+name, cm["stats"], goldcmp.Marshal(TrendStats(bars)))
	}

	// 2) block_kline
	for _, it := range g["kline_cases"].([]any) {
		cm := it.(map[string]any)
		name := cm["name"].(string)
		mode := cm["mode"].(string)
		days := int(gnum(cm["days"]))
		concept := cm["concept"].(string)
		data := fixtureData(t, cm["hq_head_b64"].(string))
		target := 20261114
		if mode != "local" {
			target = int(gnum(cm["target_date"]))
		}

		if mode == "local" {
			// 本机 .day 读取已删（2026-12-01）：这类用例原来出的是 vipdoc 那一族
			// （via='vipdoc'/'vipdoc+fill'），现在同一份夹具没有那条路可走。
			// 这里钉的是**反面**：不联网时绝不许再冒出本机来源，只能落到东财或干脆取不到。
			got, ok := BlockKline(KlineOpts{
				Name: concept, Days: days, Src: "auto", Online: false,
				Target: &target, Cli: nil, Cache: cache, Data: data,
			})
			if !ok {
				continue
			}
			if got["via"] != "em" {
				t.Errorf("%s: 本机日线删了却仍给出 via=%v（离线只许 em 或取不到）", name, got["via"])
			}
			continue
		}

		got, ok := BlockKline(KlineOpts{
			Name: concept, Days: days, Src: srcOf(mode), Online: false,
			Target: &target, Cli: nil, Cache: cache, Data: data,
		})
		if !ok {
			if cm["expect"] != nil {
				t.Fatalf("%s: BlockKline 返回未找到，但夹具里有结果", name)
			}
			continue
		}
		goldcmp.RequireEqual(t, "kline:"+name, cm["expect"], goldcmp.Marshal(got))
	}

	// 3) em_match
	for _, it := range g["match_cases"].([]any) {
		cm := it.(map[string]any)
		nm := cm["name"].(string)
		code, en, how := EmMatch(nm, cache.Concepts)
		var gotCode, gotEn any
		if code != "" {
			gotCode = code
		}
		if en != "" {
			gotEn = en
		}
		goldcmp.RequireEqual(t, "match.code:"+nm, cm["code"], goldcmp.Marshal(gotCode))
		goldcmp.RequireEqual(t, "match.name:"+nm, cm["em_name"], goldcmp.Marshal(gotEn))
		goldcmp.RequireEqual(t, "match.how:"+nm, cm["how"], goldcmp.Marshal(how))
	}

	// 4) block_minute
	//    夹具里的 `day_bytes_b64`（本机 .day）不再参与：本机读取已删（2026-12-01）。
	//    离线（Cli=nil）时昨收**没有任何来源**，只可能是空 —— 钉的就是这个反面：
	//    绝不拿陈旧/本机的收盘冒充昨收。在线昨收的钉子见 api 的 TestBlockMinuteReplay。
	for _, it := range g["minute_cases"].([]any) {
		cm := it.(map[string]any)
		name := cm["name"].(string)
		concept := cm["concept"].(string)
		date := int(gnum(cm["date"]))
		got, ok := BlockMinute(MinuteOpts{
			Name: concept, Date: &date, Cli: nil, Market: 1,
			Cache: cache, Data: fixtureData(t, cm["hq_head_b64"].(string)),
		})
		if !ok {
			if cm["expect"] != nil {
				t.Fatalf("%s: BlockMinute 未找到，但夹具里有结果", name)
			}
			continue
		}
		if got["prev"] != nil {
			t.Errorf("%s: 离线却有 prev=%v（本机 .day 已删，昨收只能来自 7709 在线K线）", name, got["prev"])
		}
		if got["prev_src"] != "" {
			t.Errorf("%s: prev_src=%v，离线时应为空", name, got["prev_src"])
		}
		if exp, ok2 := cm["expect"].(map[string]any); ok2 {
			goldcmp.RequireEqual(t, "minute.points:"+name, exp["points"], goldcmp.Marshal(got["points"]))
			goldcmp.RequireEqual(t, "minute.date:"+name, exp["date"], goldcmp.Marshal(got["date"]))
		}
	}

	// 5) minute_stats
	for _, it := range g["minute_stats_cases"].([]any) {
		cm := it.(map[string]any)
		name := cm["name"].(string)
		pts := decodePoints(cm["points"])
		var prev *float64
		if cm["prev"] != nil {
			p := gnum(cm["prev"])
			prev = &p
		}
		goldcmp.RequireEqual(t, "ministats:"+name, cm["stats"], goldcmp.Marshal(MinuteStats(pts, prev)))
	}

	// 6) 纯函数
	//    （`helper_cases.day_path` 那段删除：它钉的是 `DayPath`，本机 .day 路径 2026-12-01 已删。）
	hc := g["helper_cases"].(map[string]any)
	for _, it := range hc["days_between"].([]any) {
		r := it.([]any)
		got := DaysBetween(int(gnum(r[0])), int(gnum(r[1])))
		if float64(got) != gnum(r[2]) {
			t.Errorf("days_between(%v,%v)=%d want %v", r[0], r[1], got, r[2])
		}
	}
	for _, it := range hc["fmt_d"].([]any) {
		r := it.([]any)
		if got := FmtD(toAny(r[0])); got != r[1].(string) {
			t.Errorf("fmt_d(%v)=%q want %q", r[0], got, r[1].(string))
		}
	}
	for _, it := range hc["market_of"].([]any) {
		r := it.([]any)
		if got := MarketOf(r[0].(string)); float64(got) != gnum(r[1]) {
			t.Errorf("market_of(%q)=%d want %v", r[0], got, r[1])
		}
	}
}

// ---- 辅助 ----

// srcOf 夹具里的 mode → KlineOpts.Src。
// 'tdx'（只走本机 vipdoc .day）这一档已按要求删除，老夹具里的 'local' 一律按 auto 处理
// （与 api 层把 src='tdx' 归一成 auto 的做法一致，见 api.buildBlockTrend）。
func srcOf(mode string) string {
	if mode == "em" {
		return "em"
	}
	return "auto"
}

func decodePoints(v any) []MinutePoint {
	list := v.([]any)
	out := make([]MinutePoint, 0, len(list))
	for _, p := range list {
		arr := p.([]any)
		out = append(out, MinutePoint{
			Time:  arr[0].(string),
			Price: gnum(arr[1]),
			Vol:   int64(gnum(arr[2])),
		})
	}
	return out
}

func gnum(v any) float64 {
	switch n := v.(type) {
	case json.Number:
		f, _ := n.Float64()
		return f
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

func toAny(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	}
	return v
}
