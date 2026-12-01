package trend

// trend_unit_test.go —— 与金标准无关的纯单元钉子（统计、东财匹配、缓存、空态）。
//
// 原来的 TestReadDayFileEdges（含 packDay 那套 32 字节/根的构造）整条删除（2026-12-01）：
// 「读本机通达信 vipdoc\...\*.day」的 `ReadDayFile`/`DayPath`/`LocalFresh` 按要求撤掉，
// 解析器本体都没了，没有可测的东西。日K 一律 7709 在线，那边的钉子见
// bars_fallback_test.go（换站重试）与 net_bars_cache_test.go（日K 共享缓存）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"dingpan/internal/blocks"
	"dingpan/internal/goldcmp"
)

func TestTrendStatsEmpty(t *testing.T) {
	if got := TrendStats(nil); len(got) != 0 {
		t.Errorf("空 bars 应空 map，got %v", got)
	}
	// 单根：n=1，today 用 c1==c0 -> 0，chg5/20/60 nil，ma20 nil
	got := TrendStats([]any{map[string]any{"d": json.Number("20260101"), "o": json.Number("1"),
		"h": json.Number("2"), "l": json.Number("0.5"), "c": json.Number("1.5")}})
	if got["n"] != 1 || got["today"] != 0.0 {
		t.Errorf("单根 stats 异常: %v", got)
	}
	if got["chg5"] != nil || got["ma20"] != nil || got["above_ma20"] != nil {
		t.Errorf("单根应有若干 nil: %v", got)
	}
	if got["up_run"] != 0 || got["down_run"] != 0 {
		t.Errorf("单根连涨/连跌应为 0: %v", got)
	}
}

func TestEmMatchKinds(t *testing.T) {
	items := []Concept{
		{Code: "BK1", Name: "水产概念"},
		{Code: "BK2", Name: "机器人"},
		{Code: "BK3", Name: "脑机接口"},
		{Code: "BK4", Name: "量子"},
	}
	if c, _, how := EmMatch("水产概念", items); how != "exact" || c != "BK1" {
		t.Errorf("exact 失败: %v %v", c, how)
	}
	if _, en, how := EmMatch("水产xx", items); how != "-" {
		t.Errorf("无匹配应 -，got %v %v", en, how)
	}
	if c, en, how := EmMatch("脑机接口概念", items); how != "stem" || c != "BK3" || en != "脑机接口" {
		t.Errorf("stem 失败: %v %v %v", c, en, how)
	}
	if c, en, how := EmMatch("量子计算概念", items); how != "fuzzy" || c != "BK4" || en != "量子" {
		t.Errorf("fuzzy 失败: %v %v %v", c, en, how)
	}
	// 概念后缀去掉后 stem 命中
	if c, _, how := EmMatch("机器人概念", items); how != "stem" || c != "BK2" {
		t.Errorf("机器人概念应 stem->BK2，got %v %v", c, how)
	}
}

func TestTrendCacheRoundTrip(t *testing.T) {
	c := NewCache()
	c.Date = "20261114"
	c.ConceptsDate = "20261112"
	c.Concepts = []Concept{{Code: "BK9", Name: "测试概念", Pct: 1.5}}
	// em 日K
	kb, _ := json.Marshal([]Bar{{D: 20261001, O: 1, H: 2, L: 0.5, C: 1.5, A: 10, V: 100}})
	c.Kline["BK9:30"] = kb
	// 分时
	mb, _ := json.Marshal([]MinutePoint{{Time: "09:30", Price: 10, Vol: 100}})
	c.Kline["min:880999:20261111"] = mb

	tmp := t.TempDir()
	cp := filepath.Join(tmp, CacheFile)
	if err := WriteCache(cp, c); err != nil {
		t.Fatalf("WriteCache: %v", err)
	}
	// 结构键必须是 Python 的那几个
	var raw map[string]any
	b, _ := os.ReadFile(cp)
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("非法 JSON: %v", err)
	}
	for _, k := range []string{"ver", "date", "concepts", "concepts_date", "kline"} {
		if _, ok := raw[k]; !ok {
			t.Fatalf("缓存缺键 %s", k)
		}
	}
	if raw["ver"] != CacheVer {
		t.Errorf("ver 应为 %s", CacheVer)
	}
	back, err := ReadCache(cp)
	if err != nil {
		t.Fatalf("ReadCache: %v", err)
	}
	goldcmp.RequireEqual(t, "cache.concepts", goldcmp.Marshal(c.Concepts), goldcmp.Marshal(back.Concepts))
	goldcmp.RequireEqual(t, "cache.kline.BK9", goldcmp.Marshal(c.Kline["BK9:30"]), goldcmp.Marshal(back.Kline["BK9:30"]))
	goldcmp.RequireEqual(t, "cache.kline.min", goldcmp.Marshal(c.Kline["min:880999:20261111"]), goldcmp.Marshal(back.Kline["min:880999:20261111"]))

	// 读 Python 真实缓存（block_trend_cache.json）应能解析
	pyCache := filepath.Join("..", "..", "..", "block_trend_cache.json")
	if _, err := os.Stat(pyCache); err == nil {
		pc, err := ReadCache(pyCache)
		if err != nil {
			t.Fatalf("读 Python 缓存失败: %v", err)
		}
		if pc.Ver != CacheVer {
			t.Errorf("Python 缓存 ver=%s", pc.Ver)
		}
		if len(pc.Concepts) == 0 {
			t.Errorf("Python 缓存 concepts 为空")
		}
	}
}

// TestBlockKlineNotFound 三档全空 → 取不到。
// 原来这里还塞了个 `TdxDir: empty`（空的本机通达信目录，走 vipdoc 那一档）；
// 本机日线已删（2026-12-01），KlineOpts 里再没有那个字段，也没有那一档。
func TestBlockKlineNotFound(t *testing.T) {
	c := NewCache() // 空 concepts / 空 kline
	_, ok := BlockKline(KlineOpts{Name: "不存在", Days: 10, Src: "em", Online: false, Cache: c})
	if ok {
		t.Errorf("没有数据源时应返回未找到")
	}
	// 只有板块代码、没有在线客户端：src='tdx7709' 也不许编出行（没有本机退路了）
	d := blocksDataWithIndex("测试概念", "880999")
	_, ok = BlockKline(KlineOpts{Name: "测试概念", Days: 10, Src: "tdx7709", Online: true, Cli: nil, Cache: NewCache(), Data: d})
	if ok {
		t.Errorf("没有 7709 客户端却取到了日K：本机退路已删，应返回未找到")
	}
}

func TestMarketOfAndFmtD(t *testing.T) {
	for c, want := range map[string]int{"600519": 1, "000001": 0, "430047": 2, "880999": 1, "": 1} {
		if got := MarketOf(c); got != want {
			t.Errorf("market_of(%q)=%d want %d", c, got, want)
		}
	}
	if FmtD(20261114) != "2026-11-14" {
		t.Errorf("fmt_d int 失败: %q", FmtD(20261114))
	}
	if FmtD("2026111") != "2026111" {
		t.Errorf("fmt_d 短串失败")
	}
}

// TestIndexCodeOfOnlyFromGivenData 概念→880xxx 只问调用方给的板块数据（在线那一份）：
// 原来还有「按 tdx_dir 现解析一份」的退路（IndexCode/trendTdxDir），2026-12-01 一起删了。
func TestIndexCodeOfOnlyFromGivenData(t *testing.T) {
	d := blocksDataWithIndex("测试概念", "880999")
	if got := indexCodeOf("测试概念", d); got != "880999" {
		t.Errorf("indexCodeOf=%q，希望 880999", got)
	}
	if got := indexCodeOf("没这个概念", d); got != "" {
		t.Errorf("不存在的概念应给空码，got %q", got)
	}
	if got := indexCodeOf("测试概念", nil); got != "" {
		t.Errorf("没给板块数据（data=nil）只能给空码，got %q", got)
	}
}

// blocksDataWithIndex 造一份「只有一个概念段、带 880xxx 指数码」的板块数据。
// trend 现在只吃调用方喂进来的 *blocks.Data（本机目录那条路 2026-12-01 已删）。
func blocksDataWithIndex(name, code string) *blocks.Data {
	return &blocks.Data{
		Blocks: map[string]map[string]blocks.BlockMeta{"GN": {name: {Index: code}}},
	}
}
