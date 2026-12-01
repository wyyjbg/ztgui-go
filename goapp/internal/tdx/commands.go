package tdx

import (
	"encoding/hex"
	"errors"
	"sort"
	"strings"
)

// CodeReq 一只待查询品种：market 0=深 1=沪。
type CodeReq struct {
	Market int
	Code   string
}

// Quote 五档实时行情（0x053e）。字段名与 Python 版一致，直接进 JSON。
type Quote struct {
	Market    int     `json:"market"`
	Code      string  `json:"code"`
	Price     float64 `json:"price"`
	LastClose float64 `json:"last_close"`
	Open      float64 `json:"open"`
	High      float64 `json:"high"`
	Low       float64 `json:"low"`
	Vol       int64   `json:"vol"`
	CurVol    int64   `json:"cur_vol"`
	Amount    float64 `json:"amount"`
	SVol      int64   `json:"s_vol"`
	BVol      int64   `json:"b_vol"`
	Bid1      float64 `json:"bid1"`
	BidVol1   int64   `json:"bid_vol1"`
	Ask1      float64 `json:"ask1"`
	AskVol1   int64   `json:"ask_vol1"`
	Bid2      float64 `json:"bid2"`
	BidVol2   int64   `json:"bid_vol2"`
	Ask2      float64 `json:"ask2"`
	AskVol2   int64   `json:"ask_vol2"`
	Bid3      float64 `json:"bid3"`
	BidVol3   int64   `json:"bid_vol3"`
	Ask3      float64 `json:"ask3"`
	AskVol3   int64   `json:"ask_vol3"`
	Bid4      float64 `json:"bid4"`
	BidVol4   int64   `json:"bid_vol4"`
	Ask4      float64 `json:"ask4"`
	AskVol4   int64   `json:"ask_vol4"`
	Bid5      float64 `json:"bid5"`
	BidVol5   int64   `json:"bid_vol5"`
	Ask5      float64 `json:"ask5"`
	AskVol5   int64   `json:"ask_vol5"`
}

// Bar 一根 K 线（0x052d）。板块指数才有 Up/Down（上涨/下跌家数）。
type Bar struct {
	D      string  `json:"d"`
	O      float64 `json:"o"`
	H      float64 `json:"h"`
	L      float64 `json:"l"`
	C      float64 `json:"c"`
	Vol    float64 `json:"vol"`
	Amount float64 `json:"amount"`
	Up     int64   `json:"up"`
	Down   int64   `json:"down"`
}

// Tick 一笔分时成交（0x0fb5）。时间是「时:分」粒度（协议限制）。
type Tick struct {
	Time  string  `json:"time"`
	Price float64 `json:"price"`
	Vol   int64   `json:"vol"`
	BS    int64   `json:"bs"`
}

// MinutePoint 分时点（0x0fb4）。Python 版返回三元组，这里 MarshalJSON 保持数组形态。
type MinutePoint struct {
	Time  string
	Price float64
	Vol   int64
}

func (m MinutePoint) MarshalJSON() ([]byte, error) {
	return marshalArray([]any{m.Time, m.Price, m.Vol})
}

// SecRow 证券列表一条（0x0450）。rev1/rev2 语义未证实，原样十六进制保留。
type SecRow struct {
	Code     string  `json:"code"`
	Name     string  `json:"name"`
	Volunit  int64   `json:"volunit"`
	Decimal  int64   `json:"decimal"`
	PreClose float64 `json:"pre_close"`
	Rev1     string  `json:"rev1"`
	Rev2     string  `json:"rev2"`
	Market   int64   `json:"market"`
}

// ---------------- 请求包构造（逐字节对齐 Python） ----------------

// PkgQuotes 五档（0x053e）。一次最多约 100 只。
func PkgQuotes(codes []CodeReq) []byte {
	n := len(codes)
	if n <= 0 {
		return nil
	}
	blen := n*7 + 12
	buf := make([]byte, 22+n*7)
	PutU16(buf, 0, 0x10c)
	PutU32(buf, 2, 0x02006320)
	PutU16(buf, 6, uint16(blen))
	PutU16(buf, 8, uint16(blen))
	PutU32(buf, 10, 0x5053e)
	// 14..17 = 0, 18..19 = 0
	PutU16(buf, 20, uint16(n))
	o := 22
	for _, cq := range codes {
		buf[o] = byte(cq.Market)
		ASCII6(buf, o+1, cq.Code)
		o += 7
	}
	return buf
}

// PkgBars K 线（0x052d）。category 9=日 10=周 11=月。
func PkgBars(market int, code string, category, start, count int) []byte {
	buf := make([]byte, 38)
	PutU16(buf, 0, 0x10c)
	PutU32(buf, 2, 0x01016408)
	PutU16(buf, 6, 0x1c)
	PutU16(buf, 8, 0x1c)
	PutU16(buf, 10, 0x052d)
	PutU16(buf, 12, uint16(market))
	ASCII6(buf, 14, code)
	PutU16(buf, 20, uint16(category))
	PutU16(buf, 22, 1)
	PutU16(buf, 24, uint16(start))
	PutU16(buf, 26, uint16(count))
	return buf
}

// PkgMinute 当日分时（0x053d）。**已证伪**，仅留协议记录，别用。
func PkgMinute(market int, code string) []byte {
	head, _ := hex.DecodeString("0c1b080001010e000e001d05")
	buf := append([]byte{}, head...)
	tmp := make([]byte, 12)
	PutU16(tmp, 0, uint16(market))
	ASCII6(tmp, 2, code)
	buf = append(buf, tmp...)
	return buf
}

// PkgHistoryTicks 历史分笔（0x0fb5，含当日）。
func PkgHistoryTicks(date, market int, code string, start, count int) []byte {
	head, _ := hex.DecodeString("0c013001000112001200b50f")
	buf := append([]byte{}, head...)
	tmp := make([]byte, 16)
	PutU32(tmp, 0, uint32(date))
	PutU16(tmp, 4, uint16(market))
	ASCII6(tmp, 6, code)
	PutU16(tmp, 12, uint16(start))
	PutU16(tmp, 14, uint16(count))
	buf = append(buf, tmp...)
	return buf
}

// PkgMinuteAt 某天分时（0x0fb4，含当天，干净可解）。
func PkgMinuteAt(date, market int, code string) []byte {
	head, _ := hex.DecodeString("0c01300001010d000d00b40f")
	buf := append([]byte{}, head...)
	tmp := make([]byte, 11)
	PutU32(tmp, 0, uint32(date))
	tmp[4] = byte(market)
	ASCII6(tmp, 5, code)
	buf = append(buf, tmp...)
	return buf
}

// PkgSecurityCount 品种数量（0x044e）。
func PkgSecurityCount(market int) []byte {
	head, _ := hex.DecodeString("0c0c186c0001080008004e04")
	buf := append([]byte{}, head...)
	tmp := make([]byte, 6)
	PutU16(tmp, 0, uint16(market))
	copy(tmp[2:], []byte{0x75, 0xc7, 0x33, 0x01})
	return append(buf, tmp...)
}

// PkgSecurityList 证券列表（0x0450）。start 必须落在 0..65534。
func PkgSecurityList(market, start int) []byte {
	head, _ := hex.DecodeString("0c0118640101060006005004")
	buf := append([]byte{}, head...)
	tmp := make([]byte, 4)
	PutU16(tmp, 0, uint16(market))
	PutU16(tmp, 2, uint16(start))
	return append(buf, tmp...)
}

func filePkt(cmd int, body []byte) []byte {
	head, _ := hex.DecodeString("0c0418690001")
	ln := len(body) + 2
	out := append([]byte{}, head...)
	tmp := make([]byte, 6)
	PutU16(tmp, 0, uint16(ln))
	PutU16(tmp, 2, uint16(ln))
	PutU16(tmp, 4, uint16(cmd))
	out = append(out, tmp...)
	return append(out, body...)
}

func blockName(name string) []byte {
	b := make([]byte, BlockNameLen)
	copy(b, name)
	return b
}

// PkgFileTicket 板块文件下载票据（0x02c5）。
func PkgFileTicket(name string) []byte { return filePkt(0x02c5, blockName(name)) }

// PkgFileChunk 板块文件分块（0x06b9）。
func PkgFileChunk(name string, offset, size int) []byte {
	body := make([]byte, 8+BlockNameLen)
	PutU32(body, 0, uint32(offset))
	PutU32(body, 4, uint32(size))
	copy(body[8:], blockName(name))
	return filePkt(0x06b9, body)
}

// ---------------- 响应解析 ----------------

// ParseQuotes 解析 0x053e 响应体。
func ParseQuotes(body []byte) []Quote {
	if len(body) < 4 {
		return nil
	}
	num := int(U16(body, 2))
	pos := 4
	res := make([]Quote, 0, num)
	for i := 0; i < num; i++ {
		if pos+9 > len(body) {
			break
		}
		mkt := int(body[pos])
		code := ASCIIReplace(body[pos+1 : pos+7])
		pos += 7
		pos += 2 // 活跃板块序号
		price, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		lcD, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		opD, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		hiD, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		loD, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		_, p, err = GetPrice(body, pos) // 保留 0
		if err != nil {
			break
		}
		pos = p
		_, p, err = GetPrice(body, pos) // 保留 1
		if err != nil {
			break
		}
		pos = p
		vol, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		curVol, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		if pos+4 > len(body) {
			break
		}
		amount := KVVolume(U32(body, pos))
		pos += 4
		sVol, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		bVol, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		for k := 0; k < 2; k++ { // 两个保留字段
			if _, p, err = GetPrice(body, pos); err != nil {
				break
			}
			pos = p
		}
		var bid [5]float64
		var bidV [5]int64
		var ask [5]float64
		var askV [5]int64
		ok := true
		for k := 0; k < 5; k++ {
			var d1, d2, v1, v2 int64
			if d1, p, err = GetPrice(body, pos); err != nil {
				ok = false
				break
			}
			pos = p
			if d2, p, err = GetPrice(body, pos); err != nil {
				ok = false
				break
			}
			pos = p
			if v1, p, err = GetPrice(body, pos); err != nil {
				ok = false
				break
			}
			pos = p
			if v2, p, err = GetPrice(body, pos); err != nil {
				ok = false
				break
			}
			pos = p
			bid[k] = PyRound(float64(price+d1)/100.0, 3)
			bidV[k] = v1
			ask[k] = PyRound(float64(price+d2)/100.0, 3)
			askV[k] = v2
		}
		if !ok {
			break
		}
		pos += 2
		for k := 0; k < 4; k++ { // 4 个保留字段
			if _, p, err = GetPrice(body, pos); err != nil {
				break
			}
			pos = p
		}
		pos += 4 // reversed_bytes9(涨速) + active2
		q := Quote{
			Market: mkt, Code: code,
			Price:     PyRound(float64(price)/100.0, 3),
			LastClose: PyRound(float64(price+lcD)/100.0, 3),
			Open:      PyRound(float64(price+opD)/100.0, 3),
			High:      PyRound(float64(price+hiD)/100.0, 3),
			Low:       PyRound(float64(price+loD)/100.0, 3),
			Vol:       vol, CurVol: curVol, Amount: amount, SVol: sVol, BVol: bVol,
			Bid1: bid[0], BidVol1: bidV[0], Ask1: ask[0], AskVol1: askV[0],
			Bid2: bid[1], BidVol2: bidV[1], Ask2: ask[1], AskVol2: askV[1],
			Bid3: bid[2], BidVol3: bidV[2], Ask3: ask[2], AskVol3: askV[2],
			Bid4: bid[3], BidVol4: bidV[3], Ask4: ask[3], AskVol4: askV[3],
			Bid5: bid[4], BidVol5: bidV[4], Ask5: ask[4], AskVol5: askV[4],
		}
		res = append(res, q)
	}
	return res
}

// IsIndexCategory 日期字段走「zipday+tmin」分支的 category。
func isMinuteCat(category int) bool {
	return category < 4 || category == 7 || category == 8
}

// ParseBars 解析 0x052d 响应体。index=true 时每根多 4 字节（上涨/下跌家数）。
func ParseBars(body []byte, category int, index bool) []Bar {
	if len(body) < 4 {
		return nil
	}
	num := int(U16(body, 0))
	pos := 2
	out := make([]Bar, 0, num)
	var preBase int64
	minuteCat := isMinuteCat(category)
	for i := 0; i < num; i++ {
		if pos+4 > len(body) {
			break
		}
		var stamp string
		if minuteCat {
			zipday := int(U16(body, pos))
			tmin := int(U16(body, pos+2))
			pos += 4
			y := 2004 + (zipday >> 11)
			mo := (zipday % 2048) / 100
			dd := (zipday % 2048) % 100
			hh := tmin / 60
			mi := tmin % 60
			stamp = pad4(y) + pad2(mo) + pad2(dd) + " " + pad2(hh) + ":" + pad2(mi)
		} else {
			zipday := U32(body, pos)
			pos += 4
			stamp = itoa(int(zipday))
		}
		od, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		cd, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		hd, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		ld, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		var vol, amount float64
		if pos+8 <= len(body) {
			vol = KVVolume(U32(body, pos))
			amount = KVVolume(U32(body, pos+4))
			pos += 8
		}
		var upc, dnc int64
		if index && pos+4 <= len(body) {
			upc = int64(U16(body, pos))
			dnc = int64(U16(body, pos+2))
			pos += 4
		}
		o := float64(od+preBase) / 1000.0
		base2 := od + preBase
		c := float64(base2+cd) / 1000.0
		h := float64(base2+hd) / 1000.0
		l := float64(base2+ld) / 1000.0
		preBase = base2 + cd
		out = append(out, Bar{
			D: stamp,
			O: PyRound(o, 3), H: PyRound(h, 3), L: PyRound(l, 3), C: PyRound(c, 3),
			Vol: vol, Amount: amount, Up: upc, Down: dnc,
		})
	}
	return out
}

// ParseTicksPage 解析单页 0x0fb5 响应（不含翻页循环）。
func ParseTicksPage(body []byte) ([]Tick, int) {
	if len(body) < 6 {
		return nil, 0
	}
	num := int(U16(body, 0))
	if num == 0 {
		return nil, 0
	}
	pos := 6
	lastPrice := int64(0)
	out := make([]Tick, 0, num)
	for i := 0; i < num; i++ {
		if pos+2 > len(body) {
			break
		}
		tmin := int(U16(body, pos))
		pos += 2
		d, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		v, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		bs, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		if _, p, err = GetPrice(body, pos); err != nil {
			break
		}
		pos = p
		lastPrice += d
		out = append(out, Tick{
			Time:  pad2(tmin/60) + ":" + pad2(tmin%60),
			Price: PyRound(float64(lastPrice)/100.0, 4),
			Vol:   v,
			BS:    bs,
		})
	}
	return out, num
}

// ParseMinuteAt 解析 0x0fb4 响应体（某天分时，含当天）。
func ParseMinuteAt(body []byte) []MinutePoint {
	if len(body) < 8 {
		return nil
	}
	num := int(U16(body, 0))
	pos := 6
	last := int64(0)
	res := make([]MinutePoint, 0, num)
	for i := 0; i < num; i++ {
		d, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		_, p, err = GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		vol, p, err := GetPrice(body, pos)
		if err != nil {
			break
		}
		pos = p
		last += d
		res = append(res, MinutePoint{Time: MinLabel(i), Price: PyRound(float64(last)/100.0, 4), Vol: vol})
	}
	return res
}

// MinLabel 0x0fb4 不带时间戳，按连续竞价顺序还原：09:30-11:29、13:00-14:59。
func MinLabel(i int) string {
	var m int
	if i < 120 {
		m = 9*60 + 30 + i
	} else {
		m = 13*60 + (i - 120)
	}
	return pad2(m/60) + ":" + pad2(m%60)
}

// ParseSecurityCount 0x044e：body 只有 2 字节 num(H)。
func ParseSecurityCount(body []byte) int {
	if len(body) < 2 {
		return 0
	}
	return int(U16(body, 0))
}

// ParseSecurityList 解析 0x0450 一页（29 字节/条）。cnt 只做本地截断。
func ParseSecurityList(body []byte, market, cnt int) []SecRow {
	if len(body) < 2 {
		return nil
	}
	num := int(U16(body, 0))
	if cnt < 1 {
		cnt = 1
	}
	if cnt > SecPage {
		cnt = SecPage
	}
	pos := 2
	out := make([]SecRow, 0, num)
	for i := 0; i < num; i++ {
		if pos+29 > len(body) {
			break // 短包兜底：宁可少给也不抛
		}
		if i >= cnt {
			break
		}
		code := ASCIIReplace(body[pos : pos+6])
		volunit := int64(U16(body, pos+6))
		name := GBKDecodeTrim(body[pos+8 : pos+16])
		rev1 := body[pos+16 : pos+20]
		dec := int64(body[pos+20])
		preRaw := U32(body, pos+21)
		rev2 := body[pos+25 : pos+29]
		pos += 29
		out = append(out, SecRow{
			Code: code, Name: name, Volunit: volunit, Decimal: dec,
			PreClose: PyRound(KVVolume(preRaw), 4),
			Rev1:     hex.EncodeToString(rev1),
			Rev2:     hex.EncodeToString(rev2),
			Market:   int64(market),
		})
	}
	return out
}

// ---------------- 命令方法 ----------------

// Quotes 五档实时行情。只在「只握手 1+2」的会话里有数据。
func (c *Client) Quotes(codes []CodeReq) ([]Quote, error) {
	if len(codes) <= 0 {
		return nil, nil
	}
	body, err := c.Request(PkgQuotes(codes))
	if err != nil {
		return nil, err
	}
	return ParseQuotes(body), nil
}

// QuoteOne 便捷：单只。
func (c *Client) QuoteOne(market int, code string) (*Quote, error) {
	qs, err := c.Quotes([]CodeReq{{market, code}})
	if err != nil || len(qs) == 0 {
		return nil, err
	}
	return &qs[0], nil
}

// Bars K 线。index 默认按代码是否 88 开头猜。
func (c *Client) Bars(market int, code string, category, start, count int, index *bool) ([]Bar, error) {
	idx := strings.HasPrefix(code, "88")
	if index != nil {
		idx = *index
	}
	body, err := c.Request(PkgBars(market, code, category, start, count))
	if err != nil {
		return nil, err
	}
	return ParseBars(body, category, idx), nil
}

// HistoryTicks 历史分笔（含当日），自动翻页 + 按时间稳定排序（不同站点翻页顺序不一致）。
func (c *Client) HistoryTicks(market int, code string, date int, maxRows int) ([]Tick, error) {
	out := make([]Tick, 0, 2048)
	start := 0
	for {
		body, err := c.Request(PkgHistoryTicks(date, market, code, start, TickPage))
		if err != nil {
			return nil, err
		}
		page, num := ParseTicksPage(body)
		if num == 0 {
			break
		}
		out = append(out, page...)
		start += num
		if num < TickPage || (maxRows > 0 && len(out) >= maxRows) {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time < out[j].Time })
	return out, nil
}

// MinuteAt 某天分时（含当天）。
func (c *Client) MinuteAt(market int, code string, date int) ([]MinutePoint, error) {
	body, err := c.Request(PkgMinuteAt(date, market, code))
	if err != nil {
		return nil, err
	}
	return ParseMinuteAt(body), nil
}

// SecurityCount 品种数量。
func (c *Client) SecurityCount(market int) (int, error) {
	body, err := c.Request(PkgSecurityCount(market))
	if err != nil {
		return 0, err
	}
	return ParseSecurityCount(body), nil
}

// SecurityList 证券列表一页。
func (c *Client) SecurityList(market, start, count int) ([]SecRow, error) {
	if start < 0 || start > 65534 {
		return nil, errors.New("security_list: start 必须落在 0..65534（实测 65535 会弄死连接）")
	}
	body, err := c.Request(PkgSecurityList(market, start))
	if err != nil {
		return nil, err
	}
	return ParseSecurityList(body, market, count), nil
}

// SecurityNames 抓全某市场 code->name（含指数/板块/债券/基金）。
// 注意沪深同码不同标的，调用方必须按 market 分开存。
func (c *Client) SecurityNames(market int, maxPages int, maxRows int) map[string]string {
	if maxPages < 1 {
		maxPages = 1
	}
	names := map[string]string{}
	start := 0
	for i := 0; i < maxPages; i++ {
		rows, err := c.SecurityList(market, start, SecPage)
		if err != nil {
			break // 连接被弄脏就到此为止，别丢掉已抓到的名字
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			names[r.Code] = r.Name
		}
		if (maxRows > 0 && len(names) >= maxRows) || len(rows) < SecPage {
			break
		}
		start += len(rows)
	}
	return names
}

// FileTicket 板块文件票据（0x02c5）。
func (c *Client) FileTicket(name string) ([]byte, error) {
	return c.Request(PkgFileTicket(name))
}

// FileChunk 板块文件分块（0x06b9），返回去掉 4 字节块头之后的内容。
func (c *Client) FileChunk(name string, offset, size int) ([]byte, error) {
	if size <= 0 {
		size = BlockChunk
	}
	data, err := c.Request(PkgFileChunk(name, offset, size))
	if err != nil {
		return nil, err
	}
	if len(data) > 4 {
		return data[4:], nil
	}
	return nil, nil
}

// GetBlockFile 在线下载一个板块文件（失败返回空）。
func (c *Client) GetBlockFile(name string, maxChunks int) []byte {
	if name == "" {
		return nil
	}
	if maxChunks <= 0 {
		maxChunks = 200
	}
	if _, err := c.FileTicket(name); err != nil {
		// 票据拿不到也照样能取块（实测）
	}
	out := make([]byte, 0, 64*1024)
	for i := 0; i < maxChunks; i++ {
		chunk, err := c.FileChunk(name, len(out), BlockChunk)
		if err != nil || len(chunk) == 0 {
			break
		}
		out = append(out, chunk...)
		if len(chunk) < BlockChunk {
			break // 短块 = 文件尾
		}
	}
	return out
}

// DayBar 用历史分笔聚合某天有成交的 OHLC；无成交返回 nil。
func (c *Client) DayBar(market int, code string, date int, maxRows int) (*BarOHLC, error) {
	ticks, err := c.HistoryTicks(market, code, date, maxRows)
	if err != nil {
		return nil, err
	}
	ps := make([]float64, 0, len(ticks))
	for _, t := range ticks {
		if t.Vol > 0 {
			ps = append(ps, t.Price)
		}
	}
	if len(ps) == 0 {
		return nil, nil
	}
	hi, lo := ps[0], ps[0]
	for _, p := range ps {
		if p > hi {
			hi = p
		}
		if p < lo {
			lo = p
		}
	}
	return &BarOHLC{O: ps[0], H: hi, L: lo, C: ps[len(ps)-1], N: len(ps)}, nil
}

// BarOHLC 分笔聚合出来的单日 OHLC。
type BarOHLC struct {
	O, H, L, C float64
	N          int
}
