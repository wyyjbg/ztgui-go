// Package push 是「推送式刷新」的事件总线：后端产生事件，前端要么走 Wails 事件，
// 要么走 Pull 长轮询兜底。两边共用同一份带序号的环形队列，保证不重不漏。
package push

import (
	"sync"
	"time"
)

// Event 一条推送事件。Seq 全局单调递增，前端按它去重 / 续传。
type Event struct {
	Seq     uint64 `json:"seq"`
	Name    string `json:"name"`
	Payload any    `json:"payload"`
	TS      string `json:"ts"`
}

// Hub 事件总线：环形缓冲 + 多订阅者。
type Hub struct {
	mu   sync.Mutex
	cond *sync.Cond

	seq    uint64
	ring   []Event
	size   int
	next   int // 下一个写入位置
	count  int // ring 里有效条数
	oldest uint64

	subs map[uint64]*Sub
	sid  uint64
}

// Sub 一个订阅者（非阻塞：慢订阅者会丢事件，靠 Pull 补）。
type Sub struct {
	id   uint64
	hub  *Hub
	ch   chan Event
	done chan struct{}
	once sync.Once
}

// NewHub 建一个环形缓冲，keep 是保留的事件条数（默认 2048）。
func NewHub(keep int) *Hub {
	if keep <= 0 {
		keep = 2048
	}
	h := &Hub{
		ring: make([]Event, keep),
		size: keep,
		subs: map[uint64]*Sub{},
	}
	h.cond = sync.NewCond(&h.mu)
	return h
}

// Emit 追加一条事件并广播给所有订阅者。
func (h *Hub) Emit(name string, payload any) Event {
	h.mu.Lock()
	h.seq++
	ev := Event{Seq: h.seq, Name: name, Payload: payload, TS: time.Now().Format("15:04:05")}
	h.ring[h.next] = ev
	h.next = (h.next + 1) % h.size
	if h.count < h.size {
		h.count++
		h.oldest = h.seq - uint64(h.count) + 1
	} else {
		h.oldest = h.seq - uint64(h.size) + 1
	}
	for _, s := range h.subs {
		select {
		case s.ch <- ev:
		default:
			// 慢订阅者：丢掉这一条，前端会用 Pull 补齐
		}
	}
	h.cond.Broadcast()
	h.mu.Unlock()
	return ev
}

// EmitFunc 返回一个无返回值的推送闭包（给数据源用，避免接口里带 Event 类型）。
func (h *Hub) EmitFunc() func(name string, payload any) {
	return func(name string, payload any) { h.Emit(name, payload) }
}

// Subscribe 新增一个订阅者。
func (h *Hub) Subscribe(buf int) *Sub {
	if buf <= 0 {
		buf = 256
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sid++
	s := &Sub{id: h.sid, hub: h, ch: make(chan Event, buf), done: make(chan struct{})}
	h.subs[h.sid] = s
	return s
}

// C 订阅者的事件通道。
func (s *Sub) C() <-chan Event { return s.ch }

// Close 取消订阅。
func (s *Sub) Close() {
	s.once.Do(func() {
		close(s.done)
		h := s.hub
		h.mu.Lock()
		delete(h.subs, s.id)
		h.mu.Unlock()
	})
}

// Since 返回 cursor 之后的事件（不含 gap 处理）。
// 返回 (新游标, 事件列表, 是否有丢失)。
func (h *Hub) Since(cursor uint64, limit int) (uint64, []Event, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sinceLocked(cursor, limit)
}

func (h *Hub) sinceLocked(cursor uint64, limit int) (uint64, []Event, bool) {
	if limit <= 0 {
		limit = 512
	}
	gap := false
	start := cursor + 1
	if h.count > 0 && start < h.oldest {
		gap = true
		start = h.oldest
	}
	out := make([]Event, 0, 8)
	for i := 0; i < h.count; i++ {
		idx := (h.next - h.count + i + h.size*2) % h.size
		ev := h.ring[idx]
		if ev.Seq < start {
			continue
		}
		if len(out) >= limit {
			break
		}
		out = append(out, ev)
	}
	cur := cursor
	if len(out) > 0 {
		cur = out[len(out)-1].Seq
	} else if h.seq > cur {
		cur = h.seq // 没有可返回的事件但游标落后太多（被环形覆盖），直接推进
	}
	return cur, out, gap
}

// Wait 长轮询：等到有 cursor 之后的事件，或超时返回。
func (h *Hub) Wait(cursor uint64, limit int, timeout time.Duration) (uint64, []Event, bool) {
	deadline := time.Now().Add(timeout)
	for {
		h.mu.Lock()
		if h.seq > cursor {
			cur, evs, gap := h.sinceLocked(cursor, limit)
			h.mu.Unlock()
			if len(evs) > 0 {
				return cur, evs, gap
			}
			cursor = cur
		} else {
			h.cond.Broadcast() // 唤醒别人（无害）
			h.mu.Unlock()
		}
		left := time.Until(deadline)
		if left <= 0 {
			return cursor, nil, false
		}
		if left > 120*time.Millisecond {
			left = 120 * time.Millisecond
		}
		time.Sleep(left)
	}
}

// Len 当前缓冲的事件条数与最新序号。
func (h *Hub) Len() (count int, seq uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count, h.seq
}
