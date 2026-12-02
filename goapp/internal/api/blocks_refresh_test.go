package api

// blocks_refresh_test.go —— 板块宇宙「一律在线」的装载策略（2026-12-01 重写）。
//
// 这份文件原来测的是 `refreshBlockFiles`：先找本机通达信目录（--tdx-dir / 环境变量 / 扫盘 /
// 注册表 / 程序旁 tdx\），本机不够新就联网重下、下不动**退回本机旧文件**。
// 那条路整个删了：不扫盘、不读安装目录、也不把板块文件写到盘上再读回来。
// 现在钉住的是 `EngineSource.loadBlockData` 的四档：
//   1. 自己那份解析缓存还新鲜（<12h）→ 直接用，一次网络都不碰；
//   2. 过期 → 在线取字节、内存里解析、结果写回缓存（顺带证明 tdxhy 补齐在写缓存**之前**）；
//   3. 在线取不到 → 用**过期**缓存顶着，并且日志里必须写清「过期」；
//   4. 什么都没有 → 报错，而且错误文案里不再教用户去指通达信目录（那条路不存在了）。

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// tinyBundle 一份最小但**真能被解析**的板块包（字节，不落地）。
// 头部 `#GN_…` → 概念段；成员 token `市场号#代码`；tdxhy.cfg 里多一只只在 hy 出现的 605369。
func tinyBundle() blocks.Files {
	return blocks.Files{
		blocks.BlockFile: []byte("#GN_测试概念,2,880999\n1#600011,0#000011\n"),
		"tdxhy.cfg":      []byte("1|605369|G|X100\n0|000011|D|X200\n"),
		"tdxzs3.cfg":     []byte("测试行业|881000|1|2|3|X100\n"),
		"tdxzs.cfg":      []byte("测试指数|880999|1\n"),
	}
}

func loaderForTest(t *testing.T) (*EngineSource, string) {
	t.Helper()
	dir := t.TempDir()
	s := &EngineSource{
		opts:   engine.Options{CacheDir: dir},
		status: map[string]any{},
		sig:    map[string]string{},
	}
	return s, filepath.Join(dir, blocks.CacheFile)
}

func putCache(t *testing.T, path, body string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写缓存失败：%v", err)
	}
	stamp := time.Now().Add(-age)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatalf("改缓存时间失败：%v", err)
	}
}

// cacheWithMkt 一份**当前版本**的解析缓存。sig 前缀必须就是 `blocks.CacheVer`：
// v5 起 `LoadStaleCache` 把旧前缀（v3 的 mtime 宇宙、v4 缺 hy_index）一律拒收，
// 写死旧版本号会让下面三条「缓存新鲜就不碰网络」的用例假红。
var cacheWithMkt = `{"sig":"` + blocks.CacheVer + `:whatever","src":"7709 在线","fetched_at":"2026-12-01 09:00:00",` +
	`"data":{"mkt":{"600011":1,"000011":0}}}`

// 1. 缓存新鲜：一次网络都不许多碰。
func TestLoadBlockDataFreshCacheSkipsOnline(t *testing.T) {
	s, cp := loaderForTest(t)
	putCache(t, cp, cacheWithMkt, 2*time.Hour)
	calls := 0
	s.blocksFetch = func() (blocks.Files, int) {
		calls++
		return tinyBundle(), 4
	}
	d, err := s.loadBlockData()
	if err != nil {
		t.Fatalf("装载失败：%v", err)
	}
	if calls != 0 {
		t.Errorf("缓存还新鲜却联网取了 %d 次（省的就是这 1.3 MB 下载）", calls)
	}
	if d.Mkt["600011"] != 1 {
		t.Errorf("缓存里的代码表没读出来：%v", d.Mkt)
	}
	if s.blockLoads != 1 {
		t.Errorf("装载次数=%d，要 1", s.blockLoads)
	}
}

// 2. 缓存过期：在线重取 + 内存解析 + 写回缓存；并证明 tdxhy 的补齐发生在写缓存之前
// （否则下次命中缓存就丢代码 —— 这正是 2026-11-29 那 15 只进不了代码表的形状）。
func TestLoadBlockDataStaleCacheRefetches(t *testing.T) {
	s, cp := loaderForTest(t)
	putCache(t, cp, cacheWithMkt, 13*time.Hour) // 超过 blockFreshWindow(12h)
	calls := 0
	s.blocksFetch = func() (blocks.Files, int) {
		calls++
		return tinyBundle(), 4
	}
	d, err := s.loadBlockData()
	if err != nil {
		t.Fatalf("装载失败：%v", err)
	}
	if calls != 1 {
		t.Errorf("过期缓存应当在线重取一次，实际 %d 次", calls)
	}
	for _, code := range []string{"600011", "000011", "605369"} {
		if _, ok := d.Mkt[code]; !ok {
			t.Errorf("代码表少了 %s（mkt=%v）：605369 只能从 tdxhy.cfg 补", code, d.Mkt)
		}
	}
	if len(d.Blocks["GN"]) == 0 {
		t.Errorf("概念板块解析出 0 个")
	}
	// 缓存必须被重写，而且重写后的那份**自带补齐**：再读一次不需要任何本机文件。
	back, fetchedAt, err := blocks.LoadStaleCache(cp)
	if err != nil {
		t.Fatalf("重写的缓存读不回来：%v", err)
	}
	if back.Mkt["605369"] != 1 {
		t.Errorf("写回缓存时把 tdxhy 补齐丢了：%v", back.Mkt)
	}
	if fetchedAt == "" {
		t.Errorf("缓存里没写 fetched_at，日志就报不出「上次是几点取的」")
	}
}

// 3. 在线取不到：用过期缓存顶着，但日志必须写清「过期」——不能让用户以为看的是最新宇宙。
func TestLoadBlockDataOnlineDeadFallsBackToStaleCache(t *testing.T) {
	s, cp := loaderForTest(t)
	putCache(t, cp, cacheWithMkt, 30*time.Hour)
	s.blocksFetch = func() (blocks.Files, int) { return nil, 0 }

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	d, err := s.loadBlockData()
	if err != nil {
		t.Fatalf("有过期缓存就该起来，不该报错：%v", err)
	}
	if d.Mkt["600011"] != 1 {
		t.Errorf("降级没拿到缓存内容：%v", d.Mkt)
	}
	msg := buf.String()
	if !strings.Contains(msg, "过期") {
		t.Errorf("日志里没写「过期」：%s", msg)
	}
	if !strings.Contains(msg, "板块宇宙") {
		t.Errorf("日志里没写清用的是哪一份板块宇宙：%s", msg)
	}
}

// 4. 什么都没有：报错，而且**不再**把用户往通达信目录上引（那条路已删）。
func TestLoadBlockDataNothingAtAllFails(t *testing.T) {
	s, cp := loaderForTest(t)
	s.blocksFetch = func() (blocks.Files, int) { return nil, 0 }
	_, err := s.loadBlockData()
	if err == nil {
		t.Fatal("没有缓存、在线也取不到，必须报错")
	}
	if !strings.Contains(err.Error(), cp) {
		t.Errorf("错误里要指明去哪找缓存：%s", err)
	}
	for _, bad := range []string{"--tdx-dir", "tdx_dir.txt", "hq_cache", "安装目录"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("错误文案还在提 %q（本机通达信那条路已经删了）：%s", bad, err)
		}
	}
}

// 降级用的连接工厂仍然要能注入：blocksFetch 没设时走 fetchBlockFilesOnline，
// 那里 blocksDial 返回 nil 就演「没有可用站点」。
func TestFetchBlockFilesOnlineWithoutSite(t *testing.T) {
	s, cp := loaderForTest(t)
	s.blocksDial = func() *tdx.Client { return nil }
	files, got := s.fetchBlockFilesOnline()
	if got != 0 || len(files) != 0 {
		t.Errorf("没有站点却拿到了 %d 个文件", got)
	}
	if _, err := os.Stat(cp); !os.IsNotExist(err) {
		t.Errorf("这条路上不该写出缓存文件：%v", err)
	}
}

// 在线字节的解析与缓存指纹的关系：内容一样 → 指纹一样（省掉重复解析）；
// 改一个字节 → 指纹变（缓存必须作废）。这是把 mtime 指纹换掉之后的新判据。
func TestBlocksSigFollowsContent(t *testing.T) {
	a := tinyBundle()
	b := tinyBundle()
	if blocks.BuildSig(a) != blocks.BuildSig(b) {
		t.Errorf("同样的字节指纹却不同：%s / %s", blocks.BuildSig(a), blocks.BuildSig(b))
	}
	if !strings.HasPrefix(blocks.BuildSig(a), blocks.CacheVer+":") {
		t.Errorf("指纹前缀要带版本号（旧格式缓存必须不匹配）：%s", blocks.BuildSig(a))
	}
	b[blocks.BlockFile] = append(b[blocks.BlockFile], '\n')
	if blocks.BuildSig(a) == blocks.BuildSig(b) {
		t.Errorf("内容变了指纹却没变，缓存会串")
	}
}

// humanAge 的写法（日志里要说人话）。
func TestHumanAgeFormat(t *testing.T) {
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{45 * time.Minute, "45 分钟"},
		{3 * time.Hour, "3.0 小时"},
		{50 * time.Hour, "2 天"},
	} {
		if got := humanAge(tc.d); got != tc.want {
			t.Errorf("humanAge(%v)=%q，要 %q", tc.d, got, tc.want)
		}
	}
}
