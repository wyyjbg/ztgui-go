package api

import (
	"context"
	"log"
	"strconv"
	"sync"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"dingpan/internal/push"
)

// emitUI 把事件送到前端。单独留一个变量缝：Wails 的 runtime.EventsEmit **只认**
// 生命周期钩子里给的那个 ctx，单测里传别的会直接把测试进程终止（log.Fatal 级别）。
var emitUI = func(ctx context.Context, name string, payload map[string]any) {
	wailsruntime.EventsEmit(ctx, name, payload)
}

// App 是暴露给前端的唯一对象：window.go.api.App.*
type App struct {
	ctx      context.Context
	hub      *push.Hub
	src      Source
	canc     context.CancelFunc
	logs     []map[string]any
	logMu    sync.Mutex
	bridgeWg sync.WaitGroup
	startMu  sync.Mutex
	// stopCh 是给桥接 goroutine 用的**显式**停止信号。不能只等 ctx.Done()：
	// Wails 调 OnShutdown 时并不会取消 a.ctx，只等它就死锁（窗口关了、进程还挂着）。
	stopCh   chan struct{}
	stopOnce sync.Once
}

// NewApp 构造。src 为 nil 时用 StubSource（P0 冒烟）。
func NewApp(hub *push.Hub, src Source) *App {
	if hub == nil {
		hub = push.NewHub(4096)
	}
	a := &App{hub: hub, stopCh: make(chan struct{})}
	if src == nil {
		src = NewStubSource(Config{Mode: "full", Emit: hub.EmitFunc()})
	}
	a.src = src
	return a
}

// Startup Wails 生命周期。
func (a *App) Startup(ctx context.Context) {
	a.ctx = ctx
	if a.stopCh == nil {
		a.stopCh = make(chan struct{})
	}
	sub := a.hub.Subscribe(1024)
	a.bridgeWg.Add(1)
	go func() {
		defer a.bridgeWg.Done()
		defer sub.Close()
		// 桥接挂了不能把整个进程带走（EventsEmit 在极端情况下会 panic）。
		defer func() {
			if r := recover(); r != nil {
				log.Printf("api: 推送桥接 panic：%v", r)
			}
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case <-a.stopCh:
				return
			case ev := <-sub.C():
				emitUI(ctx, ev.Name, map[string]any{
					"seq": ev.Seq, "ts": ev.TS, "name": ev.Name, "payload": ev.Payload,
				})
			}
		}
	}()
	// 日志也进 hub，前端日志页统一收
	a.hub.Emit("log:line", map[string]any{"ts": nowHMS(), "level": "info", "text": "Go 服务已启动（Wails）"})
}

// Shutdown Wails 生命周期。
func (a *App) Shutdown(ctx context.Context) {
	// 顺序很重要：先给桥接 goroutine 显式停止信号，再停取数，最后**带超时**地等。
	// 只等 ctx.Done() 会死锁（Wails 不会在 OnShutdown 前取消 a.ctx），
	// 结果是窗口关了但进程不退，下次启动被单实例锁挡住。
	a.stopOnce.Do(func() {
		if a.stopCh != nil {
			close(a.stopCh)
		}
		a.startMu.Lock()
		defer a.startMu.Unlock()
		if a.canc != nil {
			a.canc()
			a.canc = nil
		}
		a.src.Stop()
		if c, ok := a.src.(interface{ closeSource() }); ok {
			c.closeSource()
		}
	})
	if !waitTimeout(&a.bridgeWg, 3*time.Second) {
		log.Printf("api: 推送桥接未在 3s 内退出，继续关闭窗口")
	}
}

// waitTimeout 等 wg 结束；超时返回 false。
func waitTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// StartScan 启动取数循环。返回空串表示成功。
func (a *App) StartScan() string {
	a.startMu.Lock()
	defer a.startMu.Unlock()
	select {
	case <-a.stopCh:
		return "程序已退出"
	default:
	}
	if a.canc != nil {
		return ""
	}
	ctx, canc := context.WithCancel(context.Background())
	a.canc = canc
	if err := a.src.Start(ctx); err != nil {
		canc()
		a.canc = nil
		return err.Error()
	}
	a.hub.Emit("status", a.src.Status())
	return ""
}

// StopScan 停止取数循环。
func (a *App) StopScan() {
	a.startMu.Lock()
	if a.canc != nil {
		a.canc()
		a.canc = nil
	}
	a.src.Stop()
	a.startMu.Unlock()
	a.hub.Emit("status", a.src.Status())
}

// SetMode 切换取数模式：full / zt / off。
func (a *App) SetMode(mode string) {
	a.src.SetMode(mode)
	a.hub.Emit("status", a.src.Status())
}

// Status 最近状态。
func (a *App) Status() map[string]any { return a.src.Status() }

// Rows 当前全部输出行。
func (a *App) Rows() []map[string]any { return a.src.Rows() }

// TopMovers 本轮涨幅榜前 n 只（休市时用来验证链路）。
func (a *App) TopMovers(n int) []map[string]any {
	if ss, ok := a.src.(*StubSource); ok {
		return ss.TopMovers(n)
	}
	return nil
}

// Pull 长轮询兜底通道：返回 cursor 之后的事件。
// 前端在 window.runtime 不可用时用它，语义与事件推送完全一致。
func (a *App) Pull(cursor uint64, waitMs int) map[string]any {
	wait := time.Duration(waitMs) * time.Millisecond
	if wait <= 0 {
		wait = 900 * time.Millisecond
	}
	if wait > 3*time.Second {
		wait = 3 * time.Second
	}
	cur, evs, gap := a.hub.Wait(cursor, 400, wait)
	out := map[string]any{"cursor": cur, "gap": gap, "events": evs}
	return out
}

// Logs 最近 n 条日志。
func (a *App) Logs(n int) []map[string]any {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	if n <= 0 || n > len(a.logs) {
		n = len(a.logs)
	}
	return append([]map[string]any(nil), a.logs[len(a.logs)-n:]...)
}

// ChartMinute 某天分时（前端按需拉，TTL 5 秒）。
func (a *App) ChartMinute(market int, code string, date int) map[string]any {
	return a.src.ChartMinute(market, code, date)
}

// ChartDay 日K（前端按需拉，TTL 30 秒）。
func (a *App) ChartDay(market int, code string, count int) map[string]any {
	return a.src.ChartDay(market, code, count)
}

// CycleSnapshot 板块情绪周期快照（引擎接入前返回错误提示）。
func (a *App) CycleSnapshot(days int, minStrength float64) map[string]any {
	if cs, ok := a.src.(CycleProvider); ok {
		return cs.CycleSnapshot(days, minStrength)
	}
	return map[string]any{"error": "周期引擎还没接入（internal/engine）", "rows": []any{}, "obs": []any{},
		"identity": map[string]any{}, "temp": []any{}, "avg": []any{}}
}

// CycleExplain 单概念逐日相位与证据（调阈值用）。
func (a *App) CycleExplain(concept string, days int) map[string]any {
	if cs, ok := a.src.(CycleProvider); ok {
		return cs.CycleExplain(concept, days)
	}
	return map[string]any{"error": "周期引擎还没接入（internal/engine）"}
}

// CycleThresholds 当前周期参数（前端阈值面板直接读这个）。
func (a *App) CycleThresholds() map[string]any {
	if cs, ok := a.src.(CycleProvider); ok {
		return cs.CycleThresholds()
	}
	return map[string]any{}
}

// SetCycleThreshold 改一个周期参数（下一轮生效）。
func (a *App) SetCycleThreshold(key string, value float64) string {
	if cs, ok := a.src.(CycleProvider); ok {
		cs.SetCycleThreshold(key, value)
		a.hub.Emit("log:line", map[string]any{"ts": nowHMS(), "level": "warn",
			"text": "周期参数 " + key + " = " + itoa64(value)})
		return ""
	}
	return "周期引擎还没接入"
}

// CycleProvider 引擎接入后要满足的接口。
type CycleProvider interface {
	CycleSnapshot(days int, minStrength float64) map[string]any
	CycleExplain(concept string, days int) map[string]any
	CycleThresholds() map[string]any
	SetCycleThreshold(key string, value float64)
}

// 晋级率：只用 `Promotion()` / `PromoCurve()`（promo_wire.go，字段照 Python 的
// promotion_stats / promo_curve_points）。以前那个 `Promo(days)` 多日 r1/r2/r3 序列是 Go 侧
// 自创口径（Python 没有这个页），2026-11-16 按「界面与逻辑严格照 Python」的要求删掉。

// Log 供 Go 侧写日志（也广播给前端）。err/warn/diag 额外落到 ztgui.log，
// 这样前端出问题时不用盯屏幕——`run_gui_go.bat log` 就能看到。
func (a *App) Log(level, text string) {
	switch level {
	case "err", "warn", "diag":
		log.Printf("前端[%s] %s", level, text)
	}
	item := map[string]any{"ts": nowHMS(), "level": level, "text": text}
	a.logMu.Lock()
	a.logs = append(a.logs, item)
	if len(a.logs) > 5000 {
		a.logs = a.logs[len(a.logs)-5000:]
	}
	a.logMu.Unlock()
	a.hub.Emit("log:line", item)
}

// Hub 暴露事件总线（测试用）。
func (a *App) Hub() *push.Hub { return a.hub }

func nowHMS() string { return time.Now().Format("15:04:05") }

func itoa64(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}
