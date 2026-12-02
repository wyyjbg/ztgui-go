package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"dingpan/internal/push"
)

// 夹具取数器的用例：它是「UI 成本对比」唯一的干净入口，所以**事件形状**必须与真引擎一致，
// 否则测出来的数不是同一个界面在跑。

type ev struct {
	name string
	pay  any
}

type evSink struct {
	mu sync.Mutex
	ev []ev
}

func (s *evSink) emit(name string, payload any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ev = append(s.ev, ev{name: name, pay: payload})
}

func (s *evSink) all() []ev {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ev(nil), s.ev...)
}

func (s *evSink) count(name string) int {
	n := 0
	for _, e := range s.all() {
		if e.name == name {
			n++
		}
	}
	return n
}

// lastDelta 取最后一条 rows:delta 的 payload。
func (s *evSink) lastDelta() map[string]any {
	for _, e := range s.all() {
		if e.name == "rows:delta" {
			if m, ok := e.pay.(map[string]any); ok {
				return m
			}
		}
	}
	return nil
}

func fixtureRowsJSON(n int) string {
	rows := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		rows = append(rows, map[string]any{
			"code": fmt.Sprintf("00%04d", 1000+i), "name": fmt.Sprintf("测试%d", i),
			"status": "sealed", "price": 10.0 + float64(i)/10, "prev_close": 9.5,
			"chg_pct": 5.26, "seal_amount": 1e7 + float64(i), "first_seal": "09:31:00",
			"last_seal": "14:56:00", "board_type": "首板", "lianban": "首板",
		})
	}
	b, _ := json.Marshal(map[string]any{
		"status": map[string]any{"site": "116.128.203.70:7709", "date": 20261127, "scan_ms": 24181},
		"rows":   rows,
	})
	return string(b)
}

func writeFixture(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rows.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFixtureSourceLoadsDumpRowsShape(t *testing.T) {
	path := writeFixture(t, fixtureRowsJSON(241))
	sink := &evSink{}
	s, err := NewFixtureSource(Config{Mode: "full", Emit: sink.emit}, path, 2000, 20)
	if err != nil {
		t.Fatalf("装载夹具失败：%v", err)
	}
	if got := len(s.Rows()); got != 241 {
		t.Errorf("行数 = %d, 应为 241", got)
	}
	st := s.Status()
	// 夹具自带的 status 字段必须原样留着（日期/站点/扫描耗时是当时导出的真值）
	// 注意 JSON 数字回来是 float64，别按字符串比
	if st["site"] != "116.128.203.70:7709" {
		t.Errorf("site 被覆盖：%v", st["site"])
	}
	if d, ok := st["date"].(float64); !ok || d != 20261127 {
		t.Errorf("date 被覆盖/变形：%#v", st["date"])
	}
	if m, ok := st["scan_ms"].(float64); !ok || m != 24181 {
		t.Errorf("scan_ms 被覆盖：%#v", st["scan_ms"])
	}
	if st["fixture"] != path || st["fixture_rows"] != 241 {
		t.Errorf("夹具自己的键没加上：%v", st)
	}
	// 第一行的 code 是主键，前端增量 diff 靠它
	if c, _ := s.Rows()[0]["code"].(string); c != "001000" {
		t.Errorf("首行 code = %q", c)
	}
}

// 裸数组形状（手写夹具方便）也要能读。
func TestFixtureSourceAcceptsBareRowArray(t *testing.T) {
	path := writeFixture(t, `[{"code":"600110","name":"北方华创","price":10},{"code":"002613","name":"国星光电"}]`)
	s, err := NewFixtureSource(Config{Mode: "off"}, path, 2000, 0)
	if err != nil {
		t.Fatalf("裸数组应能读：%v", err)
	}
	if len(s.Rows()) != 2 {
		t.Errorf("行数 = %d", len(s.Rows()))
	}
}

func TestFixtureSourceRejectsBadFixtures(t *testing.T) {
	cases := map[string]string{
		"没有 code": `[{"name":"缺主键"}]`,
		"空行数组":    `{"status":{},"rows":[]}`,
		"不是 JSON": `not json at all`,
	}
	for name, body := range cases {
		path := writeFixture(t, body)
		if _, err := NewFixtureSource(Config{}, path, 2000, 0); err == nil {
			t.Errorf("%s：应当报错，却没报", name)
		}
	}
	if _, err := NewFixtureSource(Config{}, filepath.Join(t.TempDir(), "没了.json"), 2000, 0); err == nil {
		t.Error("文件不存在应当报错")
	}
	if _, err := NewFixtureSource(Config{}, "", 2000, 0); err == nil {
		t.Error("没给文件名应当报错")
	}
}

// 事件形状必须与真引擎一致：首轮 rows:full，之后 rows:delta 带 order（+ 变了的 upsert）。
func TestFixtureSourceEmitsFullThenDelta(t *testing.T) {
	path := writeFixture(t, fixtureRowsJSON(5))
	sink := &evSink{}
	s, err := NewFixtureSource(Config{Mode: "full", Emit: sink.emit}, path, 30, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	s.Stop()

	if sink.count("rows:full") != 1 {
		t.Errorf("应有且只有一条 rows:full，得 %d", sink.count("rows:full"))
	}
	if sink.count("rows:delta") < 2 {
		t.Errorf("按节拍拍了 %d 条增量，太少了", sink.count("rows:delta"))
	}
	d := sink.lastDelta()
	if d == nil {
		t.Fatal("没有增量事件")
	}
	order, _ := d["order"].([]string)
	if len(order) != 5 {
		t.Errorf("order 应带全部 5 个 code，得 %v", d["order"])
	}
	// jitter=0 → 数据一模一样 → 不该有 upsert（前端只重排，不重写单元格）
	if _, ok := d["upsert"]; ok {
		t.Errorf("完全静态的夹具不该产生 upsert：%v", d["upsert"])
	}
	if st := s.Status(); st["round"] == uint64(0) {
		t.Error("轮次应当往前走")
	}
}

// 扰动开着 → 增量里必须真的有行，否则「增量刷新的成本」根本没被测到。
func TestFixtureSourceJitterDrivesRealDeltas(t *testing.T) {
	path := writeFixture(t, fixtureRowsJSON(60))
	sink := &evSink{}
	s, err := NewFixtureSource(Config{Mode: "full", Emit: sink.emit}, path, 20, 20)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = s.Start(ctx)
	time.Sleep(200 * time.Millisecond)
	s.Stop()

	d := sink.lastDelta()
	up, _ := d["upsert"].([]map[string]any)
	if len(up) == 0 {
		t.Fatalf("扰动开着却没有变化行，增量路径没被走到：%v", d)
	}
	// 扰动只该碰数值列，不许改状态/时间列（不然就不是「同一份数据在抖」）
	for _, r := range up {
		if r["status"] != "sealed" || r["first_seal"] != "09:31:00" {
			t.Fatalf("状态/时间列被动过：%v", r)
		}
	}
}

// SetMode("off") 应当连增量都不拍（只想看空转成本时用）。
func TestFixtureSourceModeOffStopsPushing(t *testing.T) {
	path := writeFixture(t, fixtureRowsJSON(3))
	sink := &evSink{}
	s, err := NewFixtureSource(Config{Mode: "full", Emit: sink.emit}, path, 20, 20)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = s.Start(ctx)
	time.Sleep(60 * time.Millisecond)
	s.SetMode("off")
	before := sink.count("rows:delta")
	time.Sleep(150 * time.Millisecond)
	if after := sink.count("rows:delta"); after != before {
		t.Errorf("mode=off 之后还在拍增量：%d → %d", before, after)
	}
	if s.Mode() != "off" {
		t.Errorf("Mode() = %q", s.Mode())
	}
}

// 图表口子：夹具没带 charts 就给 err（界面会显示那句空态文案），带了就照给。
func TestFixtureSourceChartsOptional(t *testing.T) {
	plain := writeFixture(t, fixtureRowsJSON(2))
	s, err := NewFixtureSource(Config{Mode: "off"}, plain, 2000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if m := s.ChartDay(0, "001000", 45); m["err"] == nil {
		t.Errorf("没 charts 时应给 err，得 %v", m)
	}
	if m := s.ChartMinute(0, "001000", 20261127); m["err"] == nil {
		t.Errorf("分时同理：%v", m)
	}

	withCharts := writeFixture(t, `{"rows":[{"code":"001000"}],"charts":{"day":{"bars":[{"d":"20261127","o":1,"h":2,"l":0.5,"c":1.5,"v":100}]},"minute":{"points":[{"t":"09:31","p":10}]}}}`)
	s2, err := NewFixtureSource(Config{Mode: "off"}, withCharts, 2000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if m := s2.ChartDay(0, "001000", 45); m["bars"] == nil {
		t.Errorf("带 charts 时应原样给出，得 %v", m)
	}
	if m := s2.ChartMinute(0, "001000", 20261127); m["points"] == nil {
		t.Errorf("分时同理：%v", m)
	}
}

// 三页签/周期那些绑定在夹具下必须**安全地不支持**，而不是 panic
// （App 上全是 `, ok` 断言；这条钉住「换取数器不会把界面打挂」）。
func TestFixtureSourceAppBindingsSafe(t *testing.T) {
	path := writeFixture(t, fixtureRowsJSON(2))
	hubSink := &evSink{}
	s, err := NewFixtureSource(Config{Mode: "off", Emit: hubSink.emit}, path, 2000, 0)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(push.NewHub(64), s)
	if got := app.CycleSnapshot(20, 0); got == nil || got["error"] == nil {
		t.Errorf("CycleSnapshot 应给出带 error 的结构而不是 panic/nil：%v", got)
	}
	_ = app.Promotion()  // 不支持就返回带 error 的结构，不能 panic
	_ = app.PromoCurve() // 同上
	// 三档热度榜都要点一遍：夹具取数器没接 TrendProvider，走的是「没有取数器 → 空表」那条路。
	// 少点一档就钉不住「行业这一档不会 panic、也不会静默拿到概念榜」。
	for _, kind := range hotKinds {
		if got := app.HotBlocks(kind); got == nil || len(got) != 0 {
			t.Errorf("HotBlocks(%q) 在夹具下应为空表（非 nil），得 %#v", kind, got)
		}
	}
	if got := app.HotBlocks("nope"); got == nil || len(got) != 0 {
		t.Errorf("HotBlocks(未知 kind) 应为空表（不是概念榜），得 %#v", got)
	}
	_ = app.BlockTrend(100, "auto", true)
	if got := app.BlockMinute("新能源车", 20261113, KindIndustry); got != nil {
		t.Errorf("夹具下 BlockMinute(行业) 应为 nil（取不到），得 %v", got)
	}
	if got := app.Rows(); len(got) != 2 {
		t.Errorf("夹具的 Rows 应直通给绑定层，得 %d 行", len(got))
	}
}
