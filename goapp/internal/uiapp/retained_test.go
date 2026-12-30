package uiapp

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestRetainedMarketWindow(t *testing.T) {
	u := newRefreshRuntime()
	m := u.m
	tt := ui.NewTester(u.view, 1520, 920)
	tt.Frame()
	if !tt.HasText("没有行") {
		t.Fatalf("首次挂载缺空态 %v", tt.Texts())
	}
	u.applyMarket(map[string]any{"date": "20261230"}, fakeRows(120), 1)
	tt.Frame()
	if !tt.HasExactText("000001") || !tt.HasExactText("000002") {
		t.Fatalf("首轮行情未进入表格 %v", tt.Texts())
	}
	if r, ok := tt.Find("000002"); ok {
		tt.ClickAt(r.Center())
	} else {
		t.Fatal("未找到个股")
	}
	if m.grid.SelKey() != "000002" {
		t.Fatal("选股未同步", m.grid.SelKey())
	}
	rows := fakeRows(120)
	rows[1]["name"] = "行情更新"
	u.applyMarket(m.status, rows, 2)
	tt.Frame()
	if !tt.HasExactText("行情更新") || m.grid.SelKey() != "000002" {
		t.Fatal("同主键变更未显示或选中丢失")
	}
	u.queueChart(m.buildPlan(time.Now()))
	p := <-u.charts
	old := tt.Image()
	if !m.commitChart(p, fixtureMinute(240, 1430), fixtureBars(45), time.Now()) {
		t.Fatal("图表响应没有提交")
	}
	tt.Frame()
	if diffPixels(old, tt.Image()) < 1000 {
		t.Fatal("图表到达没有触发重绘")
	}
	if err := tt.Click("过滤股票"); err != nil {
		t.Fatal(err)
	}
	tt.Type("000003")
	tt.Frame()
	if m.grid.Visible() != 1 || m.grid.SelKey() != "000003" || m.minute != nil {
		t.Fatal("过滤后选股与图表未联动", m.filterText, m.grid.Visible(), m.grid.SelKey())
	}
	tt.Type("9")
	if !tt.HasText("没有行") {
		t.Fatal("无匹配项没有清空表格")
	}
	tt.Key(0, ui.KeyBackspace)
	if !tt.HasExactText("000003") {
		t.Fatal("焦点丢失或清空后未重新显示")
	}
	for _, name := range append(tabs()[1:], tabRow) {
		if err := tt.Click(name); err != nil {
			t.Fatal(name, err)
		}
		tt.Frame()
		if lastTabName(m) != name {
			t.Fatalf("切页 %s 失败，当前 %s", name, lastTabName(m))
		}
		if (name == tabLog) != (m.logList != nil) {
			t.Fatalf("切换到 %s 时日志列表挂载状态错误 %v", name, tt.Texts())
		}
		if name == tabPromo {
			if err := tt.Click("显示小样本档位(昨日<3只)"); err != nil || !m.promoShowSmall {
				t.Fatal("晋级率开关", err, tt.Texts())
			}
		}
		if name == tabHot {
			if err := tt.Click("行业板块"); err != nil || m.hotKind != "industry" {
				t.Fatal("行业板块切换失败", err, tt.Texts())
			}
		}
		if name == tabTrend {
			if err := tt.Click("联网"); err != nil || m.trendOnline || !m.trendForce {
				t.Fatal("板块参数未刷新", err, tt.Texts())
			}
		}
	}
	if u.mounts != 1 || !tt.HasExactText("000003") {
		t.Fatalf("切页重建根视图或丢失过滤 %d", u.mounts)
	}
	if issues := append(tt.Untracked(), tt.OwnedWrites()...); len(issues) > 0 {
		t.Fatalf("响应式读写异常 %v", issues)
	}
}

// 从真实的后台 goroutine 投递首轮行情。UI 测试器逐帧清空投递队列。
func TestRetainedWorkerAndTableState(t *testing.T) {
	u := newRefreshRuntime()
	u.ctx, u.cancel = context.WithCancel(t.Context())
	defer u.cancel()
	tt := ui.NewTester(u.view, 1520, 920)
	done := make(chan struct{})
	go func() {
		defer close(done)
		u.onUI(func() bool { return u.applyMarket(nil, fakeRows(241), 1) })
	}()
	deadline := time.After(3 * time.Second)
	for {
		tt.Frame()
		select {
		case <-deadline:
			t.Fatal("后台提交未完成")
		case <-done:
			goto ready
		default:
			time.Sleep(time.Millisecond)
		}
	}
ready:
	tt.Frame()
	st := u.m.listOf("row")
	if st.ls == nil {
		t.Fatal("首轮更新没有挂载表格")
	}
	if r, ok := tt.Find("代码"); ok {
		tt.ClickAt(r.Center())
	} else {
		t.Fatal("缺少代码表头")
	}
	tt.Frame()
	if u.m.grid.SortKey != "code" || u.m.grid.SortAsc || !tt.HasExactText("000241") {
		t.Fatal("首次点击列头未降序排列", u.m.grid.SortKey, u.m.grid.SortAsc)
	}
	r, _ := tt.Find("代码")
	tt.ClickAt(r.Center())
	if !u.m.grid.SortAsc || !tt.HasExactText("000001") {
		t.Fatal("同列再次点击未切换为升序")
	}
	tt.Scroll(ui.Point{X: 220, Y: 400}, 0, 540)
	tt.Frame()
	y := st.scroll.Y()
	if y <= 0 {
		t.Fatal("主表未滚动", st.scroll.MaxY())
	}
	u.m.setTabByName(tabLog)
	tt.Frame()
	u.m.setTabByName(tabRow)
	tt.Frame()
	tt.Frame()
	if st.scroll.Y() != y || u.m.grid.SortKey != "code" || !u.m.grid.SortAsc {
		t.Fatalf("切页后表格状态丢失 %v -> %v", y, st.scroll.Y())
	}
	u.m.needCharts = false
	tt.Key(0, ui.KeyF5)
	if !u.m.needCharts {
		t.Fatal("F5 没有触发新的图表请求")
	}
	if issues := append(tt.Untracked(), tt.OwnedWrites()...); len(issues) > 0 {
		t.Fatal(issues)
	}
}
