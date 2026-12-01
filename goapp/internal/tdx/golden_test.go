package tdx

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math"
	"sync"
	"testing"
	"time"

	"dingpan/internal/goldcmp"
)

// replayConn 把金标准里录下来的「响应头 + 原始响应体」按顺序回放给传输层，
// 同时把 Go 写出去的字节课本记下来，用来验证请求包一字不差。
type replayConn struct {
	r        *bytes.Reader
	written  [][]byte
	mu       sync.Mutex
	closed   bool
	writeErr error
}

func newReplayConn(packets [][]byte) *replayConn {
	var buf []byte
	for _, p := range packets {
		buf = append(buf, p...)
	}
	return &replayConn{r: bytes.NewReader(buf)}
}

func (c *replayConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *replayConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make([]byte, len(p))
	copy(cp, p)
	c.written = append(c.written, cp)
	return len(p), nil
}

func (c *replayConn) Close() error { c.closed = true; return nil }

func (c *replayConn) SetDeadline(time.Time) error { return nil }

// 一条录制的请求/响应对
type recorded struct {
	name     string
	request  []byte
	head     []byte
	bodyZip  []byte
	body     []byte
	pushed   []recorded
	python   any
	pythonOK bool
}

func loadCases(t *testing.T) ([]recorded, int) {
	t.Helper()
	v := goldcmp.Load(t, "proto.json")
	m := v.(map[string]any)
	day := 0
	if n, ok := m["date"].(json.Number); ok {
		i, _ := n.Int64()
		day = int(i)
	}
	list := m["cases"].([]any)
	out := make([]recorded, 0, len(list))
	for i, it := range list {
		cm := it.(map[string]any)
		get := func(k string) []byte {
			s, _ := cm[k].(string)
			b, err := hex.DecodeString(s)
			if err != nil {
				t.Fatalf("cases[%d].%s 不是合法 hex: %v", i, k, err)
			}
			return b
		}
		rec := recorded{
			name:    cm["name"].(string),
			request: get("request"),
			head:    get("head"),
			bodyZip: get("body_zip"),
			body:    get("body"),
		}
		if pl, ok := cm["pushed"].([]any); ok {
			for _, pp := range pl {
				pm := pp.(map[string]any)
				hb, _ := hex.DecodeString(pm["head"].(string))
				bb, _ := hex.DecodeString(pm["body_zip"].(string))
				rec.pushed = append(rec.pushed, recorded{head: hb, bodyZip: bb})
			}
		}
		if pv, ok := cm["python"]; ok {
			rec.python = pv
			rec.pythonOK = true
		}
		out = append(out, rec)
	}
	return out, day
}

// groupByName 把同名（同一命令的连续翻页）用例归组。
func groupByName(cases []recorded) [][]recorded {
	var groups [][]recorded
	for i := 0; i < len(cases); {
		j := i + 1
		for j < len(cases) && cases[j].name == cases[i].name {
			j++
		}
		groups = append(groups, cases[i:j])
		i = j
	}
	return groups
}

func packOf(g []recorded) [][]byte {
	var packets [][]byte
	for _, rc := range g {
		for _, p := range rc.pushed {
			packets = append(packets, p.head, p.bodyZip)
		}
		packets = append(packets, rc.head, rc.bodyZip)
	}
	return packets
}

func clientFor(g []recorded) (*Client, *replayConn) {
	conn := newReplayConn(packOf(g))
	c := NewClient("replay", 7709, 2*time.Second)
	c.Attach(conn)
	return c, conn
}

func wantRequests(g []recorded) [][]byte {
	out := make([][]byte, 0, len(g))
	for _, rc := range g {
		out = append(out, rc.request)
	}
	return out
}

func TestGoldenReplay(t *testing.T) {
	cases, day := loadCases(t)
	if len(cases) == 0 {
		t.Fatal("golden 里没有用例")
	}
	idx := map[string][]recorded{}
	for _, g := range groupByName(cases) {
		idx[g[0].name] = g
	}
	True, False := true, false

	// 每个用例：跑对应方法 → 与 python 结果对拍；同时校验请求包字节。
	run := func(name string, call func(*Client) (any, error)) {
		t.Helper()
		g, ok := idx[name]
		if !ok {
			t.Fatalf("golden 缺少用例 %s", name)
		}
		c, conn := clientFor(g)
		got, err := call(c)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// 1) 请求包逐字节一致
		want := wantRequests(g)
		if len(conn.written) != len(want) {
			t.Errorf("%s: 写出请求数 %d ≠ 录制 %d", name, len(conn.written), len(want))
		}
		for i := 0; i < len(want) && i < len(conn.written); i++ {
			if !bytes.Equal(conn.written[i], want[i]) {
				t.Errorf("%s: 请求包 #%d 不一致\n  want=%s\n  got =%s",
					name, i, hex.EncodeToString(want[i]), hex.EncodeToString(conn.written[i]))
			}
		}
		// 2) 解析结果逐字段一致（翻页命令按整轮结果对拍）
		last := g[len(g)-1]
		if !last.pythonOK {
			t.Fatalf("%s: golden 缺 python 对照值", name)
		}
		goldcmp.RequireEqual(t, name, last.python, goldcmp.Marshal(got))
	}

	qCodes := []CodeReq{{1, "600519"}, {0, "000001"}, {0, "300750"}, {1, "688981"}, {0, "002102"},
		{1, "601398"}, {0, "000010"}, {1, "510300"}, {0, "880904"}, {1, "000001"}}

	run("quotes_100", func(c *Client) (any, error) { return c.Quotes(qCodes) })
	run("bars_day_stock", func(c *Client) (any, error) { return c.Bars(1, "600519", 9, 0, 45, &False) })
	run("bars_day_index", func(c *Client) (any, error) { return c.Bars(1, "880904", 9, 0, 45, &True) })
	run("bars_week_index", func(c *Client) (any, error) { return c.Bars(1, "880904", 10, 0, 20, &True) })
	run("minute_at", func(c *Client) (any, error) { return c.MinuteAt(1, "600519", day) })
	run("history_ticks_stock", func(c *Client) (any, error) { return c.HistoryTicks(1, "600519", day, 0) })
	run("history_ticks_index", func(c *Client) (any, error) { return c.HistoryTicks(1, "880904", day, 0) })
	run("security_count", func(c *Client) (any, error) { return c.SecurityCount(0) })
	run("security_list_sz", func(c *Client) (any, error) { return c.SecurityList(0, 0, 300) })
	run("security_list_sh", func(c *Client) (any, error) { return c.SecurityList(1, 0, 300) })
	run("block_ticket", func(c *Client) (any, error) {
		b, err := c.FileTicket("tdxhy.cfg")
		return latin1(b), err
	})
	run("block_chunk", func(c *Client) (any, error) {
		b, err := c.FileChunk("tdxhy.cfg", 0, 4096)
		return map[string]any{"chunk_len": len(b), "chunk_hex_head": hex.EncodeToString(headN(b, 256))}, err
	})
}

func headN(b []byte, n int) []byte {
	if len(b) < n {
		return b
	}
	return b[:n]
}

// latin1 等价于 Python 的 bytes.decode('latin1')
func latin1(b []byte) string {
	r := make([]rune, len(b))
	for i, v := range b {
		r[i] = rune(v)
	}
	return string(r)
}

// TestRequestBytes 不依赖网络：把每条命令的请求包与 Python 录制的逐字节比对。
func TestRequestBytes(t *testing.T) {
	cases, day := loadCases(t)
	for _, rc := range cases {
		var got []byte
		switch rc.name {
		case "quotes_100":
			got = PkgQuotes([]CodeReq{{1, "600519"}, {0, "000001"}, {0, "300750"}, {1, "688981"}, {0, "002102"},
				{1, "601398"}, {0, "000010"}, {1, "510300"}, {0, "880904"}, {1, "000001"}})
		case "bars_day_stock":
			got = PkgBars(1, "600519", 9, 0, 45)
		case "bars_day_index":
			got = PkgBars(1, "880904", 9, 0, 45)
		case "bars_week_index":
			got = PkgBars(1, "880904", 10, 0, 20)
		case "minute_at":
			got = PkgMinuteAt(day, 1, "600519")
		case "history_ticks_stock":
			got = PkgHistoryTicks(day, 1, "600519", startOfHistoryTicks(cases, rc), TickPage)
		case "history_ticks_index":
			got = PkgHistoryTicks(day, 1, "880904", startOfHistoryTicks(cases, rc), TickPage)
		case "security_count":
			got = PkgSecurityCount(0)
		case "security_list_sz":
			got = PkgSecurityList(0, startFromRequest(rc.request))
		case "security_list_sh":
			got = PkgSecurityList(1, startFromRequest(rc.request))
		case "block_ticket":
			got = PkgFileTicket("tdxhy.cfg")
		case "block_chunk":
			got = PkgFileChunk("tdxhy.cfg", 0, 4096)
		default:
			t.Fatalf("未知用例 %s", rc.name)
		}
		if !bytes.Equal(got, rc.request) {
			t.Errorf("%s: 请求包不一致\n  python=%s\n  go    =%s", rc.name,
				hex.EncodeToString(rc.request), hex.EncodeToString(got))
		}
	}
}

// startFromRequest 从录制包偏移 14..15 取 start（0x0450 的第二个参数）。
func startFromRequest(req []byte) int {
	if len(req) < 16 {
		return 0
	}
	return int(U16(req, 14))
}

// startOfHistoryTicks 同一命令翻页时，从录制包里读 start 字段（偏移 12..13）。
func startOfHistoryTicks(all []recorded, rc recorded) int {
	if len(rc.request) < 24 {
		return 0
	}
	return int(U16(rc.request, 24))
}

// TestZlibTransport 验证「压缩包 / 非压缩包 / 混在中间的推送包」都能按命令回显对齐。
func TestZlibTransport(t *testing.T) {
	cases, _ := loadCases(t)
	var first *recorded
	for i := range cases {
		if cases[i].name == "quotes_100" {
			first = &cases[i]
			break
		}
	}
	if first == nil {
		t.Fatal("缺 quotes_100")
	}
	// 构造：前面塞两个推送包（命令回显故意不同），再塞真响应
	pushHead := make([]byte, len(first.head))
	copy(pushHead, first.head)
	pushHead[10], pushHead[11] = 0x99, 0x99
	pushBody := []byte{0x01, 0x02, 0x03, 0x04}
	pushHead[12], pushHead[13] = byte(len(pushBody)), 0
	pushHead[14], pushHead[15] = byte(len(pushBody)), 0
	push := [][]byte{pushHead, pushBody}
	pushHead2 := make([]byte, len(first.head))
	copy(pushHead2, first.head)
	pushHead2[10], pushHead2[11] = 0x88, 0x88
	pushHead2[12], pushHead2[13] = byte(len(pushBody)), 0
	pushHead2[14], pushHead2[15] = byte(len(pushBody)), 0
	push = append(push, pushHead2, pushBody)

	conn := newReplayConn(append(push, first.head, first.bodyZip))
	c := NewClient("replay", 7709, 2*time.Second)
	c.Attach(conn)
	body, err := c.Request(first.request)
	if err != nil {
		t.Fatalf("带推送包的请求失败: %v", err)
	}
	if !bytes.Equal(body, first.body) {
		t.Errorf("解压后的 body 不一致（got %d 字节，want %d 字节）", len(body), len(first.body))
	}
}

// TestParseShortBody 兜底：残缺/空 body 不能 panic，要按 Python 的 break 语义少给。
func TestParseShortBody(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("解析残缺包时 panic: %v", r)
		}
	}()
	for _, b := range [][]byte{nil, {}, {0x01}, {0x01, 0x00}, {0xff, 0xff, 0xff, 0xff},
		bytes.Repeat([]byte{0x80}, 64), bytes.Repeat([]byte{0xff}, 200)} {
		_ = ParseQuotes(b)
		_ = ParseBars(b, 9, false)
		_ = ParseBars(b, 9, true)
		_ = ParseBars(b, 1, false)
		_ = ParseMinuteAt(b)
		_ = ParseSecurityList(b, 0, 1000)
		_ = ParseSecurityCount(b)
		_, _ = ParseTicksPage(b)
	}
}

// TestPriceVectorsGolden 变长整数与压缩浮点：逐值对拍 Python。
func TestPriceVectorsGolden(t *testing.T) {
	v := goldcmp.Load(t, "price.json")
	m := v.(map[string]any)
	for _, it := range m["get_price"].([]any) {
		cm := it.(map[string]any)
		hexs := cm["hex"].(string)
		b, err := hex.DecodeString(hexs)
		if err != nil {
			t.Fatalf("hex %q: %v", hexs, err)
		}
		got, pos, err := GetPrice(b, 0)
		if e, ok := cm["error"].(string); ok && e != "" {
			if err == nil {
				t.Errorf("GetPrice(%s) 应该报错（Python: %s），却得到 %d", hexs, e, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("GetPrice(%s): err=%v", hexs, err)
			continue
		}
		want := int64(numOf(cm["value"]))
		wantPos := int64(numOf(cm["pos"]))
		if got != want || int64(pos) != wantPos {
			t.Errorf("GetPrice(%s) = (%d,%d)，希望 (%d,%d)", hexs, got, pos, want, wantPos)
		}
	}
	for _, it := range m["kv_volume"].([]any) {
		cm := it.(map[string]any)
		raw := uint32(numOf(cm["raw"]))
		want := numOf(cm["value"])
		got := KVVolume(raw)
		if got != want && math.Abs(got-want) > 1e-9*math.Max(1, math.Abs(want)) {
			t.Errorf("KVVolume(0x%08x) = %v，希望 %v", raw, got, want)
		}
	}
	if _, _, err := GetPrice(nil, 0); err == nil {
		t.Error("空 buffer 应该报错")
	}
}

// TestPyRound 复刻 Python round 的半偶舍入（Go math.Round 是远离零，会差一格）。
func TestPyRound(t *testing.T) {
	for _, c := range []struct {
		x    float64
		n    int
		want float64
	}{
		{2.675, 2, 2.67}, {0.125, 2, 0.12}, {0.135, 2, 0.14}, {-2.5, 0, -2},
		{1.0005, 3, 1.0}, {1439.0, 3, 1439.0}, {0.00049, 4, 0.0005}, {0.00044, 4, 0.0004},
	} {
		if got := PyRound(c.x, c.n); got != c.want {
			t.Errorf("PyRound(%v,%d) = %v，希望 %v", c.x, c.n, got, c.want)
		}
	}
}

func numOf(v any) float64 {
	if n, ok := v.(json.Number); ok {
		f, _ := n.Float64()
		return f
	}
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}
