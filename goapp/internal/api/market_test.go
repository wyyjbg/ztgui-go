package api

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"dingpan/internal/engine"
	"dingpan/internal/push"
	"dingpan/internal/tdx"
)

func TestQuoteAlertTransitions(t *testing.T) {
	e := engine.New(engine.DefaultOptions())
	q := &engine.Quote{Code: "000001", Name: "测试", PrevClose: 10, Open: 10.5, High: 11, LimitUp: 11, Qtime: "09:34:00"}
	for _, price := range []float64{11, 11, 10.9, 10.9, 11, 11} {
		q.Price = price
		q.Bid[0] = engine.PriceVol{P: price, V: 500}
		e.RoundQuote(q, 0, false, "")
	}
	var kinds []string
	for _, ev := range e.Events {
		kinds = append(kinds, ev.Event)
	}
	if !slices.Equal(kinds, []string{"首次封板", "涨停打开", "回封"}) {
		t.Fatalf("封板跃迁 %v", kinds)
	}
	rows := NewApp(nil, nil).EventRows([]map[string]any{eventFields(e.Events[2])})
	if rows[0]["event"] != "回封" || rows[0]["code"] != q.Code || rows[0]["time"] != q.Qtime || rows[0]["__k"] == nil {
		t.Fatal(rows)
	}
}

func TestMarketIsolationAndVersion(t *testing.T) {
	eng := engine.New(engine.DefaultOptions())
	r := &engine.Row{Code: "000001", Price: 11, Segs: []engine.LimitSeg{{N: 4}}, BarsInfo: &engine.LianbanInfo{Boards: []int{1, 2}}}
	eng.State[r.Code] = r
	eng.Events = []engine.Event{{Event: "回封"}}
	s := &EngineSource{eng: eng}
	a := NewApp(nil, s)
	rows := []*engine.Row{r}
	s.publishMarket(eng, rows)
	st, first, v := MarketSince(a, 0)
	if st["rows"] != 1 || len(first) != 1 || v == 0 {
		t.Fatal(st, v)
	}
	s.publishMarket(eng, rows)
	if _, same, v2 := MarketSince(a, v); same != nil || v2 != v {
		t.Fatal("重复版本仍在发全表")
	}
	first[0]["_segs"].([]engine.LimitSeg)[0].N = 5
	s.RowsTyped()[0].BarsInfo.Boards[0] = 8
	s.Events(1)[0].Event = "x"
	s.StateCodes()[0] = "x"
	r.Price = 12
	r.Segs[0].N = 6
	r.BarsInfo.Boards[0] = 9
	eng.Events[0].Event = "x"
	old := s.RowsTyped()[0]
	if old.Price != 11 || old.Segs[0].N != 4 || old.BarsInfo.Boards[0] != 1 || s.Events(1)[0].Event != "回封" || s.StateCodes()[0] != r.Code {
		t.Fatal("发布后的数据被改写")
	}
	s.publishMarket(eng, rows)
	_, next, v2 := MarketSince(a, v)
	if v2 <= v || next[0]["price"] != 12.0 {
		t.Fatal("版本没有推进", next)
	}
	s.publishMarket(eng, nil)
	if _, empty, v3 := MarketSince(a, v2); empty == nil || len(empty) != 0 || v3 <= v2 {
		t.Fatal("空行情未清屏")
	}
}

func TestMarketConcurrentCharts(t *testing.T) {
	s, _, _ := indexChartHarness(t, indexChartFakeNow("10:00"))

	e := s.eng
	r := &engine.Row{Code: "000001", Segs: []engine.LimitSeg{{N: 1}}}
	e.State[r.Code] = r
	rows := []*engine.Row{r}
	s.publishMarket(e, rows)
	a := NewApp(nil, s)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for range 60 {
				status, got, _ := MarketSince(a, 0)
				if n := status["rounds"].(int); got[0]["price"] != float64(n) || status["events"] != n {
					t.Errorf("行情与状态来自不同轮次 %v %v", got, status)
					return
				}
				_ = s.RowsTyped()
				_ = s.Events(0)
				_ = s.StateCodes()
				_ = s.ChartDay(0, r.Code, 30)
				_ = s.ChartMinute(0, r.Code, 20261113)
			}
		})
	}
	for i := range 120 {
		r.Price = float64(i + 1)
		r.Segs[0].N = i
		e.Events = append(e.Events, engine.Event{Code: r.Code})
		s.installMarket(e, rows, map[string]any{"rows": 1})
	}
	wg.Wait()
	if s.chart == e || s.chart == nil {
		t.Fatal("图表与行情共享可写缓存")
	}
}

func TestAppStopAndShutdown(t *testing.T) {
	h := push.NewHub(128)
	src := &FixtureSource{cfg: Config{Emit: h.EmitFunc()}, interval: time.Hour, mode: "off"}
	a := NewApp(h, src)
	for range 2 {
		if err := a.StartScan(); err != "" {
			t.Fatal(err)
		}
		a.StopScan()
	}
	ctx := context.Background()
	a.Shutdown(ctx)
	a.Shutdown(ctx)
	if a.StartScan() == "" {
		t.Fatal("退出后又启动了扫描")
	}
}

func TestMarketChartResetDuringLoad(t *testing.T) {
	now := indexChartFakeNow("10:00")
	s, f, _ := indexChartHarness(t, now)
	t.Cleanup(ResetChartDayIndexCache)
	entered, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	f.series = func(_ int, _ string, n int) []tdx.Bar {
		if f.calls == 1 {
			close(entered)
			<-resume
		}
		return tailSeries(now, n)
	}
	go func() { defer close(done); s.ChartDay(1, "880001", 45) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(resume)
		t.Fatal("图表请求未发出")
	}
	ResetChartDayIndexCache()
	close(resume)
	<-done
	s.ChartDay(1, "880001", 45)
	if f.calls != 2 {
		t.Fatal("重置之前的请求污染了新缓存")
	}
}

func TestMarketDeltaCannotMutateSnapshot(t *testing.T) {
	e := engine.New(engine.DefaultOptions())
	h := push.NewHub(10)
	s := &EngineSource{eng: e, cfg: Config{Emit: h.EmitFunc()}, sig: map[string]string{}}
	snap := s.publishMarket(e, []*engine.Row{{Code: "000001", Price: 11}})
	sub := h.Subscribe(1)
	defer sub.Close()
	s.pushDelta(snap.typed)
	ev := <-sub.C()
	ev.Payload.(map[string]any)["upsert"].([]*engine.Row)[0].Price = 20
	if s.RowsTyped()[0].Price != 11 {
		t.Fatal("推送订阅者改写快照")
	}
}
