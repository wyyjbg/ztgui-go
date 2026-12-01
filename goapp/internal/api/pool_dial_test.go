package api

// 扫尾清单 §1.3-7：涨停池全市场扫描的旁路连接（`Engine.PoolDial`）以前每遍每片各选一次站，
// 一次选站 = `tdx.ConnectBest` 并发拨 ≥12 台 + 每台一个 0x053e 校验包 ⇒ 默认 4 片 = 每遍最多
// 48 次握手 + 48 个校验请求，而选出来的多半还是同一台已知快站。
//
// 这组用例（全离线，假连接沿用 reconnect_test.go 的 `errConn` + `tdx.NewClient(...).Attach(...)`）钉住：
//   1) 旁路**复用**主会话已选中的那条站：一遍 4 片 ⇒ 0 次选站、假 host 列表一次都没被访问；
//   2) 没有已选站点时才选一次站，**第二片起不再走 12 路 ConnectBest**（假站表被访问的台数可数）；
//   3) 首选站点拨不通 ⇒ 照实退回完整选站，并且这次选出来的结果**被记住**（下一片不再撞那条坏站）；
//   4) 两条路都不通 ⇒ 返回 nil（engine/pool_scan.go 那侧让这一片退回主会话），不塞没验过的连接；
//   5) --host 点名了站点：旁路不去公网站表里自选；
//   6) 主会话换站（轻连/heal）⇒ 旁路跟着换，且不来回翻烙饼；
//   7) 过了复用窗口（poolSiteTTL）才再选一次站（防「TCP 通但不给数据」的站被永远抱着）；
//   8) 日志只在状态变化时打一行（每片每遍各刷一行 = 噪音）。

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"dingpan/internal/tdx"
)

// newPoolDialSource 造一台「只有主会话站点、没有别的装载」的 EngineSource，日志收进切片。
func newPoolDialSource(t *testing.T, cfg Config) (*EngineSource, *[]string) {
	t.Helper()
	var logs []string
	if cfg.Emit == nil {
		cfg.Emit = func(name string, payload any) {
			if name != "log:line" {
				return
			}
			if p, ok := payload.(map[string]any); ok {
				if s, ok := p["text"].(string); ok {
					logs = append(logs, s)
				}
			}
		}
	}
	s := &EngineSource{cfg: cfg, status: map[string]any{}, mode: "full"}
	return s, &logs
}

// fakeSiteClient 一条挂着假连接的 *tdx.Client（离线，Close 安全）。
func fakeSiteClient(host string, port int) *tdx.Client {
	c := tdx.NewClient(host, port, time.Second)
	c.Attach(&errConn{})
	return c
}

// fakeHostList 造 n 台假站，好把「一次选站访问了几台」数出来。
func fakeHostList(n int) [][2]string {
	out := make([][2]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, [2]string{fmt.Sprintf("10.0.0.%d", i+1), "7709"})
	}
	return out
}

// poolDialProbe 一套可数的假件：直连了几次（分别连了谁）、选站几次、站表被访问了几台。
type poolDialProbe struct {
	dialed   []string
	resels   int
	hostSeen int
	// failFor：这些站点直连一律失败（空 = 都能连上）
	failFor map[string]bool
	// winner：选站选出来的赢家（空 = 选不出站，返回 nil）
	winner string
	hosts  [][2]string
}

// install 把假件装到 dialer 的注入点上。
func (p *poolDialProbe) install(d *poolDialer) {
	d.hosts = p.hosts
	d.dialHost = func(host string, port int) (*tdx.Client, error) {
		site := joinSite(host, port)
		p.dialed = append(p.dialed, site)
		if p.failFor[site] {
			return nil, errors.New("connection refused")
		}
		return fakeSiteClient(host, port), nil
	}
	d.resel = func(hs [][2]string) *tdx.Client {
		p.resels++
		p.hostSeen += len(hs)
		if p.winner == "" {
			return nil
		}
		h, port, ok := splitSite(p.winner)
		if !ok {
			return nil
		}
		return fakeSiteClient(h, port)
	}
}

func poolSites(ss []string) string { return strings.Join(ss, ",") }

// PD-1 主会话已经站在某台**验过**的站上了：旁路 4 片全部直连它，一次选站都不做。
// （这就是改动的主体：每遍 4 次握手 + 0 个校验包，而不是 48 + 48。）
func TestPoolDialReusesMainSessionSiteWithoutSelecting(t *testing.T) {
	s, logs := newPoolDialSource(t, Config{})
	s.mu.Lock()
	s.cli = tdx.NewClient("main-site", 7709, time.Second) // 盯盘那条：boot 时 ConnectBest 验过的站
	s.mu.Unlock()

	d := s.newPoolDialer()
	p := &poolDialProbe{hosts: fakeHostList(12), winner: "10.0.0.1:7709"}
	p.install(d)

	for i := 0; i < 4; i++ { // 默认 --pool-threads=4：每片各要一条独立会话
		if src := d.poolDial(); src == nil {
			t.Fatalf("第 %d 片应该拿到旁路会话，结果 nil（这片会被退回主会话）", i+1)
		}
	}
	if p.resels != 0 {
		t.Errorf("主会话已有已验站点却还是去选站：%d 次（每次 ≥12 台握手 + ≥12 个 0x053e 校验包）", p.resels)
	}
	if p.hostSeen != 0 {
		t.Errorf("假 host 列表被访问了 %d 台，希望 0（站表根本不该被碰）", p.hostSeen)
	}
	if len(p.dialed) != 4 {
		t.Errorf("应该每片各直连一次（4 次），实际 %d 次：%s", len(p.dialed), poolSites(p.dialed))
	}
	for _, site := range p.dialed {
		if site != "main-site:7709" {
			t.Errorf("旁路连的站点不对：%s（希望复用 main-site:7709）", site)
		}
	}
	n := 0
	for _, l := range *logs {
		if strings.Contains(l, "涨停池旁路连接") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("四片只该打一行说明，实际 %d 行：\n%s", n, strings.Join(*logs, "\n"))
	}
	if !strings.Contains(strings.Join(*logs, "\n"), "复用已选站点 main-site:7709") {
		t.Errorf("日志没说清这次是**复用**：%v", *logs)
	}
}

// PD-2 没有已选站点时只选**一次**：第二片起不再走 12 路 ConnectBest（站表被访问的台数可数）。
// 用例把主会话置空（cli=nil、无 --host），逼出「本层自己选站」这一档。
func TestPoolDialSelectsOnceAndRemembersTheWinner(t *testing.T) {
	s, logs := newPoolDialSource(t, Config{})
	d := s.newPoolDialer()
	p := &poolDialProbe{hosts: fakeHostList(12), winner: "10.0.0.3:7709"}
	p.install(d)

	for i := 0; i < 4; i++ {
		if src := d.poolDial(); src == nil {
			t.Fatalf("第 %d 片应该拿到旁路会话，结果 nil", i+1)
		}
	}
	if p.resels != 1 {
		t.Errorf("一遍 4 片只该选一次站，实际选了 %d 次", p.resels)
	}
	if p.hostSeen != 12 {
		t.Errorf("站表被访问 %d 台，希望 12（改前是 4 片各一遍 = 48 台）", p.hostSeen)
	}
	if len(p.dialed) != 3 || poolSites(p.dialed) != "10.0.0.3:7709,10.0.0.3:7709,10.0.0.3:7709" {
		t.Errorf("后三片应该直连选出来的赢家，实际：%s", poolSites(p.dialed))
	}
	if d.host != "10.0.0.3" || d.port != 7709 {
		t.Errorf("选站赢家没被记住：host=%s port=%d", d.host, d.port)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "重新选站") || !strings.Contains(joined, "新站 10.0.0.3:7709") {
		t.Errorf("日志看不出「重新选站 + 选到哪台」：%s", joined)
	}
}

// PD-3 首选站点拨不通 ⇒ 照实退回完整选站，并且**这次结果被记住**（下一片不再去撞那条坏站）。
func TestPoolDialFallsBackToFullSelectionAndRemembers(t *testing.T) {
	s, logs := newPoolDialSource(t, Config{})
	s.mu.Lock()
	s.cli = tdx.NewClient("main-site", 7709, time.Second)
	s.mu.Unlock()

	d := s.newPoolDialer()
	p := &poolDialProbe{
		hosts:   fakeHostList(12),
		winner:  "10.0.0.5:7709",
		failFor: map[string]bool{"main-site:7709": true}, // 主会话那条此刻拨不通
	}
	p.install(d)

	if src := d.poolDial(); src == nil {
		t.Fatalf("首选站点坏了、选站有赢家时不该退回主会话（拿到的是验过的站）")
	}
	if p.resels != 1 || p.hostSeen != 12 {
		t.Errorf("首选失败后应该走一次完整选站：resels=%d 站表访问=%d", p.resels, p.hostSeen)
	}
	before := len(p.dialed)
	for i := 0; i < 3; i++ {
		if src := d.poolDial(); src == nil {
			t.Fatalf("第 %d 片：已经记住赢家了，不该再退回主会话", i+1)
		}
	}
	if p.resels != 1 {
		t.Errorf("记住赢家之后还反复选站：resels=%d", p.resels)
	}
	tail := p.dialed[before:]
	for _, site := range tail {
		if site == "main-site:7709" {
			t.Errorf("坏站没被丢掉，还在反复拨它：%s", poolSites(p.dialed))
		}
		if site != "10.0.0.5:7709" {
			t.Errorf("后续各片该直连记住的赢家，实际连了 %s", site)
		}
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "main-site:7709 拨不通") {
		t.Errorf("日志没写明是**哪台**拨不通（现场对不上账）：%s", joined)
	}
}

// PD-4 直连失败**且**选站也没赢家 ⇒ 返回 nil。engine/pool_scan.go:291-296 那侧的语义是
// 「拨站失败这片退回主会话」，绝不能换成一条没验过的连接。
func TestPoolDialReturnsNilWhenNothingIsDialable(t *testing.T) {
	s, logs := newPoolDialSource(t, Config{})
	s.mu.Lock()
	s.cli = tdx.NewClient("main-site", 7709, time.Second)
	s.mu.Unlock()

	d := s.newPoolDialer()
	p := &poolDialProbe{
		hosts:   fakeHostList(12),
		winner:  "", // 选站选不出站
		failFor: map[string]bool{"main-site:7709": true},
	}
	p.install(d)
	if src := d.poolDial(); src != nil {
		t.Fatalf("拨不出站却返回了会话（等于塞一条没验过的连接进去）：%v", src)
	}
	if p.resels != 1 {
		t.Errorf("应该试过一次完整选站，resels=%d", p.resels)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "退回主会话") {
		t.Errorf("日志没说清这片会退回主会话：%s", joined)
	}
}

// PD-5 --host 点名了站点：旁路只连那一个，**不**去公网站表里自选（与 dialTDX 同一口径）。
func TestPoolDialPinnedHostNeverScansPublicHosts(t *testing.T) {
	s, logs := newPoolDialSource(t, Config{Host: "2.2.2.2", Port: 7709})
	d := s.newPoolDialer()
	p := &poolDialProbe{hosts: fakeHostList(12), winner: "10.0.0.1:7709"}
	p.install(d)

	if src := d.poolDial(); src == nil {
		t.Fatalf("指定站在，应该直连它")
	}
	if poolSites(p.dialed) != "2.2.2.2:7709" {
		t.Errorf("连的不是指定站：%s", poolSites(p.dialed))
	}
	// 指定站拨不通：照实退回主会话，但绝不换成公网站表里的某台
	p.failFor = map[string]bool{"2.2.2.2:7709": true}
	if src := d.poolDial(); src != nil {
		t.Fatalf("指定站拨不通时不该给出一条别的连接：%v", src)
	}
	if p.resels != 0 {
		t.Errorf("--host 指定了站点却还是去公网选站：%d 次", p.resels)
	}
	if !strings.Contains(strings.Join(*logs, "\n"), "--host 指定了站点") {
		t.Errorf("日志没说清为什么没选站：%v", *logs)
	}
}

// PD-6 主会话换站（轻连 / healSuspectLink）⇒ 旁路跟着换到新站；
// 而且**只在主会话真的变了时**跟，免得本层选的赢家被主会话那条顶回去、两边来回翻烙饼。
func TestPoolDialFollowsMainSessionSiteChange(t *testing.T) {
	s, _ := newPoolDialSource(t, Config{})
	s.mu.Lock()
	s.cli = tdx.NewClient("site-A", 7709, time.Second)
	s.mu.Unlock()

	d := s.newPoolDialer()
	p := &poolDialProbe{hosts: fakeHostList(12), winner: "10.0.0.9:7709"}
	p.install(d)

	d.poolDial() // 第 1 片：复用 site-A
	s.mu.Lock()
	s.cli = tdx.NewClient("site-B", 7709, time.Second) // 模拟轻连换会话
	s.mu.Unlock()
	d.poolDial() // 第 2 片：应该跟着换到 site-B
	d.poolDial() // 第 3 片：主会话没再变 → 继续 site-B，别乱换
	if poolSites(p.dialed) != "site-A:7709,site-B:7709,site-B:7709" {
		t.Errorf("旁路站点跟随主会话换站不对：%s", poolSites(p.dialed))
	}
	if p.resels != 0 {
		t.Errorf("主会话已经换到验过的站，旁路不该再自选：%d 次", p.resels)
	}
}

// PD-7 复用窗口（poolSiteTTL）过期后才再选一次站 —— 防「TCP 通但不给数据」的站被永远抱着。
func TestPoolDialReSelectsAfterReuseWindowExpires(t *testing.T) {
	s, _ := newPoolDialSource(t, Config{})
	s.mu.Lock()
	s.cli = tdx.NewClient("site-A", 7709, time.Second)
	s.mu.Unlock()

	d := s.newPoolDialer()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	d.now = func() time.Time { return at }
	p := &poolDialProbe{hosts: fakeHostList(12), winner: "10.0.0.7:7709"}
	p.install(d)

	d.poolDial()
	if p.resels != 0 {
		t.Fatalf("窗口内不该选站：resels=%d", p.resels)
	}
	at = at.Add(poolSiteTTL + time.Second)
	if src := d.poolDial(); src == nil {
		t.Fatalf("过窗后应该重新选出一站")
	}
	if p.resels != 1 || p.hostSeen != 12 {
		t.Errorf("过窗后应该重新选站一次：resels=%d 站表访问=%d", p.resels, p.hostSeen)
	}
	if d.host != "10.0.0.7" || d.port != 7709 {
		t.Errorf("过窗重新选出来的站没被记住：host=%s port=%d", d.host, d.port)
	}
	d.poolDial() // 再一片：应该直连刚选出来的新站，而不是又去问一遍站表
	if poolSites(p.dialed) != "site-A:7709,10.0.0.7:7709" {
		t.Errorf("过窗前后连的站点不对：%s", poolSites(p.dialed))
	}
	if p.resels != 1 {
		t.Errorf("过窗后每片又重新选站了：resels=%d（希望整遍只 1 次）", p.resels)
	}
}

// PD-8 日志只随**状态变化**打：两遍 8 片（复用同一条已选站点）只该有一行说明。
func TestPoolDialLogsOnlyOnStateChange(t *testing.T) {
	s, logs := newPoolDialSource(t, Config{})
	s.mu.Lock()
	s.cli = tdx.NewClient("main-site", 7709, time.Second)
	s.mu.Unlock()
	d := s.newPoolDialer()
	p := &poolDialProbe{hosts: fakeHostList(12), winner: "10.0.0.1:7709"}
	p.install(d)
	for i := 0; i < 8; i++ { // 两遍 × 4 片
		d.poolDial()
	}
	n := 0
	for _, l := range *logs {
		if strings.Contains(l, "涨停池旁路连接") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("8 片复用同一站只该打一行，实际 %d 行：\n%s", n, strings.Join(*logs, "\n"))
	}
}
