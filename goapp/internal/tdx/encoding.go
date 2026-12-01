package tdx

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// 与 Python 的 .decode(..., 'replace') 行为对齐的解码工具。
// 板块文件、证券名称都是 GBK；对拍时这块最容易差一个字符，所以单独放一个文件。

// ASCIIReplace 等价于 Python 的 bytes.decode('ascii', 'replace')：
// 每个 >=0x80 的字节替换为一个 U+FFFD。
func ASCIIReplace(b []byte) string {
	var sb []byte
	for _, c := range b {
		if c < 0x80 {
			sb = append(sb, c)
		} else {
			sb = append(sb, []byte{0xEF, 0xBF, 0xBD}...)
		}
	}
	return string(sb)
}

// GBKDecode 等价于 Python 的 bytes.decode('gbk', 'replace')。
// 自己按 GBK 的双字节范围切段，非法字节逐个换成 U+FFFD，合法段交给 x/text 解码，
// 这样「截断的名字」两边产出同样数量的替换字符。
func GBKDecode(b []byte) string {
	var out []rune
	i := 0
	segStart := 0
	flushSeg := func(end int) {
		if end <= segStart {
			return
		}
		seg := b[segStart:end]
		src := bytes.NewReader(seg)
		r := transform.NewReader(src, simplifiedchinese.GBK.NewDecoder())
		dec, err := readAllAllowShort(r)
		if err != nil && len(dec) == 0 {
			for range seg {
				out = append(out, utf8.RuneError)
			}
		} else {
			out = append(out, []rune(string(dec))...)
		}
		segStart = end
	}
	for i < len(b) {
		c := b[i]
		if c < 0x80 {
			flushSeg(i)
			out = append(out, rune(c))
			i++
			segStart = i
			continue
		}
		if i+1 < len(b) && isGBKLead(c) && isGBKTrail(b[i+1]) {
			i += 2
			continue
		}
		flushSeg(i)
		out = append(out, utf8.RuneError)
		i++
		segStart = i
	}
	flushSeg(len(b))
	return string(out)
}

func isGBKLead(c byte) bool { return c >= 0x81 && c <= 0xfe }

func isGBKTrail(c byte) bool {
	return (c >= 0x40 && c <= 0x7e) || (c >= 0x80 && c <= 0xfe)
}

func readAllAllowShort(r *transform.Reader) ([]byte, error) {
	var buf []byte
	tmp := make([]byte, 256)
	for {
		n, err := r.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			if err.Error() == "EOF" {
				return buf, nil
			}
			return buf, err
		}
	}
}

// GBKDecodeTrim 解码 GBK 并去掉补 0 和尾部空白（对应 .rstrip('\x00').rstrip()）。
// 注意：必须按 **rune** 裁剪。早先用字节 s[len(s)-1] 判断，会把「造」(U+9020 → UTF-8 E9 80 A0)
// 的尾字节 0xA0 当空格切掉，剩下半个 rune —— 对拍直接炸。
func GBKDecodeTrim(b []byte) string {
	s := GBKDecode(b)
	s = strings.TrimRight(s, "\x00")
	return strings.TrimRightFunc(s, isPySpace)
}

// isPySpace 对齐 Python str.rstrip() 的空白集合。
func isPySpace(r rune) bool {
	if r >= 0x1c && r <= 0x1f {
		return true
	}
	return unicode.IsSpace(r)
}

func trimRightBytes(s, cutset string) string {
	return strings.TrimRight(s, cutset)
}

// ASCIIZTrim 用于代码字段：去掉补 0 但保留其它字符。
func ASCIIZTrim(b []byte) string {
	return trimRightBytes(ASCIIReplace(b), "\x00")
}

func marshalArray(v []any) ([]byte, error) { return json.Marshal(v) }

func pad2(v int) string {
	if v < 0 {
		return "-" + pad2(-v)
	}
	if v < 10 {
		return "0" + itoa(v)
	}
	return itoa(v)
}

func pad4(v int) string {
	s := itoa(v)
	for len(s) < 4 {
		s = "0" + s
	}
	return s
}
