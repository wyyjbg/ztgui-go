package trend

// ---------------------------------------------------------------------------
// bars_disk_cache_test.go —— 7709 概念/指数日K 的**落盘**那层（扫尾清单 §1.3-8：
// 「概念日K（trend 侧）从不落盘」，`ResetNetBars()` 每次 boot 把热层清空 ⇒ 重启一次就得把
// 看过的概念各发一个 100 根的 0x052d）。
//
// 钉住六件事：
//   1. 冷启动（热层空、盘上有）→ 当日**只追尾部**（一个 count=netBarsPatchWin+10 的包），不发整段；
//   2. 历史日（含复盘过去的日期）→ **0 请求**；
//   3. 收盘后（过了 15:05 这条线，且末根就是当日）→ **0 请求**（永久命中）；
//   4. 写盘是 `.tmp → rename`，目录里没有 .tmp 残留，键 = `code|market|index`；
//   5. 站点失败/回空 → 不写盘（`SaveBarsDisk` 一个字节都不动）、盘上旧值原样；
//   6. market / index / 根数进判据：换市场、换解包方式、换根数都必须重取（不假装命中）。
//
// 全程离线：网络由假客户端回放，落盘写到 t.TempDir()。
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"dingpan/internal/tdx"
)

// ---------------- 假客户端：按 count 给「末根=某天」的日K ----------------

// diskSpyClient 记每次请求的 count，返回以 `last` 结尾、往前推的 n 根（日历日，含周末：
// 这里只看序列的日期先后，不看它是不是交易日）。
type diskSpyClient struct {
	last     int
	maxGive  int // 站点最多给几根（0=照 count 给）
	giveNone bool
	err      error
	calls    int
	counts   []int
}

func (c *diskSpyClient) Bars(market int, code string, category, start, count int, index *bool) ([]tdx.Bar, error) {
	c.calls++
	c.counts = append(c.counts, count)
	if c.err != nil {
		return nil, c.err
	}
	if c.giveNone || start != 0 {
		return nil, nil // 不翻页：让循环在第一页后因 have>=days 停下
	}
	n := count
	if c.maxGive > 0 && n > c.maxGive {
		n = c.maxGive
	}
	base, err := time.ParseInLocation("20060102", strconv.Itoa(c.last), time.Local)
	if err != nil {
		return nil, fmt.Errorf("假客户端造日期失败: %v", err)
	}
	out := make([]tdx.Bar, 0, n)
	for i := 0; i < n; i++ {
		d := base.AddDate(0, 0, -(n - 1 - i))
		px := float64(1000 + i)
		out = append(out, tdx.Bar{D: d.Format("20060102"), O: px, H: px + 1, L: px - 1, C: px,
			Vol: 1000 + float64(i), Amount: px * 100, Up: 100, Down: 20})
	}
	return out, nil
}

func (c *diskSpyClient) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return nil, fmt.Errorf("不用分时")
}

func (c *diskSpyClient) DayBar(market int, code string, date, maxRows int) (*tdx.BarOHLC, error) {
	return nil, fmt.Errorf("不用逐笔")
}

// ---------------- 造「上一个进程留下的那份文件」 ----------------

// calBarsBack 以 last 结尾往前 n 根（与 diskSpyClient 同一造法）。
func calBarsBack(last, n int) []Bar {
	base, err := time.ParseInLocation("20060102", strconv.Itoa(last), time.Local)
	if err != nil {
		panic(err)
	}
	out := make([]Bar, 0, n)
	for i := 0; i < n; i++ {
		d := base.AddDate(0, 0, -(n - 1 - i))
		net := 1
		up, down := int64(100), int64(20)
		out = append(out, Bar{D: atoiSafe(d.Format("20060102")), O: 10, H: 11, L: 9, C: 10,
			V: 1000, A: 10000, Up: &up, Down: &down, Net: &net})
	}
	return out
}

// writeSeedFile 写一份「上一个进程留下的」trend_bars_cache.json（不经 SaveBarsDisk：
// 要的就是「读侧面对外部文件」这条路）。
func writeSeedFile(t *testing.T, path, code string, market int, index bool, last, n int, saved string) {
	t.Helper()
	bs := calBarsBack(last, n)
	f := BarsDiskFile{Ver: BarsCacheVer, Saved: saved, Bars: map[string]*BarsDiskRec{
		BarsDiskKey(code, market, index): {
			Code: code, Market: market, Index: index, Target: last,
			First: bs[0].D, Last: bs[len(bs)-1].D, Saved: saved, Bars: bs,
		},
	}}
	b, err := json.Marshal(&f)
	if err != nil {
		t.Fatalf("造夹具失败：%v", err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("写夹具失败：%v", err)
	}
}

func todayInt(t *testing.T) int {
	t.Helper()
	n, err := strconv.Atoi(time.Now().Format("20060102"))
	if err != nil {
		t.Fatalf("取今天失败：%v", err)
	}
	return n
}

func yestInt(t *testing.T) int {
	t.Helper()
	n, _ := strconv.Atoi(time.Now().AddDate(0, 0, -1).Format("20060102"))
	return n
}

func diskSetup(t *testing.T, hm string) (string, int, int) {
	t.Helper()
	resetNetBarsForTest() // 热层 + 落盘镜像都清：用例之间互不吃对方的种子
	if hm != "" {
		old := MinuteClock
		v, err := time.ParseInLocation("20060102 15:04", time.Now().Format("20060102")+" "+hm, time.Local)
		if err != nil {
			t.Fatalf("造钟点失败：%v", err)
		}
		MinuteClock = func() time.Time { return v }
		t.Cleanup(func() { MinuteClock = old; ResetBarsDisk(); ResetNetBars() })
	} else {
		t.Cleanup(func() { ResetBarsDisk(); ResetNetBars() })
	}
	return filepath.Join(t.TempDir(), BarsCacheFile), todayInt(t), yestInt(t)
}

// ---------------- 1. 冷启动只追尾，不发整段 ----------------

func TestBarsDiskColdStartPatchesOnlyTail(t *testing.T) {
	path, today, yest := diskSetup(t, "10:30") // 盘中：当日那一格没定盘
	// 上一个进程收盘后落的盘：100 根，末根是昨天
	writeSeedFile(t, path, "880901", 1, true, yest, 100, time.Now().Add(-24*time.Hour).Format(time.RFC3339))
	n, _, err := LoadBarsDisk(path)
	if err != nil || n != 1 {
		t.Fatalf("读盘=%d err=%v，希望读回 1 条", n, err)
	}
	ResetNetBars() // boot/换会话：热层清空，但落盘那份（含内存镜像）还在

	cli := &diskSpyClient{last: today}
	got := TdxBars("880901", 100, cli, 1, boolPtr(true), today, 8)
	if cli.calls != 1 {
		t.Fatalf("冷启动发了 %d 个请求（counts=%v），希望只追尾部一次", cli.calls, cli.counts)
	}
	if cli.counts[0] != netBarsPatchWin+10 {
		t.Errorf("冷启动请求了 %d 根，希望按尾部窗（%d）——不发整段 %d 根",
			cli.counts[0], netBarsPatchWin+10, 110)
	}
	if len(got) != 100 {
		t.Errorf("补尾后 %d 根，希望还是 100 根", len(got))
	}
	if barsLastDay(got) != today {
		t.Errorf("补尾后末根=%d，希望 %d", barsLastDay(got), today)
	}
	// 取到的新根要进落盘那份（否则下次 boot 又得重取）
	if _, dirty := BarsDiskStats(); !dirty {
		t.Errorf("补尾成功却没标脏：下次重启还是整段")
	}
}

// ---------------- 2. 历史日 0 请求 ----------------

func TestBarsDiskHistoricalTargetZeroRequests(t *testing.T) {
	path, _, _ := diskSetup(t, "10:30")
	writeSeedFile(t, path, "880902", 1, true, 20261127, 100, time.Now().Format(time.RFC3339))
	if n, _, err := LoadBarsDisk(path); n != 1 || err != nil {
		t.Fatalf("读盘=%d err=%v", n, err)
	}
	ResetNetBars()
	cli := &diskSpyClient{last: 20261127}
	// 复盘目标日 = 覆盖末根：整段历史，永久命中
	got := TdxBars("880902", 100, cli, 1, boolPtr(true), 20261127, 8)
	if cli.calls != 0 {
		t.Errorf("历史日请求数=%d（counts=%v），希望 0", cli.calls, cli.counts)
	}
	if len(got) != 100 || barsLastDay(got) != 20261127 {
		t.Errorf("历史日返回 %d 根、末根 %d，希望 100 根、末根 20261127", len(got), barsLastDay(got))
	}
	// 复盘一个覆盖范围内的更早日子：`BlockMinute` 只要 12 根，也照样 0 请求
	got2 := TdxBars("880902", 12, cli, 1, boolPtr(true), 20261120, 8)
	if cli.calls != 0 {
		t.Errorf("覆盖范围内的过去日请求数=%d，希望 0", cli.calls)
	}
	if len(got2) != 12 || barsLastDay(got2) != 20261120 {
		t.Errorf("过去日返回 %d 根、末根 %d，希望 12 根、末根 20261120", len(got2), barsLastDay(got2))
	}
}

// ---------------- 3. 收盘后永久命中 ----------------

func TestBarsDiskAfterClosePermanentHit(t *testing.T) {
	path, today, _ := diskSetup(t, "15:30") // 过了 15:05 那条线（与 MinuteSettled/poolImmutable 同源）
	writeSeedFile(t, path, "880903", 1, true, today, 100, time.Now().Add(-30*time.Hour).Format(time.RFC3339))
	if n, _, err := LoadBarsDisk(path); n != 1 || err != nil {
		t.Fatalf("读盘=%d err=%v", n, err)
	}
	ResetNetBars()
	cli := &diskSpyClient{last: today}
	got := TdxBars("880903", 100, cli, 1, boolPtr(true), today, 8)
	if cli.calls != 0 {
		t.Errorf("收盘后冷启动请求数=%d（counts=%v），希望 0（永久命中）", cli.calls, cli.counts)
	}
	if len(got) != 100 || barsLastDay(got) != today {
		t.Errorf("收盘后返回 %d 根、末根 %d", len(got), barsLastDay(got))
	}
}

// 收盘后但**欠当日那根**：不能把缺尾的序列钉成结论，必须追一次尾。
func TestBarsDiskAfterCloseStillPatchesWhenTodayMissing(t *testing.T) {
	path, today, yest := diskSetup(t, "15:30")
	writeSeedFile(t, path, "880904", 1, true, yest, 100, time.Now().Add(-30*time.Hour).Format(time.RFC3339))
	if n, _, err := LoadBarsDisk(path); n != 1 || err != nil {
		t.Fatalf("读盘=%d err=%v", n, err)
	}
	ResetNetBars()
	cli := &diskSpyClient{last: today}
	if got := TdxBars("880904", 100, cli, 1, boolPtr(true), today, 8); len(got) == 0 {
		t.Fatalf("没取到")
	}
	if cli.calls != 1 || cli.counts[0] != netBarsPatchWin+10 {
		t.Errorf("欠当日那根时请求=%v，希望补一次尾（%d 根）", cli.counts, netBarsPatchWin+10)
	}
	if barsLastDay(TdxBars("880904", 100, cli, 1, boolPtr(true), today, 8)) != today {
		t.Errorf("补尾后末根没追平今天")
	}
	if cli.calls != 1 {
		t.Errorf("追平之后又发了请求（counts=%v），希望第二次 0 请求", cli.counts)
	}
}

// ---------------- 4. 写盘是 tmp + rename ----------------

func TestBarsDiskSaveIsTmpRename(t *testing.T) {
	path, today, _ := diskSetup(t, "10:30")
	dir := filepath.Dir(path)
	// 生产里这条路总是先 LoadBarsDisk（api 的 armBarsDisk），落盘这层是「装载过」才写；
	// 这里照同一顺序：没有旧文件也照样装载（读到 0 条），随后取到的东西才有地方标脏。
	if n, _, err := LoadBarsDisk(path); n != 0 || err != nil {
		t.Fatalf("首次装载=%d err=%v，希望 0 条无错", n, err)
	}

	type step struct{ op, from, to string }
	var steps []step
	ow, orn, orm := barsDiskWrite, barsDiskRename, barsDiskRemove
	defer func() { barsDiskWrite, barsDiskRename, barsDiskRemove = ow, orn, orm }()
	barsDiskWrite = func(p string, b []byte, mode os.FileMode) error {
		steps = append(steps, step{"write", p, ""})
		return ow(p, b, mode)
	}
	barsDiskRename = func(from, to string) error {
		steps = append(steps, step{"rename", from, to})
		return orn(from, to)
	}
	barsDiskRemove = func(p string) error {
		steps = append(steps, step{"remove", p, ""})
		return orm(p)
	}

	cli := &diskSpyClient{last: today}
	if got := TdxBars("880905", 100, cli, 1, boolPtr(true), today, 8); len(got) != 100 {
		t.Fatalf("取到 %d 根", len(got))
	}
	wrote, err := SaveBarsDisk(path)
	if !wrote || err != nil {
		t.Fatalf("落盘 wrote=%v err=%v", wrote, err)
	}
	var wAt, rAt = -1, -1
	for i, s := range steps {
		if s.op == "write" && filepath.Base(s.from) == BarsCacheFile+".tmp" {
			wAt = i
		}
		if s.op == "rename" {
			rAt = i
			if s.from != path+".tmp" || s.to != path {
				t.Errorf("rename(%q,%q)，希望 (%q,%q)", s.from, s.to, path+".tmp", path)
			}
		}
	}
	if wAt < 0 || rAt < 0 || wAt > rAt {
		t.Errorf("写盘顺序不对：%+v（要先写 .tmp 再 rename）", steps)
	}
	if mm, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(mm) != 0 {
		t.Errorf("目录里残留 .tmp：%v", mm)
	}
	// 内容：键必须是 code|market|index，且带覆盖判据字段
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读回失败：%v", err)
	}
	var f BarsDiskFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("落盘不是合法 JSON：%v", err)
	}
	rec, ok := f.Bars["880905|1|1"]
	if !ok {
		t.Fatalf("键不对，实际=%v（希望含 880905|1|1）", keysOfDisk(f.Bars))
	}
	if f.Ver != BarsCacheVer || f.Saved == "" {
		t.Errorf("文件头 ver=%q saved=%q", f.Ver, f.Saved)
	}
	if rec.First == 0 || rec.Last != today || len(rec.Bars) != 100 || rec.Saved == "" {
		t.Errorf("记录不完整：first=%d last=%d bars=%d saved=%q", rec.First, rec.Last, len(rec.Bars), rec.Saved)
	}
	if rec.Code != "880905" || rec.Market != 1 || !rec.Index {
		t.Errorf("记录回显的 code/market/index 与键不一致：%+v", *rec)
	}
	if _, dirty := BarsDiskStats(); dirty {
		t.Errorf("落盘成功后还标着脏")
	}
	// 没脏 ⇒ 一个字都不写
	steps = nil
	if wrote, _ := SaveBarsDisk(path); wrote {
		t.Errorf("没脏还写盘")
	}
	if len(steps) != 0 {
		t.Errorf("没脏却动了文件系统：%+v", steps)
	}
}

// ---------------- 5. 失败/回空不污染盘上旧值 ----------------

func TestBarsDiskFailureKeepsFileAndStaysUnwritten(t *testing.T) {
	path, today, yest := diskSetup(t, "10:30")
	saved := time.Now().Add(-24 * time.Hour).Format(time.RFC3339)
	writeSeedFile(t, path, "880906", 1, true, yest, 100, saved)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读夹具失败：%v", err)
	}
	if n, _, err := LoadBarsDisk(path); n != 1 || err != nil {
		t.Fatalf("读盘=%d err=%v", n, err)
	}
	ResetNetBars()

	// 站点报错：追尾失败 → 整段也失败 → 返回空（不吃旧值），而且不标脏、不写盘
	cli := &diskSpyClient{last: today, err: fmt.Errorf("站点断了")}
	if got := TdxBars("880906", 100, cli, 1, boolPtr(true), today, 8); len(got) != 0 {
		t.Errorf("站点报错时返回了 %d 根，希望空（不吃旧值）", len(got))
	}
	if _, dirty := BarsDiskStats(); dirty {
		t.Errorf("失败被标成脏了")
	}
	if wrote, err := SaveBarsDisk(path); wrote || err != nil {
		t.Errorf("失败后落盘 wrote=%v err=%v，希望不写", wrote, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Errorf("盘上旧值被改了（%d → %d 字节）", len(before), len(after))
	}

	// 站点回空：同样不写盘、不标脏
	cli2 := &diskSpyClient{last: today, giveNone: true}
	ResetNetBars()
	if got := TdxBars("880906", 100, cli2, 1, boolPtr(true), today, 8); len(got) != 0 {
		t.Errorf("回空时返回了 %d 根", len(got))
	}
	if _, dirty := BarsDiskStats(); dirty {
		t.Errorf("回空被标成脏了")
	}
	if wrote, _ := SaveBarsDisk(path); wrote {
		t.Errorf("回空后还写盘")
	}
	if mm, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.tmp")); len(mm) != 0 {
		t.Errorf("失败路径留下 .tmp：%v", mm)
	}
	if after2, _ := os.ReadFile(path); string(after2) != string(before) {
		t.Errorf("回空把盘上旧值改了")
	}
}

// 读不回（半截 JSON / 错 ver）就当没有，并且不弄坏原文件。
func TestBarsDiskLoadToleratesBadFile(t *testing.T) {
	path, _, _ := diskSetup(t, "")
	if err := os.WriteFile(path, []byte(`{"ver":"v1","bars":{"880907|1|1":[{"d":`), 0o644); err != nil {
		t.Fatalf("写坏文件失败：%v", err)
	}
	if n, _, err := LoadBarsDisk(path); n != 0 || err == nil {
		t.Errorf("半截 JSON：读回=%d err=%v，希望 0 条并报错", n, err)
	}
	bad := BarsDiskFile{Ver: "v9", Bars: map[string]*BarsDiskRec{"880907|1|1": {
		Code: "880907", Market: 1, Index: true, Bars: calBarsBack(20261127, 100)}}}
	b, _ := json.Marshal(&bad)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("写版本不对的文件失败：%v", err)
	}
	if n, _, err := LoadBarsDisk(path); n != 0 || err != nil {
		t.Errorf("ver=v9：读回=%d err=%v，希望整份当没有", n, err)
	}
}

// ---------------- 6. market / index / 根数进键与判据 ----------------

func TestBarsDiskKeySeparatesMarketAndIndex(t *testing.T) {
	path, _, _ := diskSetup(t, "10:30")
	writeSeedFile(t, path, "880951", 1, true, 20261127, 100, time.Now().Format(time.RFC3339))
	if n, _, err := LoadBarsDisk(path); n != 1 || err != nil {
		t.Fatalf("读盘=%d err=%v", n, err)
	}
	ResetNetBars()
	cli := &diskSpyClient{last: 20261127}
	// 同 code 换个市场：88 号在沪深两侧含义不同 ⇒ 必须重取
	if got := TdxBars("880951", 100, cli, 0, boolPtr(true), 20261127, 8); len(got) != 100 {
		t.Fatalf("market=0 取到 %d 根", len(got))
	}
	if cli.calls != 1 || cli.counts[0] != 110 {
		t.Errorf("market=0 应整段重取，counts=%v calls=%d", cli.counts, cli.calls)
	}
	// 同 code 同市场但**不按指数解包**：字节含义不同 ⇒ 也必须重取
	if got := TdxBars("880951", 100, cli, 1, boolPtr(false), 20261127, 8); len(got) != 100 {
		t.Fatalf("index=false 取到 %d 根", len(got))
	}
	if cli.calls != 2 {
		t.Errorf("index=false 应重取，calls=%d counts=%v", cli.calls, cli.counts)
	}
	// 正牌那条：market=1 && index=true 才是盘上那份 ⇒ 0 请求
	if got := TdxBars("880951", 100, cli, 1, boolPtr(true), 20261127, 8); len(got) != 100 {
		t.Fatalf("market=1/index=true 取到 %d 根", len(got))
	}
	if cli.calls != 2 {
		t.Errorf("正牌那条又发了请求（calls=%d counts=%v），希望 0 请求", cli.calls, cli.counts)
	}
}

// 根数（days）不进键，但进可用判据：盘上只有 100 根、这次要 150 根 ⇒ 不假装命中。
func TestBarsDiskSeedRejectsTooFewBarsAndUncoveredHistory(t *testing.T) {
	path, today, _ := diskSetup(t, "10:30")
	writeSeedFile(t, path, "880908", 1, true, today, 100, time.Now().Format(time.RFC3339))
	if n, _, err := LoadBarsDisk(path); n != 1 || err != nil {
		t.Fatalf("读盘=%d err=%v", n, err)
	}
	ResetNetBars()
	cli := &diskSpyClient{last: today}
	if got := TdxBars("880908", 150, cli, 1, boolPtr(true), today, 8); len(got) == 0 {
		t.Fatalf("要 150 根时取不到")
	}
	if len(cli.counts) != 1 || cli.counts[0] != 160 {
		t.Errorf("要 150 根 counts=%v，希望整段取一次（160）", cli.counts)
	}

	// 复盘一个**盘上没覆盖到**的过去日（目标日在覆盖末根之后）：旧序列会被当永久结论 ⇒ 不认种子。
	// 换一个文件路径重读（LoadBarsDisk 对同一路径幂等）。
	path2 := filepath.Join(t.TempDir(), BarsCacheFile)
	writeSeedFile(t, path2, "880909", 1, true, 20261101, 100, time.Now().Format(time.RFC3339))
	ResetNetBars()
	if n, _, err := LoadBarsDisk(path2); n != 1 || err != nil {
		t.Fatalf("读第二份=%d err=%v", n, err)
	}
	cli2 := &diskSpyClient{last: 20261120}
	got2 := TdxBars("880909", 100, cli2, 1, boolPtr(true), 20261120, 8)
	if len(got2) == 0 {
		t.Fatalf("未覆盖的历史日取不到（应回落到整段取）")
	}
	if cli2.calls != 1 {
		t.Errorf("未覆盖的历史日请求数=%d counts=%v，希望整段取一次（不吃旧值）", cli2.calls, cli2.counts)
	}
	if barsLastDay(got2) != 20261120 {
		t.Errorf("取回的末根=%d，希望 20261120", barsLastDay(got2))
	}
	// 同一个目标日再问一次：热层命中（历史日永久），仍是一个请求
	if got3 := TdxBars("880909", 100, cli2, 1, boolPtr(true), 20261120, 8); len(got3) == 0 || cli2.calls != 1 {
		t.Errorf("第二次 calls=%d counts=%v，希望 0 请求", cli2.calls, cli2.counts)
	}
}

// 共用文件口径不动：这条落盘**不碰** block_trend_cache.json（不与 Python 共用的东西不混写）。
func TestBarsDiskDoesNotTouchSharedCacheFile(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, CacheFile)
	if err := os.WriteFile(shared, []byte(`{"ver":"v1","date":"20261127","concepts":[],"kline":{}}`), 0o644); err != nil {
		t.Fatalf("写共用文件失败：%v", err)
	}
	before, _ := os.ReadFile(shared)
	path, today, _ := diskSetup(t, "10:30")
	cli := &diskSpyClient{last: today}
	if got := TdxBars("880910", 100, cli, 1, boolPtr(true), today, 8); len(got) != 100 {
		t.Fatalf("取到 %d 根", len(got))
	}
	if _, err := SaveBarsDisk(path); err != nil {
		t.Fatalf("落盘失败：%v", err)
	}
	after, _ := os.ReadFile(shared)
	if string(before) != string(after) {
		t.Errorf("与 Python 共用的 %s 被动了", CacheFile)
	}
	c, err := ReadCache(shared)
	if err != nil {
		t.Fatalf("共用文件读不回：%v", err)
	}
	for k := range c.Kline {
		t.Errorf("7709 日K 混进了共用文件的 kline（键 %q）", k)
	}
}

func keysOfDisk(m map[string]*BarsDiskRec) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}
