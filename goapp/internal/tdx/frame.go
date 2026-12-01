// Package tdx 是通达信 7709 协议的 Go 实现（由 Python 版 tdx_proto.py 逐函数移植）。
//
// 移植纪律（P0 已用字节级对拍验证）：
//   - 请求包的每一个字节必须与 Python 版一致（见 golden/frames 测试）；
//   - 响应解析必须与 Python 版逐字段一致（见 golden/parse 测试）；
//   - 握手默认只发 SETUP1+SETUP2：多发 SETUP3 会把会话切进推送模式，
//     五档回 num=0、日K 回 0x0320 拒绝 —— 这是 pytdx 一直取不到数据的原因。
package tdx

import (
	"encoding/binary"
	"errors"
	"math"
	"strconv"
)

// 协议常量
const (
	RspHeaderLen = 16 // 响应头长度：magic(4) 控制(6) cmd(2) zipsize(H) unzipsize(H)
	TickPage     = 1800
	SecPage      = 1000 // 0x0450 单页固定最多 1000 条
	BlockNameLen = 40
	BlockChunk   = 30000
)

// 握手包（默认只用前两个）
var (
	Setup1 = []byte{0x0c, 0x02, 0x18, 0x93, 0x00, 0x01, 0x03, 0x00, 0x03, 0x00, 0x0d, 0x00, 0x01}
	Setup2 = []byte{0x0c, 0x02, 0x18, 0x94, 0x00, 0x01, 0x03, 0x00, 0x03, 0x00, 0x0d, 0x00, 0x02}
	Setup3 = []byte{0x0c, 0x03, 0x18, 0x99, 0x00, 0x01, 0x20, 0x00, 0x20, 0x00, 0xdb, 0x0f,
		0xd5, 0xd0, 0xc9, 0xcc, 0xd6, 0xa4, 0xa8, 0xaf,
		0x00, 0x00, 0x00, 0x8f, 0xc2, 0x25, 0x40, 0x13, 0x00, 0x00,
		0xd5, 0x00, 0xc9, 0xcc, 0xbd, 0xf0, 0xd7, 0xea, 0x00, 0x00, 0x00, 0x02}
)

var (
	ErrNotConnected = errors.New("tdx: 未连接")
	ErrShortHeader  = errors.New("tdx: 响应头不完整")
	ErrShortBody    = errors.New("tdx: 响应体不完整")
	ErrNoResponse   = errors.New("tdx: 未读到该命令的响应（连接可能已失效）")
	ErrOutOfRange   = errors.New("tdx: 解析越界")
)

// GetPrice 解通达信变长整数（类 UTF-8 编码，0x40 位为符号）。
// 与 Python get_price 逐位等价；越界返回 ErrOutOfRange（调用方按 Python 的 break 语义处理）。
func GetPrice(buf []byte, pos int) (int64, int, error) {
	if pos < 0 || pos >= len(buf) {
		return 0, pos, ErrOutOfRange
	}
	shift := uint(6)
	b := buf[pos]
	val := int64(b & 0x3F)
	neg := b&0x40 != 0
	if b&0x80 != 0 {
		for {
			pos++
			if pos >= len(buf) {
				return 0, pos, ErrOutOfRange
			}
			b = buf[pos]
			val += int64(b&0x7F) << shift
			shift += 7
			if b&0x80 == 0 {
				break
			}
		}
	}
	pos++
	if neg {
		val = -val
	}
	return val, pos, nil
}

// KVVolume 解通达信 K 线/五档里的「压缩浮点」量额（与 pytdx get_volume 同算法）。
func KVVolume(ivol uint32) float64 {
	logpoint := int(ivol >> 24)
	hleax := int((ivol >> 16) & 0xff)
	lheax := int((ivol >> 8) & 0xff)
	lleax := int(ivol & 0xff)

	p2 := func(n int) float64 {
		if n >= 0 {
			return math.Pow(2.0, float64(n))
		}
		return 1.0 / math.Pow(2.0, float64(-n))
	}
	ecx := logpoint*2 - 0x7f
	edx := logpoint*2 - 0x86
	esi := logpoint*2 - 0x8e
	eax := logpoint*2 - 0x96
	xmm6 := p2(ecx)
	var xmm4 float64
	if hleax > 0x80 {
		xmm4 = p2(edx)*128.0 + float64(hleax&0x7f)*p2(edx+1)
	} else {
		xmm4 = p2(edx) * float64(hleax)
	}
	xmm3 := p2(esi) * float64(lheax)
	xmm1 := p2(eax) * float64(lleax)
	if hleax&0x80 != 0 {
		xmm3 *= 2.0
		xmm1 *= 2.0
	}
	return xmm6 + xmm4 + xmm3 + xmm1
}

// PyRound 复刻 Python round(x, n)：十进制就近、**平局取偶**（Go 的 FormatFloat 也是这个规则）。
// 直接用 math.Round 会在 x.xxxx5 上偏一格，对拍会炸。
func PyRound(x float64, n int) float64 {
	s := strconv.FormatFloat(x, 'f', n, 64)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return x
	}
	return v
}

// PutU16 / PutU32 小端写入的小助手
func PutU16(b []byte, o int, v uint16) { binary.LittleEndian.PutUint16(b[o:], v) }
func PutU32(b []byte, o int, v uint32) { binary.LittleEndian.PutUint32(b[o:], v) }

func U16(b []byte, o int) uint16 { return binary.LittleEndian.Uint16(b[o:]) }
func U32(b []byte, o int) uint32 { return binary.LittleEndian.Uint32(b[o:]) }

// ASCII6 把 6 字节代码字段写进 buf（不足补 0，超长截断）。
func ASCII6(buf []byte, o int, code string) {
	for i := 0; i < 6; i++ {
		buf[o+i] = 0
		if i < len(code) {
			buf[o+i] = code[i]
		}
	}
}
