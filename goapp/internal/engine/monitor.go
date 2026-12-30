package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dingpan/internal/tdx"
)

// nowSec 是包级时钟（可被测试替换），对应 Python 的 time.time()。
var nowSec = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// SetClock 替换全局时钟（对拍/测试用；传 nil 恢复真实时钟）。
func SetClock(f func() float64) {
	if f == nil {
		nowSec = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }
		return
	}
	nowSec = f
}

// Options 对应 zt_monitor 的 argparse 里与引擎相关的开关（默认值照抄 build_parser）。
type Options struct {
	Date        string // YYYYMMDD，空 = 当天
	OutDir      string // state_YYYYMMDD.json 所在目录
	CacheDir    string // *_cache_*.json 所在目录（Python 写在仓库根）
	Fresh       bool   // --fresh：不读上次状态
	PoolSrc     string // 'tdx'(自算,默认) / 'em'(东财口径)
	BoardGap    int    // --board-gap
	PoolWindow  int    // --pool-window
	PoolCount   int    // --pool-count
	BarsRefresh int    // --bars-refresh：状态没变也要隔 N 轮重取日K（0=默认 10 轮，负数=关掉这条兜底）
	// Batch：五档（0x053e）单批只数，对应 --batch。
	// 0 = 用默认 80；>80 会被钳到 80 并打日志（实测 100 只只回 80 只，**多发的那些是静默丢数据**）；
	// 负数同样回落到默认。复盘 §7-D1：以前这个配置只喂 P0 冒烟取数器，引擎里硬编码 BatchTDX。
	Batch int
	// CacheFlushSec：缓存周期落盘的最小间隔（秒），复盘 §7-E1。
	// 0 = 默认 DefaultCacheFlushGap；**负数 = 关掉周期落盘**（只保留 Stop() 那次，旧行为）。
	CacheFlushSec int
	StyleMax      int  // --style-max（0=全部）
	ConceptMax    int  // --concept-max（0=全部）
	Precise       bool // --precise：用逐笔重建时间线
	TickHold      int  // --tick-hold
	TickBreak     int  // --tick-break
	NoPoolCache   bool
	NoBarsCache   bool
	NoStaticCache bool
	// AllowStatusDropOnEmptyBook=false（默认）：五档队列全空（实测盘后/周末站点就不回了）时
	// 不重算 status、不清 seal_amount、不计开板，只更新价格类字段。
	// =true 是「严格复刻 Python update_from_quote 现行为」的对拍模式（Python 会把封板行判成
	// touch、把封单清零、还顺手 +1 次炸板）——只为跨语言对拍保留，线上别开。
	AllowStatusDropOnEmptyBook bool
	PoolThreads                int
	PoolWall                   float64
	Quiet                      bool
}

// DefaultOptions 与 Python 命令行默认值一致。
func DefaultOptions() Options {
	return Options{
		PoolSrc: "tdx", BoardGap: PoolGap, PoolWindow: PoolWindow, PoolCount: PoolCount,
		BarsRefresh: 10, StyleMax: 4, ConceptMax: 5, Precise: false,
		TickHold: 2, TickBreak: 4, PoolThreads: 4, PoolWall: 240.0,
		Batch: BatchTDX, CacheFlushSec: int(DefaultCacheFlushGap),
	}
}

// NoBookNote 无盘口冻结状态时写进 reason 列的标注（前端可据此给该行加「收盘后快照」角标）。
const NoBookNote = "无盘口(收盘后队列为空)：沿用当日最后状态"

// Event 一条事件流（首次封板/回封/炸板开板/涨停打开…），字段名同 Python 的 self.events 元素。
type Event struct {
	Time       string  `json:"time"`
	Code       string  `json:"code"`
	Name       string  `json:"name"`
	Event      string  `json:"event"`
	Price      float64 `json:"price"`
	SealAmount float64 `json:"seal_amount"`
	Note       string  `json:"note"`
}

type barKey struct {
	date string
	code string
}
type minKey struct {
	date int
	code string
	mkt  int // **市场号必须在键里**：市场错了站点回的是「空」（不是报错），
	// 于是 (当天,603306) 按深市问过一次的**空结论**会挡掉沪市那次的真数据
	// （minEmptyTTL：今天 120 秒、历史日永久）。603306 现场就是这么来的。
	// 日K 的 barKey 不带市场是**故意保留**的：那份缓存要落盘并与 Python 对拍（cache.go 的
	// barsCacheFile 用 code 单键），改键就是改文件格式。
}
type tickKey struct {
	date string
	code string
}
type barsStateRec struct {
	status string
	round  int
}
type minRec struct {
	pts []tdx.MinutePoint
	ts  float64
	src string
	day int // 实际取到数据的那个交易日（0x0fb4 只认真实交易日）
	// noData：空结果是**结论**（这天确实没有分时），不是「没取到」。
	// ttl 是这条结论的有效期，见 minuteEmptyTTL（复盘 §7-A4）。
	noData bool
	ttl    float64
}
type SealHit struct {
	Time string // '' = Python 的 None
	Src  string
}
type tickSumRec struct {
	Limit float64
	Res   LimitResult
	TS    float64
	Src   string
}

// Engine 就是 Python 的 Monitor（引擎核心那部分）。非并发安全：调用方自己加锁，
// 与 Python 一样，每轮由盯盘循环串行驱动。
type Engine struct {
	Opts Options
	Src  Source
	HTTP HTTPMinute
	// EM 东财 clist 快照源：**只喂显示列**（换手率/流通市值/东财行业→封成比），
	// 不参与涨停判定。见 internal/engine/em_static.go。
	EM     EMSource
	emSnap map[string]*EMQuote
	emAt   float64
	// emHybk：东财**涨停池**的 `hybk` 行业短名（code → 短名）。Python 行上的 em_industry
	// 就是这一列（zt_monitor.merge_pool → row['em_industry'] = it.get('hybk')）；
	// clist 的 f100 是全称（「电视广播Ⅱ」）且只覆盖涨幅榜前 800 只，两者不等价。
	// 所以取 em_industry 时池里的短名优先，clist 只兜底 —— 且都只在行内缺值时才写。
	emHybk   map[string]string
	emHybkAt float64
	Bl       BlocksProvider
	Now      func() time.Time

	// CodeTable：代码→市场号（本机通达信 tdxhy.cfg / 板块数据包）。blocks 同事负责喂。
	CodeTable map[string]int

	State      map[string]*Row
	stateOrder []string // Python 字典是插入序，rows_for_output 的稳定排序依赖它
	RoundNo    int
	Mode       string // 'live' / 'replay' / 'once'
	Events     []Event

	Static map[string]*Quote
	// staticRaw：从 static_cache 读回来的原始记录（save 时原样保留，只替换 dirty 的）
	staticRaw map[string]map[string]any
	// staticDirty：需要落盘的静态快照代码（对应 Python 的 _static_dirty）
	staticDirty map[string]bool

	PoolSrc string // 连板数/昨日池的实际来源标签

	poolCache   map[string]map[string]*LianbanInfo
	poolTS      map[string]float64
	poolMeta    map[string]PoolMeta
	poolLoading bool
	poolStop    atomic.Bool
	poolWorkers sync.WaitGroup
	// poolMu：**池这几张 map 是全引擎唯一被两个 goroutine 碰的裸 map**。
	// `PoolBars(Wait=false)` 把全市场扫描丢到后台 goroutine，扫完那一遍要写
	// `poolCache/poolTS/poolMeta`；而盯盘循环每轮都在 `fresh()` 里读它们
	// ⇒ 不加锁就是 `fatal error: concurrent map read and map write`（进程直接没了，
	// GUI 口连 panic 都看不见）。2026-12-01 界面那次「悄无声息地退出」就是这个形状：
	// 以前后台一遍都没扫完过（partial 全丢），所以这条写从没发生；并行+续扫修好之后
	// 第一次真发布就会撞上。
	poolMu sync.Mutex
	// poolScanMu：**同一时刻只允许一遍全市场扫描在跑**。`PoolBars` 的 `poolLoading`
	// 闸门拦住的是异步那条，`Wait=true`（命令行核实、复盘）不看它 ——
	// 两遍同时进 `scanPool` 就是 `fatal error: concurrent map writes`（都在写同一份
	// 续扫进度 poolProg）。2026-12-01 界面那次「悄无声息地退出」就是这个形状。
	poolScanMu sync.Mutex
	// poolDead：交易日历判定「这一天不是交易日」→ 涨停池**确定为空**，永久记住，
	// 不再拿 5,500+ 只日线去换回一个空池（复盘 §7-A5）。只在内存里，不落盘
	// （`zt_pool_bars_cache.json` 与 Python 共用，别把 Go 侧的判定写进共享缓存）。
	poolDead map[string]bool
	// poolProg：全市场日线涨停池的**续扫进度**（按日期组合一份）。以前一遍扫不完就直接
	// 把整份丢掉（runPool 里 `if !meta.Partial`），下一轮又从第一只开始 ⇒ 站点慢的时候
	// 永远拿不到昨日池，界面就是「取不到上一交易日涨停池」。见 pool_scan.go。
	// 2026-12-01 起这份进度**也落盘**（`zt_pool_scan_state.json`，Go 侧账本）：今天现场
	// 六次启动就从零重扫了六遍 5,593 只日线（每遍 240 秒站点时间），纯重复。
	poolProg map[string]*poolProgRec
	// poolProgWarned：续扫账本写失败只报一次（每遍都报就是刷屏）。
	poolProgWarned bool
	// poolStaleNoted：「这一轮的池子是旧的」这件事每个日期只说一次（每 5 分钟报同一句没意义）。
	poolStaleNoted map[string]bool
	// poolInflight：**正在跑**的全市场扫描各会带出哪些天（见 pool_scan.go::poolInflightRec）。
	// 现场账：cycle 要 60 个日期（每只 74 根）、promo 只要 `[prev]`（每只 45 根），
	// 两个请求各起一遍 5,593 只 = 一遍进程两遍全市场（2026-12-01 实测「问完」15 遍 + 8 遍墙钟到点）。
	poolInflight []poolInflightRec
	// poolShareNoted：「省掉了第二遍」这句说明每組日期只打一次。
	poolShareNoted map[string]bool

	// PoolDial 新建一条**独立**的 7709 会话（api 层注入；nil = 只能用 Src 那一条，串行）。
	// 为什么需要它：一条连接不能并发用（TDXSource 里那把锁），而全市场日线是 5,500+ 个
	// 请求；Python 那边「workers>1 时每个线程各连一条 7709」（bars.go:511 注释），
	// Go 口把 `--pool-threads`（默认 4）存进了 Options 却**从来没用过** ⇒ 只有 1 条会话、
	// 还和盯盘扫描抢同一把锁。见 pool_scan.go。
	PoolDial func() Source

	// Note 可选的「取数旁路」日志出口：跳过白跑这类**不影响判定**的决策打一行说明，
	// api 层把它接到 ztgui.log。nil = 不打。绝不进 alert:seal 那条事件流。
	Note func(text string)

	barsMem   map[barKey][]Bar
	barsTS    map[barKey]float64
	barsDirty map[barKey]bool
	barsState map[string]barsStateRec
	// lastSealMem 末封结论缓存（见 lastseal.go 的 DeriveLastSeals）：输入指纹没变就不重算、不打 0x0fb4。
	lastSealMem map[string]lastSealRec
	barsFetched int

	minMem map[minKey]minRec

	tickSum      map[tickKey]*tickSumRec
	tickState    map[string]string
	minBoard     map[string]*minBoardRec // 盘中逐笔没给东西时的分时兜底结论（见 minute_board.go）
	stBandNoted  map[string]bool         // 「名字档被当日成交推翻」已经报过哪几只（一次，别每轮刷屏）
	rebandNoted  map[string]bool         // 「涨停价改档 ⇒ 清掉旧档量出来的字段」已经报过哪几只
	tickCache    map[tickKey][]tdx.Tick
	tickCacheBy  map[string][]tdx.Tick // Python 还留了按代码取的老键
	tickSumDirty bool
	tickOffN     int
	tickOffUntil float64
	tickOffNoted bool

	bfCache     map[string]*SealHit
	bfDone      map[string]bool
	bfHTTPUntil float64
	bf7709Empty bool
	bfHTTPFail  int

	calMu sync.Mutex
	Cal   []int
	Names NameMap

	// TDXDead：**最近一次五档取数有没有回包出错**（连接可疑/被掐线）。
	// 置位点只有一个：TdxQuotes 里 `Src.Quotes` 报错（含 Src 为 nil）；同一次调用里
	// 只要有一批出错就置位，全部批次都正常回包就清零。读它的分支：
	//   - ApplyPrecise：站点半死时**这一轮跳过逐只 0x0fb5**（几十~几百个请求砸向一条
	//     已经不可信的会话，只会把整轮拖死）；
	//   - api 层（Status 的 tdx_dead + EngineSource 的「半死 → 轻连」判据）。
	// 复盘 §7-D3：以前全仓没有任何地方置位，这条闸门永远不进。
	TDXDead bool
	// tdxDeadNoted：TDXDead 每次**翻成 true**只打一行日志（每轮都刷就把真日志淹了）。
	tdxDeadNoted bool

	// batchNoted：--batch 被钳位时只打一行日志（QuoteBatch() 每轮都会被调）。
	batchNoted bool

	// 周期落盘（复盘 §7-E1）：上次落盘的时刻 + 是否已记基准 + 上次落盘时的轮次。
	cacheFlushInit  bool
	cacheLastFlush  float64
	stateSavedRound int

	hotConcept map[string]int

	// promoSt：连板晋级率的跨轮状态（Python Monitor 上的 _ypool_cache/_ypool_date/_ypool_last/
	// _ypool_src/_ypool_fail/_ypool_until/_last_promo/_grid/live_seal）。
	// 结构体与惰性初始化都在 promo.go，这里只挂一个字段，别的文件不用改。
	promoSt *PromoState

	// RunPool 可注入（测试里替换成「回放表」，对应 test_engine.py 给 _run_pool 打猴子补丁）。
	RunPool func(dates []string, workers int, wall float64, count int) map[string]map[string]*LianbanInfo
}

// New 构造引擎；Date 为空取当天（按 Now 时钟）。
func New(opts Options) *Engine {
	d := opts.Date
	if d == "" {
		d = time.Now().Format("20060102")
	}
	opts.Date = d
	if opts.BoardGap == 0 {
		opts.BoardGap = PoolGap
	}
	if opts.PoolWindow == 0 {
		opts.PoolWindow = PoolWindow
	}
	if opts.PoolCount == 0 {
		opts.PoolCount = PoolCount
	}
	if opts.TickHold == 0 {
		opts.TickHold = 2
	}
	if opts.TickBreak == 0 {
		opts.TickBreak = 4
	}
	if opts.PoolSrc == "" {
		opts.PoolSrc = "tdx"
	}
	if opts.PoolThreads == 0 {
		opts.PoolThreads = 4
	}
	if opts.PoolWall == 0 {
		opts.PoolWall = 240.0
	}
	// StyleMax / ConceptMax 的 0 在 Python 里是「全部」，不自动填默认值。
	m := &Engine{
		Opts:        opts,
		State:       map[string]*Row{},
		Static:      map[string]*Quote{},
		staticRaw:   map[string]map[string]any{},
		staticDirty: map[string]bool{},
		Cal:         nil,
		Names:       NewNameMap(),
		poolCache:   map[string]map[string]*LianbanInfo{},
		poolTS:      map[string]float64{},
		poolMeta:    map[string]PoolMeta{},
		poolDead:    map[string]bool{},
		barsMem:     map[barKey][]Bar{},
		barsTS:      map[barKey]float64{},
		barsDirty:   map[barKey]bool{},
		barsState:   map[string]barsStateRec{},
		minMem:      map[minKey]minRec{},
		tickSum:     map[tickKey]*tickSumRec{},
		tickState:   map[string]string{},
		tickCache:   map[tickKey][]tdx.Tick{},
		tickCacheBy: map[string][]tdx.Tick{},
		bfCache:     map[string]*SealHit{},
		bfDone:      map[string]bool{},
	}
	return m
}

func (m *Engine) nowT() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}
func (m *Engine) now() float64     { return float64(m.nowT().UnixNano()) / 1e9 }
func (m *Engine) todayStr() string { return m.nowT().Format("20060102") }
func (m *Engine) todayInt() int    { return atoiQuick(m.todayStr()) }

// dateInt 引擎的「当日」整数：**优先 Opts.Date**（Python 的 self.date 就是这个，
// 而且启动处已按交易日历对齐过），没设才退回墙上时钟。
//
// 为什么关键（2026-11-28 实测）：首封回补 `BackfillFirstSeal` 原来取的是 todayInt()，
// 于是 `--date 20261127` 在周末跑时会去问 7709 要 20261128（周六）的分时 → 空 →
// 判成「7709 没分时」并把 HTTP 兜底熔断 900 秒 → 全天首触/首封一律补不出来 →
// 「炸板未回封」的行 first_touch 恒为 '-' → rows_for_output 的 keep 条件把它们**整行丢掉**
// （Python 476 行 vs Go 441 行），三页签热度榜的代表个股因此少人（HOT 段 11/150 格不同）。
// 同文件里 HTTP 那一支用的就是 Opts.Date（1396 行），两支必须同一个日期口径。
func (m *Engine) dateInt() int {
	if v := atoiQuick(m.Opts.Date); v > 0 {
		return v
	}
	return m.todayInt()
}

// AllCodes 盯盘 Universe：代码表里的全部 A 股（对应 Monitor.all_codes）。
func (m *Engine) AllCodes() []CodeMkt {
	out := make([]CodeMkt, 0, len(m.CodeTable))
	for c, mk := range m.CodeTable {
		if !IsAShare(c) {
			continue
		}
		mk2 := mk
		if mk2 == 0 {
			mk2 = MarketOf(c)
		}
		out = append(out, CodeMkt{Code: c, Mkt: mk2})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out
}

// ---------------- 状态机 ----------------

func isDash(v string) bool { return v == "-" || v == "" }
func orDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

// truthyLianban 对应 Python `if r.get('lianban')`（0 和 ” 都算假）。
func truthyLianban(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case int:
		return x != 0
	case float64:
		return x != 0
	}
	return true
}

// getState 取行；没有就按 _blank 建一行（并记录插入顺序）。
func (m *Engine) getState(code, name string, mkt int) *Row {
	if r, ok := m.State[code]; ok {
		return r
	}
	r := m.Blank(code, name, mkt)
	m.State[code] = r
	m.stateOrder = append(m.stateOrder, code)
	return r
}

// UpdateFromQuote 对应 Monitor.update_from_quote：一条行情喂进状态机。
// backfill=false 时不做首封回补（复盘/构造数据时用），其余语义完全一致。
func (m *Engine) UpdateFromQuote(q *Quote, mkt int, backfill bool) *Row {
	code := q.Code
	_, existed := m.State[code] // getState 会把新行插进 State，闸门要用这个「进来之前有没有」
	row := m.getState(code, q.Name, mkt)
	limit := q.LimitUp
	obs := ClampSessionHMS(orDash(q.Qtime))
	if q.PrevClose != 0 {
		row.PrevClose = q.PrevClose
	}
	// **涨停价换档 = 行上那些时间全是按旧档量出来的**，混着看就是假数据。
	// 现场 2026-12-01：主板 ST 行按名字取 5% 档，可成交走到 +10.15%（压在 10% 档的涨停价上），
	// 于是 002856 这种「全天只涨 5.5%」的票被数出「开板 17 次」，而 603378 那种真封死的
	// 反而首封/末封全是空（买一不在那个假涨停价上 ⇒ 判成触板 ⇒ 走不到写首封那一支）。
	// 这里清掉旧档量出来的东西，同一轮里分时/逐笔/末封会按新档重新数出来
	// （它们的 memo 都带 limit，本来就会作废；首封那两个 memo 不带，得手动删）。
	// 阈值：差过 0.4% 的昨收才算换档，一分钱的舍入差不清（否则每轮自己刷自己）。
	if old := row.LimitUp; old > 0 && limit > 0 && q.PrevClose > 0 &&
		math.Abs(old-limit)/q.PrevClose > 0.004 {
		m.rebandRow(row, code, old, limit, backfill)
	}
	row.LimitUp = limit
	row.Price = q.Price
	if q.Name != "" {
		row.Name = q.Name
	}
	if q.PrevClose != 0 {
		row.ChgPct = tdx.PyRound((q.Price/q.PrevClose-1)*100, 2)
	}
	row.ObsTime = obs
	if q.Turnover != 0 {
		row.TurnoverPct = q.Turnover
	}
	if v := q.FloatMvYi * 1e8; v != 0 {
		row.FloatMv = v
	}
	if v := q.AmountWan * 1e4; v != 0 {
		row.Amount = v
	}

	// 盘后/周末闸门：五档队列全空（实测 15:01 之后、以及次日凌晨站点不回盘口）时，
	// 这条记录**没有资格重算判定**：否则当日已封板的行会被刷成 touch/fall、封单清零、
	// 还凭空多一次「炸板」。Go 侧默认冻结状态，只更新价格类字段（上面的那些）。
	// 严格对拍模式（AllowStatusDropOnEmptyBook=true）下跳过这条闸门，复刻 Python 现行为。
	if !HasBook(q) && !m.Opts.AllowStatusDropOnEmptyBook {
		if !existed {
			// 全新行没有「当日最后已知状态」可保留：按价格本身判（与 Python 一致），
			// 否则 _blank 的默认 'touch' 会让一只从没摸板的票凭空出现在涨停列表里。
			if IsAtLimit(q) {
				row.Status = "touch"
			} else {
				row.Status = "fall"
			}
		}
		if row.Reason == "" || !strings.HasPrefix(row.Reason, NoBookNote) {
			row.Reason = NoBookNote
		}
		if _, ok := m.State[code]; !ok {
			m.State[code] = row
			m.stateOrder = append(m.stateOrder, code)
		}
		return row
	}

	sealed := IsSealed(q)
	touched := IsAtLimit(q)
	switch {
	case sealed:
		amt := SealAmount(q)
		row.Status = "sealed"
		row.SealVolHand = q.Bid[0].V
		row.SealAmount = amt
		if amt > row.MaxSealAmt {
			row.MaxSealAmt = amt
		}
		if row.FloatMv != 0 {
			row.SealPctFloat = tdx.PyRound(amt/row.FloatMv*100, 3)
		}
		// 首触：回补值更早就用它（不管原来是不是已经填过——旧状态里那个值只是「上次看到它的时刻」）
		tt := ""
		if backfill {
			tt, _ = m.BackfillFirstSeal(code, mkt, limit, q.Open)
		}
		curFT := row.FirstTouch
		if tt != "" && (isDash(curFT) || tt < curFT) {
			row.FirstTouch = tt
		} else if isDash(curFT) && obs != "-" {
			row.FirstTouch = obs
		}
		// 首封可能是「软件刚打开时看到的这次封板」(src=poll)，要尽量用 7709 分时回补到真实时刻。
		// 判断条件里带上 src=poll 是为了修正已经污染的行（含上次运行留下的状态）。
		if isDash(row.FirstSeal) || row.FirstSealSrc == "poll" || row.FirstSealSrc == "" {
			bt, bsrc := "", ""
			if backfill && obs != "-" {
				bt, bsrc = m.BackfillFirstSeal(code, mkt, limit, q.Open)
			}
			cur := row.FirstSeal
			if bt != "" && (isDash(cur) || bt <= cur) {
				row.FirstSeal, row.FirstSealSrc = bt, bsrc
			} else if isDash(cur) && obs != "-" {
				row.FirstSeal, row.FirstSealSrc = obs, "poll"
			}
		}
		if !isDash(row.FirstSeal) {
			row.BoardTypeV = BoardType(row.FirstSeal, q.Open, limit, row.OpenTimes)
		}
		if row.LastSeal == "-" || (obs != "-" && row.LastSeal != obs) {
			row.LastSeal = obs
		}
		row.BoardTypeV = BoardType(row.FirstSeal, q.Open, limit, row.OpenTimes)
		m.fillBlocks(row)
	case touched:
		tt, tsrc := "", ""
		if backfill {
			tt, tsrc = m.BackfillFirstSeal(code, mkt, limit, q.Open)
		}
		curFT := row.FirstTouch
		if tt != "" && (isDash(curFT) || tt < curFT) {
			row.FirstTouch = tt
		} else if isDash(curFT) && obs != "-" {
			row.FirstTouch = obs
		}
		// **这一支以前只补首触、不补首封**：于是「现价在涨停价上、但卖一还挂着量」的行
		// （真炸板中，或者档位取错造成的假触板 —— ST 那批就是这种）永远拿不到首封，
		// 界面上就是用户报的「既无首封又无末封」，可同一行的 封板段/封板分钟 却有值
		// （分时数出来的），两列自相矛盾。判据与下面 fall 那一支**完全一样**：
		// 同一个 BackfillFirstSeal、同一档涨停价、只往更早的方向改。
		if tt != "" && (isDash(row.FirstSeal) || tt < row.FirstSeal) {
			row.FirstSeal, row.FirstSealSrc = tt, tsrc
		}
		if !isDash(row.FirstSeal) {
			row.BoardTypeV = BoardType(row.FirstSeal, q.Open, limit, row.OpenTimes)
		}
		if row.Status == "sealed" {
			row.OpenTimes = row.OpenTimes + 1
			if row.OpenTimesSrc != "pool" {
				row.OpenTimesSrc = "poll"
			}
			row.LastOpen = obs
			m.emit(obs, code, row.Name, "炸板开板", q.Price, 0, "现价涨停但卖一有量")
		}
		row.Status = "touch"
		row.SealAmount = 0
		row.SealVolHand = 0
	default:
		if row.Status == "sealed" {
			row.OpenTimes = row.OpenTimes + 1
			if row.OpenTimesSrc != "pool" {
				row.OpenTimesSrc = "poll"
			}
			row.LastOpen = obs
			m.emit(obs, code, row.Name, "涨停打开", q.Price, 0, "现价跌破涨停价")
		}
		row.Status = "fall"
		row.SealAmount = 0
		row.SealVolHand = 0
		// 炸板未回封的票也要回补「今天首次触板/首次封板」：它们现在不在涨停价上，
		// 走不到上面两个分支；不回补的话炸板行没有时间轴（用户反馈「炸板的数据不对」就是这个原因）。
		if limit > 0 {
			tt, _2 := "", ""
			if backfill {
				tt, _2 = m.BackfillFirstSeal(code, mkt, limit, q.Open)
			}
			_ = _2
			curFT := row.FirstTouch
			if tt != "" && (isDash(curFT) || tt < curFT) {
				row.FirstTouch = tt
			}
			curFS := row.FirstSeal
			if tt != "" && (isDash(curFS) || tt < curFS) {
				row.FirstSeal, row.FirstSealSrc = tt, "minute7709"
			}
		}
	}
	if _, ok := m.State[code]; !ok {
		m.State[code] = row
		m.stateOrder = append(m.stateOrder, code)
	}
	return row
}

// RoundQuote 复刻 one_round 里「每只票」那一段：喂行情 + 补 em_industry/open_price。
// api 层按盯盘循环调用它，就能得到与 Python 完全一致的行状态。
func (m *Engine) RoundQuote(q *Quote, mkt int, live bool, emIndustry string) *Row {
	if q == nil { // 本轮没取到行情：不更新（Python 也是按取到的行情遍历）
		return nil
	}
	before, had := m.State[q.Code]
	// UpdateFromQuote 原地写行，跃迁判定需要更新前的值。
	var prevStatus, prevSeal string
	if had {
		prevStatus, prevSeal = before.Status, before.FirstSeal
	}
	row := m.UpdateFromQuote(q, mkt, live)
	// em_industry 的口径：Python 这一列填的是**东财涨停池的 hybk**（行业短名，如「电视广播」），
	// 而 clist 钩子给的是 f100 全称（「电视广播Ⅱ」）——两个都是东财字段但不等价（实测 47 只里 13 只不同）。
	// 所以和换手率/流通市值一样：只在「还没有值」时兜底填，绝不覆盖 Python 写进 state 的值。
	if emIndustry != "" && (row.EmIndustry == "" || row.EmIndustry == "-") {
		row.EmIndustry = emIndustry
	}
	row.OpenPrice = q.Open
	if !had && row.Status == "sealed" {
		m.emit(orDash(q.Qtime), q.Code, q.Name, "首次封板", q.Price, row.SealAmount,
			"首封时间来源 "+row.FirstSealSrc)
	} else if had && prevStatus != "sealed" && row.Status == "sealed" {
		kind := "回封"
		if row.FirstSeal == "" || row.FirstSeal == "-" || isDash(prevSeal) {
			kind = "首次封板"
		}
		m.emit(orDash(q.Qtime), q.Code, q.Name, kind, q.Price, row.SealAmount, "")
	}
	return row
}

func (m *Engine) emit(t, code, name, kind string, price, amt float64, note string) {
	if t == "-" || t == "" {
		t = m.nowT().Format("15:04:05")
	}
	m.Events = append(m.Events, Event{Time: t, Code: code, Name: name, Event: kind,
		Price: price, SealAmount: amt, Note: note})
}

// ---------------- 板块列 ----------------

func (m *Engine) blocksOf(code string) Blocks {
	if m.Bl == nil {
		return Blocks{Industry: "-", Market: "?"}
	}
	b := m.Bl.BlocksOf(code)
	if b.Industry == "" {
		b.Industry = "-"
	}
	if b.Market == "" {
		b.Market = "?"
	}
	return b
}

// fillBlocks 对应 Monitor._fill_blocks。
func (m *Engine) fillBlocks(row *Row) {
	b := m.blocksOf(row.Code)
	styles := dedupKeepOrder(b.StyleAll)
	row.StyleCount = len(styles)
	show := styles
	if m.Opts.StyleMax > 0 && len(show) > m.Opts.StyleMax {
		show = show[:m.Opts.StyleMax]
	}
	row.StyleBlocks = joinCN(show)
	if row.StyleBlocks == "" {
		row.StyleBlocks = "（通达信未标风格）"
	}
	if len(styles) > len(show) {
		row.StyleBlocks += fmt.Sprintf("…(+%d)", len(styles)-len(show))
	}
	row.StyleFull = joinCN(styles)
	if row.StyleFull == "" {
		row.StyleFull = "-"
	}
	row.ConceptBlocks = describeConcept(b.ConceptAll, m.Opts.ConceptMax)
	row.ConceptFull = joinCN(dedupKeepOrder(b.ConceptAll))
	if row.ConceptFull == "" {
		row.ConceptFull = "-"
	}
	row.TdxIndustry = b.Industry
	if b.Market != "" && b.Market != "?" {
		row.Market = b.Market
	}
}

// describeConcept 复刻 tdx_blocks.describe 里的 concept 列：先按 max_items 截断再去重。
func describeConcept(gn []string, maxItems int) string {
	list := gn
	if maxItems > 0 && len(list) > maxItems {
		list = list[:maxItems]
	}
	s := joinCN(dedupKeepOrder(list))
	if s == "" {
		return "-"
	}
	return s
}

func dedupKeepOrder(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func joinCN(xs []string) string { return strings.Join(xs, "、") }

// rankHotBlocks 对应 Monitor.rank_hot_blocks：按当日涨停股共现频次给概念/风格排序。
func (m *Engine) RankHotBlocks(rows []*Row) {
	hotC := map[string]int{}
	hotS := map[string]int{}
	for _, r := range rows {
		b := m.blocksOf(r.Code)
		for _, c := range dedupKeepOrder(b.ConceptAll) {
			hotC[c]++
		}
		for _, s := range dedupKeepOrder(b.StyleAll) {
			hotS[s]++
		}
	}
	m.hotConcept = hotC
	for _, r := range rows {
		b := m.blocksOf(r.Code)
		cons := sortByHeat(dedupKeepOrder(b.ConceptAll), hotC)
		show := cons
		if m.Opts.ConceptMax > 0 && len(show) > m.Opts.ConceptMax {
			show = show[:m.Opts.ConceptMax]
		}
		r.ConceptBlocks = joinCN(show)
		if r.ConceptBlocks == "" {
			r.ConceptBlocks = "（通达信未标概念）"
		}
		if len(cons) > len(show) {
			r.ConceptBlocks += fmt.Sprintf("…(+%d)", len(cons)-len(show))
		}
		r.ConceptFull = joinCN(cons)
		if r.ConceptFull == "" {
			r.ConceptFull = "-"
		}
		if len(cons) > 0 {
			n := cons
			if len(n) > 3 {
				n = n[:3]
			}
			parts := make([]string, 0, len(n))
			for _, c := range n {
				parts = append(parts, fmt.Sprintf("%s(%d)", c, hotC[c]))
			}
			r.ConceptHot = joinCN(parts)
		} else {
			r.ConceptHot = "-"
		}
		sty := sortByHeat(dedupKeepOrder(b.StyleAll), hotS)
		showS := sty
		if m.Opts.StyleMax > 0 && len(showS) > m.Opts.StyleMax {
			showS = showS[:m.Opts.StyleMax]
		}
		r.StyleBlocks = joinCN(showS)
		if r.StyleBlocks == "" {
			r.StyleBlocks = "（通达信未标风格）"
		}
		if len(sty) > len(showS) {
			r.StyleBlocks += fmt.Sprintf("…(+%d)", len(sty)-len(showS))
		}
		r.StyleFull = joinCN(sty)
		if r.StyleFull == "" {
			r.StyleFull = "-"
		}
	}
}

func sortByHeat(items []string, hot map[string]int) []string {
	out := append([]string{}, items...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := hot[out[i]], hot[out[j]]
		if a != b {
			return a > b
		}
		return out[i] < out[j]
	})
	return out
}

// ---------------- 输出 ----------------

func timeCell(r *Row, k string) string {
	switch k {
	case "first_seal":
		return r.FirstSeal
	case "first_touch":
		return r.FirstTouch
	case "last_seal":
		return r.LastSeal
	case "last_open":
		return r.LastOpen
	case "tick_first_seal":
		return r.TickFirstSeal
	case "tick_first_touch":
		return r.TickFirstTouch
	}
	return ""
}

func setTimeCell(r *Row, k, v string) {
	switch k {
	case "first_seal":
		r.FirstSeal = v
	case "first_touch":
		r.FirstTouch = v
	case "last_seal":
		r.LastSeal = v
	case "last_open":
		r.LastOpen = v
	case "tick_first_seal":
		r.TickFirstSeal = v
	case "tick_first_touch":
		r.TickFirstTouch = v
	}
}

func normTimeCols(rows []*Row) {
	keys := [...]string{"first_seal", "first_touch", "last_seal", "last_open",
		"tick_first_seal", "tick_first_touch"}
	for _, r := range rows {
		for _, k := range keys {
			if v := timeCell(r, k); v != "" {
				setTimeCell(r, k, NormHHMMSS(v))
			}
		}
	}
}

// RowsForOutput 输出行 = 封板 + 触板中 + **炸板未回封**（今天摸过涨停、现在掉下来了）。
//
// 坑（2026-11-12 用户反馈「炸板的数据不对」）：原来只留 sealed/touch，摸板后又掉下去的股票
// 被整行丢掉，于是「炸板未回封」永远是 0 只。这里 first_touch 有值就必须留在表里。
func (m *Engine) RowsForOutput() []*Row {
	rows := make([]*Row, 0, len(m.State))
	for _, code := range m.stateOrder {
		r, ok := m.State[code]
		if !ok {
			continue
		}
		if r.Status == "sealed" || r.Status == "touch" || !isDash(r.FirstTouch) {
			rows = append(rows, r)
		}
	}
	normTimeCols(rows)
	order := map[string]int{"sealed": 0, "touch": 1, "fall": 2}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := order[rows[i].Status], order[rows[j].Status]
		if a != b {
			return a < b
		}
		return -rows[i].SealAmount < -rows[j].SealAmount
	})
	m.RankHotBlocks(rows)
	return rows
}

// ---------------- 逐笔精确定位 ----------------

// BatchTDX 实测 0x053e 单请求上限：100 只只回 80 只。
// 它同时是**默认值**和**上限**：上限这条不是风格问题，是数据完整性 —— 实测一批请求 100 只，
// 站点只回前 80 条且**不报错**，多出来的 20 只就在这一轮里凭空消失（Python 那边同样按 80 切）。
const BatchTDX = 80

// QuoteBatch 本轮五档该按几只一批切（复盘 §7-D1：`--batch` 以前只喂 P0 冒烟取数器，
// 引擎里硬编码 BatchTDX，所以「--batch 40」改了等于没改）。
//
// 钳位规则（都在日志里说清楚，不静默改用户给的值）：
//   - 0            → BatchTDX（没配 = 默认，不打日志）
//   - 负数         → BatchTDX + 一行日志（这个值只会让循环切出空批，没有别的语义）
//   - > BatchTDX   → BatchTDX + 一行日志（协议只回 80 只，超出去的是**丢数据**）
//   - 1..BatchTDX  → 照用
func (m *Engine) QuoteBatch() int {
	n := m.Opts.Batch
	switch {
	case n == 0:
		n = BatchTDX
	case n < 0:
		n = BatchTDX
		if !m.batchNoted {
			m.batchNoted = true
			m.note("五档单批：--batch %d 是无效值（≤0），已钳到 %d 只/批", m.Opts.Batch, BatchTDX)
		}
	case n > BatchTDX:
		n = BatchTDX
		if !m.batchNoted {
			m.batchNoted = true
			m.note("五档单批：--batch %d 超过协议实测上限（100 只只回 80 只，多的是**静默丢数据**），已钳到 %d 只/批",
				m.Opts.Batch, BatchTDX)
		}
	}
	return n
}

// TdxQuoteMeta tdx_quotes 的统计，字段名同 Python 的 meta。
type TdxQuoteMeta struct {
	Req      int    `json:"req"`
	Got      int    `json:"got"`
	Mismatch int    `json:"mismatch"`
	Batches  int    `json:"batches"`
	Err      string `json:"err"`
	Dead     bool   `json:"dead"`
}

// TdxQuotes 7709 五档 → ({code: q}, meta)，q 与 tx_quotes 同形状。
//
// 两个坑：① 必须校验回显代码（北交所 43x/83x 服务器会回「张冠李戴」的记录，不等就丢）；
// ② 集合竞价(09:15~09:25) 现价字段是 0，但五档里已有竞价撮合价，不顶上就会整轮候选为空。
func (m *Engine) TdxQuotes(pairs []CodeMkt, qtime string) (map[string]*Quote, TdxQuoteMeta) {
	out := map[string]*Quote{}
	meta := TdxQuoteMeta{Req: len(pairs)}
	if m.Src == nil {
		meta.Err = "7709 连不上"
		meta.Dead = true
		m.markTDXDead(meta.Err)
		return out, meta
	}
	if qtime == "" {
		qtime = m.nowT().Format("15:04:05")
	}
	// 批大小来自 --batch（复盘 §7-D1）。以前这里写死 BatchTDX，`--batch` 只被冒烟取数器读到。
	batch := m.QuoteBatch()
	dead := false
	for i := 0; i < len(pairs); i += batch {
		end := i + batch
		if end > len(pairs) {
			end = len(pairs)
		}
		chunk := pairs[i:end]
		meta.Batches++
		req := make([]tdx.CodeReq, 0, len(chunk))
		want := map[string]bool{}
		for _, p := range chunk {
			req = append(req, tdx.CodeReq{Market: p.Mkt, Code: p.Code})
			want[p.Code] = true
		}
		rows, err := m.Src.Quotes(req)
		if err != nil {
			meta.Err = err.Error()
			if len(meta.Err) > 80 {
				meta.Err = meta.Err[:80]
			}
			meta.Dead = true // 连接大概断了，调用方换新连接
			dead = true
			continue
		}
		for k := range rows {
			x := rows[k]
			code := x.Code
			if !want[code] {
				meta.Mismatch++
				continue
			}
			price := x.Price
			preOpen := price <= 0
			if preOpen {
				bids := [5]float64{x.Bid1, x.Bid2, x.Bid3, x.Bid4, x.Bid5}
				asks := [5]float64{x.Ask1, x.Ask2, x.Ask3, x.Ask4, x.Ask5}
				for k2 := 0; k2 < 5; k2++ {
					if bids[k2] > 0 {
						price = bids[k2]
						break
					}
				}
				if price <= 0 {
					for k2 := 0; k2 < 5; k2++ {
						if asks[k2] > 0 {
							price = asks[k2]
							break
						}
					}
				}
			}
			q := &Quote{
				Code: code, Name: "", // 7709 五档响应里没有名称（Python 也是 x.get('name') or ''）
				Price: price, PrevClose: x.LastClose,
				Open: x.Open, High: x.High, Low: x.Low,
				VolHand: float64(x.Vol), Vol: float64(x.Vol), Amount: x.Amount,
				Bid: [5]PriceVol{{x.Bid1, float64(x.BidVol1)}, {x.Bid2, float64(x.BidVol2)},
					{x.Bid3, float64(x.BidVol3)}, {x.Bid4, float64(x.BidVol4)},
					{x.Bid5, float64(x.BidVol5)}},
				Ask: [5]PriceVol{{x.Ask1, float64(x.AskVol1)}, {x.Ask2, float64(x.AskVol2)},
					{x.Ask3, float64(x.AskVol3)}, {x.Ask4, float64(x.AskVol4)},
					{x.Ask5, float64(x.AskVol5)}},
				Qtime: qtime, QtimeSrc: "local",
				AmountWan: x.Amount / 1e4,
				Src:       "tdx", PreOpen: preOpen, Mkt: x.Market,
			}
			out[code] = q
		}
	}
	meta.Got = len(out)
	// 复盘 §7-D3：`meta.Dead` 一直算出来了却没人读，`TDXDead` 也从没置位 ⇒
	// ApplyPrecise 那道闸门永远不进。这里把「本轮五档有没有出错」落到引擎上：
	// 出错→置位（ApplyPrecise 这一轮跳过逐只 0x0fb5），正常回包→清零（下一轮自动恢复）。
	// 只有真的取过（len(pairs)>0）才改判据：空清单不代表连接健康。
	if len(pairs) > 0 {
		if dead {
			m.markTDXDead(meta.Err)
		} else {
			m.TDXDead = false
			m.tdxDeadNoted = false
		}
	}
	return out, meta
}

// markTDXDead 把「7709 会话不可信」记到引擎上，并在**每次翻成 true**时打一行说明
// （日志里要能看出这一轮为什么没有逐笔精确定位，不然现场就会看到「首封时间没变」这种假象）。
func (m *Engine) markTDXDead(why string) {
	if m.TDXDead {
		return
	}
	m.TDXDead = true
	m.tdxDeadNoted = true
	m.note("7709 五档回包出错（%s）：标记会话可疑 ⇒ 本轮跳过逐笔重建（0x0fb5），等五档正常回包自动恢复", why)
}

// DeriveLimits 东财/腾讯的静态字段取不到时，用 7709 的昨收按板块规则推算涨/跌停价。
// 名字里带 ST 按 5%；上限：主板 10%、创业/科创 20%、北交所 30%。
// 这样深夜 HTTP 挂掉时，涨停判定依然成立（实测 000530 昨收 10.53 → 涨停 11.58）。
//
// **但 5% 这一档只是从名字读出来的先验**，当日成交是事实：2026-12-01 现场 15 只主板 ST 行
// 的名字说 5%，价格却走到 +10.15%（正好压在 10% 档的涨停价上）——档位取错时
// 状态、首封、末封、开板、连板链 会一路错下去。所以这里让成交推翻名字（判据见
// BandRefutedByPrint），并把依据标在 Quote.LimitSrc + 事件流里，现场能看见是谁被改了档。
func (m *Engine) DeriveLimits(code string, q *Quote) (float64, float64, bool) {
	prev := q.PrevClose
	if prev <= 0 {
		return 0, 0, false
	}
	nm := q.Name
	if nm == "" {
		if st, ok := m.Static[code]; ok {
			nm = st.Name
		}
	}
	mkt := MarketOf(code)
	r, src := m.bandFor(code, mkt, nm, q)
	q.LimitSrc = src
	return LimitPrice(prev, r), LimitDownPrice(prev, r), true
}

// bandFor 这一只票该用哪一档涨跌幅：先按名字/板块定，再看当日成交有没有把它推翻。
// 返回 (档位, 依据标签)：board=板块档（ST 不参与）、name=按名字收窄后成立、
// price-over-name=名字给的窄档被当日成交推翻、改回板块档。
func (m *Engine) bandFor(code string, mkt int, name string, q *Quote) (float64, string) {
	base := LimitRatio(code, mkt, false)
	r := LimitRatio(code, mkt, strings.Contains(strings.ToUpper(name), "ST"))
	if r == base {
		return r, "board"
	}
	hi, lo := q.High, q.Low
	if q.Price > hi {
		hi = q.Price
	}
	if lo <= 0 || q.Price < lo {
		lo = q.Price
	}
	// 攒档位证据：**只吃内存里已有的日K**（这一步在每轮的五档合并里，绝不能顺手打站点），
	// 再加上当日这笔成交。不够 `bandRefuteMinBars` 条就维持名字那一档 ——
	// 一根越界多半是除权缺口或脏数据，那条路 LUFlags 会用 suspect（疑除权）处理，不是改档。
	// 冷启动第一轮日K 还没到 ⇒ 只有当日这一条证据，先按名字走；下一轮就自愈（换档时
	// rebandRow 会把按旧档量出来的首封/末封/开板/封板段清掉重算）。
	// 往日那几根只数 `D < 今天`：今天那根常常就是本轮五档刷出来的，跟下面这笔是**同一条**证据。
	n := BandRefuteCountBefore(m.barsMem[barKey{m.Opts.Date, code}], r, base, atoiQuick(m.Opts.Date))
	if BandRefutedByPrint(q.PrevClose, hi, lo, r, base) {
		n++
	}
	if n < bandRefuteMinBars {
		return r, "name"
	}
	if m.stBandNoted == nil {
		m.stBandNoted = map[string]bool{}
	}
	if !m.stBandNoted[code] {
		m.stBandNoted[code] = true
		nm := name
		if nm == "" {
			nm = code
		}
		m.note("%s：名字按 %.0f%% 档，但 %d 条成交证据推翻了（当日最高 %+.2f%%）⇒ 改按 %.0f%% 档，涨停价 %.2f→%.2f",
			nm, r*100, n, (hi/q.PrevClose-1)*100, base*100,
			LimitPrice(q.PrevClose, r), LimitPrice(q.PrevClose, base))
		m.emit(orDash(q.Qtime), code, name, "档位改判", q.Price, 0,
			fmt.Sprintf("%d 条成交证据推翻名字给的 %.0f%% 档，改用 %.0f%% 档", n, r*100, base*100))
	}
	return base, "price-over-name"
}

// rebandRow 涨停价换档之后，把**按旧档量出来的**那些字段清掉。
//
// 为什么必须清：首封/末封/开板/封板段 全是「价格 ≥ 涨停价」的判定结果，涨停价一换档，
// 旧值就不是同一件事了 —— 留着就会出现「+5.5% 的票开板 17 次」（按 5% 档数出来的假板）
// 和「全天封死的票首封末封都是 -」（按假档判成触板）这两种自相矛盾的行。
// 清掉之后当轮就会按新档重新数出来：逐笔/分时/末封三条 memo 都带 limit，本来就作废；
// 只有首封回补那两份（bfCache/bfDone）是按代码索引的，得手动删，否则新档也拿回旧时刻。
func (m *Engine) rebandRow(r *Row, code string, old, limit float64, backfill bool) {
	r.FirstSeal, r.FirstSealSrc = "-", "-"
	r.TickFirstSeal, r.TickFirstTouch = "-", "-"
	r.LastSeal, r.LastOpen = "-", "-"
	r.Segs, r.SealSegments, r.SealMinutes = nil, "-", 0
	r.OpenTimes, r.TickOpens = 0, unknownOpens
	r.OpenTimesSrc, r.OpensSrc = "-", "-"
	delete(m.bfCache, code)
	delete(m.bfDone, code)
	// **当场按新档补一次首封**，别留个空窗：盘后五档是空的（`HasBook=false` 那道闸门会让
	// 状态机整支不跑），清掉之后没人再填，界面上就变成「换了档 ⇒ 首封反而没了」，
	// 比修之前还难看。这里就在扫描 goroutine 里（可以打 0x0fb4），补得到就立刻补上。
	// 尊重调用方的 backfill 开关（`--no-backfill` 是对拍对照组，别绕过它）。
	if limit > 0 && backfill {
		if tt, src := m.BackfillFirstSeal(code, rowMktOf(r), limit, r.OpenPrice); tt != "" {
			r.FirstSeal, r.FirstSealSrc = tt, src
		}
	}
	if m.rebandNoted == nil {
		m.rebandNoted = map[string]bool{}
	}
	if !m.rebandNoted[code] {
		m.rebandNoted[code] = true
		nm := r.Name
		if nm == "" {
			nm = code
		}
		m.note("%s：涨停价 %.2f → %.2f（换档）⇒ 按旧档量出来的 首封/末封/开板/封板段 清空重算", nm, old, limit)
	}
}

// RTKeys 7709 动态字段盖到静态快照上的键集（Python 的 RT_KEYS）。
var RTKeys = []string{"price", "prev_close", "open", "high", "low", "bid", "ask",
	"vol_hand", "amount_wan", "qtime"}

// MergeRT 7709 的动态字段盖到静态快照上；7709 缺的用 HTTP 值。
func (m *Engine) MergeRT(q77, qtx map[string]*Quote) (map[string]*Quote, map[string]string) {
	merged := map[string]*Quote{}
	srcs := map[string]string{}
	for c, q7 := range q77 {
		q := Quote{}
		if base, ok := m.Static[c]; ok && base != nil {
			q = *base
		}
		q.Price, q.PrevClose, q.Open, q.High, q.Low = q7.Price, q7.PrevClose, q7.Open, q7.High, q7.Low
		q.Bid, q.Ask = q7.Bid, q7.Ask
		q.VolHand, q.AmountWan, q.Qtime = q7.VolHand, q7.AmountWan, q7.Qtime
		q.Vol, q.Amount = q7.Vol, q7.Amount
		q.Code = c
		if q7.Name != "" {
			q.Name = q7.Name
		}
		if q.Name == "" {
			// Python 的名称来自 HTTP 静态快照（self.static）；Go 版有意不走 HTTP，
			// 那就用本地名称表补：7709 证券列表(0x0450) + tdxhy.cfg。
			// 这一步不只影响名字列——DeriveLimits 要靠名称里的「ST」判 5%/10%，
			// 没有名称时 ST 股的涨停价会推算错。
			q.Name = m.NameOf(c, q.Mkt)
		}
		if q.LimitUp == 0 {
			if up, dn, ok := m.DeriveLimits(c, &q); ok {
				q.LimitUp, q.LimitDown = up, dn
				q.LimitSrc = "7709推算"
			}
		}
		if q.Turnover == 0 || q.FloatMvYi == 0 {
			// 显示列补齐：Python 这两项来自腾讯静态快照（在 self.static 里，已经作为 base
			// 合并进来了）；Go 没有腾讯，就退一步用东财 clist 的 f8/f21。
			// **只在缺的时候填**，有 static 缓存时保持与 Python 完全同源，对拍不受影响。
			// 流通市值：行上存的是「元」，Python 用 float_mv_yi×1e8，所以这里除回 1e8。
			if e := m.EMOf(c); e != nil {
				if q.Turnover == 0 && e.Turnover != 0 {
					q.Turnover = e.Turnover
				}
				if q.FloatMvYi == 0 && e.FloatMv != 0 {
					q.FloatMvYi = e.FloatMv / 1e8
				}
			}
		}
		q.Src = "tdx"
		merged[c] = &q
		srcs[c] = "tdx"
	}
	for c, q := range qtx {
		if _, ok := merged[c]; !ok {
			cq := *q
			merged[c] = &cq
			srcs[c] = "tx"
		}
	}
	for c, q := range m.Static { // 本轮 7709/HTTP 都没给的，用上次快照兜着
		if _, ok := merged[c]; !ok {
			cq := *q
			merged[c] = &cq
			srcs[c] = "tx-static"
		}
	}
	return merged, srcs
}

// ---------------- 逐笔 ----------------

// TicksOf 某天的分笔（0x0fb5，**分钟精度**）。带缓存，对应 Monitor.ticks_of。
// 注意：别把「逐笔」当秒级——协议里的时间字段是分钟数。
func (m *Engine) TicksOf(code string, mkt int, date int) []tdx.Tick {
	d := date
	if d == 0 {
		d = atoiQuick(m.Opts.Date)
	}
	key := tickKey{itoa(d), code}
	if tk, ok := m.tickCache[key]; ok {
		return tk
	}
	var tk []tdx.Tick
	if m.Src != nil {
		got, err := m.Src.HistoryTicks(mkt, code, d, 0)
		if err == nil {
			tk = got
		}
	}
	m.tickCache[key] = tk
	if itoa(d) == m.Opts.Date {
		m.tickCacheBy[code] = tk // 兼容按代码取的老调用
	}
	return tk
}

// TickSummary 逐笔定位结论 (首次触板, 首次封住, 开板次数, 封板分钟, 段序列)。
//
// 分笔一只 36 毫秒、46 只就是 1.7 秒，而结论（首封/开板次数/封板段）盘中变化很慢，
// 所以按 (日期,代码) 缓存：盘中 5 分钟 TTL，收盘后永久；limit 变了自动作废。
// 实测：盘中（含午休）7709 的 0x0fb5 对「当天」返回 0 笔，要收盘后才给 ——
// 连续 3 只都空就熔断 15 分钟。第二个返回值 false = Python 返回 None。
func (m *Engine) TickSummary(code string, mkt int, limit float64, force bool) (LimitResult, bool) {
	if limit <= 0 {
		return LimitResult{}, false
	}
	if m.now() < m.tickOffUntil {
		return LimitResult{}, false
	}
	key := tickKey{m.Opts.Date, code}
	rec, ok := m.tickSum[key]
	if ok && !force {
		if m.minuteTTLSec(m.Opts.Date) > 1e8 || (m.now()-rec.TS) < 300.0 {
			if math.Abs(rec.Limit-limit) < PriceEPS {
				return rec.Res, true
			}
		}
	}
	tk := m.TicksOf(code, mkt, 0)
	if len(tk) == 0 {
		m.tickOffN++
		if m.tickOffN >= 3 {
			m.tickOffUntil = m.now() + 900.0
			m.tickOffNoted = true
		}
		return LimitResult{}, false
	}
	m.tickOffN = 0
	m.tickOffNoted = false
	res := AnalyzeLimitTicks(tk, limit, tdx.LimitOpts{
		HoldCnt: m.Opts.TickHold, BreakCnt: m.Opts.TickBreak, Eps: PriceEPS, Cutoff: "15:01"})
	m.tickSum[key] = &tickSumRec{Limit: limit, Res: res, TS: m.now(), Src: "tick"}
	m.tickSumDirty = true
	return res, true
}

func segsText(segs []LimitSeg) string {
	n := segs
	if len(n) > 6 {
		n = n[:6]
	}
	parts := make([]string, 0, len(n))
	for _, s := range n {
		parts = append(parts, s.A+"-"+s.B)
	}
	out := strings.Join(parts, " ")
	if len(segs) > 6 {
		out += "…"
	}
	return out
}

// ApplyPrecise 用 7709 历史逐笔重建涨停段时间线：首封/触板/开板次数/封板时长/段序列。
//
// 两个必修的坑：
//   - 逐笔段只统计「段与段之间」的开板；收盘时不在涨停价上（炸板未回封）的票，
//     最后一段结束本身就是一次开板，要补上，否则炸板次数恒为 0；
//   - 逐笔给的是 HH:MM，返回前统一 norm_hhmmss 补成 HH:MM:SS，否则界面/CSV 里「有的带秒有的不带」。
//
// `m.TDXDead` 这道闸门的意义（复盘 §7-D3 之前是死的）：本轮五档已经回包出错 = 这条会话不可信，
// 这时候再对每只票打一个 0x0fb5（几十~几百个请求）只会把整轮拖更久、错误更多。跳过这一轮的逐笔
// 重建，行上的 tick_* 列保留上一轮的结论（不清空），下一轮五档正常回包就自动恢复。
func (m *Engine) ApplyPrecise(rows []*Row) []*Row {
	if !m.Opts.Precise || m.TDXDead {
		return rows
	}
	done := 0
	for _, r := range rows {
		limit := r.LimitUp
		if limit <= 0 {
			continue
		}
		mkt, ok := MKTRev[r.Market]
		if !ok {
			mkt = 0
			if len(r.Code) > 0 && strings.ContainsRune("5689", rune(r.Code[0])) {
				mkt = 1
			}
		}
		// 分笔结论按 (日期,代码) 缓存：状态变化才重取，否则 5 分钟内直接用上次结论
		forceTick := m.tickState[r.Code] != r.Status
		got, ok2 := m.TickSummary(r.Code, mkt, limit, forceTick)
		m.tickState[r.Code] = r.Status
		if !ok2 {
			// 逐笔这一支**盘中拿不到东西**（0x0fb5 对当天回 0 笔，实测见 minute_board.go 顶部）。
			// 直接 continue 的话 `tick_opens` 会一直停在 Blank 的 0，而 0 在界面上的读法是
			// 「今天一次没开过板」——那是假话（同一个界面上末封≠首封的行就已经开过板了）。
			// 所以换当日分时兜底；分时也没有就标"不知道"（unknownOpens → 界面印 `-`），不装成 0。
			mb := m.minuteBoardCached(r)
			if !m.applyMinuteBoard(r, mb) && r.TickOpens == 0 {
				r.TickOpens = unknownOpens // 两样都没给：标"不知道"，别留 0 装成结论
			}
			continue
		}
		done++
		r.TickFirstTouch = orDash(got.FirstTouch)
		r.TickFirstSeal = orDash(got.FirstSeal)
		r.TickOpens = got.Opens
		r.SealMinutes = got.Minutes
		r.Segs = got.Segs
		r.SealSegments = segsText(got.Segs)
		// 触板/封住：逐笔比 1 分钟 K 线更可信（能看到段结构）
		if got.FirstTouch != "" && (r.FirstTouch == "-" || r.FirstTouch == "" || got.FirstTouch < r.FirstTouch) {
			r.FirstTouch = got.FirstTouch
		}
		fs := got.FirstSeal
		// 竞价一字板：开盘价就是涨停价 → 首封是 09:25 集合竞价成交，不是 09:30。
		// 逐笔把竞价段（vol=0）过滤掉了，所以这里用开盘价校正（东财 fbt 也是 09:25）。
		if limit > 0 && r.OpenPrice >= limit-PriceEPS {
			fs = "09:25:00"
		}
		if fs != "" {
			cur := r.FirstSeal
			if cur == "" {
				cur = "-"
			}
			if cur == "-" || cur == "" {
				r.FirstSeal, r.FirstSealSrc = fs, "tick"
			} else if fs <= cur || srcIn(r.FirstSealSrc, "minute", "minute7709", "minute_close", "poll", "pool") {
				// 逐笔是秒级、也是唯一能看出「段结构」的口径：分钟回补/轮询/pool 值一律让位
				r.FirstSeal, r.FirstSealSrc = fs, "tick"
			}
		}
		opens := got.Opens
		touched := !isDash(r.FirstTouch)
		if r.Status != "sealed" && touched &&
			(len(got.Segs) == 0 || got.Segs[len(got.Segs)-1].B < "14:56") {
			if opens < 1 {
				opens = 1
			}
		}
		r.OpenTimes = opens
		r.OpenTimesSrc = "tick"
		r.OpensSrc = "tick" // 界面详情句：这个开板数是逐笔（秒级）数的，不是分时兜的
		if fs != "" {
			r.BoardTypeV = BoardType(r.FirstSeal, r.OpenPrice, limit, r.OpenTimes)
		}
	}
	_ = done
	normTimeCols(rows)
	return rows
}

func srcIn(v string, set ...string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// ---------------- 日K / 分时 缓存 ----------------

// BarsOpts 对应 bars_for 的关键字参数。MaxAge 用指针区分「没给」和「给 0」。
type BarsOpts struct {
	Count  int
	Force  bool
	Date   string
	MaxAge *float64
	Quote  *Quote
}

// patchTodayBar 用本轮五档把**今天**那根的 OHLC 刷一遍；最后一根不是今天就不动（ok=false）。
//
// 为什么连「不重取」那条路也要刷：`fill_lianban` 只在「首次/状态变了/每 N 轮」才 force，
// 中间那些轮吃的是内存里那根**旧** K 线。2026-12-01 现场 600340：缓存里今天收盘 1.17，
// 现价早已 1.18（=涨停价），于是同一行「状态=封板」而连板写着「7709日线(今日未封)」——
// 一根旧 K 线不该否决今天的价。**今天的判定一律优先用当日 quote 的 price/high，缓存只当兜底。**
//
// 日高只增不减（同一天内单调），取 max 防某次回包把高刷小、连带把 `touch` 判没；
// 开/低/收照 Python 直接赋值（`merge_rt` 那条）。量额也只是"照旧带上"，不参与任何判定：
// Python 读的是 quote['vol']/quote['amount']（7709 原始字段名），而 merge_rt 之后的行情字典里
// 只有 vol_hand/amount_wan —— 这个不对称是 Python 侧的既有行为，保留。
// 返回**副本**：调用方手里那份旧切片可能被别人拿着，原地改会串台。
func patchTodayBar(bars []Bar, q *Quote, today string) ([]Bar, bool) {
	if len(bars) == 0 || q == nil || itoa(bars[len(bars)-1].D) != today {
		return nil, false
	}
	out := append([]Bar{}, bars...)
	last := out[len(out)-1]
	if q.Open != 0 {
		last.O = q.Open
	}
	if q.High != 0 && q.High > last.H {
		last.H = q.High
	}
	if q.Low != 0 {
		last.L = q.Low
	}
	if q.Price != 0 {
		last.C = q.Price
	}
	if q.Vol != 0 {
		last.V = q.Vol
	}
	if q.Amount != 0 {
		last.A = q.Amount
	}
	out[len(out)-1] = last
	return out, true
}

// BarsFor 取一只票的日K：内存缓存 → 当日磁盘缓存 → 7709 请求。
//
// 为什么必须缓存：连板数只在新封板/炸板时才会变，而 fill_lianban 原来每轮都把全部行重取一遍
// （实测 46 行 = 0.50 秒，100 行 = 1.1 秒），纯浪费。现在按 (日期,代码) 缓存，
// 调用方只在「状态变了 / 每 N 轮 / 跨日」时 force。
// 更快的一条：五档里本来就有当日 开/高/低/现价/量/额，用它直接改最后一根，一个请求都不发。
func (m *Engine) BarsFor(code string, mkt int, o BarsOpts) []Bar {
	today := m.todayStr()
	d := o.Date
	if d == "" {
		d = m.Opts.Date
	}
	key := barKey{d, code}
	rec, have := m.barsMem[key]
	if have && !o.Force {
		// **不重取 ≠ 不吃新价**：省的是请求，不是当天那根的现价（见 patchTodayBar）。
		// 不挪 barsTS —— 那是「上次真的重取过」的时间，MaxAge 那条判据要看它。
		if patched, ok := patchTodayBar(rec, o.Quote, today); ok {
			m.barsMem[key] = patched
			return patched
		}
		return rec
	}
	if have && o.Force && o.MaxAge != nil {
		// 首次见到的代码：磁盘缓存只要够新就先吃（避免重启后一上来把几十只全重取一遍）
		age := m.now() - m.barsTS[key]
		if age <= *o.MaxAge {
			return rec
		}
	}
	m.barsFetched++
	want := o.Count
	if want <= 0 {
		want = m.Opts.PoolCount
	}
	prev := rec
	hasToday := len(prev) > 0 && itoa(prev[len(prev)-1].D) == today
	if patched, ok := patchTodayBar(prev, o.Quote, today); ok {
		m.barsMem[key] = patched
		m.barsTS[key] = m.now()
		return patched
	}
	// 增量：已经有今天这根了，就只取最后一根（0x052d start=0,count=1，实测 4ms vs 45 根的 15ms），
	// 不再把整段历史重读一遍。没有今天这根（新交易日/首次）才全量取。
	count := want
	if hasToday {
		count = 1
	}
	var bars []Bar
	if m.Src != nil {
		raw, err := m.Src.Bars(mkt, code, 9, 0, count)
		if err == nil {
			bars = NormBars(raw)
		}
	}
	if hasToday {
		if len(bars) > 0 {
			merged := append([]Bar{}, prev...)
			last := bars[len(bars)-1]
			if itoa(last.D) == today {
				merged[len(merged)-1] = last
			} else {
				merged = append(merged, last)
			}
			bars = merged[len(merged)-len(prev):]
		} else {
			bars = prev // 取不到就沿用缓存，别把好数据丢了
		}
	}
	m.barsMem[key] = bars
	m.barsTS[key] = m.now()
	if len(bars) > 0 {
		m.barsDirty[key] = true
	}
	return bars
}

// BarsFetched 本轮/累计实际发过多少次日K请求（对拍「零请求更新最后一根」用）。
func (m *Engine) BarsFetched() int { return m.barsFetched }

// ResetBarsFetched 把计数清零（对应 Python 每轮开头的 _fetched0 快照）。
func (m *Engine) ResetBarsFetched() { m.barsFetched = 0 }

// minuteTTLSec 分时缓存有效期：收盘后/历史日永久(1e9)；盘中 MinuteTTL。
func (m *Engine) minuteTTLSec(date string) float64 {
	d := date
	if d == "" {
		d = m.Opts.Date
	}
	if d != m.todayStr() {
		return 1e9
	}
	hm := m.nowT().Format("15:04")
	if hm >= "15:00" || hm < "09:15" {
		return 1e9
	}
	return MinuteTTL
}

// MinutesOpts 对应 minutes_for 的关键字参数；TTL==nil 表示「用默认」。
type MinutesOpts struct {
	Date      int
	AllowHTTP bool
	UseSrc    bool
	TTL       *float64
	Force     bool
	// WalkBack：取空时按交易日历往前找最近交易日（只有图表路径开；判定路径必须与 Python 同口径）
	WalkBack bool
}

// MinutesFor 取一只票的分时：内存缓存（TTL）→ 7709 0x0fb4 → 可选 HTTP 兜底。
// 返回 (点, 来源标签)；来源标签原样保留 Python 的 '7709 0x0fb4' / '腾讯' / ”。
// 日期口径与 Python 完全一致（就是墙上时钟）——首封回补、逐笔精确定位这些**判定路径**
// 必须走它，否则跨语言对拍会出现「Go 比 Python 多修好一处」的假差异。
func (m *Engine) MinutesFor(code string, mkt int, o MinutesOpts) ([]tdx.MinutePoint, string) {
	o.WalkBack = false
	pts, src, _ := m.minutesAt(code, mkt, o)
	return pts, src
}

// MinutesForAt 给**图表**用：0x0fb4 只认「真实交易日」——周末/节假日拿今天的日期去问
// 必然 0 点（实测 2026-11-15 周日：20261115 → 0 点；20261113 → 240 点）。
// 所以第一次取空时，按交易日历往前找最多 4 个交易日重试，并把真正用到的日期回报给调用方
// （界面上要标出来画的是哪一天，不能悄悄换一天）。
func (m *Engine) MinutesForAt(code string, mkt int, o MinutesOpts) ([]tdx.MinutePoint, string, int) {
	o.WalkBack = true
	return m.minutesAt(code, mkt, o)
}

// ChartMinutes 对齐盯盘目标日，并区分网络失败与正常空响应。
// 无日期的界面请求也要遵守 --date 和休市回退后的交易日。
func (m *Engine) ChartMinutes(code string, mkt, date int) ([]tdx.MinutePoint, string, int, bool) {
	if date == 0 {
		date = m.dateInt()
	}
	pts, src, used := m.MinutesForAt(code, mkt, MinutesOpts{Date: date, UseSrc: true})
	rec := m.minMem[minKey{date, code, mkt}]
	return pts, src, used, len(pts) == 0 && !rec.noData
}

func (m *Engine) minutesAt(code string, mkt int, o MinutesOpts) ([]tdx.MinutePoint, string, int) {
	d := o.Date
	if d == 0 {
		d = m.todayInt()
	}
	key := minKey{d, code, mkt}
	now := m.now()
	if !o.Force {
		if rec, ok := m.minMem[key]; ok {
			ttl := m.minuteTTLSec(itoa(d))
			if o.TTL != nil {
				ttl = *o.TTL
			}
			// 今天开盘前临时显示的上一交易日不能占用今天的永久缓存。
			if rec.day != d && d == m.todayInt() && !m.knownNonTradeDay(d) {
				ttl = min(ttl, 120)
			}
			if len(rec.pts) == 0 {
				if rec.noData && rec.ttl > 0 {
					// 复盘 §7-A4：「这天确实没有」的空结果是**结论**，到点前不再问站点。
					ttl = rec.ttl
				} else if ttl > 10 {
					// 偶发失败（日历没取、站点抖动）：空结果不能按「有数据」的 TTL 缓存，
					// 否则分时白屏好几分钟。10 秒后再试 —— §6 那次修复保留。
					ttl = 10
				}
			}
			// Python 判的是 `if rec and ...`：rec 是 (pts, ts, src) 三元组，**空 pts 也算命中**。
			if (now - rec.ts) < ttl {
				return rec.pts, rec.src, rec.day
			}
		}
	}
	// 日历判死（复盘 §7-A4）：这一天不是交易日 → 一次都不问 0x0fb4/腾讯。
	// 拿到的东西与「问了但站点回空」完全相同（空点 + 空来源），只是省下往返；
	// 判定路径（MinutesFor，WalkBack=false）看到的还是同样的空 —— 口径不变。
	dead := m.knownNonTradeDay(d)
	var pts []tdx.MinutePoint
	var src string
	failed := false
	if !dead {
		pts, src, failed = m.minuteSeries(code, mkt, d, o.UseSrc, o.AllowHTTP)
	}
	used := d
	if !failed && len(pts) == 0 && o.WalkBack && o.UseSrc && m.Src != nil {
		for _, back := range m.recentTradeDays(d, 4) {
			if back == d {
				continue
			}
			p2, s2, backFailed := m.minuteSeries(code, mkt, back, true, false)
			if backFailed {
				failed = true
				break
			}
			if len(p2) > 0 {
				pts, src, used = p2, s2, back
				break
			}
		}
	}
	empty := len(pts) == 0
	m.minMem[key] = minRec{pts: pts, ts: now, src: src, day: used,
		noData: empty && !failed, ttl: m.minuteEmptyTTL(d, dead)}
	return pts, src, used
}

// minuteEmptyTTL 「这天没有分时」这条结论能留多久（复盘 §7-A4）。
//
// 以前的写法是「空结果一律把 TTL 压到 10 秒」——对**站点抖动**是对的（别白屏几分钟），
// 但对「这天确实没有分时」的 code（停牌、非交易日、指数不在这条协议里）就变成了
// 永久每 10 秒白问一次，还要连带把交易日历也问一遍。所以这里分开判：
//   - 这天不是交易日（日历判死）：永久 —— 日历不会为同一天变第二次；
//   - 这天不是「现在这一天」（复盘用的历史日）：永久 —— 历史分时不会再变；
//   - 就是现在这一天：120 秒 —— 盘中临时停牌复牌、或站点当天补数据，两分钟内跟上
//     （收盘后的空也可能是站点抖动，这一档不放宽到永久）。
//
// 站点**报过错**的空结果不走这里（按 10 秒重试），因为那多半是抖动而不是结论。
func (m *Engine) minuteEmptyTTL(d int, dead bool) float64 {
	if dead || d != m.todayInt() {
		return 1e9
	}
	return 120.0
}

// recentTradeDays 交易日历里 ≤d 的最近 n 个交易日（新的在前）。
// 日历没取过时先取一次（上证指数日K，几十毫秒）——否则启动初期回退没有候选日，
// 分时就会白屏（实测：21:59 那次 pts=0）。
func (m *Engine) recentTradeDays(d, n int) []int {
	cal := m.TradeCalendar(false, 0)
	out := make([]int, 0, n)
	for i := len(cal) - 1; i >= 0 && len(out) < n; i-- {
		if cal[i] <= d {
			out = append(out, cal[i])
		}
	}
	return out
}

// MinuteSeries 当日 1 分钟分时，统一成 (点, 来源标签, 取数是否报过错)。
// 先走 7709(0x0fb4)：十几毫秒、含当天、盘后也在；取不到再用腾讯 tx_minute（累计量差分成分钟量，两个源口径一致）。
//
// 第三个返回值是这条链路上**有没有**源报过错（连接断、响应不完整、HTTP 非 200…）。
// 它决定空结果是「可以再试」还是「这天没有」（复盘 §7-A4）：站点答了但没给行，不算报错。
func (m *Engine) minuteSeries(code string, mkt, d int, useSrc, allowHTTP bool) ([]tdx.MinutePoint, string, bool) {
	failed := false
	if useSrc && m.Src != nil {
		rows, err := m.Src.MinuteAt(mkt, code, d)
		if err != nil {
			rows, failed = nil, true
		}
		if len(rows) > 0 {
			return rows, "7709 0x0fb4", failed
		}
	}
	if !allowHTTP {
		return nil, "", failed
	}
	if m.HTTP == nil { // HTTP 源不在 P2 移植范围：等价于「腾讯返回空」这一支
		return nil, "腾讯", failed
	}
	cum, err := m.HTTP.TXMinute(mkt, code)
	if err != nil {
		return nil, "腾讯", true
	}
	if len(cum) == 0 {
		return nil, "腾讯", failed
	}
	out := make([]tdx.MinutePoint, 0, len(cum))
	prev := 0.0
	for _, c := range cum {
		v := c.Cum - prev
		if v < 0 {
			v = 0
		}
		prev = c.Cum
		out = append(out, tdx.MinutePoint{Time: firstN(c.HM, 5), Price: c.Price, Vol: int64(v)})
	}
	return out, "腾讯", failed
}

// ---------------- 首封回补 ----------------

// BackfillFirstSeal 回补首封时间（我们没盯到的时段）。顺序很关键：
//
//  1. 今开即涨停 → 集合竞价 09:25:00；
//  2. 7709 分时 0x0fb4：13 毫秒/只，含当天与历史日、盘后也在 —— 默认首选；
//  3. 东财 1 分钟K / 腾讯分时：只当兜底，并且连续 3 只拿不到就熔断 15 分钟。
//
// 返回 (HH:MM:SS, 来源)，两个都空串 = Python 的 (None, None)。
//
// 坑（test_engine.py 第 43 节）：缓存的必须是「回补结果」而不只是「算过了」的标记 ——
// first_touch 和 first_seal 各调一次，原来第二次直接返回 None，导致首封永远退化成 poll
// （= 软件打开时间）。所以 _bf_cache 里连 (None,None) 也要存。
func (m *Engine) BackfillFirstSeal(code string, mkt int, limit, openPrice float64) (string, string) {
	if hit, ok := m.bfCache[code]; ok {
		return hit.Time, hit.Src
	}
	if m.bfDone[code] || limit <= 0 {
		return "", ""
	}
	if openPrice > 0 && openPrice >= limit-PriceEPS {
		m.bfDone[code] = true
		m.bfCache[code] = &SealHit{Time: "09:25:00", Src: "open"}
		return "09:25:00", "open"
	}
	now := m.now()
	if m.Src != nil {
		// AllowHTTP=false：7709 空的时候别在这一支里去调腾讯（深夜 3.5 秒/只）
		pts, _ := m.MinutesFor(code, mkt, MinutesOpts{Date: m.dateInt(), UseSrc: true})
		for _, p := range pts {
			if p.Price >= limit-PriceEPS {
				m.bfDone[code] = true
				hm := HHMMToHMS(p.Time)
				if hm != "" {
					m.bfCache[code] = &SealHit{Time: hm, Src: "minute7709"}
					return hm, "minute7709"
				}
			}
		}
		if len(pts) > 0 { // 7709 给了全天分时却没触板，结论已经确定
			m.bfDone[code] = true
			m.bfCache[code] = &SealHit{}
			return "", ""
		}
		if !m.bf7709Empty {
			m.bf7709Empty = true        // 7709 对这个日期没分时（未开盘/非交易日）
			m.bfHTTPUntil = now + 900.0 // 那 HTTP 也不会有，别再逐只空等 3~4 秒
		}
	}
	if now < m.bfHTTPUntil {
		return "", "" // HTTP 熔断只挡 HTTP（不标记 done，之后还能补）
	}
	if m.HTTP != nil {
		hl, err := m.HTTP.EmMinuteBars(mkt, code, m.Opts.Date)
		if err == nil {
			for _, h := range hl {
				if h.High >= limit-PriceEPS {
					hm := HHMMToHMS(h.HM)
					m.bfDone[code] = true
					if hm != "" {
						m.bfCache[code] = &SealHit{Time: hm, Src: "minute"}
						return hm, "minute"
					}
					m.bfCache[code] = &SealHit{}
					return "", ""
				}
			}
		}
		ttl := 60.0
		pts, _ := m.MinutesFor(code, mkt, MinutesOpts{Date: m.dateInt(), AllowHTTP: true, TTL: &ttl})
		for _, p := range pts {
			if p.Price >= limit-PriceEPS {
				hm := HHMMToHMS(p.Time)
				m.bfDone[code] = true
				if hm != "" {
					m.bfCache[code] = &SealHit{Time: hm, Src: "minute_close"}
					return hm, "minute_close"
				}
				m.bfCache[code] = &SealHit{}
				return "", ""
			}
		}
		if len(pts) == 0 { // 腾讯也空：算一次 HTTP 失败
			m.bfHTTPFail++
			if m.bfHTTPFail >= 3 {
				m.bfHTTPUntil = now + 900.0
			}
		}
	}
	return "", ""
}

// ---------------- 连板数 ----------------

// FillLianban 逐只（当日涨停/曾触板那一两百只）用 7709 日线补 连板数 / N天M板。
//
// 坑（test_engine.py 第 29/37 节）：
//   - 炸板未回封（今天没封住）时给的是「昨日连板数」，来源标 '7709日线(今日未封)'，
//     与东财炸板池显示口径一致，但不能和真封住的混；
//   - 开盘前服务器还没有当天那根 K 线 → 退回最后一根（昨天）并把来源标 '昨收YYYYMMDD'，
//     连板数绝不能因此被清空；
//   - 状态不变不重取日K（每 N 轮或状态变了才 force）。
func (m *Engine) FillLianban(rows []*Row, quotes map[string]*Quote) []*Row {
	if len(rows) == 0 {
		return rows
	}
	if m.Opts.PoolSrc == "em" {
		for _, r := range rows { // --pool-src em：完全回到东财口径（连板数也不自算）
			if r.LianbanSrc == "" {
				r.LianbanSrc = "东财池"
			}
		}
		return rows
	}
	if m.Src == nil {
		for _, r := range rows {
			// 没 7709 就保留原值（可能是东财池给的），但把来源标清楚，别让人以为还是自算的
			if truthyLianban(r.Lianban) {
				r.LianbanSrc = "东财池(7709不可用)"
			} else {
				r.LianbanSrc = "无7709日线"
			}
		}
		return rows
	}
	gap, win, cnt := m.Opts.BoardGap, m.Opts.PoolWindow, m.Opts.PoolCount
	// 保险丝（复盘 §7-D2）：状态没变也要隔 N 轮重取一次日K，防止缓存被钉死。
	// Python 的 monitor 每轮自增 round_no ⇒ 这条一直生效；Go 这边以前**没有任何地方自增
	// Engine.RoundNo**（只有测试里手写过），于是保险丝从来没跳过：请求是省了，
	// 但「每 N 轮兜底重取」的防呆失效。现在轮次由盯盘循环对齐（api.EngineSource.bumpRound）。
	// --bars-refresh：0=默认 10 轮；**负数=关掉这条兜底**（只在状态变化时重取）。
	every := m.Opts.BarsRefresh
	if every == 0 {
		every = 10
	}
	// 定盘日**不兜底重取**：日线当日那根过了 15:05 就是终值，每 10 轮再问一遍 0x052d
	// 换回来的是同一份（2026-12-01 扫尾 §1.3-1 的收尾问答：状态机不打了，这条兜底还在打）。
	// 状态变化（新封/炸板/回封）那一档照旧 force，跨日那一档也照旧；日期为空按今天算，
	// 免得测试里没设 Opts.Date 就把保险丝整条关掉。
	dstr := m.Opts.Date
	if dstr == "" {
		dstr = m.todayStr()
	}
	fuse := every > 0 && !m.poolImmutable(dstr)
	done, sus := 0, 0
	for _, r := range rows {
		code := r.Code
		mkt := RowMkt(r)
		st := r.Status
		last, hasLast := m.barsState[code]
		// 只在「第一次 / 状态变了（新封板、炸板、回封）/ 每 N 轮 / 跨日」才重取日K。
		// 连板数不会因为股价抖动而变，所以这样缓存是安全的（实测 46 行 0.50s -> 0.02s）。
		changed := hasLast && last.status != st
		force := changed || (fuse && hasLast && m.RoundNo-last.round >= every)
		var maxAge *float64
		if !hasLast {
			v := 300.0
			maxAge = &v
		}
		var q *Quote
		if quotes != nil {
			q = quotes[code]
		}
		// 权威涨停价的取用顺序：本轮五档给的 > 行上已有的（静态快照给的）。
		// 只有两个都没有才退回「昨收×档位」反推（那一步对北交所/ST 这种带小数的档位会差一分）。
		knownLimit := r.LimitUp
		if q != nil && q.LimitUp > 0 {
			knownLimit = q.LimitUp
		}
		bars := m.BarsFor(code, mkt, BarsOpts{Count: cnt, Force: force, Quote: q, MaxAge: maxAge})
		// 轮次基准只在**真的重取过**时才挪（复盘 §7-D2 的第二层原因）。
		// 原来这里每轮都写 `round: m.RoundNo`，而 fill_lianban 每轮都被全部输出行喂一遍
		// （engine_source.go 每轮 `eng.FillLianban(eng.RowsForOutput(), …)`）⇒
		// `m.RoundNo - last.round` 恒为 0/1，`>= every`（every≥2）永远不成立：
		// 就算 RoundNo 会自增，这条保险丝照样死锁在自己手里。
		rec := barsStateRec{status: st, round: last.round}
		if !hasLast || force {
			rec.round = m.RoundNo
		}
		m.barsState[code] = rec
		info := LianbanFromBarsLimit(bars, code, mkt, r.Name, atoiQuick(m.Opts.Date), gap, win, knownLimit)
		tagDate := m.Opts.Date
		if info == nil {
			// 开盘前（09:15~09:30）服务器还没有当天那根 K 线：退回最后一根（昨天），
			// 连板数按昨收算并把来源标清楚，绝不能因此把连板数清空。
			// 注意：这条**不能**带 r.LimitUp —— 那个权威涨停价是「今天」那根的，
			// 而这里评的是昨天那根（开盘前服务器还没给当天 K 线），套上去会把昨天判成未封。
			info = LianbanFromBarsLimit(bars, code, mkt, r.Name, 0, gap, win, 0)
			tagDate = ""
			if info != nil {
				tagDate = itoa(info.Asof)
			}
			if tagDate != "" && tagDate != m.Opts.Date {
				tagDate = "昨收" + tagDate
			}
		}
		if info == nil {
			r.LianbanSrc = "无" + m.Opts.Date + "日线"
			continue
		}
		r.Lianban = info.Lianban
		r.NDayNBoard = info.NDayNBoard
		tag := "7709日线"
		if !info.LuToday && tagDate == m.Opts.Date {
			// 当天收盘没封住（炸板/砸开）：连板已经断了，这里给的是「昨日连板数」
			r.Lianban = info.LianbanPrev
			r.NDayNBoard = ""
			tag = "7709日线(今日未封)"
		}
		if info.RatioSrc == "bars5?" {
			tag += "?ST"
		}
		if info.Suspect {
			tag += "/疑除权"
			sus++
		}
		if tagDate == m.Opts.Date {
			r.LianbanSrc = tag
		} else {
			r.LianbanSrc = tag + "/" + tagDate
		}
		r.BarsInfo = info
		if r.LimitUp == 0 {
			r.LimitUp = info.Limit
		}
		done++
	}
	if done > 0 {
		m.setPoolSource("7709日线", false)
	}
	_ = sus
	return rows
}

// ---------------- 全市场日线涨停池 ----------------

// PoolQuery 对应 pool_bars 的关键字参数。
type PoolQuery struct {
	Dates   []string
	Wait    bool
	Force   bool
	Workers int
	Wall    float64
	Count   int
}

// PoolBars 全市场日线涨停池（每个交易日只需要算一次）。返回 {date: {code: 条目}}。
//
// 默认**不阻塞**：没算好就先把已缓存的返回、把抓取丢到后台 goroutine。
// 盯盘循环一秒都不能被它拖住（5,500+ 只日线 ≈ 20~60 秒），要同步拿结果就 Wait=true。
//
// 坑（test_engine.py 第 44 节）：wait=True 时必须 `out.update(got)`，不能 `return got` ——
// 否则已缓存的日期会被丢掉，板块周期的历史日 zt_n 全是 0。
func (m *Engine) PoolBars(q PoolQuery) map[string]map[string]*LianbanInfo {
	today := m.todayStr()
	now := m.now()
	// 日历判死（复盘 §7-A5）：这一天确定不是交易日 → 涨停池**确定为空**，
	// 一次都不去扫全市场日线。代价对比：以前 `--date` 指到非交易日时，每 1800 秒
	// 花 5,578 个 0x052d（单线程 60~150 秒）换回一个空池；现在 0 个请求。
	m.markDeadPoolDates(q.Dates, now)
	// 读与决策都在 poolMu 里（见字段上那段注释）：后台那一遍扫完会写 poolCache。
	out, need := m.poolTake(q.Dates, today, now, q.Force)
	if len(need) == 0 {
		return out
	}
	if q.Wait {
		// 只有**一点都没有**的日期才值得让调用方同步等（那是历史日缺数，不扫就没法算）。
		// 「有旧值但过期」（今天的池过了 30 分钟）不等：旧池先给出去、刷新丢到后台 ——
		// 三页这一轮就有内容，最多让当日那一格旧 30 分钟（2026-12-01 之前这里是硬等，
		// 每次重启都把整天重扫一遍，周期快照光是等池就 47.6 秒）。
		var must, stale []string
		for _, d := range need {
			if _, has := out[d]; has {
				stale = append(stale, d)
			} else {
				must = append(must, d)
			}
		}
		if len(must) > 0 {
			m.poolMu.Lock()
			if m.poolStop.Load() {
				m.poolMu.Unlock()
				return out
			}
			m.poolWorkers.Add(1)
			m.poolMu.Unlock()
			defer m.poolWorkers.Done()
			got := m.runPoolSafe(must, q) // **锁外**：这一条要几分钟，抱着锁会把盯盘循环钉死
			for k, v := range got {
				out[k] = v
			}
		}
		if len(stale) > 0 {
			m.kickPool(stale, q)
			m.notePoolStale(stale)
		}
		return out
	}
	m.kickPool(need, q)
	return out
}

// kickPool 把一遍全市场扫描丢到后台；同一时刻只允许一在跑（`poolLoading` 那面旗）。
// PoolBusy 有没有一遍全市场池扫描**还在后台跑**（`kickPool` 丢出去的那条协程）。
// 用途两处：① 用例收尾要等它收手，否则它会在测试结束后往夹具目录里写
// `zt_pool_scan_state.json`（Windows 下 `t.TempDir()` 清理就报「目录非空」，2026-12-01 现场抓到）；
// ② 界面/诊断显示「还在扫」而不是显示空表。判定口径不读这份旗标（那走 `PoolBars`）。
func (m *Engine) PoolBusy() bool {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	return m.poolLoading
}

func (m *Engine) kickPool(dates []string, q PoolQuery) {
	// **先问另一遍是不是已经会把这些天带出来**（promo 的 `[prev]` 与 cycle 的 60 天就是这一对）：
	// 判据见 pool_scan.go::poolCoveredElsewhere，覆盖 + 回看窗装满才算同一份口径。
	if m.poolCoveredElsewhere(dates, q.Count) {
		return
	}
	m.poolMu.Lock()
	start := !m.poolLoading && !m.poolStop.Load()
	if start {
		m.poolLoading = true
		m.poolWorkers.Add(1)
	}
	m.poolMu.Unlock()
	if !start {
		return
	}
	go func() {
		defer m.poolWorkers.Done()
		m.runPoolSafe(dates, q)
		m.poolMu.Lock()
		m.poolLoading = false
		m.poolMu.Unlock()
	}()
}

// notePoolStale 「这一轮吃的是旧池」打一次说明（每个日期只报一次，别每 5 分钟刷屏）。
func (m *Engine) notePoolStale(dates []string) {
	if m.poolStaleNoted == nil {
		m.poolStaleNoted = map[string]bool{}
	}
	for _, d := range dates {
		if m.poolStaleNoted[d] {
			continue
		}
		m.poolStaleNoted[d] = true
		m.note("涨停池 %s 这一轮吃的是旧的一份（当日已过 30 分钟），重扫已丢到后台：界面上当日那一格最多旧 30 分钟", d)
	}
}

// poolImmutable 「这一天」的日线涨停池是否已经不可能再变。
//
// 历史日当然不变；**今天**过了 15:05 也不再变（0x052d 当日那根要几分钟才落到最终价，
// 拿 15:00 整点当界会把收盘集合竞价那一下漏掉）。开盘前（<09:15）算"定盘"：那时候
// 当日根本没有涨停，扫 5,500 只换回来的一定是空池。
// 2026-12-01 现场：这条没写之前，每次进程重启都把**整天**重扫一遍（5,593 只日线、
// 47.6 秒、还占着与盯盘同一把网络锁），收盘后盯盘界面点三页每次都慢在这一刀上。
func (m *Engine) poolImmutable(d string) bool {
	if d != m.todayStr() {
		return true
	}
	hm := m.nowT().Format("15:04")
	return hm >= "15:05" || hm < "09:15"
}

// poolTake 在 poolMu 里算「哪些日期还缺」并把已有的那份取出来（`Wait` 与后台两条路都先过这里）。
// 坑（test_engine.py 第 44 节）：Wait=true 时调用方必须 `out.update(got)`，不能直接 `return got`
// —— 否则已缓存的日期会被丢掉，板块周期的历史日 zt_n 全是 0。
func (m *Engine) poolTake(dates []string, today string, now float64, force bool) (map[string]map[string]*LianbanInfo, []string) {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	fresh := func(d string) bool {
		if m.poolDead[d] {
			return true // 空池在这里是**结论**（非交易日），不是「还没取到」：永久有效
		}
		if _, ok := m.poolCache[d]; !ok {
			return false
		}
		if d != today || m.poolImmutable(d) { // 历史日 / 已定盘的今天：永久复用
			return true
		}
		return (now - m.poolTS[d]) < 1800.0 // 盘中今天的池：30 分钟内算新
	}
	out := map[string]map[string]*LianbanInfo{}
	var need []string
	for _, d := range dates {
		if m.poolDead[d] {
			out[d] = m.poolCache[d] // 空池照给：调用方（晋级率/周期）走的还是「取不到昨日池」那条既有分支
			continue                // Force 也不扫：非交易日扫多少遍都是空
		}
		if cached, has := m.poolCache[d]; has {
			// **有就先给**（哪怕过期）：周期/晋级率这一轮不至于空着。
			// 过期的同时照样进 need —— 区别只在 PoolBars 那边要不要让调用方**等**它。
			out[d] = cached
		}
		if force || !fresh(d) {
			need = append(need, d)
		}
	}
	return out, need
}

// markDeadPoolDates 把 dates 里「日历判定不是交易日」的日期记成**死池**：
// 空池写进 poolCache、并打一行日志（只记一次）。判定本身在 bars.go 的 knownNonTradeDay ——
// 日历没取到、或日期落在日历区间之外，就一律不记，照旧走原来的全市场扫描路径。
func (m *Engine) markDeadPoolDates(dates []string, now float64) {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	for _, d := range dates {
		if m.poolDead[d] {
			continue
		}
		if !m.knownNonTradeDay(atoiQuick(d)) {
			continue
		}
		if m.poolDead == nil {
			m.poolDead = map[string]bool{}
		}
		if m.poolCache == nil {
			m.poolCache = map[string]map[string]*LianbanInfo{}
		}
		if m.poolTS == nil {
			m.poolTS = map[string]float64{}
		}
		if m.poolMeta == nil {
			m.poolMeta = map[string]PoolMeta{}
		}
		m.poolDead[d] = true
		m.poolCache[d] = map[string]*LianbanInfo{}
		m.poolTS[d] = now
		m.poolMeta[d] = PoolMeta{Err: "非交易日（交易日历判定，跳过全市场日线扫描）"}
		m.note("涨停池：%s 不是交易日（交易日历判定）→ 跳过全市场日线扫描（省下 %d 只 × 0x052d）", d, len(m.CodeTable))
	}
}

// DeadPoolDates 被日历判死的池日期（诊断/状态条用）。
func (m *Engine) DeadPoolDates() []string {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	out := make([]string, 0, len(m.poolDead))
	for d := range m.poolDead {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

func (m *Engine) runPoolSafe(dates []string, q PoolQuery) map[string]map[string]*LianbanInfo {
	return m.runPool(dates, q)
}

func (m *Engine) runPool(dates []string, q PoolQuery) map[string]map[string]*LianbanInfo {
	if m.RunPool != nil {
		return m.RunPool(dates, q.Workers, q.Wall, q.Count)
	}
	codes := m.AllCodes()
	if len(codes) == 0 {
		return nil
	}
	count := q.Count
	if count <= 0 {
		count = m.Opts.PoolCount
	}
	wall := q.Wall
	if wall == 0 {
		wall = m.Opts.PoolWall
	}
	// 走**这一层**而不是直接调 MarketZTPool：并行（每片一条独立会话）+ 续扫（问过的不再重问）。
	// 判定口径仍然在 MarketZTPool 同源的那几行里（pool_scan.go::poolShard → absorbPool）。
	threads := m.Opts.PoolThreads
	if q.Workers > 0 {
		threads = q.Workers
	}
	res, meta := m.scanPool(codes, dates, count, m.Opts.BoardGap, m.Opts.PoolWindow, threads, wall)
	published := false
	if !meta.Partial {
		m.publishPool(dates, res, meta)
		published = true
	}
	any := false
	if published {
		for _, d := range dates {
			if len(res[d]) > 0 {
				any = true
			}
		}
	}
	if any {
		m.setPoolSource("7709日线", true)
		m.savePoolCache()
	}
	return m.poolSnapshot(dates)
}

// publishPool 把扫完的那份贴进缓存。**复制内层 map**：贴进去之后就只读，
// 而后台那一遍还在它自己的 prog.got 上写 —— 读侧（盯盘循环的 fresh()、周期快照）
// 拿着的必须是一份不会再动的。
func (m *Engine) publishPool(dates []string, res map[string]map[string]*LianbanInfo, meta PoolMeta) {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	if m.poolCache == nil {
		m.poolCache = map[string]map[string]*LianbanInfo{}
	}
	if m.poolTS == nil {
		m.poolTS = map[string]float64{}
	}
	if m.poolMeta == nil {
		m.poolMeta = map[string]PoolMeta{}
	}
	for _, d := range dates {
		cp := make(map[string]*LianbanInfo, len(res[d]))
		for c, v := range res[d] {
			cp[c] = v
		}
		m.poolCache[d] = cp
		m.poolTS[d] = m.now()
		m.poolMeta[d] = meta
	}
}

// poolSnapshot 取这几天的池（读锁内复制外层，内层是发布后不再改的那份）。
func (m *Engine) poolSnapshot(dates []string) map[string]map[string]*LianbanInfo {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	out := make(map[string]map[string]*LianbanInfo, len(dates))
	for _, d := range dates {
		if v, ok := m.poolCache[d]; ok {
			out[d] = v
		}
	}
	return out
}

// PoolMetaFor 某一天上次全市场扫描的 meta。
func (m *Engine) PoolMetaFor(date string) (PoolMeta, bool) {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	v, ok := m.poolMeta[date]
	return v, ok
}

// PoolCache 暴露内存里的日线池（对拍/报表用）。**返回外层副本**：
// 后台那一遍会在原 map 上贴新的一天，直接给出去就是又一场 concurrent map。
func (m *Engine) PoolCache() map[string]map[string]*LianbanInfo {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	out := make(map[string]map[string]*LianbanInfo, len(m.poolCache))
	for d, v := range m.poolCache {
		out[d] = v // 内层是发布后不再改的那份（publishPool 里复制过）
	}
	return out
}

// SetPoolCache 注入日线池缓存（测试/复盘用；对应 test_engine.py 直接改 m._pool_cache）。
func (m *Engine) SetPoolCache(c map[string]map[string]*LianbanInfo) {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	if c == nil {
		c = map[string]map[string]*LianbanInfo{}
	}
	m.poolCache = c
}

// ---------------- 状态文件（断点续跑） ----------------

func (m *Engine) statePath() string { return joinPath(m.Opts.OutDir, "state_"+m.Opts.Date+".json") }

// LoadState 读回上次状态。
//
// 坑（test_engine.py / 用户反馈「炸板数据不对」）：旧状态里从东财池抄来的首封/炸板次数
// 必须清空重算 —— first_seal_src / open_times_src 以 'pool' 或 '东财池' **开头**的都清
// （'东财池(7709缺分笔)' 也算），否则会一直显示上次运行的池子值。
func (m *Engine) LoadState() error {
	if m.Opts.Fresh {
		return nil
	}
	raw, err := readFile(m.statePath())
	if err != nil {
		return nil // 没有状态文件不算错误
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		m.State = map[string]*Row{}
		return nil
	}
	stocksRaw, ok := top["stocks"]
	if !ok {
		return nil
	}
	keys, objs, err := decodeObjectOrdered(stocksRaw)
	if err != nil {
		return nil
	}
	m.State = map[string]*Row{}
	m.stateOrder = nil
	for _, code := range keys {
		var r Row
		r.Code = code
		if err := json.Unmarshal(objs[code], &r); err != nil {
			continue
		}
		if r.Code == "" {
			r.Code = code
		}
		_src := r.FirstSealSrc
		if strings.HasPrefix(_src, "pool") || strings.HasPrefix(_src, "东财池") {
			r.FirstSeal, r.FirstSealSrc = "-", "-"
		}
		_osrc := r.OpenTimesSrc
		if strings.HasPrefix(_osrc, "pool") || strings.HasPrefix(_osrc, "东财池") {
			r.OpenTimes, r.OpenTimesSrc = 0, "-"
		}
		if r.FirstTouch != "" && r.FirstTouch != "-" {
			r.TOld = r.FirstTouch // 留个底，回补若更早会覆盖
		}
		m.State[r.Code] = &r
		m.stateOrder = append(m.stateOrder, r.Code)
	}
	return nil
}

// SaveState 写 state_YYYYMMDD.json（结构同 Python：date / saved / stocks）。
func (m *Engine) SaveState() error {
	doc := map[string]any{
		"date":   m.Opts.Date,
		"saved":  m.nowT().Format("2006-01-02T15:04:05"),
		"stocks": m.stateForWrite(),
	}
	if err := writeFile(m.statePath(), marshalNoEscape(doc)); err != nil {
		return err
	}
	// 记下「写到哪一轮为止」：周期落盘（cache.go::FlushCachesIfDue）拿它判 state 脏不脏，
	// 不然每 45 秒都会重写一篇 3.8 MB 的断点文件。
	m.stateSavedRound = m.RoundNo
	return nil
}

// stateForWrite 按插入顺序摊开行（Python 写出的就是插入顺序），每行用「全字段」形态。
func (m *Engine) stateForWrite() json.RawMessage {
	buf := strings.Builder{}
	buf.WriteByte('{')
	first := true
	for _, code := range m.stateOrder {
		r, ok := m.State[code]
		if !ok {
			continue
		}
		vb, err := r.MarshalFullJSON()
		if err != nil {
			continue
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		kb, _ := json.Marshal(code)
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return json.RawMessage(buf.String())
}

// SetStaticQuote 放一条静态快照（api 层拿到腾讯/东财静态字段后调用）；
// dirty=true 对应 Python 的 _static_dirty.add(code)。
func (m *Engine) SetStaticQuote(code string, q *Quote, dirty bool) {
	if q == nil {
		return
	}
	q.Code = code
	m.Static[code] = q
	if dirty {
		m.staticDirty[code] = true
	}
}

// NeedStaticCodes 对应 static_quotes 里「还没静态字段」的筛选（limit_up 为 0 就要补）。
func (m *Engine) NeedStaticCodes(pairs []CodeMkt) []CodeMkt {
	out := make([]CodeMkt, 0, len(pairs))
	for _, p := range pairs {
		if q, ok := m.Static[p.Code]; !ok || q.LimitUp == 0 {
			out = append(out, p)
		}
	}
	return out
}

// CachedBars 仅由扫描方在发布快照时读取。BarsFor 更新时替换切片，旧切片只读。
func (m *Engine) CachedBars(code string) []Bar { return m.barsMem[barKey{m.Opts.Date, code}] }

// CancelPool 允许在下一只股票前退出，已完成的进度仍由 scanPool 保存。
func (m *Engine) CancelPool() {
	m.poolMu.Lock()
	m.poolStop.Store(true)
	m.poolMu.Unlock()
}
func (m *Engine) ResumePool() { m.poolStop.Store(false) }
func (m *Engine) WaitPool()   { m.poolWorkers.Wait() }

func (m *Engine) setPoolSource(src string, overwrite bool) {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	if overwrite || m.PoolSrc == "" {
		m.PoolSrc = src
	}
}
func (m *Engine) poolSource() string {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	return m.PoolSrc
}
