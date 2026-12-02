package api

// ---------------------------------------------------------------------------
// trend_bars_disk_test.go —— 「概念 100 根走势的 7709 日K」**落盘**这层的接线
// （docs/扫尾清单.md §1.3-8：`GO_在线取数地图 §5` 的缓存矩阵写着「7709 概念日K 从不落盘」，
//  而 `trend.ResetNetBars()` 每次 boot/换会话把进程内那层清空 ⇒ 重启一次就得把看过的概念
//  各发一个 100 根的 0x052d。2026-12-01 实测：「周期」那侧因为落了盘变成 0 请求，走势这侧没有。）
//
// api 侧钉五条（判据本身在 internal/trend/bars_disk_cache_test.go 里钉）：
//   1. 历史目标日：重启（`ResetNetBars` + 重新读盘）之后 **0 个 0x052d**；
//   2. 当日盘中：重启之后**只追尾部**一个短包，不是整段 110 根；
//   3. 收盘后（过了 15:05 那条线、末根就是当日）：重启后 **0 个请求**；
//   4. 落盘写的是 Go 专用 `trend_bars_cache.json`（`.tmp→rename`、目录里没有 .tmp 残留、
//      键=`code|market|index`），并且**不往与 Python 共用的 `block_trend_cache.json` 里加 7709 的键**；
//   5. 站点报错/回空：不写盘、盘上旧值原样、也不吃旧值（那一行照旧空着，不画假图）；
//   6. 根数（days）是可用判据：换根数必须重取，取到的长序列也会落回盘上。
//
// 全程离线：7709 由假客户端回放，文件写在 t.TempDir()。
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/tdx"
	"dingpan/internal/trend"
)

// barsDiskSpyClient 7709 假客户端：每次给「以 last 结尾往前推 count-1 根」的日K
// （少一根是为了让 `tdxBarsWith` 在第一页后因 `len(raw)<step` 停下，不翻第二页），
// 并把每次请求的 count 记下来 —— 用例要看的就是「整段 110」还是「尾部 40」。
type barsDiskSpyClient struct {
	last        string // 站点末根（YYYYMMDD）
	err         error
	none        bool // true = 站点答空（不是报错）
	calls       int  // 0x052d 次数
	counts      []int
	minuteCalls int // 0x0fb4 次数（分时那条不该被这层省掉，也别被它多带一次）
}

func (c *barsDiskSpyClient) Bars(market int, code string, category, start, count int, index *bool) ([]tdx.Bar, error) {
	c.calls++
	c.counts = append(c.counts, count)
	if c.err != nil {
		return nil, c.err
	}
	if c.none || start != 0 {
		return nil, nil
	}
	base, err := time.ParseInLocation("20060102", c.last, time.Local)
	if err != nil {
		return nil, fmt.Errorf("假客户端造日期失败: %v", err)
	}
	n := count - 1
	out := make([]tdx.Bar, 0, n)
	for i := 0; i < n; i++ {
		d := base.AddDate(0, 0, -(n - 1 - i))
		out = append(out, tdx.Bar{D: d.Format("20060102"), O: 10, H: 11, L: 9, C: 10,
			Vol: 1000, Amount: 1e4, Up: 120, Down: 30})
	}
	return out, nil
}

func (c *barsDiskSpyClient) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	c.minuteCalls++
	if c.err != nil {
		return nil, c.err
	}
	return []tdx.MinutePoint{{Time: "09:30", Price: 10, Vol: 1}, {Time: "15:00", Price: 11, Vol: 2}}, nil
}

func (c *barsDiskSpyClient) DayBar(market int, code string, date, maxRows int) (*tdx.BarOHLC, error) {
	return nil, errors.New("不用逐笔")
}

// barsDiskSpec 一次「概念 100 日走势」的输入：合成板块表（甲概念→880951），
// 落盘文件与共用缓存文件都指到同一个临时目录（好断言后者没被掺进 7709 的键）。
func barsDiskSpec(t *testing.T, dir string, cli trend.BarsClient, target, days int) trendSpec {
	t.Helper()
	data := &blocks.Data{Blocks: map[string]map[string]blocks.BlockMeta{
		"GN": {"甲概念": {Index: "880951"}}}}
	return trendSpec{
		Names:    []trendName{{Name: "甲概念", Cnt: 3, Kind: KindConcept}},
		Days:     days,
		Src:      "auto",
		Online:   cli != nil,
		Target:   target,
		Data:     data,
		Cli:      cli,
		Cache:    &trendCache{path: filepath.Join(dir, trend.CacheFile), c: trend.NewCache()},
		BarsDisk: filepath.Join(dir, trend.BarsCacheFile),
	}
}

// rebootBarsDisk 重启一次进程的等价物：热层清空 + 落盘镜像清空（下一次 buildBlockTrend 重新读盘）
// + api 的 memo 清空。`ResetNetBars()` 的语义不动 —— 它就是每次 boot/换会话清那一层。
func rebootBarsDisk() {
	trend.ResetNetBars()
	trend.ResetBarsDisk()
	resetTrendMemo()
}

// pinBarsClock 把「当日已定盘」那把尺（`trend.MinuteClock` → `MinuteSettled`，15:05 那条线）
// 钉到墙上今天的某个 HH:MM。
func pinBarsClock(t *testing.T, hm string) {
	t.Helper()
	old := trend.MinuteClock
	v, err := time.ParseInLocation("20060102 15:04", time.Now().Format("20060102")+" "+hm, time.Local)
	if err != nil {
		t.Fatalf("造钟点失败：%v", err)
	}
	trend.MinuteClock = func() time.Time { return v }
	t.Cleanup(func() { trend.MinuteClock = old })
}

func barsDiskFile(dir string) string { return filepath.Join(dir, trend.BarsCacheFile) }

func readBarsDiskHead(t *testing.T, dir string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(barsDiskFile(dir))
	if err != nil {
		t.Fatalf("读 %s 失败：%v", trend.BarsCacheFile, err)
	}
	var f struct {
		Ver   string                     `json:"ver"`
		Saved string                     `json:"saved"`
		Bars  map[string]json.RawMessage `json:"bars"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("%s 不是合法 JSON：%v", trend.BarsCacheFile, err)
	}
	if f.Ver != trend.BarsCacheVer || f.Saved == "" {
		t.Errorf("文件头 ver=%q saved=%q，希望 %q + 一个时间戳", f.Ver, f.Saved, trend.BarsCacheVer)
	}
	return f.Bars
}

func noTmpLeftover(t *testing.T, dir string) {
	t.Helper()
	if mm, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(mm) != 0 {
		t.Errorf("目录里残留 .tmp：%v —— 落盘必须是「写 .tmp → rename」", mm)
	}
}

func barsOfRow(t *testing.T, row map[string]any) []trend.Bar {
	t.Helper()
	bs, ok := row["bars"].([]trend.Bar)
	if !ok {
		t.Fatalf("bars 字段类型不对：%T", row["bars"])
	}
	return bs
}

// 1) 历史目标日：重启之后 0 个 0x052d。
func TestBlockTrendBarsDiskHistoricalRebootZeroRequests(t *testing.T) {
	dir := t.TempDir()
	rebootBarsDisk()
	t.Cleanup(rebootBarsDisk)
	pinBarsClock(t, "10:30")

	cli := &barsDiskSpyClient{last: "20261113"}
	rows := buildBlockTrend(barsDiskSpec(t, dir, cli, 20261113, 100))
	if len(rows) != 1 {
		t.Fatalf("第一趟取到 %d 行，希望 1", len(rows))
	}
	if cli.calls == 0 {
		t.Fatalf("第一趟一个请求都没发？")
	}
	if cli.counts[0] < 110 {
		t.Errorf("第一趟请求 count=%d，希望整段（`tdxBarsWith` 每页下限 110）", cli.counts[0])
	}
	if _, err := os.Stat(barsDiskFile(dir)); err != nil {
		t.Fatalf("没写出 %s：%v", trend.BarsCacheFile, err)
	}
	noTmpLeftover(t, dir)

	// 重启：同一个历史目标日 ⇒ 盘上那份顶上，一个包都不发
	rebootBarsDisk()
	cli2 := &barsDiskSpyClient{last: "20261113"}
	rows2 := buildBlockTrend(barsDiskSpec(t, dir, cli2, 20261113, 100))
	if len(rows2) != 1 {
		t.Fatalf("重启后取到 %d 行，希望还是 1 行", len(rows2))
	}
	if cli2.calls != 0 {
		t.Errorf("重启后历史日发了 %d 个请求（counts=%v），希望 0", cli2.calls, cli2.counts)
	}
	bs := barsOfRow(t, rows2[0])
	if len(bs) != 100 || bs[len(bs)-1].D != 20261113 {
		t.Errorf("重启后 bars=%d 末根=%+v，希望 100 根、末根 20261113", len(bs), bs[len(bs)-1])
	}
}

// 2) 当日盘中：重启后只追尾部（短包），不是整段。
func TestBlockTrendBarsDiskRebootPatchesOnlyTail(t *testing.T) {
	dir := t.TempDir()
	rebootBarsDisk()
	t.Cleanup(rebootBarsDisk)
	pinBarsClock(t, "10:30") // 盘中：当日那一格还没定盘 ⇒ 必须追一次尾

	today, _ := strconv.Atoi(time.Now().Format("20060102"))
	yest := time.Now().AddDate(0, 0, -1).Format("20060102")
	cli := &barsDiskSpyClient{last: yest}
	rows := buildBlockTrend(barsDiskSpec(t, dir, cli, today, 100))
	if len(rows) != 1 {
		t.Fatalf("第一趟取到 %d 行", len(rows))
	}
	full := cli.counts[0]

	rebootBarsDisk()
	cli2 := &barsDiskSpyClient{last: time.Now().Format("20060102")}
	rows2 := buildBlockTrend(barsDiskSpec(t, dir, cli2, today, 100))
	if len(rows2) != 1 {
		t.Fatalf("重启后取到 %d 行，希望 1", len(rows2))
	}
	if cli2.calls != 1 {
		t.Fatalf("重启后请求数=%d（counts=%v），希望只追尾部一次", cli2.calls, cli2.counts)
	}
	if cli2.counts[0] >= full {
		t.Errorf("重启后请求了 %d 根，希望比整段（%d）短——只补尾部缺口", cli2.counts[0], full)
	}
	bs := barsOfRow(t, rows2[0])
	if len(bs) < 100 {
		t.Errorf("补尾后只剩 %d 根，希望合并回 100 根", len(bs))
	}
	if got := bs[len(bs)-1].D; got != today {
		t.Errorf("补尾后末根=%d，希望 %d", got, today)
	}
}

// 3) 收盘后（过了 15:05 那条线，末根就是当日）：重启后 0 请求。
func TestBlockTrendBarsDiskAfterCloseZeroRequests(t *testing.T) {
	dir := t.TempDir()
	rebootBarsDisk()
	t.Cleanup(rebootBarsDisk)
	pinBarsClock(t, "15:30")

	today, _ := strconv.Atoi(time.Now().Format("20060102"))
	cli := &barsDiskSpyClient{last: time.Now().Format("20060102")}
	if rows := buildBlockTrend(barsDiskSpec(t, dir, cli, today, 100)); len(rows) != 1 {
		t.Fatalf("第一趟取到 %d 行", len(rows))
	}
	rebootBarsDisk()
	cli2 := &barsDiskSpyClient{last: time.Now().Format("20060102")}
	if rows := buildBlockTrend(barsDiskSpec(t, dir, cli2, today, 100)); len(rows) != 1 {
		t.Fatalf("重启后取到 %d 行", len(rows))
	}
	if cli2.calls != 0 {
		t.Errorf("收盘后重启发了 %d 个请求（counts=%v），希望 0（终值不可变）", cli2.calls, cli2.counts)
	}
}

// 4) 落盘形态（Go 专用文件名 + tmp→rename + 键含市场与解包标记）+ 共用文件不被掺。
func TestBlockTrendBarsDiskFileIsGoOnlyAndSharedUntouched(t *testing.T) {
	dir := t.TempDir()
	rebootBarsDisk()
	t.Cleanup(rebootBarsDisk)
	pinBarsClock(t, "10:30")

	cli := &barsDiskSpyClient{last: "20261113"}
	sp := barsDiskSpec(t, dir, cli, 20261113, 100)
	// 共用文件里先放一条 Python 会写的那种键（em 日K `<code>:<days>`）
	sp.Cache.c.Kline["BK1100:100"] = json.RawMessage(`[{"d":20261112,"o":1,"h":1,"l":1,"c":1,"a":1,"v":1}]`)
	sp.Cache.markDirty()
	if rows := buildBlockTrend(sp); len(rows) != 1 {
		t.Fatalf("取到 %d 行", len(rows))
	}
	sp.Cache.save() // 绑定层（BlockTrend/BlockMinute）才会调这一步；这里手动走同一句
	noTmpLeftover(t, dir)

	// 体积实测（报告要的数字）：一条 100 根的记录落盘多少字节，25 个概念是多少
	if st, err := os.Stat(barsDiskFile(dir)); err == nil {
		t.Logf("实测：1 个概念 × 100 根 ⇒ %s = %d 字节（≈%.1f KB/概念）；热度榜 25 个概念 ≈ %.0f KB；"+
			"269 个概念全点过 ≈ %.1f MB",
			trend.BarsCacheFile, st.Size(), float64(st.Size())/1024,
			float64(st.Size())*25/1024, float64(st.Size())*269/1024/1024)
	}

	got := readBarsDiskHead(t, dir)
	if _, ok := got["880951|1|1"]; !ok {
		t.Errorf("落盘键不对（希望 code|market|index=880951|1|1），实际 %d 条：%v", len(got), keysOfRaw(got))
	}
	for k := range got {
		for _, bad := range []string{"min:", "BK1100"} {
			if len(k) >= len(bad) && k[:len(bad)] == bad {
				t.Errorf("Go 专用文件里出现了共用口径的键 %q", k)
			}
		}
	}

	// 共用文件：只有那条 em 键，**没有** 7709 日K 的任何形状（§10.2 tick_sum / §10.4 pool_dead 那条纪律）
	c, err := trend.ReadCache(filepath.Join(dir, trend.CacheFile))
	if err != nil {
		t.Fatalf("共用文件读不回：%v", err)
	}
	if _, ok := c.Kline["BK1100:100"]; !ok {
		t.Errorf("共用文件里原有的 em 键丢了：%v", keysOfRaw(c.Kline))
	}
	for k := range c.Kline {
		if k == "880951:100" || k == "880951|1|1" || k == "880951" {
			t.Errorf("7709 日K 混进了与 Python 共用的 %s（键 %q）", trend.CacheFile, k)
		}
	}
	if _, dirty := trend.BarsDiskStats(); dirty {
		t.Errorf("共用文件已写、落盘层却还标着脏 —— 两个写者必须各管各的")
	}
}

// 5) 站点报错/回空：不写盘、盘上旧值原样、也不吃旧值。
func TestBlockTrendBarsDiskFailureKeepsFile(t *testing.T) {
	dir := t.TempDir()
	rebootBarsDisk()
	t.Cleanup(rebootBarsDisk)
	pinBarsClock(t, "10:30")

	cli := &barsDiskSpyClient{last: "20261113"}
	if rows := buildBlockTrend(barsDiskSpec(t, dir, cli, 20261113, 100)); len(rows) != 1 {
		t.Fatalf("第一趟取到 %d 行", len(rows))
	}
	before, err := os.ReadFile(barsDiskFile(dir))
	if err != nil {
		t.Fatalf("读回失败：%v", err)
	}

	// 重启 + 站点报错，而且要的是盘上**没覆盖到**的日子 ⇒ 必须现取；取不到就空着（不画假图）
	rebootBarsDisk()
	bad := &barsDiskSpyClient{last: "20261201", err: errors.New("站点不给")}
	if rows := buildBlockTrend(barsDiskSpec(t, dir, bad, 20261201, 100)); len(rows) != 0 {
		t.Errorf("站点报错时取到 %d 行，希望 0（不吃旧值冒充结论）", len(rows))
	}
	after, err := os.ReadFile(barsDiskFile(dir))
	if err != nil {
		t.Fatalf("读回失败：%v", err)
	}
	if string(after) != string(before) {
		t.Errorf("失败把盘上旧值改了（%d → %d 字节）", len(before), len(after))
	}
	noTmpLeftover(t, dir)

	// 站点答了空：同样不写盘、不造行
	rebootBarsDisk()
	empty := &barsDiskSpyClient{last: "20261201", none: true}
	if rows := buildBlockTrend(barsDiskSpec(t, dir, empty, 20261201, 100)); len(rows) != 0 {
		t.Errorf("站点回空时取到 %d 行，希望 0", len(rows))
	}
	if after2, _ := os.ReadFile(barsDiskFile(dir)); string(after2) != string(before) {
		t.Errorf("回空把盘上旧值改了")
	}
	noTmpLeftover(t, dir)
}

// 7) 分时那侧定昨收的 0x052d 也吃这份落盘（0x0fb4 该发还是发，两侧不牵连）。
func TestBlockMinuteBarsDiskSharesDayK(t *testing.T) {
	dir := t.TempDir()
	rebootBarsDisk()
	t.Cleanup(rebootBarsDisk)
	pinBarsClock(t, "15:30") // 收盘后：当日分时是终值，日K 那段更是不可变

	today, _ := strconv.Atoi(time.Now().Format("20060102"))
	todayStr := time.Now().Format("20060102")
	cli := &barsDiskSpyClient{last: todayStr}
	if rows := buildBlockTrend(barsDiskSpec(t, dir, cli, today, 100)); len(rows) != 1 {
		t.Fatalf("先把概念日K 落盘失败：%d 行", len(rows))
	}

	rebootBarsDisk()
	cli2 := &barsDiskSpyClient{last: todayStr}
	m := buildBlockMinute("甲概念", today, "", barsDiskSpec(t, dir, cli2, today, 100))
	if m == nil {
		t.Fatalf("分时取不到")
	}
	if cli2.calls != 0 {
		t.Errorf("分时那侧又发了 %d 个 0x052d（counts=%v），希望 0：定昨收那 12 根吃概念日K 落盘的尾部",
			cli2.calls, cli2.counts)
	}
	if cli2.minuteCalls != 1 {
		t.Errorf("0x0fb4 次数=%d，希望 1（分时那一格不由这层代劳）", cli2.minuteCalls)
	}
	if p, _ := m["points"].([]trend.MinutePoint); len(p) != 2 {
		t.Errorf("点数=%d，希望 2", len(p))
	}
	if m["prev"] == nil {
		t.Errorf("昨收为空：日K 那份落盘没顶上，prev 应当有值")
	}
	noTmpLeftover(t, dir)
}

// 6) 根数（days）是可用判据：换根数必须重取；取到的长序列也落回盘上。
func TestBlockTrendBarsDiskCountIsGate(t *testing.T) {
	dir := t.TempDir()
	rebootBarsDisk()
	t.Cleanup(rebootBarsDisk)
	pinBarsClock(t, "10:30")

	cli := &barsDiskSpyClient{last: "20261113"}
	if rows := buildBlockTrend(barsDiskSpec(t, dir, cli, 20261113, 100)); len(rows) != 1 {
		t.Fatalf("第一趟取到 %d 行", len(rows))
	}
	rebootBarsDisk()
	cli2 := &barsDiskSpyClient{last: "20261113"}
	rows := buildBlockTrend(barsDiskSpec(t, dir, cli2, 20261113, 150))
	if len(rows) != 1 {
		t.Fatalf("要 150 根时取到 %d 行", len(rows))
	}
	if cli2.calls != 1 {
		t.Errorf("要 150 根时请求数=%d（counts=%v），希望整段重取一次（盘上只有 100 根）", cli2.calls, cli2.counts)
	}
	if got := barsOfRow(t, rows[0]); len(got) != 150 {
		t.Errorf("取回 %d 根，希望 150（假客户端按 count-1 回，`tdxBarsWith` 截到最后 150）", len(got))
	}

	// 取到的长序列要落回盘上：下次重启要 150 根就不必再发整段
	rebootBarsDisk()
	cli3 := &barsDiskSpyClient{last: "20261113"}
	rows3 := buildBlockTrend(barsDiskSpec(t, dir, cli3, 20261113, 150))
	if len(rows3) != 1 {
		t.Fatalf("第二次重启取到 %d 行", len(rows3))
	}
	if cli3.calls != 0 {
		t.Errorf("重启后要 150 根还发 %d 个请求（counts=%v），希望 0（盘上已覆盖 150 根）", cli3.calls, cli3.counts)
	}
	if got3 := barsOfRow(t, rows3[0]); len(got3) != 150 {
		t.Errorf("重启后 %d 根，希望 150", len(got3))
	}
}
