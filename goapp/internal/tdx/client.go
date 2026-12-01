package tdx

import (
	"compress/zlib"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

// ConnLike 是传输层抽象：真机用 net.Conn，对拍测试用「回放字节」的假连接。
type ConnLike interface {
	io.Reader
	io.Writer
	Close() error
	SetDeadline(t time.Time) error
}

// Client 一个到 7709 站点的会话。非并发安全：每个 goroutine 一条连接。
type Client struct {
	Host    string
	Port    int
	Timeout time.Duration

	conn    ConnLike
	zipBuf  []byte // 复用的解压缓冲
	Elapsed float64
}

func NewClient(host string, port int, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	return &Client{Host: host, Port: port, Timeout: timeout}
}

// Connect 建立会话并握手。setups 为空时按 (1,2) —— **千万别加 3**。
func (c *Client) Connect(setups ...int) error {
	if len(setups) == 0 {
		setups = []int{1, 2}
	}
	t0 := time.Now()
	nc, err := net.DialTimeout("tcp", net.JoinHostPort(c.Host, itoa(c.Port)), c.Timeout)
	if err != nil {
		return err
	}
	c.conn = nc
	pkts := map[int][]byte{1: Setup1, 2: Setup2, 3: Setup3}
	for _, k := range setups {
		p, ok := pkts[k]
		if !ok {
			c.Close()
			return errors.New("tdx: 未知握手包 " + itoa(k))
		}
		if err := c.send(p); err != nil {
			c.Close()
			return err
		}
		if _, err := c.recvPacket(); err != nil {
			c.Close()
			return err
		}
	}
	c.drain(250*time.Millisecond, 8)
	c.Elapsed = time.Since(t0).Seconds()
	return nil
}

// Attach 直接把一个已经连好的连接挂上（测试回放、或外部代理时用）。
func (c *Client) Attach(cn ConnLike) { c.conn = cn }

func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	return err
}

func (c *Client) setReadDeadline(d time.Duration) error {
	if c.conn == nil {
		return ErrNotConnected
	}
	return c.conn.SetDeadline(time.Now().Add(d))
}

func (c *Client) send(pkg []byte) error {
	if c.conn == nil {
		return ErrNotConnected
	}
	if err := c.setReadDeadline(c.Timeout); err != nil {
		return err
	}
	total := 0
	for total < len(pkg) {
		n, err := c.conn.Write(pkg[total:])
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		total += n
	}
	return nil
}

func (c *Client) recvExact(n int) ([]byte, error) {
	if c.conn == nil || n < 0 {
		return nil, ErrNotConnected
	}
	buf := make([]byte, n)
	got := 0
	for got < n {
		if err := c.setReadDeadline(c.Timeout); err != nil {
			return buf[:got], err
		}
		k, err := c.conn.Read(buf[got:])
		if k > 0 {
			got += k
		}
		if err != nil {
			return buf[:got], err
		}
	}
	return buf, nil
}

// unpackHead 解析 16 字节响应头，返回 zipsize / unzipsize。
func unpackHead(head []byte) (zipSize, unzipSize int) {
	zipSize = int(binary.LittleEndian.Uint16(head[12:14]))
	unzipSize = int(binary.LittleEndian.Uint16(head[14:16]))
	return
}

func (c *Client) recvPacket() ([]byte, error) {
	head, err := c.recvExact(RspHeaderLen)
	if err != nil {
		return nil, ErrShortHeader
	}
	if len(head) != RspHeaderLen {
		return nil, ErrShortHeader
	}
	zs, us := unpackHead(head)
	body, err := c.recvExact(zs)
	if err != nil || len(body) != zs {
		return nil, ErrShortBody
	}
	if zs != us {
		out, err := zlibDecompress(body)
		if err != nil {
			return nil, err
		}
		return out, nil
	}
	return body, nil
}

// Request 发一个请求并返回（解压后的）响应体；按响应头偏移 10..11 的命令回显对齐，
// 自动跳过服务器主动推送的包（最多 6 次）。
func (c *Client) Request(pkg []byte) ([]byte, error) {
	if c.conn == nil {
		return nil, ErrNotConnected
	}
	var cmd []byte
	if len(pkg) >= 12 {
		cmd = pkg[10:12]
	}
	if err := c.send(pkg); err != nil {
		return nil, err
	}
	var lastErr error
	for i := 0; i < 6; i++ {
		head, err := c.recvExact(RspHeaderLen)
		if len(head) != RspHeaderLen {
			return nil, ErrShortHeader
		}
		if err != nil {
			return nil, ErrShortHeader
		}
		zs, us := unpackHead(head)
		body, err := c.recvExact(zs)
		if err != nil || len(body) != zs {
			return nil, ErrShortBody
		}
		if zs != us {
			out, derr := zlibDecompress(body)
			if derr != nil {
				lastErr = derr
			} else {
				body = out
			}
		}
		if len(cmd) == 0 || head[10] == cmd[0] && head[11] == cmd[1] {
			if lastErr != nil {
				return nil, lastErr
			}
			return body, nil
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrNoResponse
}

// drain 读取并丢弃服务器主动推送的包，直到 quiet 内没有新数据（最多 maxPkts 个）。
func (c *Client) drain(quiet time.Duration, maxPkts int) {
	if c.conn == nil {
		return
	}
	saved := c.Timeout
	c.Timeout = quiet
	defer func() { c.Timeout = saved }()
	for i := 0; i < maxPkts; i++ {
		head, err := c.recvExact(RspHeaderLen)
		if err != nil || len(head) != RspHeaderLen {
			return
		}
		zs, _ := unpackHead(head)
		if zs > 0 {
			if _, err := c.recvExact(zs); err != nil {
				return
			}
		}
	}
}

// Drain 对外暴露（握手后清推送用）。
func (c *Client) Drain(quiet time.Duration, maxPkts int) { c.drain(quiet, maxPkts) }

func zlibDecompress(b []byte) ([]byte, error) {
	r, err := zlib.NewReader(newBytesReader(b))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// bytesReader 避免 bytes.Reader 在 Read 上的一些边界差异（这里只要简单顺序读）
type bytesReader struct {
	b   []byte
	pos int
}

func newBytesReader(b []byte) *bytesReader { return &bytesReader{b: b} }

func (r *bytesReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.pos:])
	r.pos += n
	return n, nil
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [24]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
