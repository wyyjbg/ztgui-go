package uiapp

import (
	"context"
	"fmt"
	"log"
	"reflect"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"dingpan/internal/api"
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
	viewContext atomic.Pointer[ui.Context]
	cellsBuilt  int
	m           *Model
	shell       *Shell
	win         *mygo.Window

	// 事件累计（worker 收 → Update 里并进 Model）：**两个 goroutine 都碰，必须上锁**（pendMu）
	pendMu        sync.Mutex
	pendingLogs   []logLine
	pendingEvents []map[string]any

	mounts  int
	startAt time.Time

	footLeft    string // 页脚左段：首帧前「未连接」，首帧后「窗口就绪」（旧口 §2.4）
	ctx         context.Context
	cancel      context.CancelFunc
	workers     sync.WaitGroup
	charts      chan roundPlan
	latestChart atomic.Uint64
	force       chan struct{} // 踢取数泵立刻跑一拍（容量 1，非阻塞投递）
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
	u.ctx, u.cancel = context.WithCancel(context.Background())
	u.charts = make(chan roundPlan, 1)
	defer u.shutdown()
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
		u.startPump()
		if s.StartScan {
			u.workers.Go(func() {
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
				u.requestRefresh()
			})
		}
	})
	if e := mygo.App.Run(); e != nil {
		log.Printf("mygo.App.Run 返回错误：%v", e)
		// **退出要留一行**（不管是不是错误）：现场两次「窗口没了」，日志里连
		// 「是用户关的还是进程没了」都分不开（GUI 版没有控制台，Go 的 fatal error 只能写到
		// 看不见的 stderr，比如并发写 map 那种不可 recover 的崩法）。有这一行，缺这一行就是外力结束。
		log.Printf("界面已退出：开机至今 %s，视图挂载=%d，最后页签=%s",
			time.Since(u.startAt).Round(time.Second), u.mounts, lastTabName(u.m))
		return e
	}
	log.Printf("界面已退出：开机至今 %s，视图挂载=%d，最后页签=%s",
		time.Since(u.startAt).Round(time.Second), u.mounts, lastTabName(u.m))
	return nil
}

func (u *uiRuntime) shutdown() {
	u.cancel()
	done := make(chan struct{})
	go func() {
		u.shell.App.Shutdown(context.Background())
		u.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		log.Print("关闭超时，仍有后台请求未结束")
	}
}

// 订阅必须先于 StartScan，避免丢掉启动阶段的首次告警。
func (u *uiRuntime) startPump() {
	sub := u.shell.Hub.Subscribe(8192)
	u.workers.Go(func() {
		defer sub.Close()
		for {
			select {
			case <-u.ctx.Done():
				return
			case ev := <-sub.C():
				u.receive(ev)
			}
		}
	})
	u.workers.Go(u.chartWorker)
	u.workers.Go(func() {
		ticker := time.NewTicker(u.shell.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-u.ctx.Done():
				return
			case <-ticker.C:
			case <-u.force:
			}
			if u.ctx.Err() != nil {
				return
			}
			u.fetchRound()
		}
	})
}

func (u *uiRuntime) receive(ev push.Event) {
	m, ok := ev.Payload.(map[string]any)
	if !ok {
		return
	}
	switch ev.Name {
	case "log:line":
		u.appendLog(logLine{fmt.Sprint(m["ts"]), fmt.Sprint(m["level"]), fmt.Sprint(m["text"])})
	case "alert:seal":
		u.appendEvent(m)
	}
}

// 取数计划和结果提交都在 UI 线程执行。挂载后用 Post，只唤醒订阅了变更的区域。
func (u *uiRuntime) onUI(fn func() bool) {
	if u.ctx.Err() != nil {
		return
	}
	// 等待计划生成后再发起请求，窗口销毁时取消等待。
	done := make(chan struct{})
	var post func(func())
	if c := u.viewContext.Load(); c != nil {
		post = c.Post
	} else {
		post = u.win.Update
	}
	post(func() {
		defer close(done)
		if u.ctx.Err() == nil && fn() {
			u.m.changed.footer.Notify()
		}
	})
	select {
	case <-done:
	case <-u.ctx.Done():
	}
}

func (u *uiRuntime) fetchRound() {
	now := time.Now()
	var version uint64
	var p roundPlan
	u.onUI(func() bool {
		m := u.m
		version = m.marketVersion
		p = m.buildPlan(now)
		if p.chartKind != "" {
			u.queueChart(p)
		}
		if p.trend {
			p.trend = atomic.CompareAndSwapInt32(&u.trendBusy, 0, 1)
			m.trendForce = !p.trend
		}
		return false
	})
	if u.ctx.Err() != nil {
		return
	}
	app := u.shell.App
	if p.cycle && atomic.CompareAndSwapInt32(&u.cycleBusy, 0, 1) {
		u.workers.Go(func() {
			defer atomic.StoreInt32(&u.cycleBusy, 0)
			if p.previewAvg {
				if avg := api.NativeAverage(app); len(avg) > 0 {
					u.onUI(func() bool {
						if u.m.cycle != nil {
							return false
						}
						u.m.cycle = map[string]any{"avg": avg}
						u.m.changed.cycle.Notify()
						return lastTabName(u.m) == tabTemp
					})
				}
			}
			snap := api.NativeCycle(app, p.cycleDays)
			u.onUI(func() bool {
				m := u.m
				m.cycleTriedAt = time.Now()
				if snap == nil || reflect.DeepEqual(snap, m.cycle) {
					return false
				}
				m.applyCycle(snap, m.cycleTriedAt)
				m.bits = u.presentBits(m.status, m.grid.Visible())
				m.changed.header.Notify()
				return true
			})
		})
	}
	if p.trend {
		u.workers.Go(func() {
			list := app.BlockTrend(p.trendDays, p.trendSrc, p.trendOnline)
			u.onUI(func() bool {
				atomic.StoreInt32(&u.trendBusy, 0)
				if p.trendSeq != u.m.trendSeq || u.m.trendForce {
					u.requestRefresh()
					return false
				}
				u.m.trendTriedAt = time.Now()
				if len(list) == 0 && p.trendOnline {
					// 空响应不能锁死热度指纹。下个周期即使榜单没变也要重试。
					u.m.trendGate.Set = false
					u.m.trendGate.CheckAt = u.m.trendTriedAt
					if u.m.trendGrid.Visible() > 0 {
						u.m.trendNote = "本次未取到板块走势，保留上次结果，稍后重试"
						u.m.changed.trend.Notify()
						return lastTabName(u.m) == tabTrend
					}
				}
				if list == nil {
					return false
				}
				u.applyTrend(list, u.m.trendTriedAt)
				return lastTabName(u.m) == tabTrend
			})
		})
	}
	status, rows, next := api.MarketSince(app, version)
	var promo map[string]any
	var curve []map[string]any
	if p.promo {
		promo = app.Promotion()
		if pc := app.PromoCurve(); pc != nil {
			curve = anyMaps(pc["points"])
		}
	}
	hot := make(map[string][]map[string]any, len(p.hotKinds))
	for _, kind := range p.hotKinds {
		if list := app.HotBlocks(kind); list != nil {
			hot[kind] = list
		}
	}
	u.onUI(func() bool {
		m := u.m
		dirty := u.applyMarket(status, rows, next)
		if promo != nil {
			tx := u.presentPromoText(promo, curve)
			if !reflect.DeepEqual(m.promoTx, tx) || !reflect.DeepEqual(m.promo, promo) || !reflect.DeepEqual(m.curve, curve) {
				m.promo, m.curve, m.promoTx = promo, curve, tx
				m.changed.promo.Notify()
				dirty = dirty || lastTabName(m) == tabRow || lastTabName(m) == tabPromo
			}
		}
		for kind, list := range hot {
			if !reflect.DeepEqual(m.hotByKind[kind], list) {
				m.hotByKind[kind] = list
				if kind == m.hotKind {
					m.hotGrid.SetAll(list)
					m.syncList("hot")
					dirty = dirty || lastTabName(m) == tabHot
				}
			}
			if kind == m.hotKind {
				m.hotAt, m.hotKindFetched = now, kind
				m.changed.hot.Notify()
			}
		}
		logs, events := u.takePending()
		if len(logs) > 0 {
			m.logs = append(m.logs, logs...)
			if over := len(m.logs) - logKeep; over > 0 {
				m.logs = m.logs[over:]
				m.logOffset += over
			}
			m.changed.logs.Notify()
			dirty = true
		}
		if len(events) > 0 {
			m.events = append(m.events, events...)
			if over := len(m.events) - eventKeep; over > 0 {
				m.events = m.events[over:]
			}
			m.eventsGrid.SetAll(app.EventRows(m.events))
			m.syncList("event")
			dirty = true
		}
		if dirty {
			m.lastFetch = now
		}
		return dirty
	})
}

func (u *uiRuntime) applyMarket(status map[string]any, rows []map[string]any, next uint64) bool {
	m := u.m
	oldIncomplete := m.status["cand_ok"] == false
	oldCount := m.grid.Visible()
	oldTarget := m.target
	dirty := !reflect.DeepEqual(status, m.status)
	m.status = status
	if rows != nil && (next != 0 || !reflect.DeepEqual(rows, m.raw)) {
		m.raw, m.marketVersion = rows, next
		m.rebuildRows()
		dirty = true
	}
	if dirty {
		bits := u.presentBits(status, m.grid.Visible())
		if !reflect.DeepEqual(bits, m.bits) {
			m.bits = bits
			m.changed.header.Notify()
		}
		m.syncChartTarget()
		if m.needCharts {
			u.requestRefresh()
		}
	}
	return dirty && (lastTabName(m) == tabRow || oldTarget != m.target || oldIncomplete != (status["cand_ok"] == false) || oldCount != m.grid.Visible())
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

func (u *uiRuntime) applyTrend(list []map[string]any, at time.Time) {
	m := u.m
	if tv := u.shell.App.TrendView(list); tv != nil {
		if rows, ok := tv["rows"].([]map[string]any); ok {
			m.trendGrid.SetAll(rows)
		}
		m.trendNote = fmt.Sprint(tv["note"])
	}
	m.trendAt = at
	m.changed.trend.Notify()
	g := m.trendGrid
	if g.Selected() == nil {
		g.Select("")
		if rows := g.Rows(); len(rows) > 0 {
			g.Select(g.KeyOf(rows[0]))
		}
	}
	m.syncList("trend")
	if m.syncChartTarget() {
		u.requestRefresh()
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
	logKeep   = 5000 // 虚拟列表保留上限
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
