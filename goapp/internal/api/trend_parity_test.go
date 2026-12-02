package api

// trend_parity_test.go —— 三个板块绑定 ↔ Python 金标准夹具的硬对拍。
//
// 夹具：testdata/golden/promo_20261113.json（tools\gen_go_golden_promo.py 从 Python 本体导出）
//   hot.concept / hot.style 各 25 行：name / cnt / codes **逐字节**相等；
//     （hot.industry 是 2026-12-02 加的第三档，Python 那侧没有对应物 ⇒ 夹具里没这一键，
//      对拍时只钉「本侧算出了形状正确的表」，见 TestHotBlocksGoldenPromo）
//   trend 按 kind 各 25 行：cnt/label/src/via/code/how/range/live/note + bars + s（21 个读数，1e-9 容差）。
//     `kind`/`key` 两列是 Go 侧新增（合并三档后 name 不再唯一），不进逐字节段，单独钉。
//
// 联网那一步在测试里用「夹具回放」的假 BarsClient 注入（离线、可重复）；
// 真站烟测另开一条 TDX_NET=1 门控的测试，连不上/非交易时段一律 SKIP 而不是 FAIL。

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/em"
	"dingpan/internal/engine"
	"dingpan/internal/goldcmp"
	"dingpan/internal/tdx"
	"dingpan/internal/trend"
)

const promoFixture = "promo_20261113.json"

// resetTrendMemo 清掉 TTL 内存缓存（Python 的 block_trend._MEM 是进程级的，
// Go 这边同一个测试进程里跑多个用例，必须逐个用例先清）。
func resetTrendMemo() {
	trendMemoMu.Lock()
	trendMemo = map[string]memoRec{}
	trendMemoMu.Unlock()
	// 2026-11-29 起 trend 里还多了一层「日K 跨调用共享缓存」和一个备用连接池（复盘 §7-B1/B3/C3）。
	// 它们按 (code,market,index,target) 跨调用复用 —— 用例之间必须一起清掉，
	// 否则后一个用例会吃到前一个用例那条假客户端喂进来的日K（现场：prev/bars 全是上一个用例的）。
	trend.ResetNetBars()
	trend.DropFallbackConn()
}

// ---------------- 夹具装载 ----------------

func loadPromoFixture(t *testing.T) map[string]any {
	t.Helper()
	v := goldcmp.Load(t, promoFixture)
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s 顶层不是 object", promoFixture)
	}
	return m
}

// realBlocksData 装载真实板块数据（GN/FG 全表），给 index_code 与 blocks_of 用。
// 首选 testdata 里的 **blocks_cache_20261113.json**：tools\gen_go_golden_promo.py 导出 promo
// 夹具的**同一轮**复制的板块宇宙 → 热度榜 cnt / 代表个股才有 100% 可言。
// 仓库根的 Python 缓存只当兜底：它跟着通达信客户端刷新而变（11-16 12:15、11-27 13:15 实测各变一次，
// 拿它当板块源会让夹具假红 73/150 处，跟 Go 实现无关）。找不到就 SKIP（CI 上可能没有板块缓存）。
func realBlocksData(t *testing.T) *blocks.Data {
	t.Helper()
	cands := []string{goldcmp.Path(t, "blocks_cache_20261113.json")}
	if wd, err := os.Getwd(); err == nil {
		root := filepath.Dir(filepath.Dir(filepath.Dir(wd))) // …\DINGPAN
		cands = append(cands,
			filepath.Join(root, "tdx_blocks_cache.json"),
			filepath.Join(root, "goapp", "tdx_blocks_cache.json"),
			goldcmp.Path(t, "probe_go_blocks_cache.json"),
		)
	}
	for _, p := range cands {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		d, fetchedAt, err := blocks.LoadStaleCache(p)
		if err != nil || d == nil || len(d.Blocks["GN"]) == 0 {
			continue
		}
		t.Logf("板块数据：%s（GN %d 个 / FG %d 个，缓存取于 %q）", filepath.Base(p),
			len(d.Blocks["GN"]), len(d.Blocks["FG"]), fetchedAt)
		return d
	}
	t.Skip("没有板块数据缓存（tdx_blocks_cache.json 读不到）")
	return nil
}

// goldenEngine 用 Python 发布的当日状态夹具装一台引擎（OutDir 指到临时目录，绝不写脏原文件）。
//
// 状态夹具只认 `promo_state_20261113.json`：`tools\gen_go_golden_promo.py` 与 promo 夹具
// **同一轮**导出（101 只）。`e2e_state_20261113.json` 是 11-13 收盘那轮的快照，行集不同 →
// 截断列（concept_blocks/style_blocks）的共现热度就不同 → 代表个股会差一只，
// 所以不能拿来硬对拍。
func goldenEngine(t *testing.T, d *blocks.Data) *engine.Engine {
	t.Helper()
	statePath := goldcmp.Path(t, "promo_state_20261113.json")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("缺夹具 %s：跑 python tools\\gen_go_golden_promo.py --date 20261113 导出（与 promo 夹具同轮）",
			statePath)
	}
	t.Logf("当日状态夹具：%s", filepath.Base(statePath))
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state_20261113.json"), raw, 0o644); err != nil {
		t.Fatalf("写临时状态: %v", err)
	}
	m := engine.New(engine.DefaultOptions()) // StyleMax=4 / ConceptMax=5，与夹具生成器一致
	m.Opts.Date = "20261113"
	m.Opts.OutDir = dir
	m.Opts.Fresh = false
	m.Bl = &blocksAdapter{d: d}
	m.Now = func() time.Time { return time.Date(2026, 11, 13, 15, 5, 0, 0, time.Local) }
	if err := m.LoadState(); err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if len(m.State) == 0 {
		t.Fatalf("LoadState 后状态为空")
	}
	return m
}

// ---------------- 计数式对拍 ----------------

// countCells 递归数叶子单元格并统计差异，返回 (cells, diffs, 前几条差异)。
// 数字按 1e-9（绝对或相对）容差，字符串/布尔逐字节。
func countCells(path string, a, b any, diffs *[]string) int {
	n := 0
	switch av := a.(type) {
	case map[string]any:
		bm, ok := b.(map[string]any)
		if !ok {
			*diffs = append(*diffs, fmt.Sprintf("%s: 类型不同 golden=object got=%T", orDot(path), b))
			return 1
		}
		keys := map[string]bool{}
		for k := range av {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		list := make([]string, 0, len(keys))
		for k := range keys {
			list = append(list, k)
		}
		sort.Strings(list)
		for _, k := range list {
			n += countCells(joinDot(path, k), av[k], bm[k], diffs)
		}
	case []any:
		bl, ok := b.([]any)
		if !ok {
			*diffs = append(*diffs, fmt.Sprintf("%s: 类型不同 golden=array got=%T", orDot(path), b))
			return 1
		}
		if len(av) != len(bl) {
			*diffs = append(*diffs, fmt.Sprintf("%s: 根数不同 golden=%d got=%d", orDot(path), len(av), len(bl)))
			return 1
		}
		for i := range av {
			n += countCells(fmt.Sprintf("%s[%d]", orDot(path), i), av[i], bl[i], diffs)
		}
	default:
		n = 1
		if !leafEq(a, b) {
			*diffs = append(*diffs, fmt.Sprintf("%s: golden=%v got=%v", orDot(path), a, b))
		}
	}
	return n
}

func leafEq(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	af, aok := numOf(a)
	bf, bok := numOf(b)
	if aok && bok {
		if af == bf {
			return true
		}
		if math.IsNaN(af) && math.IsNaN(bf) {
			return true
		}
		d := math.Abs(af - bf)
		return d <= 1e-9 || d/math.Max(1.0, math.Abs(af)) <= 1e-9
	}
	if ab, ok := a.(bool); ok {
		bb, ok2 := b.(bool)
		return ok2 && ab == bb
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

func numOf(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

func orDot(p string) string {
	if p == "" {
		return "$"
	}
	return p
}

func joinDot(p, k string) string {
	if p == "" {
		return k
	}
	return p + "." + k
}

func head(diffs []string, n int) string {
	if len(diffs) == 0 {
		return ""
	}
	if len(diffs) > n {
		return strings.Join(diffs[:n], "\n  ") + fmt.Sprintf("\n  …共 %d 处", len(diffs))
	}
	return strings.Join(diffs, "\n  ")
}

// ---------------- fmt_amt 边界 ----------------

func TestFmtAmtPyEdges(t *testing.T) {
	// 期望值全部由 Python 本体 zt_monitor.fmt_amt 跑出来（见 goapp\debug\fmtamt.out），
	// 不许按 Go 的直觉改。
	cases := []struct {
		in   any
		want string
	}{
		{nil, "-"},
		{9999.4, "9999"},       // <1e4 → '%.0f'
		{10000.0, "1万"},        // 刚好 1e4
		{9999.5, "10000"},      // 仍 <1e4 → '%.0f'，半偶 → 10000（Python 同）
		{99999999.5, "10000万"}, // 差一点点就到 1e8，但仍走万档 → '%.0f' 进位
		{1.005e8, "1.00亿"},     // 1.005e8/1e8 的最近双精度是 1.00499…，'%.2f' → 1.00
		{100499999.0, "1.00亿"}, // 1.00499999 亿 → 1.00
		{1e8, "1.00亿"},         // 刚好 1e8
		{5.257e7, "5257万"},     // 夹具里的 中马传动(5257万)
		{1.78e8, "1.78亿"},      // 夹具里的 北纬科技(1.78亿)
		{-5.257e7, "-5257万"},   // 负数：按绝对值判档，符号留在数字里
		{-1e8, "-1.00亿"},
		{-9999.0, "-9999"},
		{0.5, "0"}, // '%.0f' 平局取偶
		{1.5, "2"},
		{2.5, "2"},
		{4.5, "4"},
		{-0.5, "-0"}, // 负零也要带符号（Python 同）
		{0.0, "0"},
		{"12345", "1万"}, // **偏离**：Python fmt_amt 收到 str 会 TypeError（abs 报错），Go 这边按数字宽松处理
	}
	for _, c := range cases {
		got := fmtAmt(c.in)
		if got != c.want {
			t.Errorf("fmt_amt(%v) = %q，希望 %q", c.in, got, c.want)
		}
	}
	// pyFmt 与 Python '%' 的半偶舍入一致性（Go 的 fmt.Sprintf 也走同一规则，这里钉死）
	for _, p := range []struct {
		v    float64
		prec int
		want string
	}{{0.125, 2, "0.12"}, {0.135, 2, "0.14"}, {2.675, 2, "2.67"}, {-2.675, 2, "-2.67"},
		{1.005, 2, "1.00"}, {2.5, 2, "2.50"}, {9999.99995, 0, "10000"}} {
		if got := pyFmt(p.v, p.prec); got != p.want {
			t.Errorf("'%%.%df' %% %v = %q，希望 %q", p.prec, p.v, got, p.want)
		}
	}
}

// ---------------- HotBlocks ↔ 夹具 hot ----------------

func TestHotBlocksGoldenPromo(t *testing.T) {
	fx := loadPromoFixture(t)
	d := realBlocksData(t)
	m := goldenEngine(t, d)
	rows := hotRowsTyped(m.RowsForOutput()) // RowsForOutput 内部已 RankHotBlocks
	if len(rows) == 0 {
		t.Fatalf("状态夹具里没有输出行")
	}
	sealed := 0
	for _, r := range rows {
		if r.Status == "sealed" {
			sealed++
		}
	}
	t.Logf("行=%d（sealed=%d）", len(rows), sealed)

	hot, _ := fx["hot"].(map[string]any)
	cells, diffs := 0, []string{}
	// 三档都走一遍（hotKinds 的固定序）。**行业档 Python 那侧没有对应物**（zt_gui.py 只有
	// 概念/风格两档热度榜），所以夹具里没这一键时不比对数值，但仍然要钉「Go 这侧算出了一张
	// 形状正确的表」——以前这里是 `style := kind=="style"`，多一档会被静默当概念榜，
	// 有数据、画得出来，其实一档都不是那个口径。
	for _, kind := range hotKinds {
		gold, _ := hot[kind].([]any)
		if len(gold) == 0 && kind != KindIndustry {
			t.Skipf("夹具 hot.%s 段为空（导出可能被打断）：重跑 tools\\gen_go_golden_promo.py", kind)
		}
		if len(gold) > 0 && len(gold) != hotTopN {
			t.Fatalf("%s：夹具行数=%d，应为 %d（每档只留前 25）", kind, len(gold), hotTopN)
		}
		got := buildHotBlocks(rows, m.Bl, kind)
		if len(gold) == 0 {
			// 无对照的一档：只钉形状与「每档 ≤25、cnt>0 ⇒ codes 非空」这几条通则。
			if len(got) == 0 {
				t.Errorf("%s：Go 侧算出空表——真实板块表里行业列不该整列为空（未标行业的会归 %q 桶）", kind, hyUnlabeled)
			}
			if len(got) > hotTopN {
				t.Errorf("%s：%d 行，超过每档上限 %d", kind, len(got), hotTopN)
			}
			for i, r := range got {
				if r["name"].(string) == "" {
					t.Errorf("%s[%d] 板块名为空", kind, i)
				}
				if c, _ := numOf(r["cnt"]); c > 0 && r["codes"].(string) == "" {
					t.Errorf("%s[%d] %q：热度 %v 却没有代表个股", kind, i, r["name"], r["cnt"])
				}
			}
			t.Logf("%s：无 Python 对照（Go 新增维度），本侧 %d 行", kind, len(got))
			continue
		}
		if len(got) != len(gold) {
			t.Errorf("%s：行数 golden=%d got=%d", kind, len(gold), len(got))
		}
		n := 0
		for i := range gold {
			gm := gold[i].(map[string]any)
			var gr any = map[string]any{}
			if i < len(got) {
				gr = got[i]
			}
			n += countCells("hot."+kind+"["+strconv.Itoa(i)+"]", gm, goldcmp.Marshal(gr), &diffs)
			// 逐字节：name/codes 必须完全相等；cnt 必须是同一个整数
			if i < len(got) {
				if got[i]["name"] != gm["name"] {
					t.Errorf("%s[%d] name 不等：golden=%q got=%q", kind, i, gm["name"], got[i]["name"])
				}
				if got[i]["codes"] != gm["codes"] {
					t.Errorf("%s[%d] codes 逐字节不等：\n  golden=%q\n  got   =%q",
						kind, i, gm["codes"], got[i]["codes"])
				}
				wc, _ := numOf(gm["cnt"])
				gc, _ := numOf(got[i]["cnt"])
				if int(wc) != int(gc) {
					t.Errorf("%s[%d] cnt golden=%v got=%v", kind, i, gm["cnt"], got[i]["cnt"])
				}
			}
		}
		cells += n
		t.Logf("%s：%d 行 × 3 列 = %d 单元格", kind, len(gold), n)
	}
	if len(diffs) > 0 {
		t.Errorf("hot 对拍 diff=%d cells=%d\n  %s", len(diffs), cells, head(diffs, 12))
	}
	t.Logf("hot 合计 cells=%d diff=%d（每档 25 行 × name/cnt/codes，共三档）", cells, len(diffs))
}

// ---------------- BlockTrend ↔ 夹具 trend（夹具回放，不联网） ----------------

// fixtureBarsClient 把夹具里的 bars 回放成 7709 0x052d 的应答（含 up/down 涨跌家数）。
type fixtureBarsClient struct {
	byCode   map[string][]tdx.Bar
	mins     map[string][]tdx.MinutePoint
	days     map[string]map[int]*tdx.BarOHLC // 0x0fb5 逐日聚合的 OHLC（fill_online 用）
	calls    int
	minCalls int
}

func (f *fixtureBarsClient) Bars(market int, code string, category, start, count int,
	index *bool) ([]tdx.Bar, error) {
	f.calls++
	if start != 0 {
		return nil, nil // 夹具只有一页
	}
	return f.byCode[code], nil
}

func (f *fixtureBarsClient) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	f.minCalls++
	return f.mins[code], nil
}

func (f *fixtureBarsClient) DayBar(market int, code string, date int, maxRows int) (*tdx.BarOHLC, error) {
	if m, ok := f.days[code]; ok {
		if b, ok2 := m[date]; ok2 {
			return b, nil
		}
	}
	return nil, fmt.Errorf("夹具不提供逐笔")
}

// barsFromFixture 夹具里的一条 bar → tdx.Bar（7709 解出来的形态）。
func barsFromFixture(t *testing.T, list []any) []tdx.Bar {
	t.Helper()
	out := make([]tdx.Bar, 0, len(list))
	for _, v := range list {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("bar 不是 object：%v", v)
		}
		f, _ := numOf(m["d"])
		up, _ := numOf(m["up"])
		dn, _ := numOf(m["down"])
		o, _ := numOf(m["o"])
		h, _ := numOf(m["h"])
		l, _ := numOf(m["l"])
		c, _ := numOf(m["c"])
		a, _ := numOf(m["a"])
		vv, _ := numOf(m["v"])
		out = append(out, tdx.Bar{
			D: strconv.Itoa(int(f)), O: o, H: h, L: l, C: c,
			Vol: vv, Amount: a, Up: int64(up), Down: int64(dn),
		})
	}
	return out
}

// trendFixtureKind 夹具行上的 kind；旧夹具（Python 只导概念档）没有这一列 ⇒ 按 concept 算。
func trendFixtureKind(r map[string]any) string {
	k, _ := r["kind"].(string)
	if k == "" {
		return KindConcept
	}
	return k
}

// trendGoldenCols 夹具与本侧**共有**的列（逐字节对拍用这一组）。
// `key` 不在里面：它是 Go 侧新增的身份列（`api.TrendRowKey`，合并三档后 name 不再唯一），
// Python 那半边没有这一列 ⇒ 拿进对拍只会假红；`kind` 也一样，只有当夹具里带上时才比。
// 这两列单独钉（见下面的 kind/key 段），不混进逐字节段。
var trendGoldenCols = []string{"name", "cnt", "label", "src", "via", "code", "how",
	"range", "live", "note", "bars", "s"}

// trendHowOfKind 7709 成功行里 `how` 的期望值：概念仍是 "gn"（与 Python 夹具逐字节一致），
// 风格 "fg"、行业 "hy" 是 2026-12-02 新增的 Go 侧维度。
func trendHowOfKind(kind string) string {
	switch kind {
	case KindStyle:
		return "fg"
	case KindIndustry:
		return "hy"
	}
	return "gn"
}

func TestBlockTrendGoldenPromo(t *testing.T) {
	resetTrendMemo()
	fx := loadPromoFixture(t)
	d := realBlocksData(t)
	gold, _ := fx["trend"].([]any)
	if len(gold) == 0 {
		t.Skip("夹具 trend 段为空（导出可能被打断或 --no-trend）：重跑 tools\\gen_go_golden_promo.py")
	}
	// 行数钉子从「整段 25」改成**按 kind 各 25**：三档合并后整段最多 75 行，
	// 只钉整段条数等于没钉（少了哪一档都看不出来）。
	perKind := map[string]int{}
	names := make([]trendName, 0, len(gold))
	cli := &fixtureBarsClient{byCode: map[string][]tdx.Bar{}}
	for _, v := range gold {
		r := v.(map[string]any)
		nm, _ := r["name"].(string)
		code, _ := r["code"].(string)
		cnt, _ := numOf(r["cnt"])
		kind := trendFixtureKind(r)
		perKind[kind]++
		names = append(names, trendName{Name: nm, Cnt: int(cnt), Kind: kind})
		cli.byCode[code] = barsFromFixture(t, r["bars"].([]any))
	}
	for _, kind := range hotKinds { // 只有夹具里出现的那几档必须各 25（不放宽成「随便几行」）
		if n, ok := perKind[kind]; ok && n != hotTopN {
			t.Errorf("夹具 trend 里 %s 档行数=%d，应为 %d（每档热度榜前 25）", kind, n, hotTopN)
		}
	}
	for kind := range perKind {
		if kind != KindConcept && kind != KindStyle && kind != KindIndustry {
			t.Errorf("夹具 trend 里出现未知 kind=%q（钉子：hotKinds 之外的档不进走势页）", kind)
		}
	}
	t.Logf("夹具 trend：%d 行（%v）", len(gold), perKind)
	tgt := 20261113
	sp := trendSpec{
		Names: names, Days: 100, Src: "auto", Online: true, Target: tgt,
		Data: d, Cli: cli, Cache: &trendCache{c: trend.NewCache()},
	}
	got := buildBlockTrend(sp)
	if len(got) != len(gold) {
		t.Errorf("trend 行数 golden=%d got=%d", len(gold), len(got))
	}
	cells, diffs := 0, []string{}
	for i := range gold {
		gm := gold[i].(map[string]any)
		var gr any = map[string]any{}
		if i < len(got) {
			gr = onlyKeys(got[i], trendGoldenCols...)
		}
		cells += countCells("trend["+strconv.Itoa(i)+"]", onlyKeys(gm, trendGoldenCols...),
			goldcmp.Marshal(gr), &diffs)
	}
	if len(diffs) > 0 {
		t.Errorf("trend 对拍 diff=%d cells=%d\n  %s", len(diffs), cells, head(diffs, 15))
	}
	t.Logf("trend 合计 cells=%d diff=%d（假 7709 回放 %d 次请求）", cells, len(diffs), cli.calls)

	// 主路标记：这台机器上夹具里的板块全走 via='7709' / src='通达信7709'，
	// `how` 按档分（概念 gn、风格 fg、行业 hy）；每行还必须带上 kind 与 key。
	for i, r := range got {
		kind, _ := r["kind"].(string)
		name, _ := r["name"].(string)
		if kind == "" {
			t.Errorf("trend[%d] %q 没有 kind：合并三档后没这一列就分不清是哪口径的行", i, name)
		}
		if r["via"] != "7709" || r["src"] != "通达信7709" {
			t.Errorf("trend[%d] 主路标记不符：via=%v src=%v", i, r["via"], r["src"])
		}
		if want := trendHowOfKind(kind); r["how"] != want {
			t.Errorf("trend[%d] %q（kind=%q）how=%v，希望 %v", i, name, kind, r["how"], want)
		}
		if want := TrendRowKey(kind, name); r["key"] != want {
			t.Errorf("trend[%d] key=%v，希望 %q（界面上两行同名的板块靠它区分）", i, r["key"], want)
		}
		if bs, ok := r["bars"].([]trend.Bar); ok && len(bs) != 100 {
			t.Errorf("trend[%d] bars 根数=%d，应为 100", i, len(bs))
		}
	}
}

// TestTrendStatsFixtureFields 单独钉 trend_stats 的 21 个读数键（防接线漂移）。
func TestTrendStatsFixtureFields(t *testing.T) {
	fx := loadPromoFixture(t)
	gold, _ := fx["trend"].([]any)
	wantKeys := []string{"above_ma20", "breadth20", "chg", "chg20", "chg5", "chg60", "down_run",
		"down_today", "from_hi", "from_lo", "hi", "last", "lo", "ma20", "ma5", "n", "new_hi",
		"range", "today", "up_run", "up_today"}
	cells, diffs := 0, []string{}
	for i, v := range gold {
		r := v.(map[string]any)
		s := trend.TrendStats(r["bars"].([]any))
		got := goldcmp.Marshal(s)
		gm, _ := got.(map[string]any)
		if len(gm) != len(wantKeys) {
			t.Errorf("trend_stats[%d] 键数=%d，应为 %d（%v）", i, len(gm), len(wantKeys), keysOf(gm))
		}
		for _, k := range wantKeys {
			if _, ok := gm[k]; !ok {
				t.Errorf("trend_stats[%d] 缺键 %s", i, k)
			}
		}
		cells += countCells("s["+strconv.Itoa(i)+"]", r["s"], gm, &diffs)
	}
	if len(diffs) > 0 {
		t.Errorf("trend_stats 对拍 diff=%d cells=%d\n  %s", len(diffs), cells, head(diffs, 15))
	}
	t.Logf("trend_stats 合计 cells=%d diff=%d（概念数=%d × 21 字段）", cells, len(diffs), len(gold))
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------------- BlockMinute（离线回放） ----------------

func TestBlockMinuteReplay(t *testing.T) {
	resetTrendMemo()
	d := realBlocksData(t)
	pts := []tdx.MinutePoint{
		{Time: "09:30", Price: 1000, Vol: 10},
		{Time: "09:31", Price: 1010, Vol: 20},
		{Time: "09:32", Price: 990, Vol: 30},
		{Time: "09:33", Price: 1005, Vol: 40},
	}
	bar := []tdx.Bar{{D: "20261112", O: 980, H: 1020, L: 970, C: 1000, Vol: 1, Amount: 1, Up: 3, Down: 2},
		{D: "20261113", O: 1000, H: 1010, L: 990, C: 1005, Vol: 1, Amount: 1, Up: 4, Down: 1}}
	cli := &fixtureBarsClient{byCode: map[string][]tdx.Bar{"880951": bar},
		mins: map[string][]tdx.MinutePoint{"880951": pts}}
	// 用夹具里的真实概念名 → 真板块表能解出 880xxx；本机 vipdoc 没有 .day，
	// 昨收必须回落到 7709 在线K线（与 Python 同一修复）。
	name := "新能源车"
	if _, ok := d.Blocks["GN"][name]; !ok {
		t.Skipf("板块表里没有 %s，换夹具日期后需要更新用例", name)
	}
	sp := trendSpec{Data: d, Cli: cli, Cache: &trendCache{c: trend.NewCache()}, Target: 20261113}
	got := buildBlockMinute(name, 20261113, "", sp)
	if got == nil {
		t.Fatalf("BlockMinute 取不到（夹具回放应该有分时）")
	}
	code, _ := got["code"].(string)
	if code == "" {
		t.Errorf("code 为空")
	}
	if got["prev_src"] != "7709在线K线" {
		t.Errorf("prev_src=%v，希望 7709在线K线（本机没有板块 .day）", got["prev_src"])
	}
	prev := numPtr(got["prev"])
	if prev == nil || *prev != 1000 {
		t.Errorf("prev=%v，希望 1000（date 之前最后一根）", got["prev"])
	}
	st, _ := got["stats"].(map[string]any)
	if st == nil {
		t.Fatalf("stats 缺失（Python 原键）")
	}
	if _, has := got["s"]; has {
		t.Errorf("多出 `s` 键：API.md §4.1 已统一用 stats，别再造别名")
	}
	for _, k := range []string{"open", "open_chg", "close", "chg", "high", "high_t", "low",
		"low_t", "am_chg", "pm_chg", "tail_chg", "above_prev"} {
		if _, ok := st[k]; !ok {
			t.Errorf("minute_stats 缺键 %s", k)
		}
	}
	if st["open_chg"] == nil {
		t.Errorf("open_chg 为空（prev 有值时必须算得出）")
	}
	if tail, ok := st["tail_chg"]; ok && tail != nil {
		t.Errorf("tail_chg=%v，点数<=31 时应为 None", tail)
	}
	if ab, _ := numOf(st["above_prev"]); ab != 0.75 {
		t.Errorf("above_prev=%v，希望 0.75（3/4 点在昨收上方）", ab)
	}
	if label, _ := got["label"].(string); !strings.Contains(label, "昨收取自7709在线K线") {
		t.Errorf("label=%q，应标出昨收来源", label)
	}
}

// ---------------- 只走在线（7709）那条路 ----------------
//
// realTdxDir 已删除（2026-12-01）：它找的是「本机装了通达信、vipdoc\sh\lday\sh880951.day 在册」，
// 好让用例能演「本机明明有日线但就是不用它」。现在 `trend.DayPath`/`ReadDayFile` 整个没了，
// 也没有 `trendSpec.TdxDir` 这个字段 —— 那条路连读都读不到，无从演起。
// 板块宇宙只有在线一份（见 api.EngineSource.loadBlockData / blocks.FetchOnlineFiles）。

// TestBlockTrendOnlineOnly 钉概念日K **只走在线**（2026-11-28 的取数清理，2026-12-01 收尾）：
//   - 断网时一行都不给（没有「本机日线」这条退路，也不给半截数据）；
//   - 老参数 src='tdx'（原本只走本机 vipdoc）按 auto 归一，同样取不到东西；
//   - 联网时给的是 7709 在线K线：via='7709'、含目标日那根、每根带板块涨/跌家数、note 为空。
//
// 改名说明：这条原来叫 TestBlockTrendIgnoresLocalVipdoc，还要先 `realTdxDir` 找一个
// 「本机明明有 sh880951.day（末根 20261110、收 1731.01）」的安装目录来演「有也不用」。
// 本机 .day 的读取（trend.DayPath/ReadDayFile）与 trendSpec.TdxDir 都删了（2026-12-01），
// 那半截无从演起，于是去掉目录那一档、留下还能证的两件事。
func TestBlockTrendOnlineOnly(t *testing.T) {
	resetTrendMemo()
	d := realBlocksData(t)
	for _, src := range []string{"auto", "tdx7709", "tdx"} {
		sp := trendSpec{
			Names: []trendName{{Name: "新能源车", Cnt: 11, Kind: KindConcept}},
			Days:  100, Src: src, Online: false, Target: 20261113,
			Data: d, Cache: &trendCache{c: trend.NewCache()},
		}
		if got := buildBlockTrend(sp); len(got) != 0 {
			t.Errorf("src=%s 断网：取到 %d 行，希望 0（本机 vipdoc 已不作数据源）", src, len(got))
		}
	}
	fake := &fixtureBarsClient{byCode: map[string][]tdx.Bar{"880951": {
		{D: "20261112", O: 1700, H: 1720, L: 1690, C: 1710.5, Up: 120, Down: 300},
		{D: "20261113", O: 1710, H: 1730, L: 1681, C: 1681.55, Up: 108, Down: 974},
	}}}
	sp := trendSpec{
		Names: []trendName{{Name: "新能源车", Cnt: 11, Kind: KindConcept}}, Days: 100, Src: "auto",
		Online: true, Target: 20261113, Data: d, Cli: fake,
		Cache: &trendCache{c: trend.NewCache()},
	}
	got := buildBlockTrend(sp)
	if len(got) != 1 {
		t.Fatalf("联网时取到 %d 行，应为 1", len(got))
	}
	r := got[0]
	if r["via"] != "7709" || r["src"] != "通达信7709" {
		t.Errorf("via=%v src=%v，希望 7709 / 通达信7709", r["via"], r["src"])
	}
	if r["label"] != "通达信 880951（7709 在线K线）" {
		t.Errorf("label=%q", r["label"])
	}
	bs, _ := r["bars"].([]trend.Bar)
	if len(bs) != 2 || bs[len(bs)-1].D != 20261113 || bs[len(bs)-1].C != 1681.55 {
		t.Fatalf("bars=%d 末根=%+v，希望 2 根、末根 20261113/1681.55（不是本机的 20261110/1731.01）",
			len(bs), bs[len(bs)-1])
	}
	s, _ := r["s"].(map[string]any)
	if s["up_today"] == nil || s["down_today"] == nil {
		t.Errorf("在线口径必须带当日涨/跌家数，got up=%v down=%v", s["up_today"], s["down_today"])
	}
	for _, bad := range []string{"vipdoc", "vipdoc+fill"} {
		if r["via"] == bad {
			t.Errorf("via=%v：本机日线路径已删除", r["via"])
		}
	}
	if r["note"] != "" {
		t.Errorf("note=%q，在线取到当天时不应有降级说明", r["note"])
	}
	t.Logf("联网 via=%v label=%q s.up_today=%v", r["via"], r["label"], s["up_today"])
}

// TestBlockTrendVipdocFill 已删除（2026-11-28 取数清理）：「本机日线 + 7709 分笔逐日补根」
// （via='vipdoc+fill'）这条退路连同 `fill_online` 一起从取数路径里撤掉了；
// 它防的是「本机日线不新」，而现在根本不读本机日线。替代钉子见 TestBlockTrendOnlineOnly。

// ---------------- 东财分支（via='em'，夹具注入，不联网） ----------------

// fakeEM 回放 em_concepts / em_bars（概念表 + BKxxxx 日K）。
type fakeEM struct {
	concepts []em.Concept
	bars     map[string][]em.KBar
	calls    int
}

func (f *fakeEM) Concepts() ([]em.Concept, error) {
	f.calls++
	return f.concepts, nil
}

func (f *fakeEM) Bars(code string, n int) ([]em.KBar, error) {
	return f.bars[code], nil
}

func TestBlockTrendEastMoney(t *testing.T) {
	resetTrendMemo()
	d := realBlocksData(t)
	name := "新能源车"
	if _, ok := d.Blocks["GN"][name]; !ok {
		t.Skipf("板块表里没有 %s", name)
	}
	lists := []em.Concept{{Code: "BK1100", Name: "新能源车", Pct: 1.23},
		{Code: "BK0900", Name: "氢能概念", Pct: -2.0}}
	kbars := []em.KBar{
		{D: 20261111, O: 100, C: 101, H: 102, L: 99, V: 10, A: 1000},
		{D: 20261112, O: 101, C: 103, H: 104, L: 100, V: 11, A: 1100},
		{D: 20261113, O: 103, C: 102, H: 105, L: 101, V: 12, A: 1200},
	}
	fe := &fakeEM{concepts: lists, bars: map[string][]em.KBar{"BK1100": kbars}}
	// 没有 7709（Cli=nil）、也没有本机日线那一档（2026-12-01 已删）→ 第三档：东财
	// 名单必须写明 kind：生产里名单来自快照（每项都带档），而**东财这档兜底只认 concept**
	// （`runBlockKline` 的 emOK；kind 传空在这一侧不算概念，见 TestBlockTrendEmFallbackOnlyForConcept）。
	sp := trendSpec{
		Names: []trendName{{Name: name, Cnt: 11, Kind: KindConcept}}, Days: 3, Src: "auto", Online: true,
		Target: 20261113, Data: d, EM: fe, Cache: &trendCache{c: trend.NewCache()},
	}
	got := buildBlockTrend(sp)
	if len(got) != 1 {
		t.Fatalf("取到 %d 行，应为 1（东财这一档没走通？）", len(got))
	}
	r := got[0]
	if r["via"] != "em" || r["src"] != "东财" || r["how"] != "exact" {
		t.Errorf("via=%v src=%v how=%v，希望 em/东财/exact", r["via"], r["src"], r["how"])
	}
	if r["code"] != "BK1100" {
		t.Errorf("code=%v，希望 BK1100", r["code"])
	}
	if r["label"] != "东财 BK1100 新能源车" {
		t.Errorf("label=%q，希望「东财 BK1100 新能源车」（exact 不带近似名后缀）", r["label"])
	}
	if r["note"] != "东财概念口径，成分股与通达信同名概念不完全一致" {
		t.Errorf("note=%q", r["note"])
	}
	if v, _ := pyFloat(r["live"]); v != 0 {
		t.Errorf("live=%v，希望 0", r["live"])
	}
	bs, _ := r["bars"].([]trend.Bar)
	if len(bs) != 3 || bs[2].C != 102 {
		t.Errorf("bars=%d 末收=%v", len(bs), bs[len(bs)-1].C)
	}
	s, _ := r["s"].(map[string]any)
	if s["range"] != "2026-11-11~2026-11-13" {
		t.Errorf("s.range=%v", s["range"])
	}
	for _, k := range []string{"breadth20", "up_today", "down_today"} {
		if s[k] != nil {
			t.Errorf("东财根没有涨跌家数：%s=%v，希望 nil", k, s[k])
		}
	}
	// 概念表一天只取一次；日K 落进缓存后键名与 Python 一致
	if fe.calls != 1 {
		t.Errorf("概念表取了 %d 次，希望 1 次", fe.calls)
	}
	if _, ok := sp.Cache.c.Kline["BK1100:3"]; !ok {
		t.Errorf("缓存缺键 BK1100:3（Python em_bars 的键形如 '<code>:<n>'），现有=%v", keysOfRaw(sp.Cache.c.Kline))
	}
	if !sp.Cache.dirty {
		t.Errorf("缓存应被标脏（下一轮才落盘）")
	}
}

// keysOfRaw 打印缓存键（排查用）。
func keysOfRaw(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------------- TTL 内存缓存（block_trend.py:50-61 / 628-656） ----------------

func TestTrendMemoTTL(t *testing.T) {
	resetTrendMemo()
	d := realBlocksData(t)
	name := "新能源车"
	if _, ok := d.Blocks["GN"][name]; !ok {
		t.Skipf("板块表里没有 %s", name)
	}
	one := []tdx.Bar{{D: "20261113", O: 1, H: 2, L: 0.5, C: 1.5, Vol: 1, Amount: 1, Up: 2, Down: 3}}
	cli := &fixtureBarsClient{byCode: map[string][]tdx.Bar{"880951": one},
		mins: map[string][]tdx.MinutePoint{"880951": {{Time: "09:30", Price: 1, Vol: 1},
			{Time: "09:31", Price: 2, Vol: 2}}}}
	sp := trendSpec{Names: []trendName{{Name: name, Cnt: 1, Kind: KindConcept}}, Days: 5, Src: "auto",
		Online: true, Data: d, Cli: cli, Cache: &trendCache{c: trend.NewCache()}}
	if len(buildBlockTrend(sp)) != 1 {
		t.Fatalf("第一次没取到")
	}
	barCalls := cli.calls
	if len(buildBlockTrend(sp)) != 1 {
		t.Fatalf("第二次（memo）没取到")
	}
	if cli.calls != barCalls {
		t.Errorf("目标日=今天，300 秒内应走 memo：7709 请求 %d → %d", barCalls, cli.calls)
	}
	// 换参数 = 换键（Python 的键里带 days/src/online/target/today）
	sp2 := sp
	sp2.Src = "tdx7709"
	buildBlockTrend(sp2)
	if cli.calls == barCalls {
		t.Errorf("src 变了还不重取（键里必须有 src）")
	}
	barCalls = cli.calls
	// 历史目标日 → ttl=永久：第二次仍不取（键里带 target_date）
	sp3 := sp
	sp3.Target = 20261113
	buildBlockTrend(sp3)
	hist := cli.calls
	buildBlockTrend(sp3)
	if cli.calls != hist {
		t.Errorf("历史目标日应永久缓存：%d → %d", hist, cli.calls)
	}
	// 过期记录要重取
	trendMemoMu.Lock()
	for k := range trendMemo {
		trendMemo[k] = memoRec{at: time.Now().Add(-400 * time.Second), val: trendMemo[k].val}
	}
	trendMemoMu.Unlock()
	buildBlockTrend(sp)
	if cli.calls == hist {
		t.Errorf("TTL 过了还不重取（300 秒那条）")
	}
	// 分时：当天 30 秒内走 memo
	d0 := time.Now().Format("20060102")
	dd, _ := strconv.Atoi(d0)
	sp4 := sp
	if buildBlockMinute(name, dd, "", sp4) == nil {
		t.Fatalf("分时第一次没取到")
	}
	m1 := cli.minCalls
	if buildBlockMinute(name, dd, "", sp4) == nil {
		t.Fatalf("分时第二次（memo）没取到")
	}
	if cli.minCalls != m1 {
		t.Errorf("当天分时 30 秒内应走 memo：0x0fb4 请求 %d → %d", m1, cli.minCalls)
	}
	// 历史日 = 永久；且要落进 block_trend_cache.json 的 'min:<code>:<date>' 键
	if buildBlockMinute(name, 20261113, "", sp4) == nil {
		t.Fatalf("历史分时没取到")
	}
	if _, ok := sp4.Cache.c.Kline["min:880951:20261113"]; !ok {
		t.Errorf("历史分时没写进缓存（键 min:880951:20261113），现有=%v", keysOfRaw(sp4.Cache.c.Kline))
	}
	if !sp4.Cache.dirty {
		t.Errorf("缓存应被标脏")
	}
	m2 := cli.minCalls
	buildBlockMinute(name, 20261113, "", sp4)
	if cli.minCalls != m2 {
		t.Errorf("历史日分时应永久缓存：%d → %d", m2, cli.minCalls)
	}
}

// minDateClient 分时按 (code,date) 给的假客户端：用来演「周末/节假日要当天分时 → 回退最近交易日」。
type minDateClient struct {
	bars  []tdx.Bar
	mins  map[int][]tdx.MinutePoint
	calls []int
}

func (m *minDateClient) Bars(market int, code string, category, start, count int, index *bool) ([]tdx.Bar, error) {
	if start != 0 {
		return nil, nil
	}
	return m.bars, nil
}

func (m *minDateClient) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	m.calls = append(m.calls, date)
	return m.mins[date], nil
}

func (m *minDateClient) DayBar(market int, code string, date, maxRows int) (*tdx.BarOHLC, error) {
	return nil, fmt.Errorf("夹具不提供逐笔")
}

// TestBlockMinuteFallsBackToLastTradeDay 钉 2026-11-28 的现场：周六打开界面，前端拿「今天」(20261128)
// 要板块分时，站点那天没有分时（0x0fb4 只认交易日）→ 整片画「取不到」（用户问的 AI智能体 就是这么来的）。
// 回退依据只用**在线日线的末根**（20261127），并在 label 上写清楚是哪天。
func TestBlockMinuteFallsBackToLastTradeDay(t *testing.T) {
	resetTrendMemo()
	d := realBlocksData(t)
	cli := &minDateClient{
		bars: []tdx.Bar{{D: "20261126", O: 940, H: 950, L: 935, C: 944.30, Up: 90, Down: 300},
			{D: "20261127", O: 947, H: 1022.3, L: 946, C: 1022.3, Up: 210, Down: 120}},
		mins: map[int][]tdx.MinutePoint{
			// 20261128（周六）站点给空
			20261127: {{Time: "09:30", Price: 947.03, Vol: 442312},
				{Time: "14:59", Price: 1022.30, Vol: 155407}},
		},
	}
	date := 20261128
	got, ok := trend.BlockMinute(trend.MinuteOpts{Name: "AI智能体", Date: &date, Market: 1,
		Cli: cli, Cache: trend.NewCache(), Data: d})
	if !ok {
		t.Fatalf("应该回退到最近交易日拿到分时，却返回 false（请求过日期=%v）", cli.calls)
	}
	if got["date"] != 20261127 {
		t.Errorf("date=%v，希望 20261127（在线日线的末根）", got["date"])
	}
	if got["code"] != "880732" {
		t.Errorf("code=%v，希望 880732", got["code"])
	}
	pts, _ := got["points"].([]trend.MinutePoint)
	if len(pts) != 2 {
		t.Errorf("点数=%d，希望 2", len(pts))
	}
	prev := numPtr(got["prev"])
	if prev == nil || *prev != 944.30 {
		t.Errorf("prev=%v，希望 944.30（20261126 收盘）", got["prev"])
	}
	label, _ := got["label"].(string)
	if !strings.Contains(label, "2026-11-28 无分时（非交易日）") || !strings.Contains(label, "已按最近交易日 2026-11-27 画") {
		t.Errorf("label=%q：回退必须写在脸上", label)
	}
	if live, _ := got["live"].(bool); live {
		t.Errorf("live=true：回退到的那天不是当天")
	}
	t.Logf("回退成功：请求=%v 实取=%v label=%q", cli.calls, got["date"], label)
}

// ---------------- 空态 / 契约 ----------------

// TestBlockMinutePrevFromOnlineBar 板块分时的昨收**只问 7709 在线K线**：
// 昨收取自在线那根 20261112（收 1723.82）。stats 的期望值取 Python
// `block_trend.minute_stats(pts, 1723.82)` 的实测（goapp\debug\ms1723.out），chg=-2.4521121694840553 那一族。
//
// 改名说明（2026-12-01）：这条原来叫 TestBlockMinutePrevFromDayFile，先往临时目录写一份
// `vipdoc\sh\lday\sh880951.day`（末根 20261110、收 1731.01，与本机 C:\ciccwm_allinone 的停止日一致），
// 再钉「明明有本机日线也不用它，用在线的 1723.82」（拿本机那份会得到 chg=-2.8572914079063705）。
// `trend.DayPath`/`ReadDayFile` 与 `trendSpec.TdxDir` 已按要求删除，本机那份 .day 连读都读不到，
// 造它没意义了 —— 于是去掉造 .day 的那半截，Python 实测的 stats 钉子原样保留。
func TestBlockMinutePrevFromOnlineBar(t *testing.T) {
	resetTrendMemo() // 分时 memo 是进程级的（Python _MEM 同构），用例之间必须隔离
	d := realBlocksData(t)
	pts := []tdx.MinutePoint{
		{Time: "09:30", Price: 1733.64, Vol: 1412039},
		{Time: "14:04", Price: 1677.33, Vol: 100},
		{Time: "14:59", Price: 1681.55, Vol: 319028},
	}
	cli := &fixtureBarsClient{
		byCode: map[string][]tdx.Bar{"880951": {
			{D: "20261112", O: 1700, H: 1730, L: 1698, C: 1723.82, Up: 210, Down: 640},
			{D: "20261113", O: 1728.82, H: 1738.11,
				L: 1677.31, C: 1681.55, Up: 108, Down: 974}}},
		mins: map[string][]tdx.MinutePoint{"880951": pts},
	}
	sp := trendSpec{Data: d, Cli: cli, Cache: &trendCache{c: trend.NewCache()}}
	got := buildBlockMinute("新能源车", 20261113, "", sp)
	if got == nil {
		t.Fatalf("BlockMinute 取不到")
	}
	if got["prev_src"] != "7709在线K线" {
		t.Errorf("prev_src=%v，希望 7709在线K线（本机 vipdoc 已不作数据源）", got["prev_src"])
	}
	prev := numPtr(got["prev"])
	if prev == nil || *prev != 1723.82 {
		t.Errorf("prev=%v，希望 1723.82（在线 20261112 的收盘）；本机日线的 1731.01 绝不能用", got["prev"])
	}
	if label, _ := got["label"].(string); !strings.Contains(label, "昨收取自7709在线K线") {
		t.Errorf("label=%q：昨收来源必须写出来", label)
	}
	if _, has := got["s"]; has {
		t.Errorf("多出 `s` 键：API.md §4.1 已统一用 stats")
	}
	// Python `block_trend.minute_stats(pts, 1723.82)` 的实测输出（goapp\debug\ms1723.out）——
	// 昨收来自**在线**那根 20261112，不是本机日线的 1731.01。
	wantRaw := `{"above_prev":0.3333333333333333,"am_chg":-1.526454811600575,"chg":-2.4521121694840553,
		"close":1681.55,"high":1733.64,"high_chg":0.5696650462345243,"high_t":"09:30","low":1677.33,
		"low_chg":-2.6969173115522493,"low_t":"14:04","n":3,"open":1733.64,"open_chg":0.5696650462345243,
		"pm_chg":null,"t0":"09:30","t1":"14:59","tail_chg":null,"vsum":1731167.0}`
	var want any
	dec := json.NewDecoder(strings.NewReader(strings.Join(strings.Fields(wantRaw), "")))
	dec.UseNumber()
	if err := dec.Decode(&want); err != nil {
		t.Fatalf("解析期望值：%v", err)
	}
	gotJSON := goldcmp.Marshal(got["stats"])
	cells, diffs := 0, []string{}
	cells = countCells("minute.stats", want, gotJSON, &diffs)
	if len(diffs) > 0 {
		t.Errorf("minute_stats 与 Python 实测不符 diff=%d cells=%d\n  %s", len(diffs), cells, head(diffs, 12))
	}
	t.Logf("minute.stats（昨收=在线 20261112）cells=%d diff=%d", cells, len(diffs))
}

// dayRec32 / writeStaleBlockDay 已删除（2026-12-01）：这两个助手是往临时目录造
// `vipdoc\sh\lday\sh<code>.day`（再用 `trend.DayPath` 确认能发现它）好演「本机日线陈旧」那个现场。
// 本机 .day 的读取（`trend.ReadDayFile`/`DayPath`）与 `trendSpec.TdxDir` 都撤了，造出来没人读，
// 于是随之删除；下面三条分时昨收的用例改成只喂在线K线（`fixtureBarsClient.byCode`）。

// TestBlockMinutePrevUsesPrevTradeDayClose 钉 2026-11-28 那个现场的**正面**：储能 880730 目标日
// 20261127，昨收取自 7709 在线K线里目标日之前那一根（20261126 收 1281.15），
// 于是 stats.chg ≈ +7.4%。当年坏在拿本机那份止于 20261110 的日线当昨收 → 画成 -9.7%、
// 0% 线与上下量程整体错位（用户报的「储能取不到数据 / 零轴不居中」）。
// 改名说明（2026-12-01）：原 TestBlockMinutePrevRejectsStaleLocalDay 还要先造一份陈旧的
// `vipdoc\...\sh880730.day` 再钉「不用它」；本机 .day 读取已删（`trend.DayPath`/`ReadDayFile`），
// 造它没意义，于是只留「昨收必须是前一交易日的在线收盘」这一钉。
func TestBlockMinutePrevUsesPrevTradeDayClose(t *testing.T) {
	resetTrendMemo()
	d := realBlocksData(t)
	pts := []tdx.MinutePoint{
		{Time: "09:30", Price: 1281.15, Vol: 699047},
		{Time: "14:59", Price: 1376.40, Vol: 317964},
	}
	cli := &fixtureBarsClient{
		byCode: map[string][]tdx.Bar{"880730": {
			{D: "20261125", O: 1300, H: 1310, L: 1290, C: 1298.60},
			{D: "20261126", O: 1300, H: 1290, L: 1275, C: 1281.15},
			{D: "20261127", O: 1281, H: 1376.4, L: 1277.19, C: 1376.40},
		}},
		mins: map[string][]tdx.MinutePoint{"880730": pts},
	}
	sp := trendSpec{Data: d, Cli: cli, Cache: &trendCache{c: trend.NewCache()}}
	got := buildBlockMinute("储能", 20261127, "", sp)
	if got == nil {
		t.Fatalf("BlockMinute 取不到（储能 880730）")
	}
	if got["prev_src"] != "7709在线K线" {
		t.Errorf("prev_src=%v，希望 7709在线K线（昨收只可能来自在线K线，本机日线已不读）", got["prev_src"])
	}
	prev := numPtr(got["prev"])
	if prev == nil || *prev != 1281.15 {
		t.Errorf("prev=%v，希望 1281.15（前一交易日 20261126 的收盘）", got["prev"])
	}
	if label, _ := got["label"].(string); !strings.Contains(label, "昨收取自7709在线K线") {
		t.Errorf("label=%q：改用在线时必须标出来", label)
	}
	// 关键：涨幅必须是正的（1281.15 → 1376.40 ≈ +7.4%），不再是陈旧昨收造成的 -9.7%
	st, _ := got["stats"].(map[string]any)
	if st == nil {
		t.Fatalf("stats 缺失")
	}
	if chg, _ := st["chg"].(float64); !(chg > 7.0 && chg < 7.6) {
		t.Errorf("stats.chg=%v，希望 +7.43%%（陈旧昨收会算成 -9.68%%）", st["chg"])
	}
	t.Logf("储能 prev=%v（%v）stats.chg=%v", got["prev"], got["prev_src"], st["chg"])
}

// TestBlockMinutePrevEmptyWhenOnlineDead 在线取不到日K → 昨收**留空**（2026-11-28 取数清理）：
// 只画点位、不画涨幅，也不拿任何陈旧收盘冒充昨收。
// 改名说明（2026-12-01）：原 TestBlockMinutePrevKeepsStaleLocalWhenOnlineDead 还会先造一份
// 止于 20261110 的本机 `sh880730.day`，钉「在线死了也不退回本机那份」；本机 .day 读取已删，
// 「退回本机」这个分支压根不存在了，于是只钉剩下那半条：没有昨收就必须是空的。
func TestBlockMinutePrevEmptyWhenOnlineDead(t *testing.T) {
	resetTrendMemo()
	d := realBlocksData(t)
	pts := []tdx.MinutePoint{{Time: "09:30", Price: 1281.15, Vol: 1}, {Time: "14:59", Price: 1376.40, Vol: 1}}
	cli := &fixtureBarsClient{ // byCode 里没有 880730 → 在线K线取不到
		mins: map[string][]tdx.MinutePoint{"880730": pts}}
	sp := trendSpec{Data: d, Cli: cli, Cache: &trendCache{c: trend.NewCache()}}
	got := buildBlockMinute("储能", 20261127, "", sp)
	if got == nil {
		t.Fatalf("BlockMinute 取不到")
	}
	if p := numPtr(got["prev"]); p != nil {
		t.Errorf("prev=%v，在线取不到时必须留空（本机 .day 里的 1523.90 不能用）", *p)
	}
	if src, _ := got["prev_src"].(string); src != "" {
		t.Errorf("prev_src=%q，希望空（没有昨收就没有来源）", src)
	}
	if label, _ := got["label"].(string); strings.Contains(label, "昨收取自") {
		t.Errorf("label=%q：没有昨收却标了来源", label)
	}
	st, _ := got["stats"].(map[string]any)
	if st == nil {
		t.Fatalf("stats 缺失")
	}
	if st["chg"] != nil {
		t.Errorf("stats.chg=%v，没有昨收时不应编造涨幅", st["chg"])
	}
	if st["close"] == nil {
		t.Errorf("stats.close 仍应给出点位")
	}
}

func TestTrendBindingsEmptyState(t *testing.T) {
	a := NewApp(nil, nil) // StubSource：没接引擎
	if v := a.HotBlocks("concept"); v == nil || len(v) != 0 {
		t.Errorf("HotBlocks 空态应为空数组，得 %v", v)
	}
	if v := a.BlockTrend(100, "auto", true); v == nil || len(v) != 0 {
		t.Errorf("BlockTrend 空态应为空数组，得 %v", v)
	}
	if v := a.BlockMinute("新能源车", 20261113, ""); v != nil {
		t.Errorf("BlockMinute 取不到应为 nil，得 %v", v)
	}
	// 空态下带 kind 也一样给 nil（三档共用同一条绑定，kind 只是查表的档）
	for _, kind := range hotKinds {
		if v := a.BlockMinute("新能源车", 20261113, kind); v != nil {
			t.Errorf("BlockMinute(%q) 空态应为 nil，得 %v", kind, v)
		}
	}
	// 未知 kind 在空态下同样给 nil（不因为「不认识这一档」就退回概念档去取数）
	if v := a.BlockMinute("新能源车", 20261113, "nope"); v != nil {
		t.Errorf("BlockMinute(未知 kind) 应为 nil，得 %v", v)
	}
	// 夹具里的行喂给 map 版入口，确认 raw 列也能取到（zt_gui.render_hot 用的是 r['raw']）
	rows := []map[string]any{{
		"code": "600000", "name": "甲", "status": "sealed", "seal_amount": 5.257e7,
		"concept_blocks": "新能源车、人工智能…(+3)", "style_blocks": "连续亏损",
	}}
	one := hotRowsMaps(rows)
	if len(one) != 1 || one[0].ConceptBlocks == "" {
		t.Fatalf("hotRowsMaps 取列失败：%+v", one)
	}
	if got := fmtAmt(one[0].Seal); got != "5257万" {
		t.Errorf("fmt_amt=%q，希望 5257万", got)
	}
	// 截断列的 (+N) 尾巴：分组键会带上它，Python 也一样
	toks := splitBlockCell(one[0].ConceptBlocks)
	if len(toks) != 2 || toks[1] != "人工智能(+3)" {
		t.Errorf("splitBlockCell=%v，希望 [新能源车 人工智能(+3)]（'…' 去掉后 (+N) 尾巴留在最后一个 token 上）", toks)
	}
}

// numPtr 取一个可能是 *float64 / json.Number / float64 的标量（nil 原样返回 nil）。
func numPtr(v any) *float64 {
	if p, ok := v.(*float64); ok {
		return p
	}
	if v == nil {
		return nil
	}
	f, ok := numOf(v)
	if !ok {
		return nil
	}
	return &f
}

// ---------------- 真站烟测（只在 TDX_NET=1 时跑） ----------------

// TestProbeBlockTrendOnline 连真 7709 复核「板块走势」的主路：
// via/src/how/label/range 与夹具一致、根数=100、末根=20261113。
// 休市/连不上 → SKIP（不 FAIL）。
//
//	run:  set TDX_NET=1 && go test ./internal/api -run TestProbeBlockTrendOnline -v
func TestProbeBlockTrendOnline(t *testing.T) {
	if os.Getenv("TDX_NET") == "" {
		t.Skip("设 TDX_NET=1 才连真站点")
	}
	resetTrendMemo()
	d := realBlocksData(t)
	fx := loadPromoFixture(t)
	gold, _ := fx["trend"].([]any)
	if len(gold) == 0 {
		t.Skip("夹具里没有 trend 段")
	}
	names := make([]trendName, 0, 3)
	for _, v := range gold[:3] { // 烟测只取前 3 个，别把站点打急
		r := v.(map[string]any)
		nm, _ := r["name"].(string)
		cnt, _ := numOf(r["cnt"])
		names = append(names, trendName{Name: nm, Cnt: int(cnt), Kind: trendFixtureKind(r)})
	}
	cli := tdx.ConnectBest(nil, 5*time.Second, true, 6)
	if cli == nil {
		t.Skip("没有可用的 7709 站点（休市时段偶发），跳过在线对拍")
	}
	defer cli.Close()
	t.Logf("站点 %s:%d", cli.Host, cli.Port)
	tgt := 20261113
	sp := trendSpec{Names: names, Days: 100, Src: "auto", Online: true, Target: tgt,
		Data: d, Cli: cli, Cache: &trendCache{c: trend.NewCache()}}
	got := buildBlockTrend(sp)
	if len(got) != len(names) {
		t.Fatalf("在线取到 %d 个概念，名单有 %d 个", len(got), len(names))
	}
	cells, diffs := 0, []string{}
	for i, r := range got {
		gm := gold[i].(map[string]any)
		gm = onlyKeys(gm, "name", "cnt", "label", "src", "via", "code", "how", "range", "live", "note")
		cells += countCells("online["+strconv.Itoa(i)+"]", gm, goldcmp.Marshal(onlyKeys(r,
			"name", "cnt", "label", "src", "via", "code", "how", "range", "live", "note")), &diffs)
		bs, _ := r["bars"].([]trend.Bar)
		last := 0
		if len(bs) > 0 {
			last = bs[len(bs)-1].D
		}
		t.Logf("%-12s %-8s %s %d 根 末根=%d", r["name"], r["via"], r["label"], len(bs), last)
	}
	if len(diffs) > 0 {
		t.Errorf("在线主路与夹具不符 diff=%d cells=%d\n  %s", len(diffs), cells, head(diffs, 12))
	}
	t.Logf("在线主路对拍 cells=%d diff=%d", cells, len(diffs))
}

// onlyKeys 只留列出的键（夹具里还有 bars/s，在线烟测不比这两段）。
func onlyKeys(m map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}

// TestProbeBlockMinuteOnline 连真站复核「板块当日分时」（7709 0x0fb4）：
// 点数、prev/prev_src、以及 minute_stats 的几个读数——用来和
// `python block_trend.py <概念> --minute --date <日>` 的打印逐值对照。
// 休市/连不上 → SKIP。
func TestProbeBlockMinuteOnline(t *testing.T) {
	if os.Getenv("TDX_NET") == "" {
		t.Skip("设 TDX_NET=1 才连真站点")
	}
	resetTrendMemo()
	d := realBlocksData(t)
	cli := tdx.ConnectBest(nil, 5*time.Second, true, 6)
	if cli == nil {
		t.Skip("没有可用的 7709 站点，跳过分时在线对拍")
	}
	defer cli.Close()
	name := "新能源车"
	if _, ok := d.Blocks["GN"][name]; !ok {
		t.Skipf("板块表里没有 %s", name)
	}
	// 昨收**只可能来自 7709 在线K线**：原来这里还要 `realTdxDir` 拿安装目录
	// （vipdoc 里有板块 .day → 昨收取自本机日线），本机读取已删（2026-12-01）。
	sp := trendSpec{Data: d, Cli: cli, Cache: &trendCache{c: trend.NewCache()}}
	got := buildBlockMinute(name, 20261113, "", sp)
	if got == nil {
		t.Skipf("%s 20261113 分时取不到（站点无数据）", name)
	}
	st, _ := got["stats"].(map[string]any)
	bs, _ := got["points"].([]trend.MinutePoint)
	prev := numPtr(got["prev"])
	prevV := 0.0
	if prev != nil {
		prevV = *prev
	}
	t.Logf("站点 %s:%d  %s %v 点数=%d prev=%v(%v) label=%v",
		cli.Host, cli.Port, got["code"], got["date"], len(bs), prevV, got["prev_src"], got["label"])
	for _, k := range []string{"n", "t0", "t1", "open", "close", "high", "high_t", "low", "low_t",
		"chg", "open_chg", "high_chg", "low_chg", "am_chg", "pm_chg", "tail_chg", "vsum", "above_prev"} {
		t.Logf("  %-10s = %v", k, st[k])
	}
	if len(bs) == 0 || st == nil {
		t.Errorf("分时为空")
	}
	if prev == nil {
		t.Errorf("prev 为空：7709 在线K线（0x052d）该给出目标日之前那一根")
	}
	// 与 Python 本体同一 date 的实测（goapp\debug\pymint.out）
	if pn, _ := pyFloat(st["n"]); pn != 240 {
		t.Errorf("n=%v，Python=240", st["n"])
	}
	if vs, _ := pyFloat(st["vsum"]); vs != 37421220.0 {
		t.Errorf("vsum=%v，Python=37421220.0", st["vsum"])
	}
	// 来源只有一档：7709 在线K线（「本机日线」那个取值随本机读取一起删了）。
	if src, _ := got["prev_src"].(string); src != "7709在线K线" {
		t.Errorf("prev_src=%q，希望 7709在线K线（昨收没有别的来源了）", src)
	}
	if prev != nil && *prev != 1723.82 {
		t.Logf("注意：在线昨收不是 1723.82（prev=%v）→ 站点给的目标日前一根不同", *prev)
	}
}

// ---------------- 东财日K解析（不联网，走 httptest） ----------------

// ---------------- 每轮快照（panes_snapshot）----------------

// fakeSource 只填绑定要用的那几个字段（不联网、不 boot）。
// `data` 现在是原子指针（跨日重载，见 EngineSource.universe），要 Store 进去。
func fakeSource(m *engine.Engine, d *blocks.Data) *EngineSource {
	s := &EngineSource{eng: m, opts: EngineOptions(), mode: "off"}
	s.data.Store(d)
	return s
}

// TestHotSnapshotDrivesBindings doRound 末尾的快照 → 绑定只读快照，结果仍与夹具逐字节一致。
// 2026-12-02 起一轮快照算的是**三档**（concept/style/industry），走势名单也跟着合并。
func TestHotSnapshotDrivesBindings(t *testing.T) {
	fx := loadPromoFixture(t)
	d := realBlocksData(t)
	m := goldenEngine(t, d)
	s := fakeSource(m, d)
	s.runPanesSnapshots(m) // 扫描 goroutine 里该跑的那一次
	hot, _ := fx["hot"].(map[string]any)
	cells, diffs := 0, []string{}
	rows := hotRowsTyped(m.RowsForOutput())
	for _, kind := range hotKinds {
		gold, _ := hot[kind].([]any)
		got := s.HotBlocks(kind)
		if len(gold) == 0 && kind == KindIndustry {
			// 行业是 Go 侧新增维度，Python 夹具里没有这一档 ⇒ 不对数值，但仍要钉
			// 「快照里有这张表、且与就地算出来的那份一致」（漏发一档就会退回空表/概念榜）。
			if len(got) == 0 {
				t.Errorf("%s：快照里没有这一档（绑定拿到空表）", kind)
			}
			if inplace := buildHotBlocks(rows, m.Bl, kind); len(inplace) != len(got) {
				t.Errorf("%s：快照 %d 行、就地算 %d 行，两边不同", kind, len(got), len(inplace))
			}
			continue
		}
		if len(got) != len(gold) {
			t.Fatalf("%s：绑定读到 %d 行，夹具 %d 行", kind, len(got), len(gold))
		}
		for i := range gold {
			gm := gold[i].(map[string]any)
			cells += countCells("snap."+kind+"["+strconv.Itoa(i)+"]", gm, goldcmp.Marshal(got[i]), &diffs)
			if got[i]["codes"] != gm["codes"] || got[i]["name"] != gm["name"] {
				t.Errorf("%s[%d] 快照结果与夹具不等：golden=%v/%q got=%v/%q",
					kind, i, gm["name"], gm["codes"], got[i]["name"], got[i]["codes"])
			}
		}
	}
	if len(diffs) > 0 {
		t.Errorf("快照对拍 diff=%d cells=%d\n  %s", len(diffs), cells, head(diffs, 10))
	}
	// 名单钉子从「25 个」改成「三档各前 25 拼起来」：只钉总数等于 25 的话，
	// 快照少发一档（或名单只拼概念档）就看不出来。
	names := hotSnapNames()
	wantTotal := 0
	segStart := map[string]int{}
	for _, kind := range hotKinds {
		segStart[kind] = wantTotal
		wantTotal += min(len(s.HotBlocks(kind)), hotTopN)
	}
	if len(names) != wantTotal {
		t.Errorf("快照名单 %d 个，应为三档各前 %d 拼起来=%d（%v）", len(names), hotTopN, wantTotal,
			map[string]int{
				KindConcept:  len(s.HotBlocks(KindConcept)),
				KindStyle:    len(s.HotBlocks(KindStyle)),
				KindIndustry: len(s.HotBlocks(KindIndustry)),
			})
	}
	if len(names) > len(hotKinds)*hotTopN {
		t.Errorf("快照名单 %d 个，超过三档上限 %d", len(names), len(hotKinds)*hotTopN)
	}
	// 顺序必须是 concept→style→industry，且每项都带 Kind（走势页靠它去哪张表找指数码）
	for i, n := range names {
		wantKind := ""
		switch {
		case i >= segStart[KindIndustry]:
			wantKind = KindIndustry
		case i >= segStart[KindStyle]:
			wantKind = KindStyle
		default:
			wantKind = KindConcept
		}
		if n.Kind != wantKind {
			t.Errorf("名单[%d] %q 的 kind=%q，希望 %q（名单段序=hotKinds 固定序）", i, n.Name, n.Kind, wantKind)
		}
		if n.Name == "" {
			t.Errorf("名单[%d] 板块名为空", i)
		}
	}
	if len(names) > 0 {
		t.Logf("快照对拍 cells=%d diff=%d；名单=%d（第一个=%v kind=%v cnt=%d，最后一个=%v kind=%v）",
			cells, len(diffs), len(names), names[0].Name, names[0].Kind, names[0].Cnt,
			names[len(names)-1].Name, names[len(names)-1].Kind)
	}
}

// TestHotSnapshotRace 一个 goroutine 每轮写快照、多个 goroutine 读绑定：
// 给 `go test -race` 用的形状检查（Engine 只被扫描那一个 goroutine 碰，绑定只读快照拷贝）。
func TestHotSnapshotRace(t *testing.T) {
	d := realBlocksData(t)
	m := goldenEngine(t, d)
	s := fakeSource(m, d)
	s.mu.Lock()
	s.running = true // 模拟扫描循环在跑：绑定只许读快照，不许就地算（就地算=直接读 Engine）
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { // 扫描 goroutine：只有它写
		for i := 0; i < 30; i++ {
			s.runPanesSnapshots(m)
		}
		close(done)
	}()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ { // 前端按需拉：只读
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				for _, kind := range hotKinds { // 三档都读一遍（快照漏发一档时这里就会读到空表）
					_ = s.HotBlocks(kind)
				}
				for _, n := range hotSnapNames() {
					if n.Name == "" {
						t.Error("快照名单里有空名字")
						return
					}
					if n.Kind == "" {
						t.Error("快照名单里的项没有 kind（走势页拿它决定去哪张表找指数码）")
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	<-done
}

// TestBindingsDoNotTouchEngineWhileLoopRuns 钉住快照契约：扫描循环在跑时绑定**不许**
// 回退到「就地算」（那等于并发读 Engine，就是 NameMap 那次 fatal error 的同款形状）。
// 没快照 + 循环在跑 → 只能空表；循环没跑（CLI --once、测试）→ 允许就地算。
func TestBindingsDoNotTouchEngineWhileLoopRuns(t *testing.T) {
	d := realBlocksData(t)
	m := goldenEngine(t, d)
	s := fakeSource(m, d)
	hotSnapMu.Lock()
	saved := hotSnapV
	hotSnapV = nil // 假装这一轮还没算过快照
	hotSnapMu.Unlock()
	defer func() {
		hotSnapMu.Lock()
		hotSnapV = saved
		hotSnapMu.Unlock()
	}()
	s.mu.Lock()
	s.running = true
	s.mu.Unlock()
	if v := s.HotBlocks("concept"); len(v) != 0 {
		t.Errorf("循环在跑且无快照时不该出现数据（绑定直接读了 Engine）：%d 行", len(v))
	}
	if v := s.BlockTrend(100, "auto", false); len(v) != 0 {
		t.Errorf("同理 BlockTrend 不该自己取热度名单：%d 行", len(v))
	}
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
	if v := s.HotBlocks("concept"); len(v) != 25 {
		t.Errorf("单线程路径应就地算出 25 行，得 %d", len(v))
	}
}

// TestHotSnapshotNegativeControl **默认跳过**：只在 ZT_NEG_CTRL=1 时跑。
// 用途：证明「绑定直接读 Engine」这个旧形状真的会炸（fatal error 会带走整个测试进程，
// 所以绝不能进 CI），也就是快照不是走过场。
func TestHotSnapshotNegativeControl(t *testing.T) {
	if os.Getenv("ZT_NEG_CTRL") == "" {
		t.Skip("设 ZT_NEG_CTRL=1 才跑（故意制造并发读写，只用于人工复核）")
	}
	d := realBlocksData(t)
	m := goldenEngine(t, d)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ { // 8 个「绑定」并发读引擎 = 修复前的样子
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				rows := hotRowsTyped(m.RowsForOutput())
				_ = buildHotBlocks(rows, m.Bl, "concept")
			}
		}()
	}
	wg.Add(1)
	go func() { // 「扫描 goroutine」同时在写
		defer wg.Done()
		for j := 0; j < 400; j++ {
			m.RankHotBlocks(m.RowsForOutput())
		}
		close(stop)
	}()
	wg.Wait()
	t.Log("这轮没炸：Go 的 map 并发检测本身有随机性，多跑几轮或换 -race")
}

func TestEMKlineParse(t *testing.T) {
	raw := []byte(`{"data":{"klines":["2026-11-12,1,2,3,4,5,6,7","2026-11-13,100.5,101.5,102.5,99.5,1000,200000,8","坏行,1,2"]}}`)
	bars, err := em.ParseKline(raw)
	if err != nil {
		t.Fatalf("ParseKline: %v", err)
	}
	if len(bars) != 2 {
		t.Fatalf("根数=%d，希望 2（Python: len(f)<7 就跳过）", len(bars))
	}
	if bars[1].D != 20261113 || bars[1].O != 100.5 || bars[1].C != 101.5 ||
		bars[1].H != 102.5 || bars[1].L != 99.5 || bars[1].V != 1000 || bars[1].A != 200000 {
		t.Errorf("解析结果不符：%+v", bars[1])
	}
	// 键名必须与 Python em_bars 的 dict 一致（d/o/c/h/l/v/a）
	b, _ := json.Marshal(bars[1])
	if string(b) != `{"d":20261113,"o":100.5,"c":101.5,"h":102.5,"l":99.5,"v":1000,"a":200000}` {
		t.Errorf("bar JSON=%s", string(b))
	}
}
