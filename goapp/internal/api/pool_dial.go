package api

// ---------------------------------------------------------------------------
// pool_dial.go —— 涨停池**旁路会话**的连接工厂：复用已选中的快站（扫尾清单 §1.3-7）
//
// 现场（2026-12-01）：全市场涨停池跑了 15 遍「问完」+ 8 遍墙钟到点。每遍是 4 片，
// 每片各调一次 `Engine.PoolDial`（engine/pool_scan.go:291），而接上的钩子当时走
// `s.dialNow()` → `dialTDX()` → `tdx.ConnectBest(nil, 5s, true, 8)`（reconnect.go:65-90）：
// ConnectBest 每次至少并发拨 **12 台**、每台一个 `0x053e` 校验包（取 600519，hosts.go:27-74）。
// ⇒ 每遍最多 4×12 = **48 次握手 + 48 个校验请求**，而选出来的多半还是同一台已知快站。
//
// 这一层把旁路改成「**先直连已选中的那条站，只有它拨不通才做完整选站**」：
//   - 站点跟主会话（盯盘那条）走：它刚被 ConnectBest 验过（0x053e/600519），
//     主会话换站（boot / 轻连 / healSuspectLink）时旁路跟着换；本层自己选出的赢家也记下来。
//   - 只记**站点字符串**，不缓存连接：每片仍各拨一条独立会话（并行不抢锁、不拖主会话），
//     用完由 engine 那侧关掉（pool_scan.go:295 的 `defer closeSource(src)`）。
//   - 失败照实退回：直连失败 → 记为坏站 → 走完整 ConnectBest；ConnectBest 也没有赢家 → 返回 nil，
//     这一片退回主会话（pool_scan.go:292 的语义），**绝不塞一条没验过的连接进去**。
//   - `--host` 指定了站点就只连那一个：旁路**不**去公网站表里选（与 dialTDX 同一口径）。
//   - `poolSiteTTL` 是安全阀：「TCP 通但不给数据」的站不会让直连失败，没这道闸就永远抱着它。
//
// 站点侧的账（默认 4 片、`--pool-wall`=240 秒一遍）：
//   改前：每遍 ≤48 次握手 + ≤48 个 0x053e 校验包；
//   改后：每遍 4 次握手 + 0 个校验包，另加每 poolSiteTTL(5 分钟) 一次真选站（12 握手 + 12 校验）。
//
// **主会话那条路的选站/升级行为一个字没动**：reconnect.go 的 dialTDX / reconnectLight /
// handleNetFailure / healSuspectLink 都不经过这里；ConnectBest 自己的那个校验包也没减
// （扫尾清单 §1.4 把它列进「不动」：历史上靠它证伪过 0x053d）。
// ---------------------------------------------------------------------------

import (
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// poolSiteTTL 记住的快站能用多久，过期就重新选一次站。
// 为什么是 5 分钟：与同族的 `trend.fallbackConnTTL`（`GO_在线取数地图 §7-C3` 收掉的那笔）一致；
// 240 秒一遍墙钟 ⇒ 约每两遍补一次真选站（12 握手 + 12 校验），换来的是一整天不再
// 每片每遍问一次「哪台站快」。
const poolSiteTTL = 5 * time.Minute

// poolDialTimeout 直连一条已选站点的握手超时（与 ConnectBest 每台的 5 秒同量级）。
const poolDialTimeout = 5 * time.Second

// poolDialer 一台「旁路选站记忆」：engine.PoolDial 的实现（每次 boot 一个新的）。
type poolDialer struct {
	s *EngineSource

	mu       sync.Mutex
	host     string // 记住的旁路站点
	port     int
	at       time.Time // 它是什么时候定下来的（TTL 用）
	lastMain string    // 上一次看到的**主会话**站点：它变了就说明刚换过站
	logged   string    // 上次打日志的签名（走的那条路 + 站点），只在签名变了时打

	// 注入点（用例；nil = 真拨号）：
	//   dialHost 单条直连（复用那条已选站点）
	//   resel    完整选站（生产默认 = tdx.ConnectBest：并发拨 ≥12 台 + 每台一个校验包）
	//   hosts    选站用的站表（nil = tdx.Hosts）。用例换成假表 ⇒ 「这一遍到底访问了几台站」数得出来。
	dialHost func(host string, port int) (*tdx.Client, error)
	resel    func(hosts [][2]string) *tdx.Client
	hosts    [][2]string
	now      func() time.Time
}

// newPoolDialer 造一台旁路连接工厂。**每次 boot 一个新的**：整 boot 本来就要重新选站，
// 新工厂的第一遍自然跟着主会话那条刚验过的站走。
func (s *EngineSource) newPoolDialer() *poolDialer {
	return &poolDialer{s: s}
}

// poolDial 给一个分片拨一条**独立**会话（接成 `eng.PoolDial = s.newPoolDialer().poolDial`）。
// 返回 nil = 这条旁路拨不出来：调用方让这一片退回主会话（engine/pool_scan.go:291-296），
// 扫描不中断；这里不会拿一条没验过的连接顶上去。
func (d *poolDialer) poolDial() engine.Source {
	host, port, why := d.target()
	if host != "" {
		c, err := d.dialHostNow(host, port)
		if err == nil && c != nil {
			d.note("reuse "+joinSite(host, port), fmt.Sprintf(
				"涨停池旁路连接：复用已选站点 %s:%d（每片各直连一条，不再每片各做一轮并发选站）", host, port))
			return engine.NewTDXSource(c)
		}
		if err == nil {
			err = fmt.Errorf("拨号工厂返回了空连接")
		}
		d.markBad(host, port) // 抱着一条拨不通的站没有意义
		why = fmt.Sprintf("已选站点 %s:%d 拨不通（%v）", host, port, err)
	}
	if pin := d.pinnedSite(); pin != "" {
		// --host 是用户点名的：旁路也只连它，不去公网站表里自选（与 dialTDX 同一口径）。
		d.s.logf("涨停池旁路连接：%s；--host 指定了站点（%s）→ 不做公网选站，这一片退回主会话（扫描不中断）", why, pin)
		return nil
	}
	c := d.selectBest()
	if c == nil {
		d.s.logf("涨停池旁路连接：%s，而且重新选站也没拨到可用的 7709 站点 → 这一片退回主会话（扫描不中断）", why)
		return nil
	}
	d.remember(c.Host, c.Port)
	d.note("resel "+joinSite(c.Host, c.Port), fmt.Sprintf(
		"涨停池旁路连接：%s → 重新选站（并发 ≥12 台、每台一个 0x053e 校验包）→ 新站 %s:%d（后面各片直连它）",
		why, c.Host, c.Port))
	return engine.NewTDXSource(c)
}

// target 这一片该直连哪条站。返回 (host, port, why)：host 为空 = 「不知道」，why 给日志用。
//
// 顺序（现场最在意的是「别把已经验过的站丢掉，也别死抱一条坏站」）：
//  1. 主会话换站了（boot / 轻连 / healSuspectLink）⇒ 跟着换：那条站刚被 ConnectBest 验过，
//     而且主会话正在用它出数据；
//  2. 否则用本层记住的赢家（可能是上一遍自己选出来的）；
//  3. 都没有、或过 TTL ⇒ 走完整选站。
//
// 注意第 1 条只在主会话站点**变了**时生效（`lastMain`）：否则本层选出的赢家会被主会话那条
// 顶回去，两边来回换站，选站包数反而涨回去。
func (d *poolDialer) target() (string, int, string) {
	main := d.mainSite() // 自己拿放 s.mu，别在 d.mu 里嵌套
	d.mu.Lock()
	defer d.mu.Unlock()
	if main != "" && main != d.lastMain {
		if h, p, ok := splitSite(main); ok {
			d.lastMain, d.host, d.port, d.at = main, h, p, d.nowT()
		}
	}
	if d.host == "" {
		return "", 0, "还不知道哪台站快（本进程还没选过站）"
	}
	if d.nowT().Sub(d.at) > poolSiteTTL {
		old := joinSite(d.host, d.port)
		d.host, d.port = "", 0
		return "", 0, fmt.Sprintf("已选站点 %s 过了复用窗口（%v）", old, poolSiteTTL)
	}
	return d.host, d.port, ""
}

// mainSite 主会话当前那条站（没连上时退回 --host，两者都没有就返回空串）。
func (d *poolDialer) mainSite() string {
	d.s.mu.Lock()
	cli := d.s.cli
	d.s.mu.Unlock()
	if cli != nil {
		return joinSite(cli.Host, cli.Port)
	}
	return d.pinnedSite()
}

// pinnedSite --host/--port（用户点名的站）；没指定就返回空串。
func (d *poolDialer) pinnedSite() string {
	if d.s.cfg.Host == "" {
		return ""
	}
	return joinSite(d.s.cfg.Host, d.s.cfg.Port)
}

// markBad 把这条拨不通的站丢掉（下一片自然走完整选站）。
func (d *poolDialer) markBad(host string, port int) {
	d.mu.Lock()
	if d.host == host && d.port == port {
		d.host, d.port = "", 0
	}
	d.mu.Unlock()
}

// remember 记下选站赢家（站点字符串，不是连接：连接归各片自己用完就关）。
func (d *poolDialer) remember(host string, port int) {
	d.mu.Lock()
	d.host, d.port, d.at = host, port, d.nowT()
	d.mu.Unlock()
}

// dialHostNow 单条直连（复用那一档）。
func (d *poolDialer) dialHostNow(host string, port int) (*tdx.Client, error) {
	if d.dialHost != nil {
		return d.dialHost(host, port)
	}
	return tdx.Dial(host, strconv.Itoa(port), poolDialTimeout)
}

// selectBest 完整选站：并发拨 ≥12 台、每台一个 0x053e 校验，未选中的由 ConnectBest 关掉（§7-C1）。
// `tries=8` 与主会话 dialTDX 那一行一致（ConnectBest 自己钳到 ≥12 台），
// 这样「万一需要重新选站」时选出来的东西与主会话同一口径。
func (d *poolDialer) selectBest() *tdx.Client {
	if d.resel != nil {
		return d.resel(d.hosts)
	}
	return tdx.ConnectBest(d.hosts, poolDialTimeout, true, 8)
}

// note **只在状态变了的时候**打一行日志（签名 = 走的那条路 + 站点）：
// 现场要能对上「这次池扫描是复用已选站点还是重新选站、用的是哪台」，
// 但每片每遍各刷一行就是噪音（默认 4 片 ⇒ 每遍 4 行、一天上百行）。
// 真正的失败（拨不出站、要退回主会话）不走这里，每次照打：那种时候现场必须看得见。
func (d *poolDialer) note(sig, text string) {
	d.mu.Lock()
	changed := d.logged != sig
	if changed {
		d.logged = sig
	}
	d.mu.Unlock()
	if changed {
		d.s.logf("%s", text)
	}
}

func (d *poolDialer) nowT() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func joinSite(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func splitSite(site string) (string, int, bool) {
	h, p, err := net.SplitHostPort(site)
	if err != nil || h == "" {
		return "", 0, false
	}
	n, err := strconv.Atoi(p)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return h, n, true
}
