package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dingpan/internal/engine"
	"dingpan/internal/push"
	"dingpan/internal/tdx"
)

// TestHubPullContract 验证「推送 + Pull 兜底」两条通道给出的是同一份带序号事件，
// 且 App.Pull 的游标语义正确（前端靠它去重/续传）。
func TestHubPullContract(t *testing.T) {
	hub := push.NewHub(64)
	src := NewStubSource(Config{Mode: "off", Emit: hub.EmitFunc()})
	app := NewApp(hub, src)

	hub.Emit("status", map[string]any{"site": "x"})
	hub.Emit("rows:delta", map[string]any{"upsert": []any{1}})
	hub.Emit("rows:delta", map[string]any{"upsert": []any{2}})

	cur, evs, gap := hub.Since(0, 10)
	if gap || len(evs) != 3 || cur != 3 {
		t.Fatalf("Since(0) = (%d,%d,gap=%v)，希望 (3,3,false)", cur, len(evs), gap)
	}
	if evs[0].Name != "status" || evs[1].Seq != 2 {
		t.Fatalf("事件顺序/序号不对：%+v", evs)
	}
	// App.Pull 必须能续传
	res := app.Pull(1, 0)
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Cursor uint64 `json:"cursor"`
		Gap    bool   `json:"gap"`
		Events []struct {
			Seq  uint64 `json:"seq"`
			Name string `json:"name"`
		} `json:"events"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("Pull 返回结构不对：%v / %s", err, out)
	}
	if got.Cursor != 3 || len(got.Events) != 2 || got.Events[0].Seq != 2 {
		t.Fatalf("Pull(1) 续传不对：%s", out)
	}
}

// TestStubSourceDeltaFields 校验 P0 取数器输出的行字段名与 API.md §1 一致
// （前端和 Python 版都按这些名字对齐，改名就是 breaking change）。
func TestStubSourceDeltaFields(t *testing.T) {
	s := NewStubSource(Config{Mode: "off"})
	now := "09:31:00"
	q := tdx.Quote{Code: "000001", Market: 0, Price: 11, LastClose: 10, Bid1: 11, BidVol1: 1000}
	one := map[string]any{
		"code": q.Code, "name": "平安银行", "mkt": q.Market, "price": q.Price,
		"prev_close": q.LastClose, "chg_pct": 10.0, "limit_up": 11.0,
		"bid1": q.Bid1, "bid_vol1": q.BidVol1, "obs_time": now,
	}
	row := s.touch(q.Code, one, 11.0, now)
	if row == nil {
		t.Fatal("touch 应该产生一行")
	}
	for _, k := range []string{"code", "name", "status", "price", "prev_close", "chg_pct",
		"limit_up", "seal_amount", "obs_time", "first_touch", "first_seal", "last_seal",
		"open_times", "first_seal_src", "lianban", "style_blocks", "concept_blocks"} {
		if _, ok := row[k]; !ok {
			t.Errorf("行缺少字段 %s", k)
		}
	}
	if row["status"] != "sealed" {
		t.Errorf("status = %v，希望 sealed", row["status"])
	}
	if got := row["seal_amount"]; got != 11.0*1000*100.0 {
		t.Errorf("封单金额 = %v，希望 %v", got, 11.0*1000*100.0)
	}
	// 掉下来要变 fall，并记 last_open
	drop := s.drop(q.Code, map[string]any{"price": 10.5, "chg_pct": 5.0}, 11.0, "09:40:00")
	if drop == nil || drop["status"] != "fall" {
		t.Fatalf("炸板行不对：%+v", drop)
	}
	rows := s.Rows()
	if len(rows) != 1 || rows[0]["status"] != "fall" {
		t.Fatalf("Rows() = %+v", rows)
	}
}

// TestLimitRateAndPrice 是 api 层冒烟取数器的涨停价口径（与 engine 的规则一致：
// 创业板 20%、ST 5%、主板 10%，四舍五入到分）。engine 里已有严格对拍，这里是防止
// StubSource 的简化实现跑偏。
func TestLimitRateAndPrice(t *testing.T) {
	for _, c := range []struct {
		code, name string
		want       float64
	}{
		{"600519", "贵州茅台", 0.10}, {"300750", "宁德时代", 0.20}, {"688981", "中芯国际", 0.20},
		{"000010", "*ST美丽", 0.05},
	} {
		if r := LimitRate(c.code, c.name); r != c.want {
			t.Errorf("LimitRate(%s,%s) = %v，希望 %v", c.code, c.name, r, c.want)
		}
	}
	if p := LimitUpPrice(10.53, 0.10); p != 11.58 {
		t.Errorf("涨停价 10.53 → %v，希望 11.58", p)
	}
	if p := LimitUpPrice(0, 0.10); p != 0 {
		t.Errorf("昨收 0 应该给 0，得到 %v", p)
	}
}

// TestRowSigCoversOutput 保证「签名变了」能覆盖前端要显示的所有关键列：
// 漏一个字段，增量刷新就会显示旧值（Python 版 render() 踩过同类坑）。
func TestRowSigCoversOutput(t *testing.T) {
	mk := func() *engine.Row {
		r := &engine.Row{}
		r.Status = "sealed"
		r.Price = 10
		r.SealAmount = 100
		r.FirstSeal = "09:31:00"
		return r
	}
	a := mk()
	b := mk()
	if rowSig(a) != rowSig(b) {
		t.Fatal("同内容两行签名应该相同")
	}
	for _, mut := range []struct {
		name string
		f    func(*engine.Row)
	}{
		{"status", func(r *engine.Row) { r.Status = "fall" }},
		{"price", func(r *engine.Row) { r.Price = 10.01 }},
		{"seal_amount", func(r *engine.Row) { r.SealAmount = 101 }},
		{"first_seal", func(r *engine.Row) { r.FirstSeal = "09:32:00" }},
		{"last_seal", func(r *engine.Row) { r.LastSeal = "14:56:00" }},
		{"last_open", func(r *engine.Row) { r.LastOpen = "14:20:00" }},
		{"open_times", func(r *engine.Row) { r.OpenTimes = 2 }},
		{"lianban", func(r *engine.Row) { r.Lianban = 2 }},
		{"chg_pct", func(r *engine.Row) { r.ChgPct = 9.98 }},
		{"style_blocks", func(r *engine.Row) { r.StyleBlocks = "涨停板" }},
		{"concept_blocks", func(r *engine.Row) { r.ConceptBlocks = "人工智能" }},
		{"tick_opens", func(r *engine.Row) { r.TickOpens = 1 }},
		{"seal_minutes", func(r *engine.Row) { r.SealMinutes = 12 }},
		{"seal_segments", func(r *engine.Row) { r.SealSegments = "09:31-10:02" }},
		{"first_seal_src", func(r *engine.Row) { r.FirstSealSrc = "tick" }},
		{"open_times_src", func(r *engine.Row) { r.OpenTimesSrc = "tick" }},
		{"board_type", func(r *engine.Row) { r.BoardTypeV = "一字板" }},
	} {
		x, y := mk(), mk()
		mut.f(y)
		if rowSig(x) == rowSig(y) {
			t.Errorf("字段 %s 变化没有体现在行签名里 → 增量刷新会漏更新", mut.name)
		}
	}
}

// TestPushDeltaOnlyChanged 验证 rows:delta 只推变化的行（推送式刷新的核心承诺）。
func TestPushDeltaOnlyChanged(t *testing.T) {
	hub := push.NewHub(256)
	var deltas []map[string]any
	hub.Subscribe(0)
	emit := func(name string, payload any) {
		if name == "rows:delta" {
			if m, ok := payload.(map[string]any); ok {
				deltas = append(deltas, m)
			}
		}
	}
	s := &EngineSource{cfg: Config{Emit: emit}, sig: map[string]string{}, mode: "full"}
	mk := func(code string, amt float64) *engine.Row {
		r := &engine.Row{}
		r.Code = code
		r.Status = "sealed"
		r.SealAmount = amt
		r.FirstSeal = "09:31:00"
		return r
	}
	s.pushDelta([]*engine.Row{mk("000001", 100), mk("000002", 200)})
	if len(deltas) != 1 {
		t.Fatalf("应该有 1 条 rows:delta，得到 %d", len(deltas))
	}
	if up, ok := deltas[0]["upsert"].([]*engine.Row); !ok || len(up) != 2 {
		t.Fatalf("第一轮应该推 2 行，得到 %+v", deltas[0]["upsert"])
	}
	// 第二轮：完全相同 → 不再重推 upsert
	s.pushDelta([]*engine.Row{mk("000001", 100), mk("000002", 200)})
	last := deltas[len(deltas)-1]
	if _, ok := last["upsert"]; ok {
		t.Errorf("内容没变还重推 upsert：%+v", last["upsert"])
	}
	if ord, ok := last["order"].([]string); !ok || len(ord) != 2 {
		t.Errorf("order 应该在（供前端重排），得到 %+v", last["order"])
	}
	// 第三轮：只有一行变了
	s.pushDelta([]*engine.Row{mk("000001", 999), mk("000002", 200)})
	last = deltas[len(deltas)-1]
	up, ok := last["upsert"].([]*engine.Row)
	if !ok || len(up) != 1 || up[0].Code != "000001" {
		t.Fatalf("应该只推变化的 1 行，得到 %+v", last["upsert"])
	}
	// 第四轮：少了一行 → order 里不再包含它
	s.pushDelta([]*engine.Row{mk("000001", 999)})
	last = deltas[len(deltas)-1]
	if ord := last["order"].([]string); len(ord) != 1 {
		t.Fatalf("order 应该收缩到 1，得到 %+v", last["order"])
	}
	if _, ok := s.sig["000002"]; ok {
		t.Error("消失的行要从签名表里清掉，否则下次再出现会被当成未变化")
	}
}

// TestStubSmokeOffline 不联网：未连接时 ChartDay/ChartMinute 要给出结构正确的空结果，
// 而不是 panic（前端会在启动早期就调它们）。
func TestStubSmokeOffline(t *testing.T) {
	s := NewStubSource(Config{Mode: "off"})
	if got := s.ChartDay(1, "600519", 45); got["err"] == nil {
		t.Errorf("未连接时应该带 err 字段：%+v", got)
	} else if got["bars"] == nil {
		t.Errorf("bars 字段必须存在（前端直接取）：%+v", got)
	}
	if got := s.ChartMinute(1, "600519", 20261113); got["points"] == nil {
		t.Errorf("points 字段必须存在：%+v", got)
	}
	if rows := s.Rows(); rows == nil || len(rows) != 0 {
		t.Errorf("空状态 Rows() 应返回空切片：%+v", rows)
	}
	st := s.Status()
	if st["running"] != false {
		t.Errorf("未启动时 running 应为 false：%+v", st)
	}
	// Stop 幂等
	s.Stop()
	s.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Start(ctx); err != nil {
		t.Logf("Start（站点不可用时）返回：%v", err)
	}
	s.Stop()
}

// TestFindBaseIsNotNeededHere 只确认 Config 归一化不会把 BatchSize/Interval 留成 0。
func TestConfigDefaults(t *testing.T) {
	s := NewStubSource(Config{})
	if s.cfg.BatchSize != 80 || s.cfg.Interval != 2000 {
		t.Errorf("默认值不对：batch=%d interval=%d", s.cfg.BatchSize, s.cfg.Interval)
	}
	if s.Mode() != "full" {
		t.Errorf("默认模式应是 full，得到 %s", s.Mode())
	}
}

// TestEmitFuncNilSafe 数据源在 Emit 为 nil 时不能炸（单测/CLI 里常见）。
func TestEmitFuncNilSafe(t *testing.T) {
	s := NewStubSource(Config{Mode: "off"})
	s.emitLog("没有订阅者也不该 panic")
	s.setStatus(map[string]any{"a": 1})
	_ = s.Status()
	if !strings.Contains(s.siteName(), "-") {
		t.Errorf("未连接时 site 应为 '-'，得到 %s", s.siteName())
	}
	done := make(chan struct{})
	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		_ = ctx
		cancel()
		close(done)
	}()
	<-done
}

// TestShutdownNoDeadlock 钉死「窗口关了但进程不退」这个坑。
// Wails 调 OnShutdown 时**不会**取消 a.ctx；如果桥接 goroutine 只等 ctx.Done()，
// bridgeWg.Wait() 就永远返回不了 → 进程挂住 → 下次启动被单实例锁挡住（表现成"双击没反应"）。
func TestShutdownNoDeadlock(t *testing.T) {
	hub := push.NewHub(64)
	app := NewApp(hub, NewStubSource(Config{Mode: "off", Emit: hub.EmitFunc()}))
	old := emitUI
	emitUI = func(context.Context, string, map[string]any) {} // 单测里没有 Wails 运行时
	defer func() { emitUI = old }()
	ctx, canc := context.WithCancel(context.Background())
	defer canc()
	app.Startup(ctx) // 建桥接 goroutine
	hub.Emit("status", map[string]any{"site": "test"})
	time.Sleep(20 * time.Millisecond) // 让桥接真的转一圈

	done := make(chan struct{})
	t0 := time.Now()
	go func() {
		app.Shutdown(ctx)
		close(done)
	}()
	select {
	case <-done:
		if d := time.Since(t0); d > 1500*time.Millisecond {
			t.Fatalf("Shutdown 花了 %v：桥接没走 stopCh，只是被 3s 兜底超时救了（不该依赖兜底）", d.Round(time.Millisecond))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown 卡住：桥接 goroutine 没退出——必须靠 stopCh，别等 ctx")
	}
	app.Shutdown(ctx) // 二次调用不能再 panic（stopOnce 保护）
	if app.Pull(0, 0) == nil {
		t.Fatal("Shutdown 后 Pull 仍应可用（前端收尾请求）")
	}
}
