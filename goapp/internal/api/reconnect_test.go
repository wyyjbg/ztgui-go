package api

// 复盘 §7-E2：以前「一轮失败 → 整个 boot 重来」。会话抖一下就要重读板块四文件、
// 重取 0x0450 名称表（≈5.4 万条 / 1.5 MB）、重新取交易日历、重读 1.6+2 MB 缓存、
// 重读 3.7 MB 断点状态 —— 而日志里这种抖动一小时能出现十次量级。
//
// 这组用例把状态机钉死（全离线，不碰网络）：
//   1) 站点抖一下 ⇒ 只走**轻连**：换新会话 + 换 eng.Src，板块/日历/名称/缓存/状态一个都不重载；
//   2) 轻连连着失败 lightFailsToFullBoot 次 ⇒ 才**升级整 boot**；
//   3) 会话能建但连着 roundFailsToFullBoot 轮取不到数 ⇒ 也升级整 boot；
//   4) 成功一轮 ⇒ 两条计数都归零；
//   5) 只是**部分**批次回包出错（引擎 TDXDead/meta.Dead）⇒ 轮末换会话，不推失败计数、不升级。

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// countingSrc 只用来**数请求**的假取数源：日历走 Bars、五档走 Quotes。
type countingSrc struct {
	barsCalls   int
	quoteCalls  int
	minuteCalls int
	tickCalls   int
}

func (s *countingSrc) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	s.barsCalls++
	return nil, nil
}

func (s *countingSrc) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	s.minuteCalls++
	return nil, nil
}

func (s *countingSrc) HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error) {
	s.tickCalls++
	return nil, nil
}

func (s *countingSrc) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) {
	s.quoteCalls++
	return nil, nil
}

// errConn 一条「写得出去、读永远失败」的假会话（Attach 到 *tdx.Client 上就能离线数请求）。
type errConn struct{ writes int }

func (c *errConn) Read(p []byte) (int, error)    { return 0, io.ErrClosedPipe }
func (c *errConn) Write(p []byte) (int, error)   { c.writes++; return len(p), nil }
func (c *errConn) Close() error                  { return nil }
func (c *errConn) SetDeadline(t time.Time) error { return nil }

// newReconnectSource 造一台「已装载、可离线重连」的 EngineSource：
// 引擎里预置日历/板块/状态，dial/bootFull/blocksLoad 全换成可数的假件。
func newReconnectSource(t *testing.T) (*EngineSource, *countingSrc, *[]string) {
	t.Helper()
	var logs []string
	cfg := Config{Mode: "full", Interval: 2000, Emit: func(name string, payload any) {
		if name != "log:line" {
			return
		}
		if p, ok := payload.(map[string]any); ok {
			if s, ok := p["text"].(string); ok {
				logs = append(logs, s)
			}
		}
	}}
	o := EngineOptions()
	o.CacheDir = t.TempDir()
	o.OutDir = filepath.Join(o.CacheDir, "output")
	o.Fresh = true
	s := &EngineSource{cfg: cfg, opts: o, status: map[string]any{}, mode: "full"}

	src := &countingSrc{}
	eng := engine.New(o)
	eng.Src = src
	eng.Cal = []int{20261126, 20261127} // 「已经取过的交易日历」
	eng.CodeTable = map[string]int{"600011": 1}
	eng.Names.Set(1, "600011", "丁股")
	s.mu.Lock()
	s.eng = eng
	s.data.Store(&blocks.Data{Mkt: map[string]int{"600011": 1}})
	s.cli = tdx.NewClient("old-site", 7709, time.Second)
	s.mu.Unlock()
	return s, src, &logs
}

// E2-1 站点抖一下：只走轻连。日历/板块/名称/缓存/断点状态都不重载（用计数器证明）。
func TestBlipUsesLightReconnectWithoutReloadingAnything(t *testing.T) {
	s, src, logs := newReconnectSource(t)
	dials := 0
	s.dial = func() (*tdx.Client, error) {
		dials++
		c := tdx.NewClient("new-site", 7709, time.Second)
		c.Attach(&errConn{})
		return c, nil
	}
	boots := 0
	s.bootFull = func() error { boots++; return nil }
	s.blocksLoad = func(files blocks.Files) (*blocks.Data, error) {
		return &blocks.Data{Mkt: map[string]int{"600011": 1}}, nil // 计数由 loadBlocksStep 做
	}

	if err := s.handleNetFailure("7709 连接失效（tdx: 响应体不完整）"); err != nil {
		t.Fatalf("轻连应该成功：%v", err)
	}
	if boots != 0 {
		t.Errorf("抖一下就去整 boot：%d 次（板块/名称/日历/缓存全套重来）", boots)
	}
	if s.blockLoads != 0 {
		t.Errorf("轻连却重读了板块文件：%d 次", s.blockLoads)
	}
	if src.barsCalls != 0 {
		t.Errorf("轻连却重取了交易日历（0x052d）：%d 次", src.barsCalls)
	}
	if dials != 1 {
		t.Errorf("应该只重建一条会话，dials=%d", dials)
	}
	// 引擎必须还是**同一个**：换引擎就等于把 Cal/Bl/缓存/State 全丢了（旧行为正是这样）
	if s.engSnapshot() == nil || s.engSnapshot().Cal == nil || len(s.engSnapshot().Cal) != 2 {
		t.Errorf("轻连后日历没了：eng=%v", s.engSnapshot())
	}
	if s.universe() == nil || len(s.universe().Mkt) != 1 {
		t.Errorf("轻连后板块数据被换了：data=%v", s.universe())
	}
	// eng.Src 必须换成新会话（旧那条已经 Close）
	if s.engSnapshot().Src == nil {
		t.Fatalf("轻连后 eng.Src 为空")
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "轻连") || !strings.Contains(joined, "复用") {
		t.Errorf("日志看不出走的是轻连（现场没法区分两条路）：\n%s", joined)
	}
	if strings.Contains(joined, "升级") {
		t.Errorf("抖一下就打「升级整 boot」的日志：\n%s", joined)
	}
	if st := s.Status(); st["reconnect_light"] != 1 || st["reconnect_full"] != 0 {
		t.Errorf("状态条里的恢复计数不对：light=%v full=%v", st["reconnect_light"], st["reconnect_full"])
	}
}

// E2-2 连不上 lightFailsToFullBoot 次才升级整 boot（升级前一律只做轻连）。
func TestLightReconnectFailuresEscalateToFullBoot(t *testing.T) {
	s, _, logs := newReconnectSource(t)
	dials := 0
	s.dial = func() (*tdx.Client, error) {
		dials++
		return nil, errors.New("没有可用的 7709 站点")
	}
	boots := 0
	s.bootFull = func() error { boots++; return nil }

	for i := 1; i <= lightFailsToFullBoot; i++ {
		if err := s.handleNetFailure("拨站失败"); err == nil {
			t.Fatalf("第 %d 次轻连应该失败", i)
		}
		if boots != 0 {
			t.Fatalf("才失败 %d 次就去整 boot（门槛 %d）", i, lightFailsToFullBoot)
		}
		if dials != i {
			t.Errorf("第 %d 次失败时拨号次数 = %d，希望 %d", i, dials, i)
		}
	}
	// 到门槛后的下一次 ⇒ 升级
	if err := s.handleNetFailure("拨站失败"); err != nil {
		t.Logf("升级整 boot 也失败了（正常，假工厂一直报错）：%v", err)
	}
	if boots != 1 {
		t.Errorf("连续 %d 次轻连失败后应该升级整 boot 一次，得 %d 次", lightFailsToFullBoot, boots)
	}
	if s.lightFails != 0 {
		t.Errorf("升级后连续失败计数应归零，得 %d（否则会一直重跑整 boot）", s.lightFails)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "升级**整 boot**") {
		t.Errorf("日志里没有升级整 boot 这条（现场分不清是哪条路）：\n%s", joined)
	}
	if st := s.Status(); st["reconnect_full"] != 1 {
		t.Errorf("status.reconnect_full=%v，希望 1", st["reconnect_full"])
	}
}

// E2-3 另一条升级线：会话能建、但连着 roundFailsToFullBoot 轮都取不到数 ⇒ 升级整 boot。
// （只按「轻连失败」升级会漏掉这种站点：TCP 通、数据不给。）
func TestSustainedRoundFailuresEscalateEvenWhenDialSucceeds(t *testing.T) {
	s, _, _ := newReconnectSource(t)
	s.dial = func() (*tdx.Client, error) {
		c := tdx.NewClient("new-site", 7709, time.Second)
		c.Attach(&errConn{})
		return c, nil
	}
	boots := 0
	s.bootFull = func() error { boots++; return nil }
	for i := 1; i < roundFailsToFullBoot; i++ {
		_ = s.handleNetFailure("候选清单全空")
		if boots != 0 {
			t.Fatalf("第 %d 轮就升级了（门槛 %d）", i, roundFailsToFullBoot)
		}
		if s.lightFails != 0 {
			t.Errorf("轻连成功却推了失败计数：%d", s.lightFails)
		}
	}
	_ = s.handleNetFailure("候选清单全空")
	if boots != 1 {
		t.Errorf("连续 %d 轮取不到数应升级整 boot，得 %d 次", roundFailsToFullBoot, boots)
	}
}

// E2-4 成功一轮就把两条计数清零（否则上午抖三次、下午抖一次就直接整 boot）。
func TestSuccessfulRoundResetsReconnectCounters(t *testing.T) {
	s, _, _ := newReconnectSource(t)
	s.dial = func() (*tdx.Client, error) { return nil, errors.New("站点不通") }
	s.bootFull = func() error { return nil }
	_ = s.handleNetFailure("失败一")
	_ = s.handleNetFailure("失败二")
	if s.lightFails != 2 || s.roundFails != 2 {
		t.Fatalf("计数不对：lightFails=%d roundFails=%d", s.lightFails, s.roundFails)
	}
	s.noteRoundOK()
	if s.lightFails != 0 || s.roundFails != 0 {
		t.Errorf("成功一轮后没清零：lightFails=%d roundFails=%d", s.lightFails, s.roundFails)
	}
	// 清零之后重新数起：门槛前不该再整 boot
	boots := 0
	s.bootFull = func() error { boots++; return nil }
	for i := 0; i < lightFailsToFullBoot; i++ {
		_ = s.handleNetFailure("又抖了")
	}
	if boots != 0 {
		t.Errorf("清零后同一批轻连就升级了（%d 次）", boots)
	}
}

// E2-5 只是**部分**批次出错（引擎侧 TDXDead / meta.Dead，数据还在出）：
// 轮末换一条会话就够，不推失败计数、不升级整 boot；而且换会话按 suspectHealGap 节流
// —— 半死的站点会每轮都标嫌疑，一次 ConnectBest 是 8 条并发拨站，不节流就是新的风暴。
func TestPartialQuoteFailureOnlyHealsLink(t *testing.T) {
	s, _, logs := newReconnectSource(t)
	dials := 0
	s.dial = func() (*tdx.Client, error) {
		dials++
		c := tdx.NewClient("new-site", 7709, time.Second)
		c.Attach(&errConn{})
		return c, nil
	}
	boots := 0
	s.bootFull = func() error { boots++; return nil }
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	s.nowOverride = func() time.Time { return at }

	s.markNetSuspect()
	s.healSuspectLink()
	if dials != 1 {
		t.Errorf("半死会话没换：dials=%d", dials)
	}
	if s.lightFails != 0 || s.roundFails != 0 || boots != 0 {
		t.Errorf("半死却推了失败计数/升级：lightFails=%d roundFails=%d boots=%d",
			s.lightFails, s.roundFails, boots)
	}
	// 嫌疑标记要被消费掉：下一轮没问题就不该再拨
	s.healSuspectLink()
	if dials != 1 {
		t.Errorf("healSuspectLink 没消费嫌疑标记：dials=%d", dials)
	}
	// 连着四轮都半死：20 秒内只换一次会话
	for i := 1; i <= 4; i++ {
		at = at.Add(2 * time.Second) // 盘中轮周期
		s.markNetSuspect()
		s.healSuspectLink()
		if dials != 1 {
			t.Fatalf("第 %d 轮（距上次换会话 %v）就去拨站：dials=%d", i, suspectHealGap, dials)
		}
	}
	at = at.Add(suspectHealGap)
	s.markNetSuspect()
	s.healSuspectLink()
	if dials != 2 {
		t.Errorf("过了节流间隔却没换会话：dials=%d", dials)
	}
	if boots != 0 || s.lightFails != 0 {
		t.Errorf("节流换会话被当成失败了：boots=%d lightFails=%d", boots, s.lightFails)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "半死") {
		t.Errorf("日志没写明这是「会话半死→换连接」：%s", joined)
	}
}

// E2-6 对照组：整 boot 确实是重的那条路（板块重读 1 次、名称表 2 页起、日历重新问站点）。
// 这条同时给轻连的 0 提供分母 —— 没有它，「计数为 0」只是没跑起来而已。
//
// 2026-12-01：这条以前靠 `writeBlockFiles` 造一份假 `T0002\hq_cache` 目录当板块源；
// 本机通达信一律不读之后没有那条路了，改成 CacheDir 给空目录（没有解析缓存可复用）
// + `blocksFetch` 注入**内存里的**四个文件 → boot 直接走到注入的 `blocksLoad`（可数）。
func TestFullBootActuallyReloadsEverything(t *testing.T) {
	cfg := Config{Mode: "full", NoEMStatic: true}
	o := EngineOptions()
	o.CacheDir = t.TempDir() // 空缓存目录：整 boot 必须重新装载板块/名称/日历
	o.OutDir = filepath.Join(o.CacheDir, "output")
	o.Fresh = true
	s := &EngineSource{cfg: cfg, opts: o, status: map[string]any{}, mode: "full"}
	conn := &errConn{}
	s.dial = func() (*tdx.Client, error) {
		c := tdx.NewClient("fake-site", 7709, 50*time.Millisecond)
		c.Attach(conn)
		return c, nil
	}
	s.blocksFetch = func() (blocks.Files, int) {
		return blocks.Files{
			blocks.BlockFile: []byte("#GN_测试概念,2,880999\n1#600011,0#000011\n"),
			"tdxhy.cfg":      []byte("1|605369|G|X100\n0|000011|D|X200\n"),
			"tdxzs3.cfg":     []byte("测试行业|881000|1|2|3|X100\n"),
			"tdxzs.cfg":      []byte("测试指数|880999|1\n"),
		}, 4
	}
	s.blocksLoad = func(files blocks.Files) (*blocks.Data, error) {
		return &blocks.Data{Mkt: map[string]int{"600011": 1}}, nil // 计数由 loadBlocksStep 做
	}
	if err := s.boot(); err != nil {
		t.Fatalf("整 boot 失败：%v", err)
	}
	if s.blockLoads != 1 {
		t.Errorf("整 boot 应重读板块文件 1 次，得 %d", s.blockLoads)
	}
	// 名称表(0x0450) 两市各一次 + 交易日历 0x052d：都必须在整 boot 里重新发生
	if conn.writes < 3 {
		t.Errorf("整 boot 的取数次数 = %d，希望 ≥3（2 次 0x0450 + ≥1 次日历 0x052d）", conn.writes)
	}
	if s.site() != "fake-site:7709" {
		t.Errorf("整 boot 后站点没换：%v", s.site())
	}
}

// D1 的接线证据：api 层默认值必须真的落到引擎的切批逻辑上（main.go 只做 opts.Batch = *batch）。
func TestEngineOptionsBatchReachesEngine(t *testing.T) {
	o := EngineOptions()
	if o.Batch != engine.BatchTDX {
		t.Errorf("EngineOptions().Batch=%d，希望默认 %d", o.Batch, engine.BatchTDX)
	}
	o.Batch = 40
	if got := engine.New(o).QuoteBatch(); got != 40 {
		t.Errorf("opts.Batch=40 但引擎按 %d 只/批切", got)
	}
}

// E1 的接线证据：循环每轮调 maybeFlushCaches，日志按「类别」去重（不是每轮都打）。
func TestMaybeFlushCachesWritesAndDedupesLog(t *testing.T) {
	o := EngineOptions()
	o.CacheDir = t.TempDir()
	o.OutDir = filepath.Join(o.CacheDir, "output")
	o.CacheFlushSec = 5
	var logs []string
	s := &EngineSource{
		cfg: Config{Emit: func(name string, payload any) {
			if name != "log:line" {
				return
			}
			if p, ok := payload.(map[string]any); ok {
				if txt, ok := p["text"].(string); ok {
					logs = append(logs, txt)
				}
			}
		}},
		opts: o, status: map[string]any{},
	}
	eng := engine.New(o)
	eng.SetStaticQuote("600011", &engine.Quote{Code: "600011", LimitUp: 10.89, PrevClose: 9.90}, true)
	eng.RoundNo = 1
	s.mu.Lock()
	s.eng = eng
	s.mu.Unlock()

	s.maybeFlushCaches() // 记基准
	s.maybeFlushCaches() // 脏了但没到点（同一时刻）
	n := len(logs)
	for i := 0; i < 3; i++ {
		s.maybeFlushCaches() // 同样的「没到点」不该再刷日志
	}
	if len(logs) != n {
		t.Errorf("同一类别的结论每轮都打日志：%v", logs[n:])
	}
	// 推过间隔（引擎用 m.Now 取「现在」）
	base := time.Now()
	eng.Now = func() time.Time { return base.Add(10 * time.Second) }
	s.maybeFlushCaches()
	fp := filepath.Join(o.CacheDir, "static_cache_"+eng.Opts.Date+".json")
	if _, err := os.ReadFile(fp); err != nil {
		t.Errorf("到点却没落盘：%v", err)
	}
	if _, err := os.Stat(fp + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("落盘后 .tmp 残留（err=%v）", err)
	}
	var found bool
	for _, l := range logs {
		if strings.Contains(l, "缓存周期落盘：已落盘") {
			found = true
		}
	}
	if !found {
		t.Errorf("日志里没有落盘那一行：%v", logs)
	}
}
