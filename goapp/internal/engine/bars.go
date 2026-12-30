package engine

// ---------------------------------------------------------------------------
// 日K / 名称表 / 7709 取数适配 / 交易日历 —— zt_monitor.py 里「日线 + 连板」那一层。
//
//	名称表        Monitor.name_map / sect_names→NameMap（Python 用 (market,code) 与 code 两种键）
//	取数适配      bt.get_cli() 的 7709 客户端→TDXSource（Source 的实现，带互斥锁）
//	日K          norm_bars→NormBars  fetch_bars→FetchBars
//	涨停判定      board_ratio→BoardRatio  lu_flags→LUFlags  streak→Streak  wave→Wave
//	连板条目      lianban_from_bars→LianbanInfo / LianbanFromBars
//	全市场池      market_zt_pool→MarketZTPool（内部 _absorb→absorbPool，meta 字段名照搬）
//	分时兜底源    em_minute_bars→MinuteHigh  tx_minute→MinuteCum（HTTPMinute 钩子，默认不调）
//	日历          trade_calendar→TradeCalendar  Monitor.prev_trade_day→PrevTradeDay
//	日历判死      knownNonTradeDay（复盘 §7-A4/A5：这天不是交易日就别去问站点）
// ---------------------------------------------------------------------------

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	"dingpan/internal/tdx"
)

// itoa 是包内整数→字符串的小助手（日期 int 落到缓存键/来源标签上）。
func itoa(v int) string { return strconv.Itoa(v) }

// Bar 一根（不复权）日K，字段名与 bars_cache_YYYYMMDD.json 里的完全一致：
// d=YYYYMMDD 整数、o/h/l/c 价、v 成交量(手)、a 成交额(元)。
type Bar struct {
	D int     `json:"d"`
	O float64 `json:"o"`
	H float64 `json:"h"`
	L float64 `json:"l"`
	C float64 `json:"c"`
	V float64 `json:"v"`
	A float64 `json:"a"`
}

// CodeMkt 一只股票的市场+代码。
type CodeMkt struct {
	Code string
	Mkt  int
}

// nameStore 真正持有两张表 + 读写锁。用指针包一层是为了 NameMap 可以按值传来传去
// 而所有副本共享同一份数据与同一把锁。
type nameStore struct {
	mu     sync.RWMutex
	byMkt  map[[2]any]string
	byCode map[string]string
}

// NameMap 代码→名称。Python 的 names 支持 (market,code) 与 code 两种键，这里同样分开存。
//
// **必须并发安全**：界面里 boot() 之后有个后台 goroutine（fillNames，补证券列表名称，
// 要十几秒）在写，而同一时刻扫描循环、周期快照、行渲染都在读。之前是裸 map，
// 直接 `fatal error: concurrent map read and map write`——那是**不可 recover** 的致命错误。
type NameMap struct{ s *nameStore }

func NewNameMap() NameMap {
	return NameMap{s: &nameStore{byMkt: map[[2]any]string{}, byCode: map[string]string{}}}
}

func (n NameMap) Get(mkt int, code string) string {
	st := n.s
	if st == nil {
		return ""
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	if v := st.byMkt[[2]any{mkt, code}]; v != "" {
		return v
	}
	return st.byCode[code]
}

// GetCode 只查「按代码」的那半张表（对应 Python 的 names.get(code)）。
func (n NameMap) GetCode(code string) string {
	st := n.s
	if st == nil {
		return ""
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.byCode[code]
}

// Set 写 (market,code) 键。
func (n NameMap) Set(mkt int, code, name string) {
	st := n.s
	if st == nil {
		return
	}
	st.mu.Lock()
	st.byMkt[[2]any{mkt, code}] = name
	st.mu.Unlock()
}

// SetCode 写 code 键（Python 侧只在 00/30 前缀时写，调用方自己判前缀）。
func (n NameMap) SetCode(code, name string) {
	st := n.s
	if st == nil {
		return
	}
	st.mu.Lock()
	st.byCode[code] = name
	st.mu.Unlock()
}

// Len 两张表的条目数（诊断/测试用）。
func (n NameMap) Len() (mkt int, code int) {
	st := n.s
	if st == nil {
		return 0, 0
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	return len(st.byMkt), len(st.byCode)
}

// NameOf 按 (market,code) → code 两级查名称；mkt 不确定时用代码表里的市场号再试一次。
// 这是 Go 版的名称来源：Python 用 HTTP 静态快照带名称，Go 不走 HTTP，
// 名称全从这里来（7709 证券列表 0x0450 + tdxhy.cfg，覆盖面比 HTTP 还好）。
func (m *Engine) NameOf(code string, mkt int) string {
	if nm := m.Names.Get(mkt, code); nm != "" {
		return nm
	}
	if mm, ok := m.CodeTable[code]; ok && mm != mkt {
		if nm := m.Names.Get(mm, code); nm != "" {
			return nm
		}
	}
	return ""
}

// Source 7709 取数的最小接口（本包不碰网络，实现由 api 层注入）。
// 对应 Python 侧 tdx_proto.TDClient 的 bars / minute_at / history_ticks / quotes。
type Source interface {
	Bars(market int, code string, category, start, count int) ([]tdx.Bar, error)
	MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error)
	HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error)
	Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error)
}

// TDXSource 把 *tdx.Client 适配成 Source。
//
// **必须加锁**：一条 7709 连接不能并发用（请求与应答会串），而界面这边取数是并发的——
// 扫描循环、分时/日K 图表、周期快照、逐笔回补各在自己的 goroutine 里。
// 不加锁的现场（都实测过）：分时的绑定调用永远等不到响应、`候选扫描不完整：响应体不完整`、
// 名称表(0x0450)每边只拿到第一页。
type TDXSource struct {
	mu sync.Mutex
	C  *tdx.Client
}

// ReplaceClient 与图表、扫描共用同一把会话锁，切换时不打断在途请求。
func (s *TDXSource) ReplaceClient(c *tdx.Client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.C != nil && s.C != c {
		_ = s.C.Close()
	}
	s.C = c
}

func NewTDXSource(c *tdx.Client) *TDXSource { return &TDXSource{C: c} }

// Close 关掉这条会话（并行扫全市场池时，每个分片各拨一条，扫完就关）。
// 锁内关：可能还有别的调用在排队等这把锁，关之前先让它们在途的请求落地。
func (s *TDXSource) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.C == nil {
		return nil
	}
	return s.C.Close()
}

// 名称表换日重载与行情和图表共用同一条连接。
func (s *TDXSource) SecurityNames(market, pages, limit int) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.C.SecurityNames(market, pages, limit)
}

func (s *TDXSource) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	idx := IsIndexBarCode(market, code)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.C.Bars(market, code, category, start, count, &idx)
}

// IsIndexBarCode 这个 0x052d 请求的响应里有没有「上涨/下跌家数」那 4 个字节。
//
// 坑（跨语言对拍抓到的）：tdx.Client 默认只按「代码 88 开头」猜，但 000001（沪/上证指数）
// 这一类指数**也**带这 4 个字节；不显式按指数解就会把涨跌家数当价差累加进去，
// 解出 94045021 这种垃圾日期 → 交易日历整个废掉（Python 的 trade_calendar 就是显式 index=True）。
// 注意必须连市场号一起判：000001 在深市是平安银行（个股），在沪市才是上证指数。
func IsIndexBarCode(market int, code string) bool {
	if strings.HasPrefix(code, "88") || strings.HasPrefix(code, "399") {
		return true
	}
	// 沪市(market=1)的 000xxx 全是上证系列指数（深市 000xxx 才是平安银行这类个股）
	return market == 1 && strings.HasPrefix(code, "000")
}

func (s *TDXSource) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.C.MinuteAt(market, code, date)
}

func (s *TDXSource) HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.C.HistoryTicks(market, code, date, maxRows)
}

func (s *TDXSource) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.C.Quotes(pairs)
}

// MinuteHigh 东财 1 分钟K 的一条（时间 'HHMM'、该分钟最高价），对应 em_minute_bars 的元素。
type MinuteHigh struct {
	HM   string
	High float64
}

// MinuteCum 腾讯分时的一个点（价、**累计**量），对应 tx_minute 的元素；MinuteSeries 会差分成分钟量。
type MinuteCum struct {
	HM    string
	Price float64
	Cum   float64
}

// HTTPMinute 可选的 HTTP 兜底钩子（东财 1 分钟K / 腾讯分时）。
// HTTP 源本身不在 P2 移植范围：Go 版刻意不调用它，Engine.HTTP 默认为 nil
// （等价于 Python 那边「腾讯返回空」这一支）。测试里塞个桩就能把回补路径整条跑通。
type HTTPMinute interface {
	EmMinuteBars(market int, code, date string) ([]MinuteHigh, error)
	TXMinute(market int, code string) ([]MinuteCum, error)
}

// ---------------- 日K 归一 ----------------

// NormBars 7709 K 线原始结果（'d' 是 '20261111' 字符串）→ 升序 []Bar，对应 norm_bars。
//
// 坑：'d' 前 8 位不是数字的根（分钟/日线混排时带时间的 '20260208 09:30'）必须丢掉，
// 否则交易日历里会多出「一天多根」，PrevTradeDay/回退全乱。
func NormBars(raw []tdx.Bar) []Bar {
	out := make([]Bar, 0, len(raw))
	for _, b := range raw {
		d := firstN(b.D, 8)
		if !isDigits(d) {
			continue
		}
		out = append(out, Bar{D: atoiQuick(d), O: b.O, H: b.H, L: b.L, C: b.C,
			V: b.Vol, A: b.Amount})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].D < out[j].D })
	return out
}

// FetchBars 一只票的日线（0x052d，category=9，含当天，不复权）。对应 fetch_bars。
// 一次请求就够，不翻页；取不到就返回空（调用方按「无 K 线」计数）。
func FetchBars(code string, mkt int, src Source, count int) []Bar {
	if src == nil || code == "" {
		return nil
	}
	if count <= 0 {
		count = PoolCount
	}
	raw, err := src.Bars(mkt, code, 9, 0, count)
	if err != nil {
		return nil
	}
	return NormBars(raw)
}

// ---------------- 涨跌停档位 / 逐根判定 / 连板 / 波段 ----------------

// BoardRatio 这只票用哪档涨跌幅上限，以及依据。返回 (ratio, 依据标签)，对应 board_ratio。
//
// 创业板/科创板 20%、北交所 30% 由代码定死；主板 10% / ST 5%：
//
//	名称可用 -> 按名称（含 ST 就是 5%）；
//	名称不可用 -> 用 K 线反推：窗口里出现过 >5.5% 的单日波动 => 必不是 ST => 10%；
//	             一次都没有 => 按 5% 试（并在依据里标 'bars5?'，对拍会单独列出来）。
//
// 坑：无名票按 5% 判会把主板票的 +10% 也认成涨停（假板），所以反推这一支必须留依据标签。
func BoardRatio(code string, mkt int, bars []Bar, name string) (float64, string) {
	nm := strings.ToUpper(name)
	base := LimitRatio(code, mkt, false)
	if base != 0.10 {
		return base, "board"
	}
	if strings.Contains(nm, "ST") {
		// 名字只是**先验**：2026-12-01 现场 28 只主板 ST 行的名字说 5% 档，可站点自己送来的
		// 交易史全是 ±10%（130 根里越出 ±5.6% 的有 9~76 根；603378 今天收 3.58 = 3.25×1.1，
		// 全天封死）。按 5% 档判：真封在 +10% 的整天判成触板（首封/末封全空），
		// 而「收 +6% 且收=当日最高」这种反倒被算成板（假板、连板虚增、开板次数是编的）。
		// 所以窗口里攒够 `bandRefuteMinBars` 条档位证据就改回板块档；
		// 只有一根越界（可能是除权缺口/脏数据）→ 维持名字那一档，让 LUFlags 标 suspect。
		// 判据与界面那条（Engine.bandFor）共用 `BandRefutedByPrint`/`BandRefuteCount`，
		// 两边必须同一口径，否则「界面上的涨停价」和「连板判定」会各说一套。
		if base > 0.05 && BandRefuteCount(bars, 0.05, base) >= bandRefuteMinBars {
			return base, "price-over-name"
		}
		return 0.05, "name"
	}
	if nm != "" {
		return 0.10, "name"
	}
	mx := 0.0
	for i := 1; i < len(bars); i++ {
		prev := bars[i-1].C
		if prev <= 0 {
			continue
		}
		for _, v := range []float64{bars[i].C, bars[i].H, bars[i].O} {
			if v > 0 {
				mx = math.Max(mx, math.Abs(v/prev-1.0))
			}
		}
	}
	if mx > StMaxMove {
		return 0.10, "bars"
	}
	if mx > 0 {
		return 0.05, "bars5?"
	}
	return 0.10, "bars-default"
}

// LUFlag 一根日线的涨停判定，字段名与 lu_flags 的返回字典一致。
type LUFlag struct {
	D       int     `json:"d"`
	Prev    float64 `json:"prev"`
	Lim     float64 `json:"lim"`
	Lu      bool    `json:"lu"`
	Touch   bool    `json:"touch"`
	Suspect bool    `json:"suspect"`
}

// LUFlags 逐根判定：收盘涨停 / 盘中触及 / 判定不可信(suspect)。对应 lu_flags。
//
// suspect 的三种情况：第一根（没有前收）、除权除息或停牌复牌造成开盘缺口超出涨跌停范围、
// 新股上市初期无涨跌幅。suspect 这根不算涨停，并且会把连板链断掉（宁可少报也不瞎报）。
func LUFlags(bars []Bar, ratio float64) []LUFlag {
	out := make([]LUFlag, 0, len(bars))
	for i, b := range bars {
		if i == 0 {
			out = append(out, LUFlag{D: b.D, Prev: 0, Lim: 0, Lu: false, Touch: false,
				Suspect: true})
			continue
		}
		prev := bars[i-1].C
		o, h, c := b.O, b.H, b.C
		lim := LimitPrice(prev, ratio)
		bad := prev <= 0 || lim <= 0
		if !bad {
			bad = (c/prev-1.0 > ratio+0.025) || (h/prev-1.0 > ratio+0.025) ||
				math.Abs(o/prev-1.0) > ratio+0.025
		}
		lu := !bad && c >= lim-PriceEPS && c >= h-PriceEPS
		out = append(out, LUFlag{D: b.D, Prev: prev, Lim: lim, Lu: lu,
			Touch:   !bad && h >= lim-PriceEPS,
			Suspect: bad})
	}
	return out
}

// Streak 以 flags[idx] 结尾的连续收盘涨停根数（连板数）。对应 streak。idx<0 给 0。
func Streak(flags []LUFlag, idx int) int {
	n := 0
	i := idx
	for i >= 0 && i < len(flags) && flags[i].Lu {
		n++
		i--
	}
	return n
}

// Wave N天M板（自定口径）：从 idx 往前数，连续 gap 根没涨停就算波段结束。对应 wave。
// 返回 (N, M, [波段内涨停日期])；idx 当天不是收盘涨停时返回 (0, 0, 空)。
// N = 波段跨度（交易日根数，含 idx），M = 波段内收盘涨停次数。
//
// 口径（gap=4 / window=30）是跟东财逐只对拍标定出来的，别随手改。
func Wave(flags []LUFlag, idx, gap, window int) (int, int, []int) {
	if idx < 0 || idx >= len(flags) || !flags[idx].Lu {
		return 0, 0, []int{}
	}
	lo := idx - window + 1
	if lo < 0 {
		lo = 0
	}
	m, run, start := 0, 0, idx
	days := []int{}
	for i := idx; i >= lo; i-- {
		if flags[i].Lu {
			m++
			run = 0
			start = i
			days = append(days, flags[i].D)
		} else {
			run++
			if run >= gap {
				break
			}
		}
	}
	sort.Ints(days)
	return idx - start + 1, m, days
}

// LianbanInfo 一只票在 asof 当天的「日线涨停池条目」，字段名与 lianban_from_bars 的
// 返回字典逐字一致（21 个键）：写进 zt_pool_bars_cache.json 的 pool、以及 state 文件里
// 行的 _barsinfo，Python 读回去也能对上（夹具：cache_pool_bars.json、
// engine.json 的 lianban/zt_pool/cache_read/cache_write_shape 用例）。
type LianbanInfo struct {
	Asof        int     `json:"asof"`
	Code        string  `json:"code"`
	Mkt         int     `json:"mkt"`
	Name        string  `json:"name"`
	LianbanPrev int     `json:"lianban_prev"`
	LuToday     bool    `json:"lu_today"`
	TouchToday  bool    `json:"touch_today"`
	Lianban     int     `json:"lianban"`
	NDayNBoard  string  `json:"n_day_n_board"`
	NDay        [2]int  `json:"nday"`
	Boards      []int   `json:"boards"`
	Prev        float64 `json:"prev"`
	Close       float64 `json:"close"`
	Open        float64 `json:"open"`
	High        float64 `json:"high"`
	Limit       float64 `json:"limit"`
	Ratio       float64 `json:"ratio"`
	RatioSrc    string  `json:"ratio_src"`
	Suspect     bool    `json:"suspect"`
	OneWord     bool    `json:"one_word"`
	Bars        int     `json:"bars"`
}

// LianbanFromBars 日线 → 连板数 / N天M板 / 波段涨停日。对应 lianban_from_bars。
// asof 不给（0）就用最后一根。
//
// 返回 nil = 没有日线，或 asof 当天没有这根 K 线（停牌/未上市/开盘前还没有今天那根）——
// fill_lianban 靠这一支回退到「最后一根（昨天）」的口径，连板数不能被清空。
func LianbanFromBars(bars []Bar, code string, mkt int, name string, asof, gap, window int) *LianbanInfo {
	return LianbanFromBarsLimit(bars, code, mkt, name, asof, gap, window, 0)
}

// LianbanFromBarsLimit 同上，多一个 **knownLimit**：目标日已知的权威涨停价（7709 五档给的、
// 或东财/腾讯静态给的 `limit_up`）。红线是「涨停判定只用 7709」，而日K 里没有涨停价，只能按
// `昨收×(1+比例)` 反推 —— 这一步对北交所/创业板这种带小数的档位会差一分：
// 现场 2026-11-28：920092 汉鑫科技 11-26 收 18.92，18.92×1.3=24.596，交易所给的是 **24.59**，
// 而「+0.5 截断」算出 24.60 → 收盘 24.59 被判成「今日未封」，连板数被清成 0（Python 侧则被
// 东财池的 1 顶掉）。所以目标日有权威涨停价时一律用它，只有拿不到才回落到按比例推算。
func LianbanFromBarsLimit(bars []Bar, code string, mkt int, name string,
	asof, gap, window int, knownLimit float64) *LianbanInfo {
	if len(bars) == 0 {
		return nil
	}
	want := asof
	if want == 0 {
		want = bars[len(bars)-1].D
	}
	idx := -1
	for i, b := range bars {
		if b.D == want {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	ratio, rsrc := BoardRatio(code, mkt, bars, name)
	flags := LUFlags(bars, ratio)
	if knownLimit > 0 && idx >= 1 && bars[idx-1].C > 0 {
		// 权威涨停价覆盖目标日这一根（历史那几根只能继续按比例反推，见函数注释）
		b := bars[idx]
		f := flags[idx]
		f.Lim = knownLimit
		f.Lu = b.C >= knownLimit-PriceEPS && b.C >= b.H-PriceEPS
		f.Touch = b.H >= knownLimit-PriceEPS
		flags[idx] = f
		rsrc = "7709涨停价"
	}
	lb := Streak(flags, idx)
	n, m, days := Wave(flags, idx, gap, window)
	bar, fl := bars[idx], flags[idx]
	// 连板链里任何一根判定不可信（除权跳空、缺口超档）整条链都要标出来。
	suspect := fl.Suspect
	lo := idx - lb + 1
	if lo < 0 {
		lo = 0
	}
	for i := lo; i < idx; i++ {
		if flags[i].Suspect {
			suspect = true
			break
		}
	}
	nday := ""
	if lb != 0 {
		nday = itoa(n) + "天" + itoa(m) + "板"
	}
	oneWord := fl.Lu && bar.O > 0 &&
		math.Abs(bar.O-bar.C) <= PriceEPS &&
		math.Abs(bar.H-bar.C) <= PriceEPS &&
		math.Abs(bar.L-bar.C) <= PriceEPS
	return &LianbanInfo{
		Asof: want, Code: code, Mkt: mkt, Name: name,
		LianbanPrev: Streak(flags, idx-1),
		LuToday:     fl.Lu, TouchToday: fl.Touch,
		Lianban: lb, NDayNBoard: nday, NDay: [2]int{n, m}, Boards: days,
		Prev: fl.Prev, Close: bar.C, Open: bar.O, High: bar.H, Limit: fl.Lim,
		Ratio: ratio, RatioSrc: rsrc, Suspect: suspect, OneWord: oneWord,
		Bars: len(bars),
	}
}

// ---------------- 全市场日线涨停池 ----------------

// pool 统计，字段名与 Python 的 meta 一致：codes/got/no_bar/lu/err/partial/secs/threads
type PoolMeta struct {
	Codes   int     `json:"codes"`
	Got     int     `json:"got"`
	NoBar   int     `json:"no_bar"`
	Lu      int     `json:"lu"`
	Err     string  `json:"err"`
	Partial bool    `json:"partial"`
	Seconds float64 `json:"secs"`
	Threads int     `json:"threads"`
}

// MarketZTPool 全市场日线扫一遍，一次抓取同时给出多个日期的涨停池（每天只需要跑一次）。
// 对应 market_zt_pool。
//
// codes: 代码+市场号；dates: ['20261111', ...]
// 返回 ({date: {code: LianbanInfo}}, meta)；out 里每个日期都有键（可能为空池）。
//
// Python 用 workers>1 时每个线程各连一条 7709（同一连接不能并发请求）；Go 这层的 Source
// 已经带互斥锁（TDXSource），全市场扫描由 Engine.runPool 串行驱动，所以 threads 恒为 1。
// wall 是墙钟保护：站点慢到超过它就直接返回已算出的部分并标 partial，
// 绝不把盯盘循环拖死（这是"界面刷不出列表"那类事故的防线）。
func MarketZTPool(codes []CodeMkt, dates []string, src Source, names NameMap,
	count, gap, window int, wall float64) (map[string]map[string]*LianbanInfo, PoolMeta) {
	t0 := nowSec()
	out := make(map[string]map[string]*LianbanInfo, len(dates))
	for _, d := range dates {
		out[d] = map[string]*LianbanInfo{}
	}
	meta := PoolMeta{Codes: len(codes), Threads: 1}
	if len(codes) == 0 || len(dates) == 0 {
		meta.Err = "no-codes"
		return out, meta
	}
	for _, p := range codes {
		if nowSec()-t0 > wall {
			meta.Partial = true
			break
		}
		absorbPool(p.Code, p.Mkt, FetchBars(p.Code, p.Mkt, src, count), dates, out, names,
			gap, window, &meta)
	}
	meta.Seconds = tdx.PyRound(nowSec()-t0, 1)
	return out, meta
}

// absorbPool 把一只票的日线结果落到各个日期的池子里（对应 market_zt_pool 内部的 _absorb）。
// 名称口径与 Python 一致：先 (market,code)，再 code（NameMap.Get 就是这两级）。
func absorbPool(code string, mkt int, bars []Bar, dates []string,
	out map[string]map[string]*LianbanInfo, names NameMap,
	gap, window int, meta *PoolMeta) {
	if len(bars) == 0 {
		meta.NoBar++
		return
	}
	meta.Got++
	nm := names.Get(mkt, code)
	for _, d := range dates {
		info := LianbanFromBars(bars, code, mkt, nm, atoiQuick(d), gap, window)
		if info != nil && info.LuToday {
			out[d][code] = info
			meta.Lu++
		}
	}
}

// ---------------- 交易日历 ----------------

// TradeCalendar 交易日历：上证指数(000001/沪/指数口径)的日线日期，升序 int。
// 对应 zt_monitor.trade_calendar + Monitor.calendar。
func (m *Engine) TradeCalendar(force bool, count int) []int {
	m.calMu.Lock()
	defer m.calMu.Unlock()
	if len(m.Cal) == 0 || force {
		m.Cal = nil
		if m.Src != nil {
			if count <= 0 {
				count = 60
			}
			raw, err := m.Src.Bars(1, "000001", 9, 0, count)
			if err == nil {
				for _, b := range NormBars(raw) {
					m.Cal = append(m.Cal, b.D)
				}
			}
		}
	}
	return m.Cal
}

// PrevTradeDay 上一个交易日：直接用交易日历定位，不再逐日回找东财。
// 对应 Monitor.prev_trade_day：日历里 < d 的最大者；没有（d 落在日历头之前）给空串。
func (m *Engine) PrevTradeDay(date string) string {
	d := atoiQuick(date)
	if d == 0 {
		d = atoiQuick(m.Opts.Date)
	}
	cal := m.TradeCalendar(false, 0)
	for i := len(cal) - 1; i >= 0; i-- {
		if cal[i] < d {
			return itoa(cal[i])
		}
	}
	return ""
}

// knownNonTradeDay 只有当**已加载的交易日历覆盖了这一天**、而日历里没有它时，才返回 true。
//
// 这是「日历判死」（复盘 §7-A4/A5）唯一允许的判断形状：
//   - 日历还没取到（len==0）→ false：不能拿"我不知道"当"确定不是"；
//   - d 落在日历区间之外（太久远的复盘日 / 未来的日期）→ false：同样不覆盖，不判死；
//   - 覆盖且不含 d → true：周末/节假日，站点这天必然不给分时、也不会有涨停池。
//
// 只看已经在内存里的那份日历（boot 时已取，见 engine_source.boot），**不在这打网络**：
// 调用点在盯盘循环与后台 goroutine 里，判死失败退回原路径就行，不值得为它加一次往返。
func (m *Engine) knownNonTradeDay(d int) bool {
	cal := m.CachedCalendar()
	if d <= 0 || len(cal) == 0 {
		return false
	}
	lo, hi := cal[0], cal[len(cal)-1]
	if d < lo || d > hi {
		return false
	}
	for _, c := range cal {
		if c == d {
			return false
		}
	}
	return true
}

// NonTradeDay 给 api 层用的字符串口径：这一天确定不是交易日吗（日历已覆盖且不含它）。
func (m *Engine) NonTradeDay(date string) bool { return m.knownNonTradeDay(atoiQuick(date)) }

// note 打一行「取数旁路」说明（不影响判定、不进事件流）。没接出口就静默。
func (m *Engine) note(format string, a ...any) {
	if m.Note == nil {
		return
	}
	m.Note(fmt.Sprintf(format, a...))
}

// CachedCalendar 返回当前只读日历。刷新会分配新切片，不修改旧的底层数组。
func (m *Engine) CachedCalendar() []int {
	m.calMu.Lock()
	defer m.calMu.Unlock()
	return m.Cal
}
