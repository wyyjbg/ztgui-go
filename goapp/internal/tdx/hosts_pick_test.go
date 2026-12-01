package tdx

// ConnectBest 的收尾（复盘 §7-C1）：**成功但没被选中的连接必须 Close**。
// 以前只 return 第一条非 nil，另外 ~11 条已经握完手、还各发过一次 0x053e 校验的会话没人管。

import (
	"io"
	"testing"
	"time"
)

type stubConn struct{ closed bool }

func (s *stubConn) Read(p []byte) (int, error)  { return 0, io.EOF }
func (s *stubConn) Write(p []byte) (int, error) { return len(p), nil }
func (s *stubConn) Close() error                { s.closed = true; return nil }
func (s *stubConn) SetDeadline(time.Time) error { return nil }

func TestPickBestClientClosesSiblings(t *testing.T) {
	conns := []*stubConn{{}, {}, {}, {}}
	res := make([]*Client, len(conns))
	for i, c := range conns {
		cl := NewClient("10.0.0."+string(rune('0'+i)), 7709, time.Second)
		cl.Attach(c)
		res[i] = cl
	}
	got := pickBestClient(res)
	if got != res[0] {
		t.Fatalf("选中的不是第一条成功的连接")
	}
	if conns[0].closed {
		t.Errorf("选中的那条不该被关")
	}
	for i := 1; i < len(conns); i++ {
		if !conns[i].closed {
			t.Errorf("第 %d 条（没选中的）没关掉", i)
		}
	}
	if pickBestClient([]*Client{nil, nil}) != nil {
		t.Errorf("全失败时应该返回 nil")
	}
}
