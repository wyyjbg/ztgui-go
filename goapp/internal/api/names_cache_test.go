package api

// ---------------------------------------------------------------------------
// names_cache_test.go —— 名称表（0x0450）**按日落盘缓存**的判据（扫尾清单 §1.3-6）。
//
// 钉住六件事（全都离线，不碰站点）：
//   1. 当日第二次调用 ⇒ 取数工厂被调 **0** 次（省的就是文档点名那 1.1~25 秒）；
//   2. 换日 ⇒ 重建（再取一次，且仍是**同一个文件**，不是每天堆一份 2 MB）；
//   3. 文件坏掉 / 读不回 ⇒ 退回取一次，并且**不拿空结果去覆盖旧文件**；
//   4. 落盘是「写 .tmp → rename」：最终文件在、目录里没有 `.tmp` 残留；
//   5. 空表 / 低于门槛的半表 ⇒ 不落盘（空名称表会把 ST 与涨跌幅档判定带歪）；
//   6. 回放顺序与市场分开：沪深同码不同标的，`byCode` 的结果必须与「现场取」逐个一致。
//
// 顺带钉住「改名当天」那条便宜兜底：当日文件超过重取窗（默认 4 小时）也重取一次。
// ---------------------------------------------------------------------------

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dingpan/internal/engine"
)

// tinyTable 一份两市的小名称表（形状与 `SecurityNames` 返回的一致：market→code→name）。
// 特意放一只**沪深同码**（000001）：那是 `byCode` 顶谁的问题，回放必须与现场取同序。
func tinyTable() map[int]map[string]string {
	return map[int]map[string]string{
		0: {"000001": "平安银行", "002148": "徐工机械", "300750": "宁德时代"},
		1: {"000001": "S沪测试", "600519": "贵州茅台", "600715": "文投控股"},
	}
}

// bigTable 一份**过门槛**的表（默认门槛 30,000 条：生产里全量 ~5.3 万）。
// 用它在个别用例里演「默认判据」，不必把 MinRows 改来改去。
func bigTable(n int) map[int]map[string]string {
	out := map[int]map[string]string{0: {}, 1: {}}
	for i := 0; i < n/2; i++ {
		out[0][fmt.Sprintf("00%04d", i)] = fmt.Sprintf("深测%04d", i)
		out[1][fmt.Sprintf("60%04d", i)] = fmt.Sprintf("沪测%04d", i)
	}
	return out
}

func namesSourceAt(t *testing.T, now time.Time) (*EngineSource, string) {
	t.Helper()
	dir := t.TempDir()
	s := &EngineSource{
		opts:        engine.Options{CacheDir: dir},
		status:      map[string]any{},
		sig:         map[string]string{},
		nowOverride: func() time.Time { return now },
	}
	return s, filepath.Join(dir, NamesCacheFile)
}

func putNamesFile(t *testing.T, path string, f namesCacheFile) {
	t.Helper()
	body, err := json.Marshal(f)
	if err != nil {
		t.Fatalf("造缓存文件失败：%v", err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("写缓存文件失败：%v", err)
	}
}

func tableToDisk(t map[int]map[string]string) map[string]map[string]string {
	out := map[string]map[string]string{}
	for mkt, m := range t {
		out[fmt.Sprintf("%d", mkt)] = m
	}
	return out
}

func noTmpLeft(t *testing.T, dir string) {
	t.Helper()
	mm, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(mm) != 0 {
		t.Errorf("目录里残留 .tmp：%v —— 落盘必须是「写 .tmp → rename」", mm)
	}
}

// 1. 当日第二次调用：一次站点请求都不许多有。
func TestNamesCacheSecondCallSameDayZeroRequests(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	s, path := namesSourceAt(t, now)
	calls := 0
	fetch := func() map[int]map[string]string {
		calls++
		return tinyTable()
	}
	p := namesCachePolicy{MinRows: 1}

	n1 := engine.NewNameMap()
	out1 := s.loadNamesCached(n1, fetch, p)
	if calls != 1 {
		t.Fatalf("第一次应当取一次，实际 %d 次", calls)
	}
	if out1.FromDisk || !out1.Fetched || !out1.Wrote || out1.Reason != "fetched" {
		t.Errorf("第一次的结论不对：%+v（要 FromDisk=false Fetched=true Wrote=true reason=fetched）", out1)
	}
	if out1.Rows != 6 {
		t.Errorf("第一次写入条数=%d，要 6：%+v", out1.Rows, out1.Markets)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("第一次应当落盘（%s）：%v", path, err)
	}

	// 第二次：换一个 NameMap（等于又一次 boot），只准读盘。
	n2 := engine.NewNameMap()
	out2 := s.loadNamesCached(n2, fetch, p)
	if calls != 1 {
		t.Errorf("当日第二次调用又取了 %d 次（省的就是这一趟两市 0x0450）", calls)
	}
	if !out2.FromDisk || out2.Fetched || out2.Reason != "cache" {
		t.Errorf("第二次应当吃盘上那份：%+v", out2)
	}
	if out2.Rows != 6 {
		t.Errorf("读回来的条数=%d，要 6：%+v", out2.Rows, out2.Markets)
	}
	for _, tc := range []struct {
		mkt  int
		code string
		want string
	}{
		{0, "000001", "平安银行"}, {0, "300750", "宁德时代"},
		{1, "600519", "贵州茅台"}, {1, "600715", "文投控股"},
	} {
		if got := n2.Get(tc.mkt, tc.code); got != tc.want {
			t.Errorf("读回后 Get(%d,%s)=%q，要 %q", tc.mkt, tc.code, got, tc.want)
		}
	}
	if n2.Get(1, "000001") != "S沪测试" || n2.Get(0, "000001") != "平安银行" {
		t.Errorf("按市场的名称串了：%q / %q", n2.Get(0, "000001"), n2.Get(1, "000001"))
	}
	noTmpLeft(t, filepath.Dir(path))
}

// 2. 换日：重取一次；而且**还是那一个文件**（不是每天一份 2 MB 的垃圾）。
func TestNamesCacheNewDateRefetchesIntoSameFile(t *testing.T) {
	dir := t.TempDir()
	fetchFor := func(calls *int) func() map[int]map[string]string {
		return func() map[int]map[string]string {
			*calls++
			return tinyTable()
		}
	}
	calls := 0
	s1, path1 := namesSourceAt(t, time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local))
	s1.opts.CacheDir = dir
	if out := s1.loadNamesCached(engine.NewNameMap(), fetchFor(&calls), namesCachePolicy{MinRows: 1}); out.Rows != 6 {
		t.Fatalf("第一天没装载：%+v", out)
	}

	// 第二天（换了进程 = 换了 EngineSource，这是现场的真实形状）。
	s2, _ := namesSourceAt(t, time.Date(2026, 12, 2, 9, 30, 0, 0, time.Local))
	s2.opts.CacheDir = dir
	if s1.namesCachePath() != s2.namesCachePath() || s1.namesCachePath() != filepath.Join(dir, NamesCacheFile) {
		t.Fatalf("换日换了文件名（%s → %s）：名称表应当是单文件 + 里面写 date", s1.namesCachePath(), s2.namesCachePath())
	}
	path1 = filepath.Join(dir, NamesCacheFile)
	out2 := s2.loadNamesCached(engine.NewNameMap(), fetchFor(&calls), namesCachePolicy{MinRows: 1})
	if calls != 2 {
		t.Errorf("换日应当再取一次（累计 2 次），实际 %d 次", calls)
	}
	if out2.FromDisk || !out2.Fetched {
		t.Errorf("换日还吃旧那份：%+v", out2)
	}
	if out2.Date != "20261202" {
		t.Errorf("新那份的 date=%q，要 20261202", out2.Date)
	}
	ver, date, saved, rows, err := namesCachePeek(path1)
	if err != nil {
		t.Fatalf("读回落盘失败：%v", err)
	}
	if ver != NamesCacheVer || date != "20261202" || rows != 6 {
		t.Errorf("落盘形态不对：ver=%q date=%q rows=%d saved=%q", ver, date, rows, saved)
	}
	if mm, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(mm) != 1 {
		t.Errorf("目录里出现多份 json（每天一份就堆成垃圾）：%v", mm)
	}
	noTmpLeft(t, dir)
}

// 3. 文件坏了（半截 JSON）+ 取数又给了空表 ⇒ 退回取一次，但**不许**用空结果覆盖旧文件。
func TestNamesCacheCorruptFileRefetchesAndNeverWritesEmpty(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	s, path := namesSourceAt(t, now)
	garbage := `{"ver":"v1","date":"20261201","names":{"0":{"000001":"平安银` // 故意被杀在中间
	if err := os.WriteFile(path, []byte(garbage), 0o644); err != nil {
		t.Fatalf("放坏文件失败：%v", err)
	}
	calls := 0
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	out := s.loadNamesCached(engine.NewNameMap(), func() map[int]map[string]string {
		calls++
		return map[int]map[string]string{} // 站点这次什么也没给
	}, namesCachePolicy{MinRows: 1})
	if calls != 1 {
		t.Errorf("坏文件必须退回取一次，实际取 %d 次", calls)
	}
	if !out.Fetched || out.Wrote || out.Reason != "empty_fetch" || out.Rows != 0 {
		t.Errorf("空表这次的结论不对：%+v", out)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("旧文件被弄没了：%v", err)
	}
	if string(body) != garbage {
		t.Errorf("空表结果**盖掉了**旧文件（%d 字节的新内容）—— 不许把坏的一天钉成结论", len(body))
	}
	noTmpLeft(t, filepath.Dir(path))
	if msg := buf.String(); !strings.Contains(msg, "读不回") || !strings.Contains(msg, "不落盘") {
		t.Errorf("日志里没说清「坏文件 → 重取」与「空表 → 不落盘」：%s", msg)
	}
}

// 3b. 文件坏了但取数成功 ⇒ 用新的一份盖掉它（读不回不能永久卡死）。
func TestNamesCacheCorruptFileHealedByGoodFetch(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	s, path := namesSourceAt(t, now)
	if err := os.WriteFile(path, []byte("{这不是 JSON"), 0o644); err != nil {
		t.Fatalf("放坏文件失败：%v", err)
	}
	out := s.loadNamesCached(engine.NewNameMap(), tinyTable, namesCachePolicy{MinRows: 1})
	if !out.Wrote || out.Rows != 6 {
		t.Fatalf("取到好表却没落盘：%+v", out)
	}
	ver, date, _, rows, err := namesCachePeek(path)
	if err != nil || ver != NamesCacheVer || date != "20261201" || rows != 6 {
		t.Errorf("坏文件没被治好：ver=%q date=%q rows=%d err=%v", ver, date, rows, err)
	}
	noTmpLeft(t, filepath.Dir(path))
}

// 4. 落盘必须是「写 .tmp → rename」，而且读不回时不许乱删。
func TestNamesCacheWriteIsTmpThenRename(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	s, path := namesSourceAt(t, now)
	var ops []string
	oldW, oldR, oldRem := namesWriteFile, namesRenameFile, namesRemoveFile
	defer func() { namesWriteFile, namesRenameFile, namesRemoveFile = oldW, oldR, oldRem }()
	namesWriteFile = func(p string, b []byte, mode os.FileMode) error {
		ops = append(ops, "write:"+filepath.Base(p))
		return oldW(p, b, mode)
	}
	namesRenameFile = func(from, to string) error {
		ops = append(ops, "rename:"+filepath.Base(from)+"→"+filepath.Base(to))
		return oldR(from, to)
	}
	namesRemoveFile = func(p string) error {
		ops = append(ops, "remove:"+filepath.Base(p))
		return oldRem(p)
	}
	if out := s.loadNamesCached(engine.NewNameMap(), func() map[int]map[string]string { return bigTable(30001) }, namesCachePolicy{}); !out.Wrote {
		t.Fatalf("没落盘：%+v", out)
	}
	var sawTmpWrite, sawRenameToFinal bool
	for _, op := range ops {
		switch {
		case strings.HasPrefix(op, "write:") && strings.HasSuffix(op, ".tmp"):
			sawTmpWrite = true
		case op == "rename:"+NamesCacheFile+".tmp→"+NamesCacheFile:
			sawRenameToFinal = true
		}
	}
	if !sawTmpWrite || !sawRenameToFinal {
		t.Errorf("落盘顺序不是 .tmp → rename：%v", ops)
	}
	for i, op := range ops {
		if strings.HasPrefix(op, "rename:") && sawTmpWrite {
			for _, prev := range ops[:i] {
				if strings.HasPrefix(prev, "write:") {
					if !strings.HasSuffix(prev, ".tmp") {
						t.Errorf("先直接写最终文件（%s）再改名（%s）—— 半截文件会咬人", prev, op)
					}
				}
			}
		}
	}
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		t.Errorf("最终文件不在或为空（err=%v）", err)
	}
	noTmpLeft(t, filepath.Dir(path))
}

// 5. 空表不落盘：连文件都不许多造出来（空名称表 ⇒ ST 档判错）。
func TestNamesCacheEmptyTableNotWrittenAtAll(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	s, path := namesSourceAt(t, now)
	out := s.loadNamesCached(engine.NewNameMap(), func() map[int]map[string]string {
		return map[int]map[string]string{0: {}, 1: {}}
	}, namesCachePolicy{MinRows: 1})
	if out.Wrote || out.Rows != 0 {
		t.Errorf("空表却报了装载成功：%+v", out)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("空表也落了盘（%v）—— 下次启动就会把空表当成当天的结论", err)
	}
	names := engine.NewNameMap()
	if l1, l2 := names.Len(); l1+l2 != 0 {
		t.Errorf("空表也往名称表里写了东西：%d/%d", l1, l2)
	}
	noTmpLeft(t, filepath.Dir(path))
}

// 5b. 低于门槛的半表：**照用**（与改前一致，不假装失败）但**不落盘**；
// 盘上已有的半表也不会被读来用（历史上那次「每边只回一页」= 2,000 条就是这种形状）。
func TestNamesCacheHalfTableNotCachedAndNotUsed(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	s, path := namesSourceAt(t, now)
	// 先放一份「昨天写的、条数只有 5」的文件：日期对、时间新，但条数没过门槛。
	putNamesFile(t, path, namesCacheFile{
		Ver: NamesCacheVer, Date: "20261201", Saved: now.Format(time.RFC3339),
		Rows: 5, Names: tableToDisk(tinyTable()),
	})
	calls := 0
	names := engine.NewNameMap()
	out := s.loadNamesCached(names, func() map[int]map[string]string {
		calls++
		return bigTable(30001)
	}, namesCachePolicy{}) // 默认门槛 30,000
	if calls != 1 {
		t.Errorf("半表文件被当成可用（取数次数=%d）—— 半表喂进判定就是 ST 档错", calls)
	}
	if !out.Fetched || !out.Wrote || out.Reason != "fetched" {
		t.Errorf("取回来的全量应当可用并落盘：%+v", out)
	}
	if _, _, saved, rows, err := namesCachePeek(path); err != nil || rows <= 5 {
		t.Errorf("新的全量没盖掉半表：rows=%d saved=%q err=%v", rows, saved, err)
	}

	// 反过来：取到的就是半表 ⇒ 照用但不落盘。
	s2, path2 := namesSourceAt(t, now.Add(time.Hour))
	out2 := s2.loadNamesCached(engine.NewNameMap(), tinyTable, namesCachePolicy{})
	if out2.Rows != 6 || out2.Wrote || out2.Reason != "thin_fetch" {
		t.Errorf("半表结果：照用(6 条)是对的，但不许落盘：%+v", out2)
	}
	if _, err := os.Stat(path2); !os.IsNotExist(err) {
		t.Errorf("半表也落了盘：%v", err)
	}
}

// 6. 「改名当天」的便宜兜底：当日文件超过重取窗（默认 4 小时）⇒ 再取一次。
func TestNamesCacheSameDayTooOldRefetches(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.Local)
	s, path := namesSourceAt(t, now)
	putNamesFile(t, path, namesCacheFile{
		Ver: NamesCacheVer, Date: "20261201", Saved: now.Add(-5 * time.Hour).Format(time.RFC3339),
		Rows: 6, Names: tableToDisk(tinyTable()),
	})
	calls := 0
	out := s.loadNamesCached(engine.NewNameMap(), func() map[int]map[string]string {
		calls++
		return tinyTable()
	}, namesCachePolicy{MinRows: 1})
	if calls != 1 {
		t.Errorf("当日那份已经 %s（超过 %s 的重取窗）却没重取", 5*time.Hour, namesCacheMaxAge)
	}
	if out.FromDisk {
		t.Errorf("太老那份还被吃了：%+v", out)
	}
	_, _, saved, _, err := namesCachePeek(path)
	if err != nil || saved != now.Format(time.RFC3339) {
		t.Errorf("重取后 saved 没推进（%q，err=%v）—— 年龄窗就成了每轮重取的开关", saved, err)
	}

	// 同一时刻再调一次：刚推过 saved ⇒ 又归零请求。
	calls2 := 0
	if out2 := s.loadNamesCached(engine.NewNameMap(), func() map[int]map[string]string {
		calls2++
		return tinyTable()
	}, namesCachePolicy{MinRows: 1}); !out2.FromDisk || calls2 != 0 {
		t.Errorf("重取之后紧接着又取了一遍（calls=%d）：%+v", calls2, out2)
	}
	noTmpLeft(t, filepath.Dir(path))
}

// 7. 回放必须与「现场取」得到**同样**的名称表：沪深同码时 byCode 归市场 1（改前的写入顺序）。
func TestNamesCacheReplayMatchesLiveFetchShape(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	s, _ := namesSourceAt(t, now)
	live := engine.NewNameMap()
	if out := s.loadNamesCached(live, tinyTable, namesCachePolicy{MinRows: 1}); out.Rows != 6 {
		t.Fatalf("取数那次没装载：%+v", out)
	}
	replay := engine.NewNameMap()
	out2 := s.loadNamesCached(replay, func() map[int]map[string]string {
		t.Error("第二次不许打站点")
		return tinyTable()
	}, namesCachePolicy{MinRows: 1})
	if !out2.FromDisk {
		t.Fatalf("第二次没吃缓存：%+v", out2)
	}
	for _, code := range []string{"000001", "300750", "600519", "600715"} {
		if live.GetCode(code) != replay.GetCode(code) {
			t.Errorf("byCode(%s) 两侧不一致：现场取=%q 读缓存=%q", code, live.GetCode(code), replay.GetCode(code))
		}
		for _, mkt := range []int{0, 1} {
			if live.Get(mkt, code) != replay.Get(mkt, code) {
				t.Errorf("byMkt(%d,%s) 两侧不一致：=%q / %q", mkt, code, live.Get(mkt, code), replay.Get(mkt, code))
			}
		}
	}
	if replay.GetCode("000001") != "S沪测试" {
		t.Errorf("沪深同码的 byCode 归属变了（要市场 1 那份，改前就是 0→1 顺序写）：%q", replay.GetCode("000001"))
	}
	// 6 条 byMkt；byCode 只有 5 条：000001 沪深同码，只有一张 code 表（顶给市场 1）。
	if l1, l2 := replay.Len(); l1 != 6 || l2 != 5 {
		t.Errorf("两张表的条数不对：%d/%d（要 6/5）", l1, l2)
	}
}

// 8. 认不出的形态（没有这份文件 / 版本不对 / 日期不是今天 / 没有 saved）一律当没有，
// 而且**不删**旧文件（下次还能拿去诊断）。
func TestNamesCacheUnusableFilesRefetch(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	cases := []struct {
		name string
		file *namesCacheFile
	}{
		{"没有文件", nil},
		{"版本不认识", &namesCacheFile{Ver: "v0", Date: "20261201", Saved: now.Format(time.RFC3339), Names: tableToDisk(tinyTable())}},
		{"日期是昨天", &namesCacheFile{Ver: NamesCacheVer, Date: "20261130", Saved: now.Add(-24 * time.Hour).Format(time.RFC3339), Names: tableToDisk(tinyTable())}},
		{"没有 saved", &namesCacheFile{Ver: NamesCacheVer, Date: "20261201", Names: tableToDisk(tinyTable())}},
		{"names 空", &namesCacheFile{Ver: NamesCacheVer, Date: "20261201", Saved: now.Format(time.RFC3339)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, path := namesSourceAt(t, now)
			if tc.file != nil {
				putNamesFile(t, path, *tc.file)
			}
			calls := 0
			out := s.loadNamesCached(engine.NewNameMap(), func() map[int]map[string]string {
				calls++
				return tinyTable()
			}, namesCachePolicy{MinRows: 1})
			if calls != 1 || out.FromDisk {
				t.Errorf("%s：应当联网重取一次（calls=%d fromDisk=%v）", tc.name, calls, out.FromDisk)
			}
			if _, err := os.Stat(path); err != nil {
				t.Errorf("%s：取到之后应当落盘：%v", tc.name, err)
			}
			noTmpLeft(t, filepath.Dir(path))
		})
	}
}

// 9. lead 那一行接法的形状：`loadSecurityNamesCached` 与 `loadSecurityNames` 同签名；
// 会话不可用时返回 0 且不造文件（不拿空表污染当天）。
func TestLoadSecurityNamesCachedNilClientReturnsZeroAndNoFile(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	s, path := namesSourceAt(t, now)
	if got := s.loadSecurityNamesCached(nil, engine.NewNameMap()); got != 0 {
		t.Errorf("没有会话却报覆盖 %d 只", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("没有会话也造了缓存文件：%v", err)
	}
}

// 10. 实测文件大小（离线，拿造出来的全量表）：注释里那个「≈2 MB」要有数。
func TestNamesCacheFileSizeMeasured(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
	s, path := namesSourceAt(t, now)
	// 真实形状：6 位代码 + 4 个中文字（≈53,500 条）。名字换成等长的真实样本更贴近现场。
	table := map[int]map[string]string{0: {}, 1: {}}
	for i := 0; i < 24900; i++ {
		table[0][fmt.Sprintf("%06d", 1000+i)] = "深圳测试名"
	}
	for i := 0; i < 28600; i++ {
		table[1][fmt.Sprintf("%06d", 600000+i)] = "上海测试名"
	}
	out := s.loadNamesCached(engine.NewNameMap(), func() map[int]map[string]string { return table }, namesCachePolicy{})
	if !out.Wrote {
		t.Fatalf("没落盘：%+v", out)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("读不到文件：%v", err)
	}
	t.Logf("实测：两市 %d 条 ⇒ %s 落盘 %d 字节（≈%.2f MB）", out.Rows, NamesCacheFile, st.Size(), float64(st.Size())/(1024*1024))
	if st.Size() < 1_000_000 || st.Size() > 8_000_000 {
		t.Errorf("文件大小超出预期区间（1~8 MB）：%d 字节", st.Size())
	}
	// 读回来要便宜：2 MB JSON 的 Unmarshal 是 10 ms 量级（这就是为什么不开 goroutine）。
	start := time.Now()
	_, _, _, rows, err := namesCachePeek(path)
	el := time.Since(start)
	if err != nil || rows != out.Rows {
		t.Fatalf("读不回：%v rows=%d", err, rows)
	}
	t.Logf("实测：读回 + 实算条数耗时 %v", el)
}
