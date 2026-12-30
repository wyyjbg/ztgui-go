package uiapp

import (
	"reflect"
	"time"

	"dingpan/internal/present"
)

type trendQuery struct {
	days   int
	source string
	online bool
}

func (m *Model) trendQuery() trendQuery { return trendQuery{m.trendDays, m.trendSrc, m.trendOnline} }

type chartTarget struct {
	table, date, code, kind, key, name string
	market                             int
	query                              trendQuery
}

func (m *Model) syncChartTarget() bool {
	var target chartTarget
	switch m.currentTable() {
	case "row":
		if r := m.grid.Selected(); r != nil {
			target = chartTarget{table: "row", code: present.Str(r["code"]), market: chartMarket(r)}
		}
	case "trend":
		if r := m.trendGrid.Selected(); r != nil {
			target = chartTarget{table: "trend", key: m.trendGrid.SelKey(), kind: present.Str(r["kind"]), name: present.Str(r["name"]), code: present.Str(r["code"]), query: m.trendQuery()}
		}
	}
	if target.table != "" {
		target.date = present.Str(m.status["date"])
	}
	if m.target == target {
		return false
	}
	m.target = target
	m.chartSeq++
	m.chartPending = false
	m.minute, m.kline = nil, nil
	m.minuteStale, m.dayStale = false, false
	m.minutePlot, m.dayPlot = nil, nil
	m.chartGate = present.ChartGate{}
	m.selKey, m.chartSkip = "", ""
	m.needCharts = target.table != ""
	m.changed.chart.Notify()
	m.changed.detail.Notify()
	return true
}

// 单个图表 worker，快速切换时仅保留最后一个等待中的请求。
// 序号也能区分 A → B → A，避免两次 A 的响应乱序。
func (u *uiRuntime) queueChart(p roundPlan) {
	m := u.m
	m.chartSeq++
	p.chartSeq = m.chartSeq
	m.chartPending = true
	u.latestChart.Store(p.chartSeq)
	select {
	case <-u.charts:
	default:
	}
	u.charts <- p
}

func (u *uiRuntime) chartWorker() {
	for {
		select {
		case <-u.ctx.Done():
			return
		case p := <-u.charts:
			if u.ctx.Err() != nil || p.chartSeq != u.latestChart.Load() {
				continue
			}
			app := u.shell.App
			var minute, day map[string]any
			if p.chartMin {
				if p.chartKind == "stock" {
					minute = app.ChartMinute(p.chartMkt, p.chartCode, 0)
				} else {
					minute = app.BlockMinute(p.chartBlock, 0, p.chartBlockKind)
				}
			}
			if u.ctx.Err() != nil || p.chartSeq != u.latestChart.Load() {
				continue
			}
			if p.chartDay && p.chartMin {
				// 日K 可能在等站点。已收到的分时可以先画，仍保持当前请求在途。
				part := p
				part.chartDay = false
				result := minute
				u.onUI(func() bool {
					return u.m.applyChart(part, result, nil, time.Now(), false)
				})
				p.chartMin = false
				minute = nil
			}
			if u.ctx.Err() != nil || p.chartSeq != u.latestChart.Load() {
				continue
			}
			if p.chartDay {
				if p.chartKind == "stock" {
					day = app.ChartDay(p.chartMkt, p.chartCode, p.chartBars)
				} else {
					day = app.ChartDay(present.MarketOf(p.chartIdx), p.chartIdx, p.chartBars)
				}
			}
			u.onUI(func() bool { return u.m.commitChart(p, minute, day, time.Now()) })
		}
	}
}

func (m *Model) commitChart(p roundPlan, minute, day map[string]any, at time.Time) bool {
	return m.applyChart(p, minute, day, at, true)
}

func (m *Model) applyChart(p roundPlan, minute, day map[string]any, at time.Time, complete bool) bool {
	m.syncChartTarget()
	if p.chartSeq != m.chartSeq {
		return false
	}
	m.chartPending = !complete
	m.markChartFetched(p, at)
	oldMin, oldDay := m.minuteStale, m.dayStale
	if p.chartMin {
		m.minuteStale = chartCount(m.minute["points"]) >= 2 && chartCount(minute["points"]) < 2
		if m.minuteStale {
			minute = nil
		}
	}
	if p.chartDay {
		m.dayStale = chartCount(m.kline["bars"]) > 0 && chartCount(day["bars"]) == 0
		if m.dayStale {
			day = nil
		}
	}
	changed := oldMin != m.minuteStale || oldDay != m.dayStale
	if minute != nil {
		minute = m.minuteWithPrev(minute, p.chartCode)
		if !reflect.DeepEqual(minute, m.minute) {
			m.minute, m.minutePlot = minute, nil
			changed = true
		}
	}
	if day != nil && !reflect.DeepEqual(day, m.kline) {
		m.kline, m.dayPlot = day, nil
		changed = true
	}
	if changed {
		m.changed.chart.Notify()
	}
	return changed
}

// 只缓存由行情决定的序列。坐标、十字线与文字仍按当帧布局生成。
type minutePlot struct {
	series     minuteSeries
	fracs, avg []float64
	guessed    int
}
type dayPlot struct {
	series          barSeries
	ma5, ma10, ma20 []float64
}

func prepareMinute(res map[string]any) *minutePlot {
	s := parseMinuteSeries(res)
	f, g := minuteFracsOf(s.T)
	return &minutePlot{s, f, vwapOf(s.P, s.V), g}
}
func prepareDay(res map[string]any) *dayPlot {
	s := parseBarSeries(res)
	return &dayPlot{s, maOf(s.C, 5), maOf(s.C, 10), maOf(s.C, 20)}
}

func chartCount(v any) int {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		return rv.Len()
	}
	return 0
}
