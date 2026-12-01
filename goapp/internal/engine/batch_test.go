package engine

// 复盘 §7-D1：`--batch` 以前只喂 P0 冒烟取数器（`api.Config.BatchSize` → `stub.go`），
// 引擎里切五档批是**写死的** `BatchTDX`，所以界面/命令行改 `--batch 40` 对引擎毫无作用。
// 这组用例用注入的假 source 数「每一批到底几只」，把批大小钉死（全程不联网）。

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"dingpan/internal/tdx"
)

// spyBatchSrc 记下每次 `Quotes` 收到的只数（= 引擎这一批切了多大），可选让某一批报错。
type spyBatchSrc struct {
	mu      sync.Mutex
	sizes   []int // 每批只数，按调用顺序
	errAt   int   // 第 N 批（1 起）返回错误；0 = 永不报错
	quoteOK func(req []tdx.CodeReq) []tdx.Quote
}

func (s *spyBatchSrc) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	return nil, nil
}

func (s *spyBatchSrc) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return nil, nil
}

func (s *spyBatchSrc) HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error) {
	return nil, nil
}

func (s *spyBatchSrc) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sizes = append(s.sizes, len(pairs))
	n := len(s.sizes)
	if s.errAt != 0 && n == s.errAt {
		return nil, fmt.Errorf("tdx: 响应体不完整（第 %d 批）", n)
	}
	out := make([]tdx.Quote, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, tdx.Quote{Market: p.Market, Code: p.Code, Price: 10, LastClose: 10})
	}
	return out, nil
}

// sizesOf 取记录下来的批大小（并发安全）。
func (s *spyBatchSrc) sizesOf() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.sizes...)
}

func batchPairs(n int) []CodeMkt {
	out := make([]CodeMkt, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, CodeMkt{Code: fmt.Sprintf("60%04d", i), Mkt: 1})
	}
	return out
}

// D1-1 给了 --batch 40，每批只数就必须真的是 40（尾巴批按余数）。
// 旧代码在这里必然红：它永远按 80 切，100 只会切成 [80,20]。
func TestTdxQuotesHonorsBatchFromOptions(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.Opts.Batch = 40
	src := &spyBatchSrc{}
	m.Src = src
	_, meta := m.TdxQuotes(batchPairs(100), "09:30:00")
	want := []int{40, 40, 20}
	if gotSizes := src.sizesOf(); fmt.Sprint(gotSizes) != fmt.Sprint(want) {
		t.Errorf("每批只数 = %v，希望 %v（--batch 没接到引擎上）", gotSizes, want)
	}
	if meta.Batches != 3 || meta.Req != 100 || meta.Got != 100 {
		t.Errorf("meta 不对：%+v（希望 batches=3 req=100 got=100）", meta)
	}
	if meta.Dead || m.TDXDead {
		t.Errorf("全部批次都成功却报了 dead：meta=%+v TDXDead=%v", meta, m.TDXDead)
	}
}

// D1-2 没配 = 默认 80（协议实测上限），批大小不能被配置成「比协议还大」。
func TestTdxQuotesBatchDefaultsToProtocolCap(t *testing.T) {
	m := newTestEngine(t, "20260105")
	m.Opts.Batch = 0 // 没配
	src := &spyBatchSrc{}
	m.Src = src
	if got := m.QuoteBatch(); got != BatchTDX {
		t.Errorf("QuoteBatch()=%d，希望默认 %d", got, BatchTDX)
	}
	if _, meta := m.TdxQuotes(batchPairs(205), "09:30:00"); meta.Batches != 3 {
		t.Errorf("默认批下 205 只应切 3 批，得 %+v", meta)
	}
	if sizes := src.sizesOf(); fmt.Sprint(sizes) != fmt.Sprint([]int{80, 80, 45}) {
		t.Errorf("默认每批只数 = %v，希望 [80 80 45]", sizes)
	}
}

// D1-3 超界/负数/零：一律钳位，而且要在日志里说清楚（不能静默改用户给的值）。
func TestTdxQuotesBatchClampsBadValuesAndLogs(t *testing.T) {
	cases := []struct {
		name    string
		batch   int
		want    int
		wantLog string
	}{
		// 100 只只回 80 只是实测事实（多发的那 20 只是**静默丢数据**），所以上限就是 80
		{name: "超界 200", batch: 200, want: BatchTDX, wantLog: "超过协议实测上限"},
		{name: "刚好上限", batch: BatchTDX, want: BatchTDX, wantLog: ""},
		{name: "负数", batch: -5, want: BatchTDX, wantLog: "无效值"},
		{name: "零=没配", batch: 0, want: BatchTDX, wantLog: ""},
		{name: "合法小值", batch: 7, want: 7, wantLog: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newTestEngine(t, "20260105")
			m.Opts.Batch = c.batch
			var notes []string
			m.Note = func(text string) { notes = append(notes, text) }
			if got := m.QuoteBatch(); got != c.want {
				t.Errorf("QuoteBatch()=%d，希望 %d", got, c.want)
			}
			src := &spyBatchSrc{}
			m.Src = src
			if _, meta := m.TdxQuotes(batchPairs(100), "09:30:00"); meta.Err != "" {
				t.Fatalf("取数本身出错：%+v", meta)
			}
			joined := strings.Join(notes, "\n")
			if c.wantLog == "" {
				if strings.Contains(joined, "五档单批") {
					t.Errorf("合法值却打了钳位日志：%s", joined)
				}
				return
			}
			if !strings.Contains(joined, c.wantLog) {
				t.Errorf("钳位日志缺少说明（应含 %q）：%s", c.wantLog, joined)
			}
			// 钳位必须真的生效到切批上，不只是返回值
			sizes := src.sizesOf()
			if sizes[0] != c.want {
				t.Errorf("钳位后每批仍是 %v，希望第一批 %d", sizes, c.want)
			}
		})
	}
}

// D1-4 引擎默认值与 api 层默认值必须是同一个数（否则「README 写 80、引擎用别的」又会重现）。
func TestDefaultOptionsBatchIsProtocolCap(t *testing.T) {
	if got := DefaultOptions().Batch; got != BatchTDX {
		t.Errorf("DefaultOptions().Batch=%d，希望 %d", got, BatchTDX)
	}
}
