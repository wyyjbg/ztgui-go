package api

// FixtureSource —— **离线喂数据**的取数器：把 `--dump-rows` 导出的 JSON 原样拍给界面，
// 不连 7709、不读板块文件、不跑引擎。
//
// 为什么要它（2026-11-30，来自 MyGo 原型那一轮的反馈）：测「UI 自身成本」时本包**没有**
// 「喂 241 行但不联网」的入口 ——
//   - 用 `--stub` 会混进全市场扫描（首轮 25~29 秒、五档几百批），那不是 UI 的开销；
//   - 用 `--stub --mode off` 只剩空表地板，又不是真实行数。
// 于是换 UI 的对比（Wails vs MyGo）只能拿两个都不干净的数比。FixtureSource 补的就是这个口：
// 数据是**真引擎导出的 41 列 map**，走的是**同一套事件**（rows:full / rows:delta / status /
// log:line）与**同一套绑定**（App.Rows/Status/ChartDay/ViewCells…），前端与绑定层分不出真假。
//
// 它不参与任何口径：不改字段名、不格式化、不排序、不过滤 —— 只做「读 JSON → 按节拍拍出去」。

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"slices"
	"sync"
	"time"
)

// FixtureSource 实现 Source。
type FixtureSource struct {
	cfg      Config
	path     string
	interval time.Duration // 每轮间隔（--fixture-interval）
	jitter   int           // 每轮轻微扰动几行（--fixture-jitter，0=完全静态）

	workers sync.WaitGroup
	cancel  context.CancelFunc
	mu      sync.Mutex
	status  map[string]any
	rows    []map[string]any
	order   []string
	charts  map[string]any // 可选：{"minute":{…},"day":{"bars":[…]}}，让右侧两张图也有数据
	mode    string
	running bool
	round   uint64
	sig     map[string]string
}

// NewFixtureSource 读 JSON 并校验。支持两种形状：
//
//	{"status": {…}, "rows": [ {41 列…}, … ]}   ← --dump-rows 的原样输出（首选）
//	[ {41 列…}, … ]                            ← 只有行（手写夹具方便）
//
// 行里必须有 `code`，否则报错 —— 没有主键前端增量 diff 就无从谈起。
func NewFixtureSource(cfg Config, path string, intervalMS, jitter int) (*FixtureSource, error) {
	if path == "" {
		return nil, fmt.Errorf("--fixture-rows 没给文件")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读夹具 %s 失败：%w", path, err)
	}
	var rows []map[string]any
	status := map[string]any{}
	var charts map[string]any

	var wrapped struct {
		Status map[string]any   `json:"status"`
		Rows   []map[string]any `json:"rows"`
		Charts map[string]any   `json:"charts"`
	}
	if err := json.Unmarshal(b, &wrapped); err == nil && len(wrapped.Rows) > 0 {
		rows = wrapped.Rows
		if wrapped.Status != nil {
			status = wrapped.Status
		}
		charts = wrapped.Charts
	} else {
		if err := json.Unmarshal(b, &rows); err != nil {
			return nil, fmt.Errorf("夹具 %s 看不懂：既不是 {\"status\",\"rows\"} 也不是行数组：%w", path, err)
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("夹具 %s 里一行都没有", path)
	}
	order := make([]string, 0, len(rows))
	for i, r := range rows {
		code, _ := r["code"].(string)
		if code == "" {
			return nil, fmt.Errorf("夹具第 %d 行没有 code：没法做增量 diff", i+1)
		}
		order = append(order, code)
	}
	if cfg.Mode == "" {
		cfg.Mode = "full"
	}
	if intervalMS <= 0 {
		intervalMS = 2000
	}
	if jitter < 0 {
		jitter = 0
	}
	s := &FixtureSource{
		cfg:      cfg,
		path:     path,
		mode:     cfg.Mode,
		rows:     rows,
		order:    order,
		charts:   charts,
		status:   map[string]any{},
		interval: time.Duration(intervalMS) * time.Millisecond,
		jitter:   jitter,
		sig:      map[string]string{},
	}
	// 夹具自带的 status 字段照用（日期/站点/扫描耗时都是当时导出的），再补几个只有夹具才有的键
	for k, v := range status {
		s.status[k] = v
	}
	s.status["fixture"] = path
	s.status["fixture_rows"] = len(rows)
	s.status["fixture_jitter"] = jitter
	if _, ok := s.status["site"]; !ok {
		s.status["site"] = "fixture（离线）"
	}
	return s, nil
}

// Start 立刻推一轮全量，然后按 --fixture-interval 拍增量。
func (s *FixtureSource) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.running = true
	n := len(s.rows)
	jit := s.jitter
	s.mu.Unlock()
	s.logf("夹具取数：已装载 %s（%d 行；每 %v 一拍；扰动 %d 行/轮；不联网、不跑引擎）",
		s.path, n, s.interval, jit)
	s.emitStatus()
	s.push(true)
	if s.interval == 0 {
		return nil
	}
	s.workers.Go(func() {
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			s.mu.Lock()
			run := s.running
			mode := s.mode
			s.mu.Unlock()
			if !run {
				return
			}
			if mode != "off" {
				if s.jitter > 0 {
					s.perturb(s.jitter)
				}
				s.push(false)
			}
			s.mu.Lock()
			s.round++
			s.mu.Unlock()
			s.emitStatus()
			select {
			case <-t.C:
			case <-ctx.Done():
				return
			}
		}
	})
	return nil
}

// Stop 停拍。
func (s *FixtureSource) Stop() {
	s.mu.Lock()
	s.running = false
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.mu.Unlock()
	s.workers.Wait()
}

// SetMode 切模式：off = 连增量都不拍（只想看空转成本时用）。
func (s *FixtureSource) SetMode(mode string) {
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}

// Mode 当前模式。
func (s *FixtureSource) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// Rows 夹具里的全部行（顺序 = 导出时的顺序，即引擎当时的排名）。
func (s *FixtureSource) Rows() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]any, 0, len(s.rows))
	for _, r := range s.rows {
		out = append(out, r)
	}
	return out
}

// Status 状态：夹具自带 + 只有夹具才有的几键。
func (s *FixtureSource) Status() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{}
	for k, v := range s.status {
		out[k] = v
	}
	out["running"] = s.running
	out["mode"] = s.mode
	out["round"] = s.round
	out["rows"] = len(s.rows)
	return out
}

// ChartMinute / ChartDay：夹具里带 `charts` 就照给，没带就给 err（界面会显示「无数据」那句话）。
func (s *FixtureSource) ChartMinute(market int, code string, date int) map[string]any {
	return s.chart("minute")
}

func (s *FixtureSource) ChartDay(market int, code string, count int) map[string]any {
	return s.chart("day")
}

func (s *FixtureSource) chart(key string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.charts == nil {
		return map[string]any{"err": "夹具模式没有图表数据（要就在 JSON 里加 \"charts\"）"}
	}
	if m, ok := s.charts[key].(map[string]any); ok {
		return m
	}
	return map[string]any{"err": fmt.Sprintf("夹具里没有 charts.%s", key)}
}

// push 推一轮：首轮全量（rows:full），之后只推 order + 签名变了的行（rows:delta），
// 事件形状与 EngineSource 完全一致，所以前端的增量 diff / 保持选中 / 计数都不受影响。
//
// 首轮之后把签名**垫好**：不然下一条 delta 会把全部行再当「变了」重写一遍 —— 那样
// `--fixture-jitter 0`（完全静态）也测不出「零重写」这个基线，增量成本就被高估了。
func (s *FixtureSource) push(first bool) {
	if s.cfg.Emit == nil {
		return
	}
	now := time.Now().Format("15:04:05")
	s.mu.Lock()
	defer s.mu.Unlock()
	if first {
		for _, r := range s.rows {
			code, _ := r["code"].(string)
			s.sig[code] = fixtureSig(r)
		}
		s.cfg.Emit("rows:full", map[string]any{"ts": now, "rows": slices.Clone(s.rows)})
		return
	}
	var changed []map[string]any
	for _, r := range s.rows {
		code, _ := r["code"].(string)
		sig := fixtureSig(r)
		if s.sig[code] != sig {
			changed = append(changed, r)
			s.sig[code] = sig
		}
	}
	payload := map[string]any{"ts": now, "order": s.order}
	if len(changed) > 0 {
		payload["upsert"] = changed
	}
	s.cfg.Emit("rows:delta", payload)
}

// fixtureSig 与 EngineSource.rowSig 同族：决定「这行的单元格要不要重写」。
// 这里覆盖会被扰动的那几个字段就够（夹具不做真实状态机）。
func fixtureSig(r map[string]any) string {
	return fmt.Sprintf("%v|%v|%v|%v|%v", r["price"], r["chg_pct"], r["seal_amount"], r["status"], r["last_seal"])
}

// perturb 轻微改动几行的行情字段，让增量路径**真的有活干**：
// 只动 price/chg_pct/seal_amount 三个数（幅度 ≤0.6% / ≤10%），不碰状态与时间列，
// 所以界面看到的还是那份数据的「抖动」，不是另一天的行情。
func (s *FixtureSource) perturb(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.rows) == 0 {
		return
	}
	for i := 0; i < n; i++ {
		i := rand.Intn(len(s.rows))
		r := maps.Clone(s.rows[i])
		s.rows[i] = r
		if p, ok := r["price"].(float64); ok && p > 0 {
			delta := p * (rand.Float64()*0.012 - 0.006) // ±0.6%
			np := p + delta
			r["price"] = np
			if pc, ok2 := r["prev_close"].(float64); ok2 && pc > 0 {
				r["chg_pct"] = (np/pc - 1) * 100
			}
		}
		if a, ok := r["seal_amount"].(float64); ok && a > 0 {
			r["seal_amount"] = a * (1 + (rand.Float64()*0.2 - 0.1)) // ±10%
		}
	}
}

func (s *FixtureSource) emitStatus() {
	if s.cfg.Emit == nil {
		return
	}
	s.cfg.Emit("status", s.Status())
}

func (s *FixtureSource) logf(format string, a ...any) {
	if s.cfg.Emit == nil {
		return
	}
	s.cfg.Emit("log:line", map[string]any{
		"ts": time.Now().Format("15:04:05"), "level": "info", "text": fmt.Sprintf(format, a...),
	})
}
