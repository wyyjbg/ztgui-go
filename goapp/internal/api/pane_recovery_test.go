package api

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// 重放一个只有两个采样点的 0x0fb4 包，不依赖外部站点。
type minuteReply struct {
	bytes.Buffer
	requests [][]byte
	closed   bool
}

func (c *minuteReply) SetDeadline(time.Time) error { return nil }
func (c *minuteReply) Close() error                { c.closed = true; return nil }
func (c *minuteReply) Write(b []byte) (int, error) {
	c.requests = append(c.requests, bytes.Clone(b))
	head := make([]byte, tdx.RspHeaderLen)
	copy(head[10:12], b[10:12])
	body := []byte{2, 0, 0, 0, 0, 0, 55, 0, 4, 1, 0, 2}
	tdx.PutU16(head, 12, uint16(len(body)))
	tdx.PutU16(head, 14, uint16(len(body)))
	c.Buffer.Write(head)
	c.Buffer.Write(body)
	return len(b), nil
}

func TestPaneRecoversWithoutScanAndReusesSession(t *testing.T) {
	s, _, _ := cycleSrcForTest(t, "20261230")
	s.eng.Src = engine.NewTDXSource(s.cli) // 主会话已断开
	conn := &minuteReply{}
	n := 0
	s.dial = func() (*tdx.Client, error) {
		n++
		c := tdx.NewClient("test", 7709, time.Second)
		c.Attach(conn)
		return c, nil
	}
	primary := s.cli
	res := s.ChartMinute(0, "002912", 0)
	if snapLen(res["points"]) != 2 || res["date"] != 20261230 || res["err"] != nil {
		t.Fatal(res)
	}
	if !bytes.Equal(conn.requests[0], tdx.PkgMinuteAt(20261230, 0, "002912")) {
		t.Fatal("请求使用了错误的日期或市场")
	}
	pts, err := (lockedBarsClient{s}).MinuteAt(1, "880948", 20261230)
	if err != nil || len(pts) != 2 || n != 1 || len(conn.requests) != 2 || s.cli != primary {
		t.Fatal("板块未复用恢复后的连接", n, err)
	}
	s.closeSource()
	if !conn.closed {
		t.Fatal("退出未释放图表连接")
	}
	if _, err = s.srcMinute(1, "880948", 20261230); err == nil || n != 1 {
		t.Fatal("关闭后仍然取数")
	}
}

func TestPaneFailureBackoffAndNoWrongDate(t *testing.T) {
	s, _, _ := cycleSrcForTest(t, "20261230")
	s.eng.Src = engine.NewTDXSource(s.cli)
	s.eng.Cal = []int{20261229, 20261230}
	s.publishMarket(s.eng, nil)
	n := 0
	s.dial = func() (*tdx.Client, error) { n++; return nil, errors.New("断网") }
	for _, code := range []string{"002912", "000590", "000779"} {
		res := s.ChartMinute(0, code, 0)
		if res["date"] != 20261230 || !strings.Contains(strOf(res["err"]), "连接异常") {
			t.Fatal(res)
		}
	}
	if n != 1 {
		t.Fatalf("断网时连续拨号 %d 次", n)
	}
}

func TestAverageEmptyResponseDoesNotFreeze(t *testing.T) {
	s, f, _ := cycleSrcForTest(t, "20261230")
	a := NewApp(nil, s)
	if got := NativeAverage(a); len(got) > 0 {
		t.Fatal(got)
	}
	f.series = func(n int) []tdx.Bar { return tailSeries(indexChartFakeNow("10:30"), n) }
	if got := NativeAverage(a); len(got) != 65 {
		t.Fatal("盘后空响应导致后续不再请求", len(got))
	}
	if got := NativeAverage(a); len(got) != 65 || f.calls != 2 {
		t.Fatal("有效响应未被复用", len(got), f.calls)
	}
}

func TestCycleUsesRowsPublishedDuringPoolScan(t *testing.T) {
	s, _, _ := cycleSrcForTest(t, "20261230")
	w := s.newWiring()
	if len(w.live) != 0 {
		t.Fatal("起始行不为空")
	}
	s.publishMarket(s.eng, []*engine.Row{{Code: "002912", Status: "sealed"}})
	if rows := w.LiveRows(); len(rows) != 1 || rows[0]["code"] != "002912" {
		t.Fatal("第一轮行情未进入辨识度计算")
	}
}
