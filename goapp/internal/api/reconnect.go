package api

// ---------------------------------------------------------------------------
// reconnect.go —— 取数通道坏了之后的**分级恢复**状态机（复盘 §7-E2）
//
// 以前的形状：`loop` 里一轮失败就 `s.cli = nil; s.boot()` —— 也就是把整个装载流程重跑一遍：
// ConnectBest（并发拨 8~12 条）→ refreshBlockFiles（可能要 0x02c5+0x06b9 分块下载 ≈100 个请求）
// → loadSecurityNames（0x0450 两市 5.4 万条 ≈1.5 MB / ~1.1 秒）→ 新建 Engine →
// LoadAllCaches（1.6+2 MB）→ TradeCalendar（1 个 0x052d）→ LoadState（3.7 MB）→ setupEM（10 个 HTTPS）。
// 而日志里「候选扫描不完整」这种抖动一小时能出现十次量级 ⇒ 站点眨个眼，就把整套重活干一遍。
//
// 现在分两级（门槛写死在下面两个常量，注释里给理由）：
//
//	一轮失败(doRound err)
//	  ├─ 引擎从没装载成功（eng == nil）──────────────→ **整 boot**（轻连无从谈起，没有可复用的东西）
//	  └─ 否则 → **轻连** reconnectLight()
//	          只拨一条新会话 + 换 eng.Src；**日历 m.Cal / 板块 eng.Bl+CodeTable /
//	          四份缓存 / State 断点全部照用**（它们本来就是按代码/日期缓存的，与会话无关）
//	            ├─ 轻连成功 → lightFails 归零，下一轮继续
//	            └─ 轻连失败 → lightFails++
//	                  lightFails ≥ lightFailsToFullBoot(=3) ──→ **升级：整 boot**
//		另外一条独立升级线：连着 roundFailsToFullBoot(=5) 轮都取不到数
//		（会话能建、但站点就是不给数据 / 站点换了 IP 而板块日历已过期）──→ **升级：整 boot**
//		任何一轮成功 → lightFails / roundFails 同时归零
//
//	还有一条「不算失败」的旁路：本轮五档**部分**回包出错（meta.Dead 且 Got>0，
//	引擎那边对应 TDXDead=复盘 §7-D3）→ 只在轮末换一条会话（healSuspectLink），
//	不推失败计数、不升级：数据还在出，只是这条会话被站点掐了一半。
//	换会话按 `suspectHealGap`(=20s) 节流：半死的站点会每轮都标嫌疑，
//	而一次 ConnectBest = 8 条并发拨站，每 2 秒来一次比原问题还大。
//
// 日志上两条路必须能一眼分开（现场排查就问「刚才到底是轻连还是整 boot」）：
//
//	取数通道：轻连（…复用 日历/板块/缓存/断点状态…）→ 取数通道：轻连成功 → 会话 host:port
//	取数通道：升级**整 boot**（原因：…）→ 已连接通达信行情站 …（boot 自己的那串日志）
// ---------------------------------------------------------------------------

import (
	"fmt"
	"time"

	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// lightFailsToFullBoot 轻连**连续**失败几次之后升级成整 boot。
// 为什么是 3：轻连本身就很快（一条 TCP + 两个握手包，实测 <1 秒），前两次失败通常就是
// 这一批站此刻都不通；再连续两次也一样，说明不是「会话断了」而是「装载的东西/站表过期了」，
// 这时候才有必要把板块四文件、名称表、缓存整套重来。3 次 ≈ 最多多花 2~3 秒。
const lightFailsToFullBoot = 3

// roundFailsToFullBoot 连续几轮取不到数（哪怕轻连成功）就升级整 boot。
// 为什么是 5：轮周期 2 秒时约 10 秒、盘中候选刷新周期（20 秒）已经跨过一两轮 ——
// 连着 5 轮都失败而会话一直能建，说明问题不在连接（例如站点换协议/返回全空），
// 需要把板块与日历这些「装载类」数据也重来一遍。
const roundFailsToFullBoot = 5

// suspectHealGap 「会话半死（部分批次回包出错）→ 换会话」的最小间隔。
// 为什么是 20 秒：一次 ConnectBest 是 8 条并发拨站 + 每条一个 0x053e 校验（§7-C1 才刚把
// 这种风暴收掉），半死的站点会**每轮**都标嫌疑（盘中 2 秒一轮）⇒ 不节流就等于把换来的
// 好处又还回去。20 秒 = 一个候选刷新周期，够快也够安静。
const suspectHealGap = 20 * time.Second

// dialNow 取当前配置的拨号工厂（测试注入点）。
func (s *EngineSource) dialNow() (*tdx.Client, error) {
	d := s.dial
	if d == nil {
		d = s.dialTDX
	}
	return d()
}

// dialTDX 真拨号：--host 只连那一个（对拍/指定站），否则并发选最快可用站。
// 日志照搬旧 boot 的那一行，别改措辞（现场和文档里都在 grep「已连接通达信行情站」）。
func (s *EngineSource) dialTDX() (*tdx.Client, error) {
	if s.cfg.Host != "" {
		c := tdx.NewClient(s.cfg.Host, s.cfg.Port, 6*time.Second)
		if err := c.Connect(); err != nil {
			return nil, fmt.Errorf("连接 %s 失败：%w", s.cfg.Host, err)
		}
		s.logf("已连接通达信行情站 %s:%d（握手 %.2fs）", c.Host, c.Port, c.Elapsed)
		return c, nil
	}
	c := tdx.ConnectBest(nil, 5*time.Second, true, 8)
	if c == nil {
		return nil, fmt.Errorf("没有可用的 7709 站点")
	}
	s.logf("已连接通达信行情站 %s:%d（握手 %.2fs）", c.Host, c.Port, c.Elapsed)
	return c, nil
}

// reconnectLight **轻连**：只重建 7709 会话，把 eng.Src 换到新会话上。
// 复用：交易日历（eng.Cal）、板块与代码表（eng.Bl/CodeTable）、名称表（eng.Names）、
// 四份磁盘缓存的内存副本（bars/tick/static/pool）、以及 State 断点状态。
//
// 只能在**扫描 goroutine** 里调（Engine 非并发安全：eng.Src 是裸字段）。
// 写 eng.Src 时拿 s.mu，是为了让绑定那侧（locked_net.go 的 src()）能无竞态地读到它。
func (s *EngineSource) reconnectLight() error {
	s.mu.Lock()
	eng, old := s.eng, s.cli
	s.mu.Unlock()
	if eng == nil {
		return fmt.Errorf("引擎未装载：没有可复用的东西，只能整 boot")
	}
	cli, err := s.dialNow()
	if err != nil {
		return err
	}
	// 旧会话必须关掉：ConnectBest 已经不留未选中的连接（§7-C1），这里再把被换掉的那条也收掉。
	current, live := eng.Src.(*engine.TDXSource)
	if live {
		current.ReplaceClient(cli)
	} else if old != nil {
		_ = old.Close()
	}
	s.mu.Lock()
	s.cli = cli
	if !live {
		eng.Src = engine.NewTDXSource(cli)
	}
	s.netSuspect = false
	s.mu.Unlock()
	return nil
}

// healSuspectLink 本轮**部分**五档回包出错（Got>0 但 meta.Dead）→ 换一条会话。
// 不推失败计数也不升级：数据还在出，只是这条会话被站点掐了一半；真掐死了下一轮会走失败线。
//
// 必须节流（`suspectHealGap`）：站点持续半死时它会**每轮**都标嫌疑，而一次 `ConnectBest`
// 是 8 条并发拨站 + 每条一个校验查询 —— 每 2 秒来一次比原来的问题还大。
// 嫌疑标记一律消费掉（下一轮若还不完整会重新标上），换会话只在间隔到了之后做。
func (s *EngineSource) healSuspectLink() {
	s.mu.Lock()
	suspect := s.netSuspect
	last := s.lastHealAt
	s.mu.Unlock()
	if !suspect {
		return
	}
	now := s.nowT()
	if !last.IsZero() && now.Sub(last) < suspectHealGap {
		s.mu.Lock()
		s.netSuspect = false
		s.mu.Unlock()
		return
	}
	s.logf("取数通道：本轮五档**部分**回包出错（会话半死）→ 轻连换会话（不升级整 boot，最多每 %v 一次）", suspectHealGap)
	s.mu.Lock()
	s.lastHealAt = now
	s.mu.Unlock()
	if err := s.reconnectLight(); err != nil {
		s.logf("取数通道：轻连换会话失败（下一轮按失败处理）：%v", err)
	}
}

// handleNetFailure 一轮失败后的分级恢复。返回的 error 只用于日志，循环照常继续。
// 只能在扫描 goroutine 里调（改 lightFails/roundFails 的就是这个 goroutine）。
func (s *EngineSource) handleNetFailure(why string) error {
	s.mu.Lock()
	s.roundFails++
	roundFails, lightFails := s.roundFails, s.lightFails
	s.mu.Unlock()

	upgrade := ""
	if s.engSnapshot() == nil {
		upgrade = "引擎还没装载成功过（没有可复用的东西）"
	} else if lightFails >= lightFailsToFullBoot {
		upgrade = fmt.Sprintf("轻连已连续失败 %d 次（门槛 %d）", lightFails, lightFailsToFullBoot)
	} else if roundFails >= roundFailsToFullBoot {
		upgrade = fmt.Sprintf("连续 %d 轮取不到数（门槛 %d）：会话能建，站点不可信", roundFails, roundFailsToFullBoot)
	}
	if upgrade != "" {
		s.logf("取数通道：升级**整 boot**（重新选站+重读板块/名称/日历/缓存/断点状态；原因：%s；本轮失败：%s）", upgrade, why)
		// 整 boot 前把旧会话丢掉：boot 看到 cli==nil 就会重新拨站（与旧行为一致）。
		s.mu.Lock()
		s.lightFails = 0
		old := s.cli
		s.cli = nil
		s.mu.Unlock()
		if old != nil {
			src, _ := s.src()
			if c, ok := src.(*engine.TDXSource); ok {
				_ = c.Close()
			} else {
				_ = old.Close()
			}
		}
		return s.runFullBoot()
	}
	s.logf("取数通道：轻连（只重建 7709 会话，**复用** 日历/板块/名称/缓存/断点状态；本轮失败：%s）", why)
	s.mu.Lock()
	s.lightTries++
	s.mu.Unlock()
	if err := s.reconnectLight(); err != nil {
		s.mu.Lock()
		s.lightFails++
		lightFails = s.lightFails
		s.mu.Unlock()
		s.logf("取数通道：轻连失败（连续 %d 次，到 %d 次就升级整 boot）：%v", lightFails, lightFailsToFullBoot, err)
		return err
	}
	s.mu.Lock()
	s.lightFails = 0
	s.mu.Unlock()
	s.logf("取数通道：轻连成功 → 会话 %s（板块/日历/缓存/状态都没重载）", s.site())
	return nil
}

// runFullBoot 调整 boot（测试里可把 s.bootFull 换成计数器，不必真去连站）。
// `fullBoots` 在这里加，不在 boot 里：Status 的 `reconnect_full` 要的是**恢复次数**，
// 首次装载（NewEngineSource→boot）不该混进来；用例注入 bootFull 时也才数得到升级发生了几次。
func (s *EngineSource) runFullBoot() error {
	s.mu.Lock()
	f := s.bootFull
	s.fullBoots++
	s.mu.Unlock()
	if f == nil {
		f = s.boot
	}
	return f()
}

// noteRoundOK 一轮成功：两条失败计数都归零（状态机回到「健康」）。
func (s *EngineSource) noteRoundOK() {
	s.mu.Lock()
	s.roundFails = 0
	s.lightFails = 0
	s.mu.Unlock()
}

// markNetSuspect 记「本轮五档部分回包出错」（doRound 里由 meta.Dead 调用）。
func (s *EngineSource) markNetSuspect() {
	s.mu.Lock()
	s.netSuspect = true
	s.mu.Unlock()
}

// engSnapshot 锁内取引擎指针（handleNetFailure 要判「装载过没有」）。
func (s *EngineSource) engSnapshot() *engine.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eng
}
