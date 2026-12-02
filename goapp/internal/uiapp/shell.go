package uiapp

import (
	"fmt"
	"log"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"dingpan/internal/api"
	"dingpan/internal/present"
	"dingpan/internal/push"
)

// Shell：MyGo 界面的宿主。main.go 只给它「数据源 + 事件总线」，界面内部的事全在这里。
type Shell struct {
	App       *api.App
	Hub       *push.Hub
	Base      string        // 工作目录（导出 CSV、日志落点都在这）
	StartScan bool          // --start
	Interval  time.Duration // 取数节拍（默认 1 秒；界面重绘不由它决定）
	// StartTab --ui-tab：起来先显示哪一页（按**标签**找，找不到用默认页并记日志）。
	// 截图 A/B 与现场排障都要能直接落到某一页，而不是靠手点。
	StartTab string
	// SelectKey --select <代码>：第一轮数据到手时就选中这一行（等价于用户点它一下）。
	// 加它是因为「沪市某只读不到」这类问题必须能在真窗口里眼看为实，而自动选中只会选第一行
	// （涨停表按连板数排，第一行多半是深市）—— 没有这个口就只能靠 --probe-minute 的打印。
	SelectKey string
}

// uiRuntime：一次运行期会话（view 树 + 窗口 + 工作线程）。
type uiRuntime struct {
	m     *Model
	shell *Shell
	win   *mygo.Window

	// 事件累计（worker 收 → Update 里并进 Model）：**两个 goroutine 都碰，必须上锁**（pendMu）
	pendMu        sync.Mutex
	pendingLogs   []logLine
	pendingEvents []map[string]any

	frames  int
	startAt time.Time

	footLeft string // 页脚左段：首帧前「未连接」，首帧后「窗口就绪」（旧口 §2.4）

	cellsPainted  int // 本帧画过的单元格数（渲染自证，见 grid.go 的日志）
	cellSeen      bool
	f5Held        bool          // F5 是「按住」不是「按下」，自己找上升沿（见 view.go）
	timeoutLogged bool          // 取数计划超时的日志只响一次（窗口不可见时每拍都会超时）
	force         chan struct{} // 踢取数泵立刻跑一拍（容量 1，非阻塞投递）
	// 重请求的 in-flight 闸门（0/1，走 atomic 不走布尔）：周期快照与概念走势各自最多一个在跑。
	// 为什么不是布尔：泵 goroutine、取数 goroutine 都会读写，布尔就是数据竞争。
	cycleBusy  int32
	trendBusy  int32
	accel      bool
	accelKnown bool

	// nowFn 时钟口：曲线页「当前时刻之后不画线」这条要能在测试里把钟拨到 10:30 / 12:15 / 盘后，
	// 否则同一个用例在不同时刻跑出不同结果。界面留空 = 用 time.Now。
	nowFn func() time.Time
}

// nowTime 取当前时刻（见 nowFn）。
func (u *uiRuntime) nowTime() time.Time {
	if u.nowFn != nil {
		return u.nowFn()
	}
	return time.Now()
}

// Run 起窗口并阻塞到窗口关闭。panic 落日志（与 Wails 口同样的自保方式）：
// GUI 版是 -H windowsgui 编的，没有控制台，不 recover 就是「一闪就没、没有遗言」。
func (s *Shell) Run() (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("MyGo 界面 panic：%v\n%s", r, debug.Stack())
			err = fmt.Errorf("MyGo panic: %v", r)
		}
	}()
	if s.Interval <= 0 {
		s.Interval = time.Second
	}
	u := &uiRuntime{
		m:        newModel(s.App, s.Hub),
		shell:    s,
		startAt:  time.Now(),
		footLeft: "未连接", // 旧口 #status 初始文案（index.html:34）
		force:    make(chan struct{}, 1),
	}
	if s.StartTab != "" {
		// 在建窗之前落页签：取数泵按页签决定取哪些数据，晚一步就白等一拍。
		// 找不到时 setTabByName 自己会记日志（把整张页签表打出来）。
		if u.m.setTabByName(s.StartTab) {
			log.Printf("界面：起始页签=%s（--ui-tab）", s.StartTab)
		}
	}
	if s.SelectKey != "" {
		// 只是记一个偏好：行还没到手，真正的选中发生在每拍的 autoSelectFirst 里。
		u.m.selectPref = s.SelectKey
		log.Printf("界面：起始选中=%s（--select，等第一轮行到手再生效）", s.SelectKey)
	}
	mygo.App.WhenReady(func() {
		w := mygo.NewWindow(mygo.WindowOptions{
			Title:     "涨停盯盘 · Go/MyGo",
			Width:     1520,
			Height:    920,
			MinWidth:  1100,
			MinHeight: 700,
			Content:   ui.View(u.view),
		})
		u.win = w
		log.Printf("MyGo：窗口已创建（渲染后端等到第一帧由 Painter.Accelerated() 判定）")
		if s.StartScan {
			go func() {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("启动扫描 panic：%v", r)
					}
				}()
				if e := s.App.StartScan(); e != "" {
					log.Printf("启动扫描失败：%s", e)
					s.App.Log("err", "启动扫描失败："+e)
				} else {
					log.Printf("扫描循环已启动")
				}
			}()
		}
		u.startPump()
	})
	if e := mygo.App.Run(); e != nil {
		log.Printf("mygo.App.Run 返回错误：%v", e)
		// **退出要留一行**（不管是不是错误）：现场两次「窗口没了」，日志里连
		// 「是用户关的还是进程没了」都分不开（GUI 版没有控制台，Go 的 fatal error 只能写到
		// 看不见的 stderr，比如并发写 map 那种不可 recover 的崩法）。有这一行，缺这一行就是外力结束。
		log.Printf("界面已退出：开机至今 %s，帧=%d，最后页签=%s",
			time.Since(u.startAt).Round(time.Second), u.frames, lastTabName(u.m))
		return e
	}
	log.Printf("界面已退出：开机至今 %s，帧=%d，最后页签=%s",
		time.Since(u.startAt).Round(time.Second), u.frames, lastTabName(u.m))
	return nil
}

// startPump 起两条 goroutine：
//   - 事件泵：订阅 push.Hub（log:line / alert:seal / status / rows:* 都只标脏，不在泵里改 Model）
//   - 取数泵：按节拍调 App.*（**在工作线程**），把结果通过 win.Update 挪回 UI 线程落地
//
// 为什么不用 rows:delta 的 order/upsert 直接喂表格：MyGo 是「每帧重建 view」的模型，
// 增量 diff 的收益在 DOM 那边，这里增量只会带来「漏一次事件就永久错位」这类难查的病。
// 所以表格走**每拍取快照 + present 重排**，而事件流/日志走事件累积（那两类本来就是流）。
// 这条与 Wails 口的差别写进 docs，别当 bug 找。
func (u *uiRuntime) startPump() {
	sub := u.shell.Hub.Subscribe(8192)
	go func() {
		defer sub.Close()
		for ev := range sub.C() {
			switch ev.Name {
			case "log:line":
				if m, ok := ev.Payload.(map[string]any); ok {
					u.appendLog(logLine{
						TS:    fmt.Sprint(m["ts"]),
						Level: fmt.Sprint(m["level"]),
						Text:  fmt.Sprint(m["text"]),
					})
				}
			case "alert:seal", "pool:meta":
				if m, ok := ev.Payload.(map[string]any); ok {
					u.appendEvent(m)
				}
			case "status", "rows:full", "rows:delta":
				// 不靠事件驱动重绘：取数泵每拍都会取快照（见 startPump 的说明），
				// 事件在这里只用来「知道有事发生」，不进 Model（避免跨线程改状态）。
			}
		}
	}()

	go func() {
		tkr := time.NewTicker(u.shell.Interval)
		defer tkr.Stop()
		for {
			// u.force：F5（或以后任何「立刻刷一次」）踢一拍，不等节拍。
			select {
			case <-tkr.C:
				u.fetchRound()
			case <-u.force:
				u.fetchRound()
			}
		}
	}()
}

// fetchRound 一拍：**UI 线程算计划 → worker 取数 → UI 线程落地 → 请重绘**。
// 三段各归各的线程（为什么必须这么切，见 state.go::roundPlan 上面的注释）。
// 工作线程里一个 Model 字段都不许直接读，只读本地变量。
func (u *uiRuntime) fetchRound() {
	if u.win == nil {
		return
	}
	now := time.Now()
	p := u.planOnUI(now)

	// —— 以下在工作线程：只调 App.*，只碰本地变量 ——
	status := u.shell.App.Status()
	rows := u.shell.App.Rows()
	if rows == nil {
		rows = []map[string]any{}
	}
	var promo map[string]any
	var curve []map[string]any
	if p.promo {
		promo = u.shell.App.Promotion()
		if pc := u.shell.App.PromoCurve(); pc != nil {
			// 不直接断言 []map[string]any：这里真回来的是 []engine.PromoPoint（见 adapt.go）。
			curve = anyMaps(pc["points"])
		}
	}
	// 周期快照与概念走势是**重请求**（周期一次 20 日 ≈271 个请求，冷缓存要一两分钟；
	// 走势回看 100 日也不轻）。它们绝不能挂在每拍取数泵的主干上：实测冷启动时一次慢取数
	// 把状态条、涨停表、晋级率全饿死 —— 4 分钟里表格一直 0 行，界面看着像「没数据」。
	// 所以这两条各自起 goroutine + in-flight 闸门（同一时刻最多一个在跑），
	// 结果照样回 UI 线程落地（规矩②：改 Model 只在 win.Update 里）。
	if p.cycle && atomic.CompareAndSwapInt32(&u.cycleBusy, 0, 1) {
		go func(days int) {
			defer atomic.StoreInt32(&u.cycleBusy, 0)
			started := time.Now()
			// 开跑也记一条：没有这条，「还在算」与「根本没开始算」在现场完全分不开
			// （冷缓存一次周期取数在盘后实测过 8 分钟没回，界面只有「还没取到」一句话）。
			// 2026-12-01 之后这句不再是警告而是事实核对：板块日K 与涨停池都落了盘，
			// 热缓存一趟 0.5 秒、269 个概念 0 个请求；只有**第一次**启动才是那 271 个请求。
			log.Printf("周期快照取数：开始（days=%d；冷缓存约 271 个请求、热缓存基本 0 个）", days)
			snap := u.shell.App.CycleSnapshot(days, 0)
			at := time.Now()
			// 自证：一次周期取数到底取回没有、几行、多久 —— 这条是「相位/辨识度/温度三页空白」
			// 唯一的现场证据（271 个请求的慢取数没有别的日志）。
			log.Printf("周期快照取数：days=%d 耗时=%s 返回=%v 行数=%d",
				days, at.Sub(started).Round(100*time.Millisecond), snap != nil, len(anyMaps(mapVal(snap, "rows"))))
			// **成没成都记 cycleTriedAt**：没取到也要占一个 TTL 窗口，
			// 否则「站点抽风」= 每拍 271 个请求。取到的那份才落到三个页签。
			u.win.Update(func() {
				u.m.cycleTriedAt = at
				if snap != nil {
					u.m.applyCycle(snap, at) // 一份快照喂相位表 / 辨识度 / 情绪温度
				}
			})
			u.win.Invalidate()
		}(p.cycleDays)
	}

	var hot map[string][]map[string]any
	for _, kind := range p.hotKinds {
		list := u.shell.App.HotBlocks(kind)
		if list == nil {
			continue
		}
		if hot == nil {
			hot = map[string][]map[string]any{}
		}
		hot[kind] = list
	}

	if p.trend && atomic.CompareAndSwapInt32(&u.trendBusy, 0, 1) {
		go func(days int, src string, online bool) {
			defer atomic.StoreInt32(&u.trendBusy, 0)
			list := u.shell.App.BlockTrend(days, src, online)
			at := time.Now()
			u.win.Update(func() {
				u.m.trendTriedAt = at
				if list != nil {
					u.applyTrend(list, at)
				}
			})
			u.win.Invalidate()
		}(p.trendDays, p.trendSrc, p.trendOnline)
	}
	var minute, kline map[string]any
	switch p.chartKind {
	case "stock":
		if p.chartMin {
			minute = u.shell.App.ChartMinute(p.chartMkt, p.chartCode, 0)
			if minute == nil {
				log.Printf("个股分时取不到：%s", p.chartCode)
			}
		}
		if p.chartDay {
			kline = u.shell.App.ChartDay(p.chartMkt, p.chartCode, p.chartBars)
		}
	case "block":
		if p.chartMin {
			// kind 决定去概念/风格/行业哪张表找指数码（880xxx / 880xxx / 881xxx）：
			// 只按名字取的话，「聚氨酯」这类同名行业行会拿到概念档那份分时。
			minute = u.shell.App.BlockMinute(p.chartBlock, 0, p.chartBlockKind)
			if minute == nil {
				// 取不到是常态（那 3 个没有指数码的风格板块、站点不给分时）：打成日志，别在界面上留个空白当谜。
				log.Printf("板块分时取不到：kind=%s %s", present.KindLabel(p.chartBlockKind), p.chartBlock)
			}
		}
		if p.chartDay {
			kline = u.shell.App.ChartDay(present.MarketOf(p.chartIdx), p.chartIdx, p.chartBars)
		}
	}

	u.win.Update(func() {
		// —— 以下全在 UI 线程：改 Model、改 Grid，与 view 串行 ——
		m := u.m
		m.status = status
		m.raw = rows
		// 每拍取快照整表重排：MyGo 是每帧重建 view 的模型，DOM 那套增量 diff 在这里没有收益，
		// 反而会带来「漏一个事件就永久错位」这类难查的病（与 Wails 口的差别，写进 docs）。
		m.grid.SetAll(rows)
		// 首轮自动选第一行（旧口 maybeAutoSelect，app.js:521-526）：不然右侧两张图要等用户点一下才有内容。
		m.autoSelectFirst()
		m.bits = u.presentBits(status, m.grid.Visible())
		if promo != nil {
			m.promo = promo
			m.curve = curve
			m.promoTx = u.presentPromoText(promo, curve)
		}
		if hot != nil {
			// 按**请求顺序**落地，不用 map 遍历序：`hotKindFetched` 取最后一档的话，
			// 一次计划里有几档时就可能记下没显示的那档，下一拍看起来「档位没变」又不重取。
			for _, kind := range hotKinds {
				list, ok := hot[kind]
				if !ok {
					continue
				}
				m.hotByKind[kind] = list
				if kind == m.hotKind {
					m.hotGrid.SetAll(list)
					// 落地自证（照周期快照那条的写法），只打**当前显示这一档**：
					// 三档每 60 秒各打一行会把日志页刷爆，而现场要看的正是屏上那档。
					log.Printf("热度榜落地：档=%s %d 行", present.KindLabel(kind), len(list))
				}
				m.hotAt, m.hotKindFetched = now, kind
			}
		}
		logs, events := u.takePending()
		if len(logs) > 0 {
			m.logs = append(m.logs, logs...)
			if over := len(m.logs) - logKeep; over > 0 {
				m.logs = m.logs[over:]
			}
		}
		if len(events) > 0 {
			m.events = append(m.events, events...)
			if over := len(m.events) - eventKeep; over > 0 {
				m.events = m.events[over:]
			}
			// EventRows 的复合主键 __k 里带下标，必须喂**整个**数组（切片喂进去编号会歪，
			// 这条 Wails 口踩过一次）。
			if evRows := u.shell.App.EventRows(m.events); evRows != nil {
				m.eventsGrid.SetAll(evRows)
			}
		}
		m.lastFetch = now
		if p.chartKind != "" {
			if minute != nil {
				// 站点不给昨收时从选中行补（没有昨收就没有 0 轴，见 Model.minuteWithPrev）。
				m.minute = m.minuteWithPrev(minute, p.chartCode)
			}
			if kline != nil {
				m.kline = kline
			}
			// 这一拍重取过又取不到：清掉上一只的曲线，别让旧图冒充现状。
			if p.chartMin && minute == nil {
				m.minute = nil
			}
			if p.chartDay && kline == nil {
				m.kline = nil
			}
			m.markChartFetched(p, now)
		}
		// 换了选中、但这一行压根没有可取日K 的代码（走势页来源是东财 BKxxxx 的那些概念）：
		// 上面那段不会跑（没请求），日K 也必须清掉 —— 别拿上一个概念的蜡烛图冒充这一行。
		if p.chartDayClear {
			m.kline = nil
		}
	})
	// **必须显式 Invalidate()**：实测 `win.Update(fn)` 只把 fn 投到主线程跑，
	// 并不一定产生新帧（9 秒里只跑了 3 帧，界面停在第一帧的样子）。
	// Invalidate() 是任意 goroutine 安全的（content.go:156-167，内部 CAS 去重成一帧）。
	if u.win != nil {
		u.win.Invalidate()
	}
}

// appendLog / appendEvent 由**事件泵 goroutine** 写，落地由 **UI 线程** 取（takePending）。
// 两边不在一个线程上，所以必须上锁；而且窗口不可见时 UI 线程一直不取，
// 这里就得自己封顶（logKeep/eventKeep），否则「最小化挂一天」就是一个只涨不消的队列。
func (u *uiRuntime) appendLog(l logLine) {
	u.pendMu.Lock()
	defer u.pendMu.Unlock()
	u.pendingLogs = append(u.pendingLogs, l)
	if over := len(u.pendingLogs) - logKeep; over > 0 {
		u.pendingLogs = u.pendingLogs[over:]
	}
}

func (u *uiRuntime) appendEvent(m map[string]any) {
	u.pendMu.Lock()
	defer u.pendMu.Unlock()
	u.pendingEvents = append(u.pendingEvents, m)
	if over := len(u.pendingEvents) - eventKeep; over > 0 {
		u.pendingEvents = u.pendingEvents[over:]
	}
}

// takePending 把攒下的日志/事件搬到 UI 线程（取完清空，返回的是所有权转移后的切片）。
func (u *uiRuntime) takePending() ([]logLine, []map[string]any) {
	u.pendMu.Lock()
	defer u.pendMu.Unlock()
	l, e := u.pendingLogs, u.pendingEvents
	u.pendingLogs, u.pendingEvents = nil, nil
	return l, e
}

// planOnUI 把「算计划」这一小段挪回 UI 线程执行，只把**值快照**带回工作线程。
// win.Update 是往主线程投递：主线程正在建帧也会排到（一帧几十毫秒量级），所以 3 秒
// 是极大的余量；真超时（窗口关了 / 主线程卡死）就这一拍什么都不取并记日志，
// 绝不在工作线程直接读 Model —— 那是数据竞争，也是规矩①的破口。
func (u *uiRuntime) planOnUI(now time.Time) roundPlan {
	ch := make(chan roundPlan, 1)
	u.win.Update(func() { ch <- u.m.buildPlan(now) })
	select {
	case p := <-ch:
		u.timeoutLogged = false
		return p
	case <-time.After(3 * time.Second):
		// 窗口被遮挡/最小化时 MyGo **一帧都不画**，投给主线程的闭包也就迟迟不跑（spike 实测）。
		// 这一拍只留 status+rows 那两个每拍必备项，页签专属的重取一律不做：
		// 沿用上一拍的计划看着省事，但闸门没推进（周期那页会变成每秒 271 个请求），那是更坏的行为。
		if !u.timeoutLogged {
			log.Printf("取数计划算不出来（UI 线程 3 秒没回话，多半是窗口不可见）：这一拍只取状态与行，页签数据暂停")
			u.timeoutLogged = true
		}
		return roundPlan{}
	}
}

// applyTrend 落地一次「概念100日走势」的取数结果：**只在 UI 线程调**（win.Update 里）。
// TrendView 是纯口径绑定（internal/present，不碰引擎不联网），在 UI 线程调没关系；
// 真联网的 BlockTrend 已经在工作线程跑完了。
func (u *uiRuntime) applyTrend(list []map[string]any, at time.Time) {
	m := u.m
	if tv := u.shell.App.TrendView(list); tv != nil {
		if rowsAny, ok := tv["rows"].([]map[string]any); ok {
			m.trendGrid.SetAll(rowsAny)
		}
		m.trendNote = fmt.Sprint(tv["note"])
	}
	m.trendAt = at
	m.trendForce = false // force 只在「这一拍真的取了」之后清，别吞掉点击
	// 走势表也一样：没选中就自动选第一个概念（旧口 app.js:1272），
	// 否则这页右侧的分时/日K 要等用户点一下才出东西。
	if g := m.gridOf("trend"); g.SelKey() == "" {
		if rows := g.Rows(); len(rows) > 0 {
			if k := g.KeyOf(rows[0]); k != "" {
				g.Select(k)
				m.needCharts = true
				m.selKey = ""
			}
		}
	}
}

// requestRefresh 踢取数泵立刻跑一拍（F5 / 以后要加的「立即刷新」都走这里）。
// 非阻塞投递：已经排了一次就不排第二次。标志位走 channel，不用布尔 ——
// UI 线程写布尔、worker 读布尔就是又一次数据竞争（这个包已经栽过一次）。
func (u *uiRuntime) requestRefresh() {
	select {
	case u.force <- struct{}{}:
	default:
	}
}

// 页签名与顺序**照旧界面**（index.html:44-52：rows→promo→heat→trend→phase→ident→temp→events→logs）。
// 换 UI 不许顺手改标签：现场认的是这几个字，而且截图 A/B 要能逐页对上。
// 例外：2026-12-02 用户明确要求「概念100日走势」改名「板块走势」——那一页不再只有概念，
// 而是概念/风格/行业三类板块按涨幅排在一起。改名只动**显示文字**：`data-tab="trend"`、
// 表名 `trend`、CSV 名 `zt_trend*.csv`、`--ui-tab` 的匹配方式都不动（旧标签仍会在
// 页签表里消失，这条由 TestTabLabelsAreThePublishedOnes 钉住）。
const (
	tabRow    = "涨停列表"
	tabPromo  = "晋级率曲线"
	tabHot    = "板块热度"
	tabTrend  = "板块走势"
	tabPhase  = "周期相位"
	tabIdent  = "辨识度·信号"
	tabTemp   = "情绪温度"
	tabEvents = "事件流"
	tabLog    = "日志"

	cycleDays = 20
	trendDays = 100

	cycleTTL = 60 * time.Second
	hotTTL   = 20 * time.Second // 与旧口 STATS_EVERY 一致（前端功能清单 §4）
	trendTTL = 60 * time.Second
	// promoTTL：晋级率摘要+曲线的取数节拍。绑定读的是引擎每轮**发布好的快照**
	// （不联网、不打站点），所以这一档只管界面多久看一次；2 秒 = 盘中曲线跟着分钟走。
	promoTTL  = 2 * time.Second
	logKeep   = 5000 // 模型环形上限（旧口 MAX_LOG=5000；画出来只画尾部若干行）
	eventKeep = 5000
)

// lastTabName 退出日志里的页签名：越界或没落页签就写「未定」，日志本身绝不能 panic。
func lastTabName(m *Model) string {
	if m == nil || m.tab < 0 || m.tab >= len(m.tabsOn) {
		return "未定"
	}
	return m.tabsOn[m.tab]
}

// tabs 页签顺序。
func tabs() []string {
	return []string{tabRow, tabPromo, tabHot, tabTrend, tabPhase, tabIdent, tabTemp, tabEvents, tabLog}
}
