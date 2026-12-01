package engine

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"dingpan/internal/tdx"
)

// PriceVol 一档盘口（价, 量[手]），对应 Python 行情字典里 bid/ask 的五元组元素。
// JSON 形态是 [价, 量] 两元数组 —— 与 Python 的 bid/ask 完全一致（前端拿到的形状也一样）。
type PriceVol struct {
	P float64 `json:"p"`
	V float64 `json:"v"`
}

func (p PriceVol) MarshalJSON() ([]byte, error) {
	return []byte(`[` + strconv.FormatFloat(p.P, 'g', -1, 64) + `,` +
		strconv.FormatFloat(p.V, 'g', -1, 64) + `]`), nil
}

func (p *PriceVol) UnmarshalJSON(b []byte) error {
	var arr []float64
	if err := json.Unmarshal(b, &arr); err == nil {
		if len(arr) > 0 {
			p.P = arr[0]
		}
		if len(arr) > 1 {
			p.V = arr[1]
		}
		return nil
	}
	var obj struct {
		P float64 `json:"p"`
		V float64 `json:"v"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		return err
	}
	p.P, p.V = obj.P, obj.V
	return nil
}

// Quote 归一后的行情记录：tdx_quotes / tx_quotes / static 三处的字典在这里合并成一个结构。
// JSON 字段名与 Python 行情字典的键一致（price/prev_close/open/high/low/vol_hand/bid/ask/
// qtime/amount_wan/turnover/float_mv_yi/limit_up/limit_down/src/pre_open/limit_src）。
type Quote struct {
	Code      string      `json:"code"`
	Name      string      `json:"name"`
	Price     float64     `json:"price"`
	PrevClose float64     `json:"prev_close"`
	Open      float64     `json:"open"`
	High      float64     `json:"high"`
	Low       float64     `json:"low"`
	VolHand   float64     `json:"vol_hand"`
	Vol       float64     `json:"vol,omitempty"`
	Amount    float64     `json:"amount,omitempty"`
	Bid       [5]PriceVol `json:"bid"`
	Ask       [5]PriceVol `json:"ask"`
	Qtime     string      `json:"qtime"`
	QtimeSrc  string      `json:"qtime_src"`
	AmountWan float64     `json:"amount_wan"`
	Turnover  float64     `json:"turnover"`
	FloatMvYi float64     `json:"float_mv_yi"`
	LimitUp   float64     `json:"limit_up"`
	LimitDown float64     `json:"limit_down"`
	Src       string      `json:"src"`
	PreOpen   bool        `json:"pre_open"`
	LimitSrc  string      `json:"limit_src"`
	Mkt       int         `json:"mkt"`
}

// LimitRatio 涨跌幅上限：创业板/科创板 20%、北交所 30%、主板 10%（ST 5%）。
func LimitRatio(code string, mkt int, isST bool) float64 {
	c := code
	if len(c) >= 2 && (c[:2] == "30" || c[:2] == "68") {
		return 0.20
	}
	if mkt == 2 || (len(c) >= 2 && (c[:2] == "43" || c[:2] == "83" || c[:2] == "87" || c[:2] == "92")) {
		return 0.30
	}
	if isST {
		return 0.05
	}
	return 0.10
}

// LimitPrice 涨停价 = 昨收×(1+上限) 四舍五入到分。
//
// 坑：不能用 tdx.PyRound（那是 Python round 的半偶舍入），交易所是「+0.5 截断」。
// 实测 10.53×1.1=11.583 → 11.58；12.34×1.1=13.574 → 13.57；round 会给 13.57 但对 11.575
// 这种半偶点会差一分，所以照搬 Python 的 int(x*100+0.5)/100。
func LimitPrice(prev, ratio float64) float64 {
	if prev <= 0 {
		return 0
	}
	return math.Trunc(prev*(1.0+ratio)*100.0+0.5) / 100.0
}

// LimitDownPrice 跌停价（_derive_limits 里的 dn），同样 +0.5 截断，且不小于 0。
func LimitDownPrice(prev, ratio float64) float64 {
	if prev <= 0 {
		return 0
	}
	dn := math.Trunc(prev*(1.0-ratio)*100.0+0.5) / 100.0
	if dn < 0 {
		return 0
	}
	return dn
}

// BandRefutedByPrint 「名字给的窄档」有没有被**当日已经打印出来的成交**推翻。
//
// 背景（2026-12-01 用户报「一些 ST/*ST 既无首封又无末封」）：主板 ST 是 ±5%，这一档只能从
// 名字里读；可站点自己送来的价格会互相打架 —— 现场 603378 名字是「*ST亚士」，当日昨收 3.25、
// 最高 3.58、收 3.58（+10.15%，正好 = 3.25×1.1），130 根日K 里 3 根 >9.5%、还有 -10.00%。
// 名字说是 5% 档，价格说它是 10% 档。**盯盘盯的是价格**：档位取错，涨停价就错，
// 于是 状态判成「触板」（买一不在那个假涨停价上）、首封/末封/开板/封板段 全部对不上，
// 连板链还被 LUFlags 的 suspect（疑除权）断掉。
//
// 所以名字只是**先验**，当日成交是**事实**。判据（两条都要满足才算推翻）：
//  1. 有成交落在窄档之外（高于窄档涨停价，或低于窄档跌停价）—— 真按窄档限速的票不可能有这种成交；
//  2. 而且它仍在板块默认档之内（|幅度| ≤ 宽档 + bandRefuteTol）—— 超出宽档的那种（±11%、-30%）
//     不当作档位证据：那更像除权/复牌的缺口，交给 LUFlags 标 suspect，别在这儿顺手改档。
//
// 只看**成交价**（High/Low/Close/Price），不看盘口挂单：挂单可以挂在涨停价外面，成交不行。
// prev/hi/lo 任一无效（<=0）→ 不改档（宁可用名字，也别拿脏数改判）。
const bandRefuteTol = 0.006 // 宽档之外再留 0.6 个百分点的余地，超过就当作非档位事件

func BandRefutedByPrint(prev, hi, lo, narrow, wide float64) bool {
	if prev <= 0 || narrow <= 0 || wide <= 0 || wide <= narrow {
		return false
	}
	up, dn := LimitPrice(prev, narrow), LimitDownPrice(prev, narrow)
	wideUp, wideDn := LimitPrice(prev, wide), LimitDownPrice(prev, wide)
	if hi > 0 && hi > up+PriceEPS {
		return hi <= wideUp+prev*bandRefuteTol
	}
	if lo > 0 && lo < dn-PriceEPS {
		return lo >= wideDn-prev*bandRefuteTol
	}
	return false
}

// bandRefuteMinBars 推翻「名字给的窄档」至少要有几条独立的档位证据。
//
// 为什么不是 1 条：单根越界可能是脏数据（前收取自除权那天、某根 K 线本身坏了），
// 而 LUFlags 对这种情况本来就有说法 —— 标 suspect（疑除权）、断掉连板链，宁少不错
// （`TestLUFlagsGuards` 就钉着这条：ST 单日 +9.97% 不算涨停）。
// 2026-12-01 现场的 28 只主板「ST」行，130 根窗口里越出 ±5.6% 的根数是 **9~76 根**
// （探针 goapp/debug/stprobe），全是 ±10% 的交易史 ⇒ 名字那一档整个错，两条证据远远不够。
const bandRefuteMinBars = 2

// BandRefuteCount 窗口里有多少根 K 线的成交「越出窄档、但仍在宽档之内」，即几条档位证据。
// 超出宽档的那些不计入（除权/复牌缺口不是档位证据，留给 suspect 标）。
func BandRefuteCount(bars []Bar, narrow, wide float64) int {
	n := 0
	for i := 1; i < len(bars); i++ {
		if BandRefutedByPrint(bars[i-1].C, bars[i].H, bars[i].L, narrow, wide) {
			n++
		}
	}
	return n
}

// BandRefuteCountBefore 同 `BandRefuteCount`，但只看 `D < before` 那几天。
//
// 为什么要把当日那根剔掉：它往往就是**本轮五档刷出来的**（`patchTodayBar` 把 quote 的
// 现价/日高写进今天那根），再和当日这笔成交一起数，就是把**同一条证据数了两遍** ——
// 「至少两条」的门槛当场形同虚设（一根坏数据就够改档了）。所以界面那条只数**往日**，
// 当日这一笔另算。连板那条（`BoardRatio`）手里没有 quote，照常全窗口数。
func BandRefuteCountBefore(bars []Bar, narrow, wide float64, before int) int {
	n := 0
	for i := 1; i < len(bars); i++ {
		if bars[i].D >= before {
			continue
		}
		if BandRefutedByPrint(bars[i-1].C, bars[i].H, bars[i].L, narrow, wide) {
			n++
		}
	}
	return n
}

// IsLimitBar 收盘涨停判定：收盘价=涨停价 且 收盘就是当日最高。
//
// 坑：直接拿「收盘/前收 ≥ 1.10」判会因分级别离散化漏掉 9.98%/10.03% 这类板，
// 必须先按前收算出涨停价（LimitPrice）再比。
func IsLimitBar(prev, close, high, ratio float64) bool {
	return isLimitBarEps(prev, close, high, ratio, PriceEPS)
}

func isLimitBarEps(prev, close, high, ratio, eps float64) bool {
	if prev <= 0 || close <= 0 {
		return false
	}
	lim := LimitPrice(prev, ratio)
	return close >= lim-eps && close >= high-eps
}

// IsAtLimit 现价是否（按容差）在涨停价上。
func IsAtLimit(q *Quote) bool {
	if q == nil || q.LimitUp <= 0 {
		return false
	}
	return q.Price >= q.LimitUp-PriceEPS
}

// IsSealed 封板判定：现价=涨停价，且买一挂在涨停价上，且卖一为空（无卖出挂单）。
func IsSealed(q *Quote) bool {
	if q == nil || q.LimitUp <= 0 || !IsAtLimit(q) {
		return false
	}
	bidP, bidV := q.Bid[0].P, q.Bid[0].V
	askP, askV := q.Ask[0].P, q.Ask[0].V
	atBid := math.Abs(bidP-q.LimitUp) < PriceEPS
	noAsk := askV <= 0 || askP <= 0 || (askP >= q.LimitUp-PriceEPS && askV <= 0)
	return atBid && bidV > 0 && noAsk
}

// SealAmount 封单金额 = 涨停价 × 买一量(手) × 100（与东财涨停池口径一致）。
func SealAmount(q *Quote) float64 {
	limit := q.LimitUp
	if limit == 0 {
		limit = q.Price
	}
	return tdx.PyRound(limit*q.Bid[0].V*100.0, 0)
}

// BoardType 板型：一字 / 开板一字 / 竞价板 / 秒板 / 早盘 / 盘中 / 午后尾段 / 尾盘。
func BoardType(first string, openPrice, limit float64, openTimes int) string {
	if first == "" || first == "-" {
		return "-"
	}
	t := strings.ReplaceAll(first, ":", "")
	oneWord := limit > 0 && openPrice > 0 && openPrice >= limit-PriceEPS
	if oneWord && openTimes == 0 {
		return "一字板"
	}
	if oneWord {
		return "开板一字"
	}
	switch {
	case t <= "092510":
		return "竞价板"
	case t <= "093100":
		return "秒板"
	case t >= "145000":
		return "尾盘板"
	case t <= "100000":
		return "早盘板"
	case t >= "140000":
		return "午后尾段"
	}
	return "盘中板"
}

// HasBook 盘口是否有五档数据。收盘后（实测 15:01）腾讯 HTTP 的五档全为 0，只剩成交价，
// 这种记录不能参与判定级对拍，否则会把整天的涨停股都误报成「分歧」。
func HasBook(q *Quote) bool {
	if q == nil {
		return false
	}
	for i := 0; i < 5; i++ {
		if q.Bid[i].P > 0 || q.Bid[i].V > 0 || q.Ask[i].P > 0 || q.Ask[i].V > 0 {
			return true
		}
	}
	return false
}

// RTDiffItem 判定级对拍的一条不一致。
type RTDiffItem struct {
	What string `json:"what"`
	A    any    `json:"a"`
	B    any    `json:"b"`
}

// RTCompare 只比「会不会改变结果」的东西，避开 1-3 秒取数时差的噪音。
// 返回 (判定不一致项, 价格相对差%, 封单金额相对差%)，对应 zt_monitor.rt_compare。
func RTCompare(q1, q2 *Quote) ([]RTDiffItem, float64, float64) {
	var bad []RTDiffItem
	l1, l2 := q1.LimitUp, q2.LimitUp
	if l1 != 0 && l2 != 0 && math.Abs(l1-l2) > 0.005 {
		bad = append(bad, RTDiffItem{What: "涨停价", A: l1, B: l2})
	}
	if IsAtLimit(q1) != IsAtLimit(q2) {
		bad = append(bad, RTDiffItem{What: "触及涨停", A: q1.Price, B: q2.Price})
	}
	if IsSealed(q1) != IsSealed(q2) {
		bad = append(bad, RTDiffItem{What: "封板判定", A: q1.Bid, B: q2.Ask})
	}
	p1, p2 := q1.Price, q2.Price
	pdiff := 0.0
	if p1 != 0 && p2 != 0 {
		pdiff = math.Abs(p1-p2) / p2 * 100.0
	}
	s1, s2 := 0.0, 0.0
	if IsSealed(q1) {
		s1 = SealAmount(q1)
	}
	if IsSealed(q2) {
		s2 = SealAmount(q2)
	}
	sdiff := 0.0
	if math.Max(s1, s2) != 0 {
		sdiff = math.Abs(s1-s2) / math.Max(s1, s2) * 100.0
	}
	return bad, pdiff, sdiff
}
