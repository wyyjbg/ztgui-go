package engine

// 复盘 §7-D3：`TDXDead` 这个字段以前**从来没有被置位**（全仓只有读、没有写），
// 于是 `ApplyPrecise` 里那道「会话死了就别再逐只打 0x0fb5」的闸门永远不进，
// `Status()` 里的 `tdx_dead` 也恒 false —— 站点半死时整轮反而更慢、错更多。
//
// 本轮的处理是**置位**（不是删）：置位点就是引擎里唯一知道「回包出错」的地方
// （`TdxQuotes` 里 `Src.Quotes` 报错，那里连 `meta.Dead` 都已经算出来只是没人读）。
// 下面两条用例一起构成反证：旧代码里第一段也会打 0x0fb5（计数 >0），必然红。

import (
	"errors"
	"strings"
	"testing"

	"dingpan/internal/tdx"
)

// deadSwitchSrc 五档可按需报错、逐笔照常回数的假源。
type deadSwitchSrc struct {
	failQuotes bool
	quotesErr  error
	ticks      map[string][]tdx.Tick
	quoteCalls int
	tickCalls  int
}

func (s *deadSwitchSrc) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	return nil, nil
}

func (s *deadSwitchSrc) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return nil, nil
}

func (s *deadSwitchSrc) HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error) {
	s.tickCalls++
	return s.ticks[code], nil
}

func (s *deadSwitchSrc) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) {
	s.quoteCalls++
	if s.failQuotes {
		if s.quotesErr != nil {
			return nil, s.quotesErr
		}
		return nil, errors.New("tdx: 响应体不完整")
	}
	out := make([]tdx.Quote, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, tdx.Quote{Market: p.Market, Code: p.Code, Price: 10.89, LastClose: 9.90})
	}
	return out, nil
}

// preciseRow 一条「已封住」的行，够 ApplyPrecise 走逐笔分支。
// （名字不叫 sealedRow：lastseal_test.go 里已经有一个同名助手，别混用。）
func preciseRow(m *Engine, code, name string, mkt int) *Row {
	r := m.Blank(code, name, mkt)
	r.Status, r.LimitUp, r.FirstTouch, r.FirstSeal = "sealed", 10.89, "10:19:00", "10:19:00"
	m.State[code] = r
	m.stateOrder = append(m.stateOrder, code)
	return r
}

// D3-1 五档回包出错 → TDXDead 置位，同一轮 ApplyPrecise 一个 0x0fb5 都不发。
func TestTdxQuotesMarksTDXDeadAndPreciseStopsHammering(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.Opts.Precise = true
	src := &deadSwitchSrc{
		failQuotes: true,
		ticks: map[string][]tdx.Tick{"600011": {
			{Time: "10:18", Price: 10.89, Vol: 5}, {Time: "10:19", Price: 10.89, Vol: 5}}},
	}
	m.Src = src
	var notes []string
	m.Note = func(text string) { notes = append(notes, text) }

	_, meta := m.TdxQuotes([]CodeMkt{{Code: "600011", Mkt: 1}}, "10:20:00")
	if !meta.Dead {
		t.Fatalf("五档出错却没报 meta.Dead：%+v", meta)
	}
	if !m.TDXDead {
		t.Fatalf("meta.Dead 却没把引擎标死：TDXDead=%v（§7-D3 的旧形状就是这个）", m.TDXDead)
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "跳过逐笔重建") {
		t.Errorf("日志没说明这一轮为什么没有逐笔精确定位：%s", joined)
	}

	r := preciseRow(m, "600011", "丁股", 1)
	before := *r // 留个影子：跳过这一轮就该一个字段都不动（tick_* 保留上一轮结论）
	rows := m.ApplyPrecise([]*Row{r})
	if src.tickCalls != 0 {
		t.Errorf("会话已判死仍逐只打 0x0fb5：%d 次", src.tickCalls)
	}
	got, want := rows[0], &before
	if got.FirstSeal != want.FirstSeal || got.TickFirstSeal != want.TickFirstSeal ||
		got.TickOpens != want.TickOpens || got.OpenTimesSrc != want.OpenTimesSrc {
		t.Errorf("跳过这一轮却改了行：FirstSeal %q→%q / tick_first_seal %q→%q / tick_opens %d→%d",
			want.FirstSeal, got.FirstSeal, want.TickFirstSeal, got.TickFirstSeal,
			want.TickOpens, got.TickOpens)
	}

	// 只打一行：连续几轮判死不能把日志淹了
	notes = nil
	m.TdxQuotes([]CodeMkt{{Code: "600011", Mkt: 1}}, "10:22:00")
	for _, n := range notes {
		if strings.Contains(n, "跳过逐笔重建") {
			t.Errorf("TDXDead 已为 true 又打了一行判死说明：%s", n)
		}
	}
}

// D3-2 五档正常回包 → 判据自动清零，下一轮 ApplyPrecise 又真的去取逐笔（行为变化 = 分支活了）。
func TestTDXDeadClearsWhenQuotesRecoverAndPreciseResumes(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.Opts.Precise = true
	src := &deadSwitchSrc{
		failQuotes: true,
		ticks: map[string][]tdx.Tick{"600011": {
			{Time: "10:18", Price: 10.89, Vol: 5}, {Time: "10:19", Price: 10.89, Vol: 5},
			{Time: "13:05", Price: 10.20, Vol: 5}, {Time: "13:06", Price: 10.10, Vol: 5}}},
	}
	m.Src = src
	if _, meta := m.TdxQuotes([]CodeMkt{{Code: "600011", Mkt: 1}}, "10:20:00"); !m.TDXDead {
		t.Fatalf("第一段就该判死：%+v", meta)
	}
	src.failQuotes = false
	if _, meta := m.TdxQuotes([]CodeMkt{{Code: "600011", Mkt: 1}}, "13:10:00"); meta.Dead || m.TDXDead {
		t.Fatalf("五档恢复了却没清判据：meta=%+v TDXDead=%v", meta, m.TDXDead)
	}
	r := preciseRow(m, "600011", "丁股", 1)
	rows := m.ApplyPrecise([]*Row{r})
	if src.tickCalls == 0 {
		t.Errorf("会话恢复后逐笔重建仍未取逐笔（读 TDXDead 的分支等于没活）")
	}
	if rows[0].OpenTimesSrc != "tick" {
		t.Errorf("恢复后 open_times_src=%q，希望 tick（说明逐笔分支真的跑了）", rows[0].OpenTimesSrc)
	}
	if !strings.Contains(rows[0].TickFirstSeal, ":") {
		t.Errorf("恢复后没补出 tick_first_seal：%q", rows[0].TickFirstSeal)
	}
}

// D3-3 判据只由「真的取过」决定：空清单不能把判死抹平（否则一轮空清单就伪装成连接健康）。
func TestEmptyQuoteListKeepsTDXDead(t *testing.T) {
	m := newTestEngine(t, "20260105")
	src := &deadSwitchSrc{failQuotes: true}
	m.Src = src
	m.TdxQuotes([]CodeMkt{{Code: "600011", Mkt: 1}}, "10:20:00")
	if !m.TDXDead {
		t.Fatalf("出错后未判死")
	}
	if _, meta := m.TdxQuotes(nil, "10:21:00"); meta.Req != 0 {
		t.Errorf("空清单却切了批：%+v", meta)
	}
	if !m.TDXDead {
		t.Errorf("空清单把 TDXDead 抹平了：判据不能拿「没取数」当「取数正常」")
	}
}

// D3-4 压根没有源（Src==nil）也算死：这条路径以前只填 meta.Err，判据不参与。
func TestNoSourceCountsAsTDXDead(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.Src = nil
	_, meta := m.TdxQuotes([]CodeMkt{{Code: "600011", Mkt: 1}}, "10:20:00")
	if meta.Err == "" || !meta.Dead || !m.TDXDead {
		t.Errorf("无源时 meta=%+v TDXDead=%v，希望 err+dead+置位", meta, m.TDXDead)
	}
}
