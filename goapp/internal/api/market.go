package api

import (
	"maps"
	"reflect"
	"slices"
	"sort"

	"dingpan/internal/engine"
)

// 只有扫描线程读取活动中的 Engine。发布后的对象及其嵌套切片均只读。
// 行版本只随内容或顺序变化，状态栏、事件和日K可独立更新。
type marketSnapshot struct {
	owner    *engine.Engine
	version  uint64
	typed    []*engine.Row
	events   []engine.Event
	codes    []string
	bars     map[string][]engine.Bar
	calendar []int
	stats    map[string]any
}

func cloneRow(r *engine.Row) *engine.Row {
	c := *r
	c.Segs = slices.Clone(r.Segs)
	if r.BarsInfo != nil {
		b := *r.BarsInfo
		b.Boards = slices.Clone(b.Boards)
		c.BarsInfo = &b
	}
	return &c
}

func eventFields(e engine.Event) map[string]any {
	return map[string]any{"time": e.Time, "code": e.Code, "name": e.Name, "event": e.Event,
		"price": e.Price, "seal_amount": e.SealAmount, "note": e.Note}
}

func (s *EngineSource) publishMarket(eng *engine.Engine, rows []*engine.Row) *marketSnapshot {
	return s.installMarket(eng, rows, nil)
}

// 先在锁外构造不可变数据，再一次性交换行情、轮次和状态。
func (s *EngineSource) installMarket(eng *engine.Engine, rows []*engine.Row, patch map[string]any) *marketSnapshot {
	s.mu.Lock()
	prev := s.market
	s.mu.Unlock()
	snap := &marketSnapshot{owner: eng, version: 1, events: slices.Clone(eng.Events),
		bars: make(map[string][]engine.Bar, len(rows)), calendar: eng.CachedCalendar(),
		stats: map[string]any{"tracked": len(eng.State), "events": len(eng.Events),
			"bars_fetched": eng.BarsFetched(), "tdx_dead": eng.TDXDead, "pool_dead": eng.DeadPoolDates()}}
	snap.codes = make([]string, 0, len(eng.State))
	for code := range eng.State {
		snap.codes = append(snap.codes, code)
	}
	sort.Strings(snap.codes)
	for _, r := range rows {
		snap.bars[r.Code] = eng.CachedBars(r.Code)
	}
	if prev != nil {
		snap.version = prev.version + 1
	}
	if prev != nil && prev.owner == eng && (len(prev.typed) == 0 && len(rows) == 0 || reflect.DeepEqual(prev.typed, rows)) {
		snap.typed, snap.version = prev.typed, prev.version
	} else {
		snap.typed = make([]*engine.Row, len(rows))
		for i, r := range rows {
			snap.typed[i] = cloneRow(r)
		}
	}
	s.mu.Lock()
	s.market = snap
	if patch != nil {
		s.advanceRoundLocked()
		patch["round"] = s.round
		if s.status == nil {
			s.status = map[string]any{}
		}
		delete(s.status, "err")
		maps.Copy(s.status, patch)
		patch = maps.Clone(s.status)
	}
	s.mu.Unlock()
	if patch != nil && s.cfg.Emit != nil {
		s.cfg.Emit("status", patch)
	}
	return snap
}

// 仅未启动的单线程调用方（离线测试、命令行）允许就地取初始值。
func (s *EngineSource) currentMarket() *marketSnapshot {
	s.mu.Lock()
	snap, eng, running := s.market, s.eng, s.running
	s.mu.Unlock()
	if snap == nil && eng != nil && !running {
		return s.publishMarket(eng, eng.RowsForOutput())
	}
	if snap == nil {
		return &marketSnapshot{}
	}
	return snap
}

func (snap *marketSnapshot) rows() []map[string]any {
	out := make([]map[string]any, len(snap.typed))
	for i, r := range snap.typed {
		out[i] = r.RowMap()
		if len(r.Segs) > 0 {
			out[i]["_segs"] = slices.Clone(r.Segs)
		}
	}
	return out
}

// MarketSince 仅供原生界面使用。nil 表示该版本仍有效，空切片表示应清空列表。
func MarketSince(a *App, version uint64) (map[string]any, []map[string]any, uint64) {
	s, ok := a.src.(*EngineSource)
	if !ok {
		rows := a.Rows()
		if rows == nil {
			rows = []map[string]any{}
		}
		return a.Status(), rows, 0
	}
	s.mu.Lock()
	snap := s.market
	status := s.statusLocked(snap)
	s.mu.Unlock()
	if snap == nil || version == snap.version {
		return status, nil, version
	}
	return status, snap.rows(), snap.version
}

func (s *EngineSource) Rows() []map[string]any { return s.currentMarket().rows() }
func (s *EngineSource) RowsTyped() []*engine.Row {
	rows := s.currentMarket().typed
	out := make([]*engine.Row, len(rows))
	for i, r := range rows {
		out[i] = cloneRow(r)
	}
	return out
}
func (s *EngineSource) StateCodes() []string { return slices.Clone(s.currentMarket().codes) }
func (s *EngineSource) Events(n int) []engine.Event {
	events := s.currentMarket().events
	if n > 0 && n < len(events) {
		events = events[len(events)-n:]
	}
	return slices.Clone(events)
}
func (s *EngineSource) statusLocked(snap *marketSnapshot) map[string]any {
	out := make(map[string]any, len(s.status)+10)
	maps.Copy(out, s.status)
	if snap != nil {
		maps.Copy(out, snap.stats)
		if dates, ok := out["pool_dead"].([]string); ok {
			out["pool_dead"] = slices.Clone(dates)
		}
		out["rows"] = len(snap.typed)
	}
	out["rounds"] = int(s.round)
	out["reconnect_light"] = s.lightTries
	out["reconnect_light_fails"] = s.lightFails
	out["reconnect_full"] = s.fullBoots
	return out
}
func (s *EngineSource) Status() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked(s.market)
}

// 调用方持有 chartMu。图表使用自己的分时和日K缓存，网络仍复用串行化的 TDXSource。
// 不能把扫描线程正在写入或落盘的 map 交给异步图表请求。
func (s *EngineSource) chartEngine() *engine.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	eng := s.eng
	if eng == nil {
		return nil
	}
	if s.chartOwner != eng || s.chart.Opts.Date != eng.Opts.Date {
		s.chartOwner = eng
		s.chart = engine.New(eng.Opts)
		s.chart.Now = eng.Now
	}
	s.chart.Src = eng.Src
	if eng.Src != nil {
		s.chart.Src = chartSource{Source: eng.Src, s: s}
	}
	if snap := s.market; snap != nil && snap.owner == eng && len(snap.calendar) > 0 {
		s.chart.Cal = snap.calendar
	}
	return s.chart
}
