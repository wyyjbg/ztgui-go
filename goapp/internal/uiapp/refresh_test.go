package uiapp

import (
	"context"
	"testing"
	"time"

	"dingpan/internal/api"
	"dingpan/internal/push"
)

func newRefreshRuntime() *uiRuntime {
	return &uiRuntime{m: newModel(nil, nil), force: make(chan struct{}, 1), charts: make(chan roundPlan, 1)}
}

func TestRefreshVersionFilterAndChartOrder(t *testing.T) {
	u := newRefreshRuntime()
	m := u.m
	status := map[string]any{"date": "20261113"}
	now := time.Now()
	if !u.applyMarket(status, fakeRows(3), 1) {
		t.Fatal("首帧未更新")
	}
	if u.applyMarket(status, nil, 1) {
		t.Fatal("相同版本仍重绘")
	}
	p := m.buildPlan(now)
	u.queueChart(p)
	first := <-u.charts
	if m.buildPlan(now).chartKind != "" {
		t.Fatal("重复请求")
	}
	minute, day := fixtureMinute(242, 14.3), fixtureBars(45)
	if !m.commitChart(first, minute, day, now) {
		t.Fatal("首个请求未落地")
	}
	m.minutePlot, m.dayPlot = prepareMinute(m.minute), prepareDay(m.kline)
	mp, dp := m.minutePlot, m.dayPlot
	if m.commitChart(first, minute, day, now) || m.minutePlot != mp || m.dayPlot != dp {
		t.Fatal("重复数据使缓存失效")
	}
	m.setFilter("000002")
	if m.minute != nil || m.kline != nil || m.minutePlot != nil || m.dayPlot != nil || m.grid.SelKey() != "000002" {
		t.Fatal("切股后旧图未清空")
	}
	u.queueChart(m.buildPlan(now))
	m.setFilter("000001")
	u.queueChart(m.buildPlan(now))
	current := <-u.charts
	if current.chartCode != "000001" || first.chartSeq == current.chartSeq {
		t.Fatal("连续切股未合并")
	}
	if m.commitChart(first, minute, day, now) || !m.chartPending || m.kline != nil {
		t.Fatal("过期请求覆盖新股")
	}
	if !m.commitChart(current, minute, day, now) {
		t.Fatal("新图未显示")
	}
	m.setFilter("不存在的股票")
	if m.grid.Visible() != 0 || m.grid.SelKey() != "" || m.sideInfoNow() != "" || m.kline != nil || m.minute != nil {
		t.Fatal("无匹配时残留旧数据")
	}
	m.setFilter("")
	if !u.applyMarket(status, []map[string]any{}, 2) || m.grid.Visible() != 0 {
		t.Fatal("空版本未清表")
	}
}

func TestRefreshTrendInputs(t *testing.T) {
	u := newRefreshRuntime()
	m := u.m
	m.setTabByName(tabTrend)
	now := time.Now()
	_ = m.buildPlan(now)
	for _, change := range []func(){func() { m.trendDays = 60 }, func() { m.trendSrc = "em" }, func() { m.trendOnline = false }} {
		prev := m.trendSeq
		change()
		u.updateTrendQuery(false)
		select {
		case <-u.force:
		default:
			t.Fatal("参数改变未唤醒取数")
		}
		p := m.buildPlan(now)
		if !p.trend || p.trendSeq <= prev || p.trendDays != m.trendDays || p.trendSrc != m.trendSrc || p.trendOnline != m.trendOnline {
			t.Fatal("未按最新参数刷新")
		}
		m.trendForce = false
		u.updateTrendQuery(false)
		if len(u.force) > 0 {
			t.Fatal("相同参数触发重复刷新")
		}
	}
}

func TestRefreshAlertStream(t *testing.T) {
	u := newRefreshRuntime()
	h := push.NewHub(32)
	u.receive(h.Emit("pool:meta", map[string]any{"rows": 5}))
	u.receive(h.Emit("alert:seal", map[string]any{"event": "回封", "code": "000001", "time": "10:01:02"}))
	u.receive(h.Emit("log:line", map[string]any{"text": "运行中"}))
	logs, events := u.takePending()
	if len(logs) != 1 || len(events) != 1 || events[0]["event"] != "回封" {
		t.Fatal(logs, events)
	}
}

type slowChartSource struct {
	api.Source
	entered chan string
	resume  chan struct{}
}

func (s *slowChartSource) ChartMinute(_ int, code string, _ int) map[string]any {
	s.entered <- code
	<-s.resume
	return nil
}

func TestRefreshSlowChartDoesNotBlockMarket(t *testing.T) {
	src := &slowChartSource{entered: make(chan string, 2), resume: make(chan struct{})}
	u := newRefreshRuntime()
	u.shell = &Shell{App: api.NewApp(nil, src)}
	u.ctx, u.cancel = context.WithCancel(context.Background())
	u.workers.Go(u.chartWorker)
	defer func() { u.cancel(); close(src.resume); u.workers.Wait() }()
	u.applyMarket(nil, fakeRows(3), 1)
	u.queueChart(u.m.buildPlan(time.Now()))
	select {
	case <-src.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("图表线程未启动")
	}
	if !u.applyMarket(nil, fakeRows(4), 2) || u.m.grid.Visible() != 4 {
		t.Fatal("主行情被图表阻塞")
	}
	for _, k := range []string{"000002", "000003"} {
		u.m.selectRow(k)
		u.queueChart(u.m.buildPlan(time.Now()))
	}
	src.resume <- struct{}{}
	select {
	case code := <-src.entered:
		if code != "000003" {
			t.Fatal("未跳过中间请求", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("图表队列阻塞")
	}
}

func TestRefreshLogVirtualRange(t *testing.T) {
	u := newRefreshRuntime()
	u.m.logs = fakeLogs(0, logKeep)
	tester := logPageTester(u)
	tester.Frame()
	tester.Frame()
	first, last := u.m.logList.Visible()
	if first < logKeep-100 || last-first > 100 {
		t.Fatalf("日志未按可见行构建 %d..%d", first, last)
	}
}

func TestRefreshHiddenMarketHeartbeat(t *testing.T) {
	u := newRefreshRuntime()
	u.applyMarket(map[string]any{"round": 1}, fakeRows(5), 1)
	u.m.setTabByName(tabLog)
	if u.applyMarket(map[string]any{"round": 2}, nil, 1) {
		t.Fatal("日志页被行情心跳重绘")
	}
	if u.m.status["round"] != 2 {
		t.Fatal("切回行情前状态未更新")
	}
}

func TestMinuteVisibleBeforeDayAndTransientFailures(t *testing.T) {
	for _, kind := range []string{"stock", "block"} {
		t.Run(kind, func(t *testing.T) {
			u := newRefreshRuntime()
			m := u.m
			m.raw = fakeRows(2)
			m.rebuildRows()
			if kind == "block" {
				m.setTabByName(tabTrend)
				m.trendGrid.SetAll([]map[string]any{{"key": "concept:人工智能", "name": "人工智能", "kind": "concept", "code": "880948"}})
				m.trendGrid.Select("concept:人工智能")
			}
			now := time.Now()
			u.queueChart(m.buildPlan(now))
			p := <-u.charts
			if p.chartKind != kind {
				t.Fatal(p)
			}
			minute, day := fixtureMinute(240, 13), fixtureBars(45)
			onlyMin := p
			onlyMin.chartDay = false
			if !m.applyChart(onlyMin, minute, nil, now, false) || !m.chartPending || m.minute == nil || m.kline != nil {
				t.Fatal("分时没有提前显示")
			}
			onlyDay := p
			onlyDay.chartMin = false
			if !m.commitChart(onlyDay, nil, day, now) || m.chartPending || m.kline == nil {
				t.Fatal("日K 没有独立落地")
			}
			if !m.commitChart(p, map[string]any{"err": "offline"}, nil, now) || !m.minuteStale || !m.dayStale || chartCount(m.minute["points"]) != 240 || chartCount(m.kline["bars"]) != 45 {
				t.Fatal("失败覆盖上次有效的图表")
			}
			if !m.commitChart(p, minute, day, now) || m.minuteStale || m.dayStale {
				t.Fatal("恢复后仍然提示旧数据")
			}
		})
	}
}
