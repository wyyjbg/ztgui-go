package push

import (
	"sync"
	"testing"
	"time"
)

func TestEmitSeqMonotonic(t *testing.T) {
	h := NewHub(8)
	for i := 0; i < 5; i++ {
		ev := h.Emit("rows:delta", map[string]any{"i": i})
		if ev.Seq != uint64(i+1) {
			t.Fatalf("Seq 应该是 %d，得到 %d", i+1, ev.Seq)
		}
		if ev.Name != "rows:delta" || ev.TS == "" {
			t.Fatalf("事件字段不对：%+v", ev)
		}
	}
	cur, evs, gap := h.Since(0, 100)
	if gap || len(evs) != 5 || cur != 5 {
		t.Fatalf("Since(0) = (%d, %d 条, gap=%v)，希望 (5,5,false)", cur, len(evs), gap)
	}
	cur, evs, _ = h.Since(3, 100)
	if cur != 5 || len(evs) != 2 || evs[0].Seq != 4 {
		t.Fatalf("Since(3) = (%d, %+v)", cur, evs)
	}
	cur, evs, _ = h.Since(5, 100)
	if cur != 5 || len(evs) != 0 {
		t.Fatalf("Since(5) 应该空，得到 (%d, %d)", cur, len(evs))
	}
}

func TestRingGap(t *testing.T) {
	h := NewHub(4)
	for i := 0; i < 10; i++ {
		h.Emit("log:line", i)
	}
	// 只保留 6..10
	cur, evs, gap := h.Since(0, 100)
	if !gap {
		t.Fatal("环形覆盖后必须报告 gap")
	}
	if len(evs) != 4 || evs[0].Seq != 7 || cur != 10 {
		t.Fatalf("Since(0) 事件不对：%+v cur=%d", evs, cur)
	}
	if c2, n := h.Len(); c2 != 4 || n != 10 {
		t.Fatalf("Len = (%d,%d)，希望 (4,10)", c2, n)
	}
	// 游标落后且无可返回事件（全被覆盖）→ 游标要推进，不能死循环
	cur, evs, _ = h.Since(1, 0)
	_ = evs
	if cur != 10 {
		t.Fatalf("游标应推进到 10，得到 %d", cur)
	}
}

func TestLimit(t *testing.T) {
	h := NewHub(64)
	for i := 0; i < 30; i++ {
		h.Emit("rows:delta", i)
	}
	cur, evs, _ := h.Since(0, 10)
	if len(evs) != 10 || cur != 10 {
		t.Fatalf("limit=10 应该只给 10 条并停在 seq=10，得到 %d 条 cur=%d", len(evs), cur)
	}
	cur, evs, _ = h.Since(cur, 100)
	if len(evs) != 20 || cur != 30 {
		t.Fatalf("续传应该拿到剩下 20 条，得到 %d 条 cur=%d", len(evs), cur)
	}
}

func TestSubscribeNonBlocking(t *testing.T) {
	h := NewHub(64)
	s := h.Subscribe(2)
	for i := 0; i < 10; i++ {
		h.Emit("status", i) // 订阅者不收，缓冲只有 2 → 不能阻塞
	}
	if got := len(s.C()); got != 2 {
		t.Fatalf("慢订阅者应该只堆 2 条，得到 %d", got)
	}
	a := <-s.C()
	if a.Seq != 1 {
		t.Fatalf("第一条应是 seq=1，得到 %d", a.Seq)
	}
	s.Close()
	s.Close() // 幂等
	h.Emit("status", 99)
	if _, ok := h.subs[s.id]; ok {
		t.Fatal("Close 后应该退订")
	}
}

func TestWaitLongPoll(t *testing.T) {
	h := NewHub(64)
	go func() {
		time.Sleep(120 * time.Millisecond)
		h.Emit("rows:delta", "late")
	}()
	t0 := time.Now()
	cur, evs, gap := h.Wait(0, 10, 2*time.Second)
	if len(evs) != 1 || cur != 1 || gap {
		t.Fatalf("Wait 应该等到 1 条：(%d,%+v,gap=%v)", cur, evs, gap)
	}
	if d := time.Since(t0); d < 100*time.Millisecond {
		t.Fatalf("Wait 提前返回了：%v", d)
	}
	// 超时路径：没有新事件也要在 timeout 内返回
	t0 = time.Now()
	cur, evs, _ = h.Wait(cur, 10, 150*time.Millisecond)
	if len(evs) != 0 || cur != 1 {
		t.Fatalf("超时应该空手而归：%+v cur=%d", evs, cur)
	}
	if time.Since(t0) > time.Second {
		t.Fatalf("超时没在 timeout 附近返回：%v", time.Since(t0))
	}
}

func TestConcurrentEmit(t *testing.T) {
	h := NewHub(4096)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for k := 0; k < 100; k++ {
				h.Emit("rows:delta", map[string]any{"g": i, "k": k})
			}
		}(i)
	}
	wg.Wait()
	_, seq := h.Len()
	if seq != 800 {
		t.Fatalf("并发 Emit 后 seq = %d，希望 800（序号不能丢/重）", seq)
	}
	seen := map[uint64]bool{}
	_, evs, _ := h.Since(0, 2000)
	if len(evs) != 800 {
		t.Fatalf("环形里应该有 800 条，得到 %d", len(evs))
	}
	for _, e := range evs {
		if seen[e.Seq] {
			t.Fatalf("序号重复：%d", e.Seq)
		}
		seen[e.Seq] = true
	}
}

func TestEmitFunc(t *testing.T) {
	h := NewHub(8)
	f := h.EmitFunc()
	f("status", 1)
	if _, seq := h.Len(); seq != 1 {
		t.Fatalf("EmitFunc 没有写入事件")
	}
}
