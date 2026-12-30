package api

// ---------------------------------------------------------------------------
// trend_wire.go —— 三个「板块」绑定的接线（契约见 API.md §4.1，口径逐行照搬 Python）：
//
//	HotBlocks(kind)             = zt_gui.py:293-309（榜单只数当日 sealed 行）
//	                            + zt_gui.py:1983-1998 render_hot（代表个股按封单）
//	                            kind=concept|style|industry；未知档给空表（不"当概念兜底"）
//	BlockTrend(days,src,online) = zt_gui.py:1255-1291 reload_trend
//	                            （名单 2026-12-02 起 = 三档热度榜各前 25 合并，输出按今日% 降序）
//	                            + block_trend.block_kline / trend_stats（internal/trend 已移植）
//	BlockMinute(name,date,kind) = block_trend.block_minute + minute_stats（block_trend.py:542/572）
//
// 这里只负责「契约形态 + 并发保护 + 空态 + 东财取数的注入」，不重算任何口径：
// 日K/分时/统计全部走 internal/trend（block_trend.py 的移植），
// 热度榜的板块归属走引擎现成的 BlocksProvider（与行上的 concept_all/style_all 同源）。
//
// 不改 app.go / engine_source.go：*EngineSource 上的方法在本文件里补齐（同包合法），
// App.* 通过接口断言转发；取数器没接引擎时三个绑定都回空态（前端按空表渲染）。
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/em"
	"dingpan/internal/engine"
	"dingpan/internal/tdx"
	"dingpan/internal/trend"
)

// 板块的三种口径（热度榜的 kind、走势页名单里的 Kind、界面子页按钮都吃这一组）。
//
//	concept  = 通达信概念板块（GN，269 个，指数码 880xxx，一只股票可挂多个）
//	style    = 通达信风格板块（FG，161 个，指数码 880xxx，同样多对多；实测 3 个没有指数码）
//	industry = 通达信行业·**二级**（tdxhy.cfg 里**每股只有一条**，指数码 881xxx；
//	           层级只有一个真源：`blocks.hyLevelRunes`。2026-12-02 从三级（细分，349 个名）改成
//	           二级（128 个名）——涨停列表的 `tdx_industry` 列与这一档是同一个出口，一起换）
//
// 行业与概念/风格不可混着比：行业互斥 ⇒ 各组涨停家数相加 = 当日封板只数，
// 概念/风格可重叠 ⇒ 相加会远超封板只数。实测 2026-12-01（三级口径、71 只封板）：行业 58 组、最大组 4 只。
const (
	KindConcept  = "concept"
	KindStyle    = "style"
	KindIndustry = "industry"
)

// hotKinds 快照/名单/界面都要按这个顺序处理三档（写死顺序，别拿 map 的遍历序）。
var hotKinds = []string{KindConcept, KindStyle, KindIndustry}

// hotTopN 每档热度榜的条数上限（Python zt_gui.py:308-309）。
// 板块走势页的名单就是这三档 × 25 = 最多 75 行，两边必须同一个数。
const hotTopN = 25

// hyUnlabeled 行业名缺失（tdxhy.cfg 里 79 只没有行业名）时归的桶。
// 不归桶的话 Σcnt 会小于当日封板只数，却又没人解释差在哪。
const hyUnlabeled = "（未标行业）"

// TrendProvider 能出「板块热度 / 板块走势 / 板块分时」的取数器。
type TrendProvider interface {
	// HotBlocks 板块热度表；kind = concept|style|industry。空态或未知 kind → 空数组。
	HotBlocks(kind string) []map[string]any
	// BlockTrend 板块走势（名单=三档热度榜各前 25，合并后由 present 按今日% 排）。
	BlockTrend(days int, src string, online bool) []map[string]any
	// BlockMinute 板块指数分时；kind 决定去概念/风格/行业哪张表里找指数码，
	// 传空按 concept（老调用与回放夹具）。取不到 → nil（Python block_minute 返回 None）。
	BlockMinute(name string, date int, kind string) map[string]any
}

var (
	trendFallbackMu sync.RWMutex
	trendFallback   TrendProvider
)

// SetTrendProvider 注册板块数据后备源（取数器本身没实现 TrendProvider 时用）。
func SetTrendProvider(p TrendProvider) {
	trendFallbackMu.Lock()
	trendFallback = p
	trendFallbackMu.Unlock()
}

// trendProvider 先找取数器，再找后备（与 promo_wire.go 同一套路）。
func (a *App) trendProvider() TrendProvider {
	if a != nil && a.src != nil {
		if p, ok := a.src.(TrendProvider); ok {
			return p
		}
	}
	trendFallbackMu.RLock()
	defer trendFallbackMu.RUnlock()
	return trendFallback
}

// ---------------- fmt_amt（zt_monitor.py:132-141） ----------------

// pyFmt 复刻 Python 的 '%.*f'：十进制就近、**平局取偶**（Go 的 FormatFloat 同规则，
// 但和 C 的 printf 不一样，所以这里显式走 strconv，不用 fmt.Sprintf）。
func pyFmt(v float64, prec int) string {
	return strconv.FormatFloat(v, 'f', prec, 64)
}

// fmtAmt Python zt_monitor.fmt_amt：None→'-'；|v|>=1e8→'%.2f亿'；>=1e4→'%.0f万'；否则 '%.0f'。
// 入参用 any，和 Python 一样能接 None / 字符串数字。
func fmtAmt(v any) string {
	if v == nil {
		return "-"
	}
	f, ok := pyFloat(v)
	if !ok {
		return "-"
	}
	return fmtAmtFloat(f)
}

// fmtAmtFloat 数字版 fmt_amt。
func fmtAmtFloat(v float64) string {
	a := v
	if a < 0 {
		a = -a
	}
	switch {
	case a >= 1e8:
		return pyFmt(v/1e8, 2) + "亿"
	case a >= 1e4:
		return pyFmt(v/1e4, 0) + "万"
	default:
		return pyFmt(v, 0)
	}
}

// pyFloat 按 Python 的 float()/真值语义把 any 转成 float64；nil 或非数字 → ok=false。
func pyFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// ---------------- HotBlocks ----------------

// hotRow 热度榜要的那几列（Python 里就是 row dict 的 status/code/name/seal_amount/
// concept_blocks/style_blocks）。
type hotRow struct {
	Code          string
	Name          string
	Status        string
	Seal          float64
	ConceptBlocks string
	StyleBlocks   string
}

// hotRowsTyped 从引擎输出行取热度榜输入。
// 传进来的行必须已经过 RankHotBlocks（Engine.RowsForOutput 内部就会调），
// 否则 concept_blocks/style_blocks 这两个**截断列**还是旧值。
func hotRowsTyped(rows []*engine.Row) []hotRow {
	out := make([]hotRow, 0, len(rows))
	for _, r := range rows {
		if r == nil {
			continue
		}
		out = append(out, hotRow{
			Code: r.Code, Name: r.Name, Status: r.Status, Seal: r.SealAmount,
			ConceptBlocks: r.ConceptBlocks, StyleBlocks: r.StyleBlocks,
		})
	}
	return out
}

// hotRowsMaps 同上，但吃 api 层的行 map（API.md §1：r['raw'] 才是原始列）。
func hotRowsMaps(rows []map[string]any) []hotRow {
	out := make([]hotRow, 0, len(rows))
	for _, r := range rows {
		src := r
		if raw, ok := r["raw"].(map[string]any); ok && raw != nil {
			src = raw
		}
		seal, _ := pyFloat(src["seal_amount"])
		co, _ := src["code"].(string)
		nm, _ := src["name"].(string)
		st, _ := src["status"].(string)
		cb, _ := src["concept_blocks"].(string)
		sb, _ := src["style_blocks"].(string)
		out = append(out, hotRow{Code: co, Name: nm, Status: st, Seal: seal,
			ConceptBlocks: cb, StyleBlocks: sb})
	}
	return out
}

// blockNamesFor 榜单键对应的板块名列表，按 kind 三查：
//   - concept → `ConceptAll`、style → `StyleAll`（都是全列表，不是行上那列已截断的显示值）；
//   - industry → `Industry` 单值包成一条（行业是**一对一**，见 hotKinds 注释），空/'-' 归 hyUnlabeled；
//   - 其它 kind → nil（**不再回退成概念榜**，见 buildHotBlocks）。
func blockNamesFor(b engine.Blocks, kind string) []string {
	switch kind {
	case KindConcept:
		return b.ConceptAll
	case KindStyle:
		return b.StyleAll
	case KindIndustry:
		nm := strings.TrimSpace(b.Industry)
		if nm == "" || nm == "-" {
			return []string{hyUnlabeled}
		}
		return []string{nm}
	}
	return nil
}

// buildHotBlocks 板块热度表：
//
//	cnt   —— 当日 **status=='sealed'** 的行，按 blocks_of(code) 的 concept_all/style_all/industry
//	           去重后计数（zt_gui.py:293-300），排序 (-cnt, name) 取前 25（:308-309）。
//	codes —— **与 cnt 同一个集合**里按 seal_amount 降序取前 6，拼成 `名称(fmt_amt(seal))`、
//	           空格连接；seal 为 0 时只写名称。
//
// 2026-12-01 改的（现场：「信息安全」热度 6、代表个股空白）：以前 codes 的分组用行上
// **已截断的显示列** concept_blocks/style_blocks（Python zt_gui.py:1990-1993 就是
// `.replace('…',”)` 再 `split('、')`），而显示列只留前 5 个板块名、其余全塞进 `…(+27)`。
// 于是「只存在于被截掉那部分」的板块：计数有它（走全列表），个股却一个都凑不出来。
// 当天实测 50 行里 7 行整列空（概念：信创/信息安全/华为鸿蒙/智慧政务；风格：高市盈率/
// 风险提示/高市净率），另有二十多行半残（如 昨日连板 cnt=13 只列了 2 只）。
// 根子是把显示字符串当数据源使 ⇒ 改成与计数同一个来源，一次遍历同时出 cnt 与成员。
//
// 这是对 Python 的**有意偏离**（旧口那列本来就不可信），顺带一个语义变化：codes 现在只含
// **封板**行（与 cnt 同集合），旧口按显示列分组、不看 status，会把炸板/触板的行也塞进来。
// 热度榜排的就是封板只数，代表个股与它同一集合才对得上；炸板行封单为 0，列在那儿只会让人
// 误以为它也算进热度。对拍侧：golden 的 `hot.*.codes` 会与本实现不一致，需重生成夹具或
// 登记成有意偏离列（见 docs/GO_迁移结果.md §16）。
//
// 2026-12-02 加第三档 industry（通达信行业·二级）并把 kind 改成显式三查。以前这里是
// `style := kind == "style"`，**任何别的 kind 都当概念**：界面多点一个按钮就会静默拿到概念榜，
// 有数据、画得出来、像素用例全绿，其实一档都不是那个口径。现在未知 kind 直接给空表。
func buildHotBlocks(rows []hotRow, bl engine.BlocksProvider, kind string) []map[string]any {
	switch kind {
	case KindConcept, KindStyle, KindIndustry:
	default:
		return []map[string]any{} // 未知档：空表，不是概念榜
	}

	// 1) 榜单 + 成员：同一个循环、同一个来源（blocks_of 的全列表）⇒ cnt 与 codes 从此对得上。
	hot := map[string]int{}
	byname := map[string][]hotRow{}
	if bl != nil {
		for _, r := range rows {
			if r.Status != "sealed" {
				continue
			}
			for _, nm := range dedupStr(blockNamesFor(bl.BlocksOf(r.Code), kind)) {
				hot[nm]++
				byname[nm] = append(byname[nm], r)
			}
		}
	}
	type pair struct {
		name string
		cnt  int
	}
	pairs := make([]pair, 0, len(hot))
	for nm, c := range hot {
		pairs = append(pairs, pair{nm, c})
	}
	sort.SliceStable(pairs, func(i, j int) bool {
		if pairs[i].cnt != pairs[j].cnt {
			return pairs[i].cnt > pairs[j].cnt
		}
		return pairs[i].name < pairs[j].name // Python key=(-cnt, name)：UTF-8 字节序=码点序
	})
	if len(pairs) > hotTopN {
		pairs = pairs[:hotTopN] // Python zt_gui.py:308-309：每档只留前 25
	}

	// 2) 代表个股：按封单降序取前 6（成员就是上面那一份，不再反解显示列）
	out := make([]map[string]any, 0, len(pairs))
	for _, pr := range pairs {
		picks := append([]hotRow{}, byname[pr.name]...)
		sort.SliceStable(picks, func(i, j int) bool { return picks[i].Seal > picks[j].Seal })
		if len(picks) > 6 {
			picks = picks[:6]
		}
		parts := make([]string, 0, len(picks))
		for _, p := range picks {
			if p.Seal != 0 { // Python: if p.get('seal_amount')
				parts = append(parts, p.Name+"("+fmtAmtFloat(p.Seal)+")")
				continue
			}
			parts = append(parts, p.Name)
		}
		out = append(out, map[string]any{
			"name":  pr.name,
			"cnt":   pr.cnt,
			"codes": strings.Join(parts, " "),
		})
	}
	return out
}

// splitBlockCell zt_gui.py:1990-1993：.replace('…',”) → split('、') → strip() → 丢空串。
func splitBlockCell(s string) []string {
	parts := strings.Split(strings.ReplaceAll(s, "…", ""), "、")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// dedupStr 对应 dict.fromkeys(list)：去重并保持首次出现顺序。
func dedupStr(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ---------------- BlockTrend ----------------

// ---- TTL 内存缓存（block_trend.py:50-61 `_MEM` + :628-656 的包装）----
//
//	概念日K：目标日=今天 → 300 秒；历史日 → 永久（1e9 秒）
//	板块分时：当天**且未收盘** → 30 秒；历史日 → 永久；
//	          当天且已定盘（过了 15:05）→ 永久（2026-12-01 扫尾清单 §1.3-5，
//	          判据 `trend.MinuteSettled`，与 trend 里那层缓存同一个钟点，不再各判各的）
//
// 键与 Python 完全同构：('kl', name, days, src, target_date, online, today) /
// ('min', name, date)。**只记取到的结果**（Python: if val: _memo_set）。
type memoRec struct {
	at  time.Time
	val any
}

var (
	trendMemoMu sync.Mutex
	trendMemo   = map[string]memoRec{}
)

// memoForever 对应 Python 的 ttl=1e9 秒。
const memoForever = time.Duration(1e9) * time.Second

func memoGet(key string, ttl time.Duration) (any, bool) {
	trendMemoMu.Lock()
	defer trendMemoMu.Unlock()
	rec, ok := trendMemo[key]
	if ok && time.Since(rec.at) < ttl {
		return rec.val, true
	}
	return nil, false
}

func memoSet(key string, v any) {
	trendMemoMu.Lock()
	trendMemo[key] = memoRec{at: time.Now(), val: v}
	trendMemoMu.Unlock()
}

// trendName 热度榜里的一个板块（名单顺序=榜单顺序，zt_gui.py:1256）。
// Kind 决定去哪张表找指数码（概念 880xxx / 风格 880xxx / 行业 881xxx），也进 memo 键。
type trendName struct {
	Name string
	Cnt  int
	Kind string
}

// TrendRowKey 板块走势页里一行的**身份**：`kind|板块名`。
// 为什么不用 name：合并三档后名字会撞——实测「聚氨酯」「跨境电商」「燃料电池」
// 同时是概念板块名和行业板块名，两张表并存时用 name 当主键，后写入的那行会顶掉前一行
// （present.Grid 用 map[key] 存行、order 里却留了两把同名键，选中/增量刷新都会串）。
// 界面（热度页双击跳转、Wails 的 Table key）都用这个函数拼，别各自造。
func TrendRowKey(kind, name string) string { return kind + "|" + name }

// EMBoardSource 东财板块日K/概念表的注入点（nil = 没有东财这一档；测试可塞夹具）。
// 只在 src=='em' 或「7709 与本机都没取到」时被调用，与 Python 的降级顺序一致。
type EMBoardSource interface {
	Concepts() ([]em.Concept, error)
	Bars(code string, n int) ([]em.KBar, error)
}

// trendCache 一层薄壳：持有 trend.Cache + 落盘路径 + 「本轮有没有写脏」标志。
// （Python 的 _cache_save 只在 em_bars/概念表/分时 落到缓存时才写盘。）
type trendCache struct {
	c     *trend.Cache
	path  string
	dirty bool
}

func (tc *trendCache) markDirty() {
	if tc != nil {
		tc.dirty = true
	}
}

// save 落盘（对应 _cache_save）。没写脏就不碰磁盘。
func (tc *trendCache) save() {
	if tc == nil || !tc.dirty || tc.path == "" {
		return
	}
	if err := trend.WriteCache(tc.path, tc.c); err != nil {
		return
	}
	tc.dirty = false
}

// trendSpec 一次「板块走势 / 板块分时」的全部输入。抽出来是为了离线对拍：
// Cli/EM 换成夹具回放就不联网，其余口径一模一样走 internal/trend。
type trendSpec struct {
	Names  []trendName
	Days   int
	Src    string
	Online bool
	Target int // 0 → 今天（Python target_date=None）
	// Data：板块成分（给 index_code 用）。**只有在线那一份**（boot 时 FetchOnlineFiles 解析出来的），
	// 没有「按目录现解析」的退路了 —— 本机通达信一律不读（2026-12-01）。
	Data  *blocks.Data
	Cli   trend.BarsClient
	Cache *trendCache
	EM    EMBoardSource
	// BarsDisk：7709 概念/指数日K 的**落盘**文件（`trend.BarsCacheFile`，Go 专用）。
	// 空 = 不落盘（离线夹具/单测）。扫尾清单 §1.3-8：以前这侧从不落盘，`ResetNetBars()`
	// 每次 boot 把进程内那层清空 ⇒ 重启一次就得把看过的概念各发一个 100 根的 0x052d。
	// 它与 `Cache`（与 Python 共用的 block_trend_cache.json）是**两个文件**，
	// 理由与证据写在 internal/trend/bars_disk_cache.go 文件头。
	BarsDisk string
	// Log：只为把「落盘读回/写失败」这两行接到日志页（nil = 不打）。
	// 放进 spec 是为了离线对拍的 buildBlockTrend 也能自己落盘、自己报警。
	Log func(string, ...any)
}

// ---------------- 7709 日K 落盘那层的接线（扫尾清单 §1.3-8） ----------------

// armBarsDisk 把落盘那份读回来当**种子**（trend 内部按路径幂等，只读一次）。
// 读不回只打一行日志，行为退回改之前（照 `cycle_wire.go::loadCycleKlineOnce` 的处置）。
func armBarsDisk(sp trendSpec, logf func(string, ...any)) {
	if sp.BarsDisk == "" {
		return
	}
	n, saved, err := trend.LoadBarsDisk(sp.BarsDisk)
	if err != nil {
		if logf != nil {
			logf("概念日K 落盘读不回（%s）：%v —— 这一趟按老办法整段取", sp.BarsDisk, err)
		}
		return
	}
	if n > 0 && logf != nil {
		trendBarsLogMu.Lock()
		done := trendBarsLoadedOK[sp.BarsDisk]
		trendBarsLoadedOK[sp.BarsDisk] = true
		trendBarsLogMu.Unlock()
		if !done {
			logf("概念日K 落盘：读回 %s ——当日那根只追尾部，历史日/收盘后 0 请求（盘上存于 %s）",
				trend.BarsDiskPreview(), saved)
		}
	}
}

// saveBarsDisk 落盘（只在真的取过新数据时才写；没脏 0 字节都不动）。
// 写失败按 path 节流打日志：目录不可写这类问题每次都失败，别把日志页刷爆。
func saveBarsDisk(sp trendSpec, logf func(string, ...any)) {
	if sp.BarsDisk == "" {
		return
	}
	if _, err := trend.SaveBarsDisk(sp.BarsDisk); err != nil && logf != nil && trendBarsErrDue(sp.BarsDisk) {
		logf("概念日K 落盘失败（%s）：%v —— 下次启动还得整段取", sp.BarsDisk, err)
	}
}

var (
	trendBarsLogMu    sync.Mutex
	trendBarsLoadedOK = map[string]bool{}
	trendBarsErrAt    = map[string]time.Time{}
	trendBarsErrGap   = 10 * time.Minute // 同一条落盘错误每 10 分钟最多打一次
)

// trendBarsErrDue 同一条错误日志每个 path 最多每 `trendBarsErrGap` 打一次。
func trendBarsErrDue(path string) bool {
	trendBarsLogMu.Lock()
	defer trendBarsLogMu.Unlock()
	now := time.Now()
	if t, ok := trendBarsErrAt[path]; ok && now.Sub(t) < trendBarsErrGap {
		return false
	}
	trendBarsErrAt[path] = now
	return true
}

// buildBlockTrend reload_trend 的 work()：逐个概念取日K，补 cnt 与 s=trend_stats。
// 取不到的概念直接跳过（Python 也是 continue，不塞空行）。
// trendDialOnce / installTrendFallback：给 trend 装「在线 K 线明显不新就换一条站再试」的连接工厂。
// 站点之间给同一个 880xxx 的日K 长度不一样（实测 880732 在有的站只到 2026-10-26、在
// 116.128.203.70 上是 120 根到 11-27），重试只发生在**判定为旧**的时候，且有五分钟节流。
var trendDialOnce sync.Once

// trendFallbackFactory：换站重试用的连接工厂。测试里把它（或直接 `trend.FallbackDial`）换成
// 不联网的桩，免得对拍/回放用例去赌真网络。
var trendFallbackFactory = func() (trend.BarsClient, func()) {
	c := tdx.ConnectBest(nil, 5*time.Second, true, 6)
	if c == nil {
		return nil, nil
	}
	return c, func() { c.Close() }
}

func installTrendFallback() {
	trendDialOnce.Do(func() {
		if trend.FallbackDial == nil {
			trend.FallbackDial = trendFallbackFactory
		}
	})
}

// normalizeKind 把「没带档位」的老调用归到概念档 —— 与 `trend.IndexCodeOf`、
// `present.TrendRows` 同一个兜底口径，三处必须一致（2026-12-02 api-tests 报出来：
// 只有 kline 那条没归，结果 kind 传空时东财兜底整条被关掉、key 还会拼成 `|聚氨酯`）。
//
// **未知的档位不归一**（`heat`、`foo` 原样往下传）：那正是这次要杀的错法 ——
// `buildHotBlocks` 以前把非 `style` 一律当 concept，界面多点一个按钮就静默拿到概念榜。
// 空串是有意的向后兼容，不是"认不出来就当概念"。
func normalizeKind(kind string) string {
	if k := strings.TrimSpace(kind); k != "" {
		return k
	}
	return KindConcept
}

func buildBlockTrend(sp trendSpec) []map[string]any {
	installTrendFallback()
	// 7709 日K 落盘这层（§1.3-8）：第一次用到把盘上那份读回来当种子，
	// 这趟真的取过东西就写回去（tmp→rename 由 trend 那边保证）。
	armBarsDisk(sp, sp.Log)
	defer saveBarsDisk(sp, sp.Log)
	days := sp.Days
	if days <= 0 {
		days = 100 // GUI 默认 100 日
	}
	src := strings.TrimSpace(sp.Src)
	if src == "" || src == "tdx" {
		// 'tdx'（只走本机 vipdoc .day）已按要求删掉：老参数/老界面残留一律按 auto（在线优先）处理。
		src = "auto"
	}
	var target *int
	if sp.Target != 0 {
		t := sp.Target
		target = &t
	}
	cli := sp.Cli
	if !sp.Online {
		cli = nil // Python: cli=cli if online else None
	}
	out := make([]map[string]any, 0, len(sp.Names))
	for _, n := range sp.Names {
		kind := normalizeKind(n.Kind)
		got, ok := runBlockKline(kind, n.Name, days, src, sp, cli, target)
		if !ok {
			continue
		}
		// 别在 memo 里的那张 map 上加键：copy 一份再补 cnt/s（bars 切片共享，不复制）。
		row := make(map[string]any, len(got)+4)
		for k, v := range got {
			row[k] = v
		}
		row["cnt"] = n.Cnt
		row["kind"] = kind
		// 界面身份：合并三档后 name 不再唯一（聚氨酯/跨境电商/燃料电池 既是概念名也是行业名），
		// Grid/Table 的主键换成这一列，见 present.TrendColumns 与 api.TrendRowKey。
		row["key"] = TrendRowKey(kind, n.Name)
		row["s"] = trend.TrendStats(barsToAny(row["bars"]))
		out = append(out, row)
	}
	sortTrendRowsByToday(out)
	return out
}

// sortTrendRowsByToday 把合并出来的板块行按**当日涨幅降序**排（2026-12-02 用户要求：
// 概念/风格/行业放一张表里按涨幅排）。排在**后端**、不排在界面：
//   - MyGo 口的 Grid 本来就带着 `present.TrendDefaultSort`（今日% 降序），这里排完它再排一遍是幂等的；
//   - Wails 回滚口没有前端排序（`ViewCells` 明确不排序，Python 旧口也从不排）——名单若是
//     concept→style→industry 三段拼接，滚回那个口就等于没满足用户点名的那条要求。
//
// 缺 `s.today` 的行排最后，并且用 **Stable**：同值/都缺数的行保持取数顺序（concept→style→industry），
// 日志与夹具因此确定。
func sortTrendRowsByToday(rows []map[string]any) {
	todayOf := func(r map[string]any) (float64, bool) {
		s, ok := r["s"].(map[string]any)
		if !ok {
			return 0, false
		}
		switch v := s["today"].(type) {
		case float64:
			return v, true
		case int:
			return float64(v), true
		case string:
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			return f, err == nil
		}
		return 0, false
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, aok := todayOf(rows[i])
		b, bok := todayOf(rows[j])
		if aok != bok {
			return aok // 有数的排在缺数的前面
		}
		return a > b
	})
}

// runBlockKline 调一次 trend.BlockKline（外面套 Python 的 TTL memo）。需要走东财时，
// 先把概念表/板块日K 喂进缓存（Python em_bars 自带缓存，键 '<code>:<days>'，这里同构）。
//
// kind 进 memo 键：「聚氨酯」既是概念名也是行业名（实测三组同名：聚氨酯/跨境电商/燃料电池），
// 不带 kind 这两行会共用一份日K，第二行拿到的是第一行的指数码。
// 东财兜底**只对概念有效**：东财没有风格板块这套分类，行业又是另一套名（hybk 短名/f100 带 Ⅱ），
// 风格与行业宁可这行缺失（note 里点名），也不要被近似匹配顶成一个不相干的板块。
func runBlockKline(kind, name string, days int, src string, sp trendSpec,
	cli trend.BarsClient, target *int) (map[string]any, bool) {
	kind = normalizeKind(kind) // 空档=概念（与 buildBlockTrend/trend 侧同一兜底）
	today := time.Now().Format("20060102")
	targetStr := today
	if target != nil {
		targetStr = strconv.Itoa(*target)
	}
	ttl := memoForever
	if targetStr == today {
		ttl = 300 * time.Second // block_trend.py:636
	}
	key := fmt.Sprintf("kl|%s|%s|%d|%s|%s|%v|%s", kind, name, days, src, targetStr, sp.Online, today)
	if hit, ok := memoGet(key, ttl); ok {
		m, _ := hit.(map[string]any)
		return m, m != nil
	}
	opts := trend.KlineOpts{
		Kind: kind, Name: name, Days: days, Src: src, Data: sp.Data,
		Online: sp.Online && cli != nil, Target: target,
		Cli: cli, Cache: cacheOf(sp.Cache),
	}
	emOK := kind == KindConcept // 见函数头：风格/行业不走东财那条退路
	// src='em'：只走东财（Python 的第三档）
	if src == "em" && emOK {
		warmEM(name, days, sp)
	}
	got, ok := trend.BlockKline(opts)
	if !ok && src != "em" && sp.EM != nil && emOK {
		// 7709 在线没取到 → 补一次东财再走一遍（本机 vipdoc 档已按要求撤掉，不再有第三条退路）
		if warmEM(name, days, sp) {
			got, ok = trend.BlockKline(opts)
		}
	}
	if ok && got != nil {
		memoSet(key, got)
	}
	return got, ok
}

// cacheOf 取壳里的真缓存（nil 时给一个空的，trend 那边能接 nil map）。
func cacheOf(tc *trendCache) *trend.Cache {
	if tc == nil {
		return trend.NewCache()
	}
	if tc.c == nil {
		tc.c = trend.NewCache()
	}
	return tc.c
}

// warmEM 取东财概念表（缓存里没有才取，对应 em_concepts 的一天一次）
// 和该概念的板块日K（对应 em_bars），都写进 trend.Cache。返回是否拿到日K。
// 失败一律静默：取不到就当没有这个源（Python 那边由调用方 except 兜掉）。
func warmEM(name string, days int, sp trendSpec) bool {
	tc := sp.Cache
	if sp.EM == nil || tc == nil {
		return false
	}
	c := cacheOf(tc)
	if len(c.Concepts) == 0 {
		if cs, err := sp.EM.Concepts(); err == nil && len(cs) > 0 {
			c.Concepts = conceptRows(cs)
			c.ConceptsDate = time.Now().Format("20060102")
			tc.markDirty()
		}
	}
	code, _, _ := trend.EmMatch(name, c.Concepts)
	if code == "" {
		return false
	}
	key := emKlineKey(code, days)
	if _, ok := c.Kline[key]; ok {
		return true
	}
	bars, err := sp.EM.Bars(code, days)
	if err != nil || len(bars) == 0 {
		return false
	}
	b, err := json.Marshal(bars)
	if err != nil {
		return false
	}
	if c.Kline == nil {
		c.Kline = map[string]json.RawMessage{}
	}
	c.Kline[key] = b
	tc.markDirty()
	return true
}

// conceptRows []em.Concept → []trend.Concept（Python 的 concepts 就是 code/name/pct）。
func conceptRows(in []em.Concept) []trend.Concept {
	out := make([]trend.Concept, 0, len(in))
	for _, it := range in {
		out = append(out, trend.Concept{Code: it.Code, Name: it.Name, Pct: it.Pct})
	}
	return out
}

// emKlineKey Python em_bars 的缓存键：'%s:%d' % (code, n)。
func emKlineKey(code string, n int) string { return fmt.Sprintf("%s:%d", code, n) }

// minuteKey Python block_minute 的缓存键：'min:%s:%d' % (code, date)。
func minuteKey(code string, date int) string { return fmt.Sprintf("min:%s:%d", code, date) }

// barsToAny 把 trend.Bar 数组过一遍 JSON，变成 Python 那种 dict 列表
// （trend.TrendStats 吃 dict 列表，键集合与夹具里的 bars 一致）。
func barsToAny(v any) []any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out []any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil
	}
	return out
}

// ---------------- 板块分时 ----------------

// buildBlockMinute block_minute（block_trend.py:572）：7709 0x0fb4 + 昨收回落在线K线。
// 键名只留 Python 原样：name/code/date/points/prev/prev_src/stats/label/live
// （API.md §4.1 已统一到 `stats`；charts.js 里是 `m.s || m.stats`，兼容）。
//
// kind 决定去概念/风格/行业哪张表找指数码（880xxx / 881xxx），并进 memo 键——
// 「聚氨酯」同时是概念名和行业名，不带 kind 这两行会共用一份分时。
func buildBlockMinute(name string, date int, kind string, sp trendSpec) map[string]any {
	kind = normalizeKind(kind) // 老调用与回放夹具：空档=概念，与改名前行为一致（memo 键也吃归一后的）
	installTrendFallback()
	// `BlockMinute` 为了定昨收/最近交易日也要发一次 0x052d（`TdxBars(code,12,…)`），
	// 所以这侧同样接落盘那层：读回当种子（12 根吃 100 根的尾部，0 请求），取到的写回去。
	armBarsDisk(sp, sp.Log)
	defer saveBarsDisk(sp, sp.Log)
	c := cacheOf(sp.Cache)
	opts := trend.MinuteOpts{
		Name: name, Kind: kind, Data: sp.Data, Market: 1, Cache: c, Cli: sp.Cli,
	}
	if date != 0 {
		d := date
		opts.Date = &d
	}
	today := time.Now().Format("20060102")
	dStr := today
	if date != 0 {
		dStr = strconv.Itoa(date)
	}
	ttl := memoForever
	if dStr == today && !trend.MinuteSettled(date) {
		// **盘中**才要 30 秒一刷（block_trend.py:650）。2026-12-01 扫尾清单 §1.3-5：
		// 这一档以前只看「date==今天」，收盘后每 30 秒照样重取一份终值分时（挂那页一小时
		// ≈120 个 0x0fb4，全排在盯盘那把锁上）。判据换成与 `trend.BlockMinute` 同一个
		// `trend.MinuteSettled`：当日已过 15:05（或历史日）→ 永久，不再重取。
		ttl = 30 * time.Second
	}
	memoKey := "min|" + kind + "|" + name + "|" + dStr
	if hit, ok := memoGet(memoKey, ttl); ok {
		if m, _ := hit.(map[string]any); m != nil {
			return m
		}
	}
	key := ""
	if sp.Cache != nil {
		if code := indexCodeOf(sp, name, kind); code != "" {
			key = minuteKey(code, date)
		}
	}
	_, had := c.Kline[key]
	got, ok := trend.BlockMinute(opts)
	if !ok {
		return nil
	}
	if key != "" && !had {
		if _, now := c.Kline[key]; now {
			sp.Cache.markDirty() // 历史分时按天缓存（Python: if not live and pts）
		}
	}
	memoSet(memoKey, got)
	return got
}

// indexCodeOf 板块名 → 指数代码（概念/风格 880xxx、行业 881xxx），只给分时缓存键用；
// 取数路径里 trend 自己会再取一次。真正的查表在 trend.IndexCodeOf（一处真相）。
func indexCodeOf(sp trendSpec, name string, kind string) string {
	return trend.IndexCodeOf(sp.Data, kind, name)
}

// ---------------- 缓存文件（Python block_trend_cache.json） ----------------

// loadTrendCache Python _cache_load（block_trend.py:134-152）的语义：
// 换天不丢概念表（东财 push2 时不时整段 502），kline 段按天作废。
func loadTrendCache(path string) *trendCache {
	today := time.Now().Format("20060102")
	tc := &trendCache{path: path}
	raw, err := os.ReadFile(path)
	if err != nil {
		tc.c = &trend.Cache{Ver: trend.CacheVer, Date: today, Kline: map[string]json.RawMessage{}}
		return tc
	}
	c := &trend.Cache{}
	if err := json.Unmarshal(raw, c); err != nil {
		tc.c = &trend.Cache{Ver: trend.CacheVer, Date: today, Kline: map[string]json.RawMessage{}}
		return tc
	}
	if c.Ver == trend.CacheVer && c.Date == today {
		if c.Kline == nil {
			c.Kline = map[string]json.RawMessage{}
		}
		tc.c = c
		return tc
	}
	keep := []trend.Concept(nil)
	if c.Ver == trend.CacheVer && len(c.Concepts) > 0 {
		keep = c.Concepts
	}
	cd := c.ConceptsDate
	if cd == "" && len(keep) > 0 {
		cd = c.Date
	}
	tc.c = &trend.Cache{Ver: trend.CacheVer, Date: today, Concepts: keep,
		ConceptsDate: cd, Kline: map[string]json.RawMessage{}}
	return tc
}

// trendCachePath 与 Python 同一个 `<工作目录>\block_trend_cache.json`。
func trendCachePath(s *EngineSource) string {
	dir := s.opts.CacheDir
	if dir == "" {
		return trend.CacheFile
	}
	return filepath.Join(dir, trend.CacheFile)
}

// trendBarsCachePath **Go 专用**的 7709 日K 落盘（`trend_bars_cache.json`）。
// 不与 Python 共用：共用那份（block_trend_cache.json）的 kline 段按天作废、且 Python
// 从不写 7709 日K 的键 —— 证据与理由见 internal/trend/bars_disk_cache.go 文件头
// （§10.2 `tick_sum` 与 §10.4 `pool_dead` 两条教训）。
func trendBarsCachePath(s *EngineSource) string {
	return trend.BarsDiskPathIn(s.opts.CacheDir)
}

// ---------------- EngineSource 接线 ----------------

// trendNetMu 7709 客户端**不是并发安全**的（见 tdx.Client 注释），
// 而盯盘循环与前端按需拉这三个绑定会同时用它。
var trendNetMu sync.Mutex

// trendInputs 把一次板块请求要的东西一次取齐（引擎日期/客户端/板块数据/缓存路径）。
// 这里**不再有通达信目录**：板块成分来自 boot 时在线取到的 `s.data`，
// 日K/分时昨收来自 7709 在线（本机 vipdoc 那条路 2026-11-28 已撤，目录扫描 2026-12-01 已删）。
func (s *EngineSource) trendInputs() (trendSpec, bool) {
	s.mu.Lock()
	eng, data := s.eng, s.universe()
	noEM := s.cfg.NoEMStatic
	s.mu.Unlock()
	if eng == nil {
		return trendSpec{}, false
	}
	sp := trendSpec{
		Data:   data,
		Target: atoiSafeDate(eng.Opts.Date), // Python: tgt = m0.date
		EM:     &emKlineBridge{noEM: noEM},
		Cache:  loadTrendCache(trendCachePath(s)),
		// 7709 概念/指数日K 的落盘（扫尾清单 §1.3-8）。**Go 专用文件**，与上面那份
		// （与 Python 共用的 block_trend_cache.json）分开：那份的 kline 段按天作废，
		// 而且 Python 从不写 7709 日K 的键。
		BarsDisk: trendBarsCachePath(s),
		Log:      s.logf,
	}
	if _, ok := s.src(); ok {
		// 一律走 TDXSource 的同一把锁（复盘 §7-C2）；直接拿 s.cli 会和扫描循环的五档串包。
		sp.Cli = lockedBarsClient{s: s}
	}
	return sp, true
}

// HotBlocks 板块热度表（kind=concept|style|industry；未知 kind → 空表）。
//
// **只读每轮快照**（panes_snapshot.go，对应 Python zt_gui.py:289-317 publish() 里算好的
// hot_c/hot_s，2026-12-02 起多算一份行业榜）：绑定里绝不调 `eng.RowsForOutput()` —— Engine
// 不是并发安全的（monitor.go:111），而 doRound 在扫描 goroutine 里不持锁地改 State 并让
// RankHotBlocks 写回行的 concept_blocks/style_blocks。这就是以前 NameMap 那次
// `fatal error: concurrent map read and map write` 的同款形状。
// 快照还没产生过（没跑过行情）且扫描循环没在跑时，才就地算一次（CLI/测试的单线程路径）。
func (s *EngineSource) HotBlocks(kind string) []map[string]any {
	if v := hotSnapRows(kind); v != nil {
		return v
	}
	eng := s.engine()
	if eng == nil || s.scanLoopRunning() {
		return []map[string]any{}
	}
	rows := hotRowsTyped(eng.RowsForOutput())
	out := buildHotBlocks(rows, eng.Bl, kind)
	if out == nil {
		out = []map[string]any{}
	}
	return out
}

// scanLoopRunning 扫描循环是否在跑（true 时绑定只能读快照）。
func (s *EngineSource) scanLoopRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// ---------------- 每轮快照（Python publish() 同构） ----------------

// hotSnap 一轮末尾算好的**三档**热度表 + 板块走势要的合并名单（每档前 25）。
// 写：只在扫描 goroutine（doRound 末尾的 runPanesSnapshots）；读：绑定 → 必须带锁。
// 按 kind 存一张 map（而不是三个字段）：漏一档就会退回「非 style 即 concept」那个老坑。
type hotSnap struct {
	at     time.Time
	tables map[string][]map[string]any // kind → 表；不在 map 里的 kind 读侧拿 nil
	names  []trendName                 // 三档各前 25 拼起来，顺序 concept→style→industry
}

var (
	hotSnapMu sync.Mutex
	hotSnapV  *hotSnap
)

func init() {
	// doRound 末尾自动跑（panes_snapshot.go）。注册表方式让各 wire 文件互不牵连。
	RegisterPanesSnapshot(panesSnapshotBlocks)
}

// panesSnapshotBlocks 在扫描 goroutine 内算 concept/style/industry 三份热度表 + 走势名单。
// 纯内存（RowsForOutput + blocks 全列表），不取数 ⇒ 启动时先发布一次也安全。
// 注：代表个股自 2026-12-01 起直接用 `eng.Bl` 的板块**全列表**，不再依赖
// RowsForOutput 写出的截断显示列（见 buildHotBlocks 那段）。
func panesSnapshotBlocks(_ *EngineSource, eng *engine.Engine) {
	if eng == nil {
		return
	}
	rows := hotRowsTyped(eng.RowsForOutput())
	tables := make(map[string][]map[string]any, len(hotKinds))
	names := make([]trendName, 0, len(hotKinds)*hotTopN)
	for _, kind := range hotKinds {
		tbl := buildHotBlocks(rows, eng.Bl, kind)
		if tbl == nil {
			tbl = []map[string]any{}
		}
		tables[kind] = tbl
		names = append(names, trendNamesFromHot(tbl, kind)...)
	}
	sn := &hotSnap{at: time.Now(), tables: tables, names: names}
	hotSnapMu.Lock()
	hotSnapV = sn
	hotSnapMu.Unlock()
}

// hotSnapRows 读快照里的一份表（kind=concept|style|industry）。
// 没快照 → nil；kind 不在快照里 → 也 nil（绑定据此给空表，不会拿概念榜顶包）。
func hotSnapRows(kind string) []map[string]any {
	hotSnapMu.Lock()
	defer hotSnapMu.Unlock()
	if hotSnapV == nil {
		return nil
	}
	tbl, ok := hotSnapV.tables[kind]
	if !ok {
		return nil
	}
	return append([]map[string]any(nil), tbl...)
}

// hotSnapNames 读快照里的走势名单（三档热度榜各前 25 拼起来，顺序 concept→style→industry）。
func hotSnapNames() []trendName {
	hotSnapMu.Lock()
	defer hotSnapMu.Unlock()
	if hotSnapV == nil {
		return nil
	}
	return append([]trendName(nil), hotSnapV.names...)
}

// BlockTrend 板块100日K（名单=三档热度榜各前 25，最多 75 行；不做二次排序，
// 默认行序由 present.TrendDefaultSort 定：今日% 降序）。
// 名单来自快照；取数本身只走 trend/7709（只有概念档还留东财兜底），不读 Engine 状态。
func (s *EngineSource) BlockTrend(days int, src string, online bool) []map[string]any {
	names := hotSnapNames()
	if len(names) == 0 {
		// 单线程路径（CLI/测试）：就地按三档各取一份，顺序与快照一致。
		if eng := s.engine(); eng != nil && !s.scanLoopRunning() {
			for _, kind := range hotKinds {
				names = append(names, trendNamesFromHot(s.HotBlocks(kind), kind)...)
			}
		}
	}
	if len(names) == 0 {
		return []map[string]any{}
	}
	sp, ok := s.trendInputs()
	if !ok {
		return []map[string]any{}
	}
	sp.Names = names
	sp.Days = days
	sp.Src = src
	sp.Online = online
	trendNetMu.Lock()
	defer trendNetMu.Unlock()
	res := buildBlockTrend(sp)
	if sp.Cache != nil {
		sp.Cache.save()
	}
	if res == nil {
		res = []map[string]any{}
	}
	return res
}

// trendNamesFromHot 一份热度榜（前 25）→ 走势名单，每项打上 kind（顺序保持榜单顺序）。
func trendNamesFromHot(hot []map[string]any, kind string) []trendName {
	out := make([]trendName, 0, len(hot))
	for _, r := range hot {
		nm, _ := r["name"].(string)
		if nm == "" {
			continue
		}
		cnt, _ := pyFloat(r["cnt"])
		out = append(out, trendName{Name: nm, Cnt: int(cnt), Kind: kind})
	}
	return out
}

// BlockMinute 板块指数分时（7709 0x0fb4）。kind=concept|style|industry（空按 concept）；
// 取不到 → nil（Python 返回 None）。
func (s *EngineSource) BlockMinute(name string, date int, kind string) map[string]any {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	sp, ok := s.trendInputs()
	if !ok {
		return nil
	}
	trendNetMu.Lock()
	defer trendNetMu.Unlock()
	if date == 0 {
		date = sp.Target
	}
	res := buildBlockMinute(name, date, kind, sp)
	if sp.Cache != nil {
		sp.Cache.save()
	}
	return res
}

// ---------------- App 绑定（前端 window.go.api.App.*） ----------------

// HotBlocks 板块热度表：每档前 25 行 {name,cnt,codes}，kind=concept|style|industry。
// 未知 kind → 空表（不是概念榜）。
func (a *App) HotBlocks(kind string) []map[string]any {
	if p := a.trendProvider(); p != nil {
		if v := p.HotBlocks(kind); v != nil {
			return v
		}
	}
	return []map[string]any{}
}

// BlockTrend 板块走势（概念/风格/行业三档各前 25 合并）：
// {key,kind,name,cnt,label,src,via,code,how,range,live,note,bars,s}。
func (a *App) BlockTrend(days int, src string, online bool) []map[string]any {
	if p := a.trendProvider(); p != nil {
		if v := p.BlockTrend(days, src, online); v != nil {
			return v
		}
	}
	return []map[string]any{}
}

// BlockMinute 板块当日分时；kind=concept|style|industry（空按 concept）；
// 取不到返回 nil（前端与 Python 一样按「取不到」处理）。
func (a *App) BlockMinute(name string, date int, kind string) map[string]any {
	if p := a.trendProvider(); p != nil {
		return p.BlockMinute(name, date, kind)
	}
	return nil
}

// ---------------- 东财桥 ----------------

// emKlineBridge 把 internal/em 的板块日K 接到 EMBoardSource。
// --no-em-static 时完全不碰外网（与 clist 快照那个开关同一语义）。
type emKlineBridge struct{ noEM bool }

func (b *emKlineBridge) Concepts() ([]em.Concept, error) {
	if b != nil && b.noEM {
		return nil, fmt.Errorf("已按 --no-em-static 关闭东财")
	}
	return em.Concepts()
}

func (b *emKlineBridge) Bars(code string, n int) ([]em.KBar, error) {
	if b != nil && b.noEM {
		return nil, fmt.Errorf("已按 --no-em-static 关闭东财")
	}
	return em.Kline(code, n)
}

// atoiSafeDate 'YYYYMMDD' → int；空/非法 → 0（让 trend 自己取今天）。
func atoiSafeDate(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// 编译期断言：绑定齐了、签名与 API.md §4.1 一致。
var (
	_ TrendProvider                                  = (*EngineSource)(nil)
	_ func(*App, string) []map[string]any            = (*App).HotBlocks
	_ func(*App, int, string, bool) []map[string]any = (*App).BlockTrend
	_ func(*App, string, int, string) map[string]any = (*App).BlockMinute
)
