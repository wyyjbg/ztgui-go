// Package trend 是 block_trend.py 的 Go 移植（板块日K/分时、走势统计、本地 .day、在线补、缓存）。
//
// 移植纪律：
//   - read_day_file 的 32 字节/根布局逐字节核对（日期 uint32、价格 /100、amount 是 float32）；
//   - trend_stats / minute_stats 的空值（None）与数字类型与 Python 对齐；
//   - JSON 字段名保持 Python 原样（d/o/h/l/c/v/a/up/down、name/code/members/count…）；
//   - block_trend_cache.json 的 {ver,date,concepts,concepts_date,kline} 结构与 Python 互读互写；
//   - 联网部分（7709 bars/minute、fill_online）通过 BarsClient 接口注入，离线传 nil 即降级，
//     绝不自己联网（金标准夹具全部离线跑，避免和 lead 抢网络）。
//
// 注：Python 里给 block_kline/block_minute 套的 TTL 内存 memo（_MEM）是纯缓存包装，
// 对结果无影响，这里省略（Go 侧调用方按需用自己的缓存）。
package trend

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dingpan/internal/blocks"
	"dingpan/internal/tdx"
)

const CacheFile = "block_trend_cache.json"
const CacheVer = "v1"

// Bar 一根日K（本地 .day / em / 7709 共用形态）。可选字段用指针 + omitempty，
// 这样本地/em 的根不会多出 up/down，与 Python 的 dict 键集合一致。
type Bar struct {
	D    int     `json:"d"`
	O    float64 `json:"o"`
	H    float64 `json:"h"`
	L    float64 `json:"l"`
	C    float64 `json:"c"`
	A    float64 `json:"a"`
	V    float64 `json:"v"`
	Up   *int64  `json:"up,omitempty"`
	Down *int64  `json:"down,omitempty"`
	Live *int    `json:"live,omitempty"`
	Net  *int    `json:"net,omitempty"`
}

// MinutePoint 分时点 [time, price, vol]（与 tdx.MinutePoint 数组形态一致）。
type MinutePoint struct {
	Time  string
	Price float64
	Vol   int64
}

func (m MinutePoint) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{m.Time, m.Price, m.Vol})
}

// UnmarshalJSON 接受缓存/夹具里的 [time, price, vol] 三元组。
func (m *MinutePoint) UnmarshalJSON(b []byte) error {
	var arr []any
	if err := json.Unmarshal(b, &arr); err != nil {
		return err
	}
	if len(arr) < 3 {
		return fmt.Errorf("MinutePoint 需要 3 元素，得到 %d", len(arr))
	}
	if s, ok := arr[0].(string); ok {
		m.Time = s
	}
	switch x := arr[1].(type) {
	case float64:
		m.Price = x
	case json.Number:
		f, _ := x.Float64()
		m.Price = f
	}
	switch x := arr[2].(type) {
	case float64:
		m.Vol = int64(x)
	case json.Number:
		i, _ := x.Int64()
		m.Vol = i
	}
	return nil
}

// BarsClient 是联网数据源的抽象；离线测试传 nil 即全部降级。
type BarsClient interface {
	Bars(market int, code string, category, start, count int, index *bool) ([]tdx.Bar, error)
	MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error)
	DayBar(market int, code string, date int, maxRows int) (*tdx.BarOHLC, error)
}

// ---- 市场号 ----
//
// 这里**不再有任何读本机通达信 `.day` 的代码**（2026-12-01 删除）：
// `ReadDayFile`/`DayPath`/`marketOfDayPath`/`fileExists`/`LocalFresh`/`IndexCode` 全删了。
// 日K 与分时昨收一律 7709 在线（见 BlockKline/BlockMinute 的注释），
// 概念→880xxx 代码只从在线取到的板块数据里查（indexCodeOf）。

// MarketOf 代码 -> 通达信市场号（0=深 1=沪 2=北）。
func MarketOf(code string) int {
	c := strings.TrimSpace(code)
	if len(c) == 0 {
		return 1
	}
	switch c[0] {
	case '0', '1', '2', '3':
		return 0
	}
	if len(c) >= 2 {
		switch c[:2] {
		case "43", "83", "87", "92":
			return 2
		}
	}
	return 1
}

// BlockKind 板块口径（与 api.KindConcept/Style/Industry 同一组字符串）。
const (
	KindConcept  = "concept"
	KindStyle    = "style"
	KindIndustry = "industry"
)

// IndexCodeOf 板块名 -> 板块指数代码，按 kind 三查：
//   - concept → Blocks["GN"]（880xxx，实测 269 个全有码）
//   - style   → Blocks["FG"]（880xxx，161 个里 3 个没码：深港通SZ/融资融券/沪港通SH）
//   - industry→ Data.HyIndex（881xxx，来自 tdxzs3.cfg 的 467 行行业指数）
//
// 2026-12-02 起从「只查 GN」改成这样：板块走势页现在三档并存，而行业名既不在 GN 里、
// 也没有任何 880 码可查（早先 881 码在解析 tdxzs3 时被当场丢掉，只留了 X 码→名）。
// kind 传空按 concept，保持旧调用（回放夹具/CLI）的行为不变。
// 实测这三类码在 7709 上都取得到（market=1）：880569 昨收 3220.81、880771 1315.10、
// 881083 743.34、881070 1166.21，分时各 240 个点（debug/tickprobe，2026-12-02 14:26）。
func IndexCodeOf(d *blocks.Data, kind, name string) string {
	if d == nil || name == "" {
		return ""
	}
	switch kind {
	case "", KindConcept:
		if m, ok := d.Blocks["GN"][name]; ok {
			return m.Index
		}
		return ""
	case KindStyle:
		if m, ok := d.Blocks["FG"][name]; ok {
			return m.Index
		}
		return ""
	case KindIndustry:
		return d.HyIndex[name]
	}
	return ""
}

// ---- 缓存 ----

// Concept 东财概念表一条（pct 可能是数字或字符串，用 any 兼容 Python 缓存）。
type Concept struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Pct  any    `json:"pct"`
}

// Cache block_trend_cache.json 的落盘形态。Kline 保留原始 JSON（异构：日K 或 分时）。
type Cache struct {
	Ver          string                     `json:"ver"`
	Date         string                     `json:"date"`
	Concepts     []Concept                  `json:"concepts"`
	ConceptsDate string                     `json:"concepts_date"`
	Kline        map[string]json.RawMessage `json:"kline"`
}

func NewCache() *Cache { return &Cache{Ver: CacheVer, Kline: map[string]json.RawMessage{}} }

// ReadCache 读一个 Python 写出的 block_trend_cache.json。
func ReadCache(path string) (*Cache, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Cache
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if c.Kline == nil {
		c.Kline = map[string]json.RawMessage{}
	}
	return &c, nil
}

// WriteCache 写出（Go 写 → Python 可读：合法 JSON、键名一致）。
func WriteCache(path string, c *Cache) error {
	if c.Ver == "" {
		c.Ver = CacheVer
	}
	if c.Kline == nil {
		c.Kline = map[string]json.RawMessage{}
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func (c *Cache) conceptsOrDefault() []Concept {
	if c == nil {
		return nil
	}
	return c.Concepts
}

func emKey(code string, n int) string { return fmt.Sprintf("%s:%d", code, n) }

// emBars 从缓存取东财日K（缺则返回 nil，不联网）。
func (c *Cache) emBars(code string, n int) []Bar {
	if c == nil || c.Kline == nil {
		return nil
	}
	rm, ok := c.Kline[emKey(code, n)]
	if !ok {
		return nil
	}
	var out []Bar
	if err := json.Unmarshal(rm, &out); err != nil {
		return nil
	}
	return out
}

func (c *Cache) minuteKeyPoints(code string, date int) ([]MinutePoint, bool) {
	if c == nil || c.Kline == nil {
		return nil, false
	}
	key := fmt.Sprintf("min:%s:%d", code, date)
	rm, ok := c.Kline[key]
	if !ok {
		return nil, false
	}
	var pts []MinutePoint
	if err := json.Unmarshal(rm, &pts); err != nil {
		return nil, false
	}
	return pts, true
}

// ---- 东财概念匹配 ----

// EmMatch 通达信概念名 -> 东财板块；返回 (code, 东财名, 方式 exact/stem/fuzzy/-)。
func EmMatch(name string, items []Concept) (string, string, string) {
	// 按 concepts 插入序建立映射（Python dict 保序，stem/fuzzy 依赖这个顺序）。
	by := map[string]string{}
	var order []string
	for _, it := range items {
		if _, ok := by[it.Name]; !ok {
			order = append(order, it.Name)
		}
		by[it.Name] = it.Code // 后写覆盖（与 Python 字典推导一致）
	}
	if code, ok := by[name]; ok {
		return code, name, "exact"
	}
	stem := name
	if strings.HasSuffix(name, "概念") {
		stem = trimSuffixRunes(name, "概念")
	}
	for _, en := range order {
		ekey := en
		if strings.HasSuffix(en, "概念") {
			ekey = trimSuffixRunes(en, "概念")
		}
		if ekey == stem {
			return by[en], en, "stem"
		}
	}
	var cands []candSortInfo
	if stem != "" {
		for _, en := range order {
			if strings.Contains(en, stem) || strings.Contains(name, en) {
				cands = append(cands, candSortInfo{
					en: en, bc: by[en],
					dl: absInt(utf8.RuneCountInString(en) - utf8.RuneCountInString(stem)),
					ln: utf8.RuneCountInString(en),
				})
			}
		}
	}
	if len(cands) > 0 {
		sortCands(&cands)
		return cands[0].bc, cands[0].en, "fuzzy"
	}
	return "", "", "-"
}

// candSortInfo 供 EmMatch 的 fuzzy 候选排序使用。
type candSortInfo struct {
	en string
	bc string
	dl int
	ln int
}

func sortCands(cs *[]candSortInfo) {
	a := *cs
	for i := 1; i < len(a); i++ {
		for j := i; j > 0; j-- {
			x, y := a[j], a[j-1]
			if x.dl < y.dl || (x.dl == y.dl && x.ln < y.ln) {
				a[j], a[j-1] = y, x
			} else {
				break
			}
		}
	}
}

// ---- K 线（联网）----

// FallbackDial：在线 K 线**明显不新**时，另开一条连接重试一次的钩子（由 api 层装：
// `tdx.ConnectBest` + `Close`；测试里可注入假客户端）。
//
// 现场（2026-11-28）：同一个 `880732`、同一条命令（0x052d），在 `116.128.203.70` 上给 120 根到
// 20261127，另一台站只给到 2026-10-26 —— 差别在站点，不是本地缺文件、也不是协议。
// 不重试就会画出「7709 最新只到 …」那一截短序列（用户看到的「概念日K 缺一截」）。
var FallbackDial func() (BarsClient, func())

const (
	fallbackStaleDays = 3               // 末根比目标日旧过这个天数才换站（够覆盖周末 + 短假）
	fallbackTryTTL    = 5 * time.Minute // 同一 code 五分钟内只换一次站，别把站点打爆
	fallbackConnTTL   = 5 * time.Minute // 备用连接**复用**时长（复盘 §7-C3：以前每个 stale 的 code 各拨一批连接）
)

var (
	fallbackMu    sync.Mutex
	fallbackTried = map[string]time.Time{}
	// 备用连接复用池：一次换站只拨一条，之后 fallbackConnTTL 内所有 stale 的 code 共用它。
	fbConn  BarsClient
	fbClose func()
	fbAt    time.Time
)

// fallbackConn 取（必要时新建）一条备用连接。返回的释放函数是空操作 —— 连接归池子管，
// 由 DropFallbackConn 或 TTL 到期时统一释放（25 个概念都旧时不再变成 25×12 次握手）。
func fallbackConn() (BarsClient, func()) {
	fallbackMu.Lock()
	defer fallbackMu.Unlock()
	if fbConn != nil && time.Since(fbAt) < fallbackConnTTL {
		return fbConn, func() {}
	}
	dropFallbackLocked()
	if FallbackDial == nil {
		return nil, nil
	}
	c, closeFn := FallbackDial()
	if c == nil {
		return nil, nil
	}
	fbConn, fbClose, fbAt = c, closeFn, time.Now()
	return fbConn, func() {}
}

func dropFallbackLocked() {
	if fbConn != nil && fbClose != nil {
		fbClose()
	}
	fbConn, fbClose = nil, nil
}

// DropFallbackConn 释放备用连接（引擎重连、进程收尾时调；池子自己在 TTL 到期时也会换新的）。
func DropFallbackConn() {
	fallbackMu.Lock()
	defer fallbackMu.Unlock()
	dropFallbackLocked()
}

func fallbackAllowed(code string) bool {
	fallbackMu.Lock()
	defer fallbackMu.Unlock()
	if t, ok := fallbackTried[code]; ok && time.Since(t) < fallbackTryTTL {
		return false
	}
	fallbackTried[code] = time.Now()
	return true
}

func barsLastDay(bs []Bar) int {
	if len(bs) == 0 {
		return 0
	}
	return bs[len(bs)-1].D
}

// barsStaleForRetry：末根落后目标日超过 fallbackStaleDays（或压根没有根）就值得换一条站再试。
func barsStaleForRetry(bs []Bar, target int) bool {
	if target == 0 {
		return false
	}
	last := barsLastDay(bs)
	if last == 0 {
		return true
	}
	return DaysBetween(last, target) > fallbackStaleDays
}

// ---- 概念/指数日K 的进程内共享缓存（复盘 §7-B1/B3）----
//
// 为什么要它：`BlockKline` 要 100 根、`BlockMinute` 为定昨收只要 12 根，但 `tdxBarsWith` 的
// 每页下限是 110 根 —— 以前两者各发各的，选中一个概念看「分时 + 日K」= 两次 110 根请求；
// 300 秒 memo 一过又是整条 110 根。现在：同 (code, market, index, target) 只留一份，
// 短请求吃长缓存的尾部（0 请求），当天过期时只拉近 30 根合并（历史那部分不会变）。
//
// 这层是**进程内**的：`ResetNetBars()` 每次 boot / 换会话都清掉它（engine_source.go），
// 所以重启一次就得把看过的概念各发一个 100 根的 0x052d。跨 boot 那一格由
// `bars_disk_cache.go`（Go 专用 `trend_bars_cache.json`）补：它只当**种子**播回这里，
// TTL 判定仍然只看 `at`（种子的 `at` 是零值 ⇒ 当日一律先追尾部）。
type netBarsRec struct {
	bars []Bar
	at   time.Time
}

var (
	netBarsMu sync.Mutex
	netBars   = map[string]netBarsRec{}
)

const (
	netBarsTTLToday = 300 * time.Second // 当天：与 api 层 memo 同长度
	netBarsPatchWin = 30                // 过期后只补最近这么几根
)

func netBarsKey(code string, market int, index bool, target int) string {
	return code + "|" + itoaQuick(market) + "|" + btoa(index) + "|" + itoaQuick(target)
}

// netBarsImmutable 「这根序列再问站点也不会变」= **永久命中**的那一档。
//
//	历史日（target 比墙上今天旧）              → 是：那一段不可变（本来就这么判，没改）
//	当日 && 已过 15:05 && 末根就是当日        → 是（本条新增，扫尾清单 §1.3-8 同一族）
//	当日 && 未过线（盘中/午休/盘前）          → 否：走 300 秒 TTL + 只追尾部
//	当日 && 过了线但末根不是当日              → 否：站点还欠当日那根，得追一次才知道
//	target 比今天还新                         → 否：不认识的将来日不给永久档
//
// 钟点线**复用** `MinuteSettled`（`minuteSettledHM`＝15:05，与 `engine.poolImmutable`、
// `api/cycle_wire.cycleDayImmutableAt` 同一条），不自创第三条线：
// 这里一判「定盘」就是永久（没有 TTL 兜底），拿 15:00 会把收盘竞价那几分钟截成半成品并钉一整天。
// 「末根必须是当日」这个尾部闸门照 `chart_day_index_cache.go::chartIndexImmutable` 与
// `cycle_wire.go::cycleKlineGet` 的形状，少了它就会把一份缺当日根的序列钉到换天。
func netBarsImmutable(target, today int, bars []Bar) bool {
	if target == 0 {
		target = today
	}
	if target != today {
		return target < today
	}
	return MinuteSettled(target) && barsLastDay(bars) == target
}

func btoa(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// ResetNetBars 清空日K 共享缓存（跨日、或测试）。
// 语义不动：清的是**进程内**热层，盘上那份（`bars_disk_cache.go`）不碰 ——
// 跨 boot 活下来正是它的目的；下一次 `TdxBars` 会把盘上那份当种子重新播回这里。
func ResetNetBars() {
	netBarsMu.Lock()
	defer netBarsMu.Unlock()
	netBars = map[string]netBarsRec{}
}

// ---- 分时的进程内缓存（只补「已定盘的**当日**」那一格；不落盘）----
//
// 2026-12-01 扫尾清单 §1.3-5：板块分时的缓存闸门以前只看「date==今天」，于是收盘之后
// 走势页每 30 秒还发一个 0x0fb4 —— 那份分时自收盘起就是终值（判定侧的
// `engine.minuteTTLSec` 早就是「15:00 之后永久」）。现在「这一天已定盘」也吃缓存。
//
// 这层**只管当日那一格**：历史日本来就由 `Cache.Kline`（block_trend_cache.json，与 Python 互读）
// 管着，写入口径是 Python 的 `if not live and pts` —— 当日那一格它从不写、也不会读
// （live 的时候跳过缓存）。所以「收盘后的当日」是个两边都没有的空档，才由内存这层补上：
// 不往共用文件里加 Python 不会写的键，重启/换会话（跟 `ResetNetBars()` 同一步）就清掉。
var (
	netMinuteMu sync.Mutex
	netMinutes  = map[string][]MinutePoint{}
)

func netMinuteKey(code string, date int) string { return code + "|" + strconv.Itoa(date) }

func netMinuteGet(code string, date int) ([]MinutePoint, bool) {
	netMinuteMu.Lock()
	defer netMinuteMu.Unlock()
	pts, ok := netMinutes[netMinuteKey(code, date)]
	if !ok || len(pts) == 0 {
		return nil, false
	}
	return pts, true
}

// netMinutePut 只存非空结果：站点这会儿没给是「还没取到」，不是「这天没有」。
func netMinutePut(code string, date int, pts []MinutePoint) {
	if len(pts) == 0 {
		return
	}
	netMinuteMu.Lock()
	netMinutes[netMinuteKey(code, date)] = pts
	netMinuteMu.Unlock()
}

// ResetNetMinutes 清空分时的进程内缓存。与 `ResetNetBars()` 同一节奏（每次 boot、换会话都清），
// 用例之间也用它隔离。语义不动 netBars 那层。
func ResetNetMinutes() {
	netMinuteMu.Lock()
	netMinutes = map[string][]MinutePoint{}
	netMinuteMu.Unlock()
}

func tailBars(bs []Bar, days int) []Bar {
	if days > 0 && len(bs) > days {
		return bs[len(bs)-days:]
	}
	return bs
}

// mergeBars 按日期合并两份日K（b 覆盖 a 的同日根），只保留 <= target 的。
func mergeBars(a, b []Bar, target int) []Bar {
	byDay := map[int]Bar{}
	for _, x := range a {
		byDay[x.D] = x
	}
	for _, x := range b {
		byDay[x.D] = x
	}
	keys := make([]int, 0, len(byDay))
	for d := range byDay {
		if target == 0 || d <= target {
			keys = append(keys, d)
		}
	}
	sortInts(keys)
	out := make([]Bar, 0, len(keys))
	for _, d := range keys {
		out = append(out, byDay[d])
	}
	return out
}

// TdxBars 7709 K线（0x052d）。cli==nil 时返回空（离线降级）。
// 先吃进程内共享缓存；没有就试**盘上那份种子**（`bars_disk_cache.go`，扫尾清单 §1.3-8）；
// 真要取数时，明显不新（或压根没根）且装了 FallbackDial → 换一条站再试一次。
func TdxBars(code string, days int, cli BarsClient, market int, index *bool, target int, maxPages int) []Bar {
	if code == "" || cli == nil {
		return nil
	}
	idx := index != nil && *index
	today, _ := strconv.Atoi(time.Now().Format("20060102"))
	key := netBarsKey(code, market, idx, target)

	netBarsMu.Lock()
	rec, have := netBars[key]
	netBarsMu.Unlock()

	if !have {
		// 冷启动/换会话（`ResetNetBars()` 之后）：先吃盘上那份。
		// 它只当**种子**：`at` 是零值 ⇒ 当日那一格照样要追尾部，不会被当成「刚取过」。
		if seed, ok := barsDiskSeed(code, market, idx, target, days, today); ok {
			rec, have = seed, true
			netBarsMu.Lock()
			netBars[key] = seed // 播回热层：后面的追尾/切片都走同一条代码
			netBarsMu.Unlock()
		}
	}

	if have && len(rec.bars) >= days {
		fresh := true
		if target == today {
			fresh = time.Since(rec.at) < netBarsTTLToday
		}
		if fresh || netBarsImmutable(target, today, rec.bars) {
			return tailBars(rec.bars, days) // 0 请求
		}
		if target == today {
			// 只补尾：历史那部分不可变，拉近 30 根合并（B3）
			patch := tdxBarsNet(code, netBarsPatchWin, cli, market, index, target, 2, netBarsPatchWin+10)
			if len(patch) > 0 {
				merged := mergeBars(rec.bars, patch, target)
				netBarsMu.Lock()
				netBars[key] = netBarsRec{bars: merged, at: time.Now()}
				netBarsMu.Unlock()
				barsDiskUpdate(code, market, idx, target, merged) // 落盘那份只吃真取到的
				return tailBars(merged, days)
			}
		}
	}

	out := tdxBarsNet(code, days, cli, market, index, target, maxPages, 110)
	if len(out) > 0 {
		netBarsMu.Lock()
		netBars[key] = netBarsRec{bars: out, at: time.Now()}
		netBarsMu.Unlock()
		barsDiskUpdate(code, market, idx, target, out) // **失败/回空不进这里**（不写盘、不标脏）
	}
	return out
}

// tdxBarsNet 真正打网络的那一层（含换站重试）。minStep 是每页下限根数。
func tdxBarsNet(code string, days int, cli BarsClient, market int, index *bool,
	target, maxPages, minStep int) []Bar {
	out := tdxBarsWith(code, days, cli, market, index, target, maxPages, minStep)
	if FallbackDial == nil || !barsStaleForRetry(out, target) || !fallbackAllowed(code) {
		return out
	}
	c2, closeFn := fallbackConn()
	if c2 == nil {
		return out
	}
	if closeFn != nil {
		defer closeFn() // 池给的其实是空操作：连接复用，不在此关闭
	}
	alt := tdxBarsWith(code, days, c2, market, index, target, maxPages, minStep)
	if len(alt) > 0 && (len(out) == 0 || barsLastDay(alt) > barsLastDay(out) ||
		(barsLastDay(alt) == barsLastDay(out) && len(alt) > len(out))) {
		return alt
	}
	// 这条备用站也没给更好的：丢掉它，下次另拨一条（别让一条烂连接被复用 5 分钟）
	DropFallbackConn()
	return out
}

func tdxBarsWith(code string, days int, cli BarsClient, market int, index *bool,
	target, maxPages, minStep int) []Bar {
	if code == "" || cli == nil {
		return nil
	}
	step := days + 10
	if step < minStep {
		step = minStep
	}
	tgt := target
	pages := 0
	start, have := 0, 0
	merged := map[string]tdx.Bar{}
	for i := 0; i < maxPages; i++ {
		raw, err := cli.Bars(market, code, 9, start, step, index)
		if err != nil || len(raw) == 0 {
			break
		}
		pages++
		for _, b := range raw {
			dstr := b.D
			if len(dstr) > 8 {
				dstr = dstr[:8]
			}
			if tgt == 0 || atoiSafe(dstr) <= tgt {
				have++
			}
		}
		for _, b := range raw {
			d := b.D
			if len(d) > 8 {
				d = d[:8]
			}
			if len(d) == 8 && allDigits(d) {
				merged[d] = b
			}
		}
		if have >= days || len(raw) < step {
			break
		}
		start += step
	}
	if pages == 0 {
		return nil
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sortStrings(keys)
	out := []Bar{}
	for _, k := range keys {
		if tgt != 0 && atoiSafe(k) > tgt {
			continue
		}
		b := merged[k]
		nb := Bar{
			D: atoiSafe(k), O: b.O, H: b.H, L: b.L, C: b.C,
			A: b.Amount, V: b.Vol,
		}
		up, dn := b.Up, b.Down
		nb.Up = &up
		nb.Down = &dn
		net := 1
		nb.Net = &net
		out = append(out, nb)
	}
	if days > 0 && len(out) > days {
		out = out[len(out)-days:]
	}
	return out
}

// ---- block_kline ----

// KlineOpts block_kline 参数。
//
// Src：'auto'（默认，7709 在线 → 东财 BK 兜底）/ 'tdx7709'（只走 7709）/ 'em'（只走东财）。
// 原来的 'tdx'（只走本机 vipdoc .day）已按要求删除 —— 见 BlockKline 注释。
type KlineOpts struct {
	Name string
	// Kind 板块口径：concept（880xxx）/ style（880xxx）/ industry（881xxx）；空=concept。
	// 它决定去哪张表找指数码，也决定**能不能走东财兜底**（东财只有概念表，风格/行业
	// 宁可这行缺失，也不被近似匹配顶成一个不相干的板块）。
	Kind   string
	Days   int
	Src    string // auto/tdx7709/em
	Online bool
	Target *int // nil=今天
	Cli    BarsClient
	Cache  *Cache
	// Data：已经装载好的板块数据（对应 Python block_trend 的模块级 `_blocks` memo，
	// block_trend.py:163-168 `blocks(tdx_dir)` 一个进程只解析一次）。
	// api 层一次要跑三档各 25 个板块（最多 75 行），靠这份 memo 少解析 74 次
	// （744KB 的 infoharbor_block.dat）。这份 Data 只可能来自在线板块包：本机目录不再解析（2026-12-01）。
	Data *blocks.Data
}

// indexCodeOf 板块的指数代码：只查调用方给的板块数据（在线那份），按 kind 三查。
func indexCodeOf(name string, data *blocks.Data, kind string) string {
	return IndexCodeOf(data, kind, name)
}

// BlockKline 一个板块的日K。found=false 表示 7709 在线与东财都没取到。
//
// 2026-11-28 按要求清理取数：**只走在线**（7709 bars → 东财 BK 兜底），不再读通达信本机
// `vipdoc\...\*.day`。原先的两条本机退路（via='vipdoc'、'vipdoc+fill'）已删除 —— 那份 880xxx
// 日线常年止于客户端上次下载那天（实测 2026-11-10），既落后（比在线差十几天）又缺涨/跌家数，
// 正是「储能这类板块看着取不到数据」「分时昨收错位、零轴不居中」的根源。
// 2026-12-01 连 `.day` 的解析器本身也删了（ReadDayFile/DayPath/LocalFresh），
// 夹具与离线核对改走 7709 在线（trend_parity_test 那批用例随之调整）。
// 2026-12-02 加 Kind：风格板块查 FG、行业板块查 HyIndex（881xxx），三档都走同一条
// 7709 路径（market=1、index=true，实测 881083/881070 与 880xxx 一样有日K 与 240 点分时）。
func BlockKline(o KlineOpts) (map[string]any, bool) {
	days := o.Days
	src := o.Src
	if src == "" {
		src = "auto"
	}
	kind := o.Kind
	if kind == "" {
		kind = KindConcept
	}
	code := indexCodeOf(o.Name, o.Data, kind)
	emc, emn, how := "", "", "-"
	if kind == KindConcept {
		// 东财概念表只认概念板块名；风格/行业不去那儿近似匹配（见 KlineOpts.Kind）。
		emc, emn, how = EmMatch(o.Name, o.Cache.conceptsOrDefault())
	}

	today, _ := strconv.Atoi(time.Now().Format("20060102"))
	tgt := today
	if o.Target != nil {
		tgt = *o.Target
	}

	var net []Bar
	if o.Online && code != "" && (src == "auto" || src == "tdx7709") {
		net = TdxBars(code, days, o.Cli, 1, boolPtr(true), tgt, 8)
	}

	if len(net) > 0 {
		note := ""
		if !(tgt == today || net[len(net)-1].D >= tgt) {
			note = fmt.Sprintf("7709 最新只到 %s（目标日 %s 之后无数据）", FmtD(net[len(net)-1].D), FmtD(tgt))
		}
		return map[string]any{
			// how 标出这一行是从哪张板块表取到码的：概念沿用 "gn"（与 Python 夹具一致），
			// 风格 "fg"、行业 "hy"（2026-12-02 新增，Go 侧独有维度）。
			"name": o.Name, "src": "通达信7709", "via": "7709", "code": code,
			"how": howOfKind(kind), "kind": kind,
			"live": len(net), "label": fmt.Sprintf("通达信 %s（7709 在线K线）", code),
			"bars": net, "range": []int{net[0].D, net[len(net)-1].D}, "note": note,
		}, true
	}
	if src == "tdx7709" {
		// 只要 7709：没取到就直说。本机 vipdoc 日线已按要求撤掉，不再有任何本机退路。
		return nil, false
	}
	if emc == "" {
		return nil, false
	}
	bars := o.Cache.emBars(emc, days)
	if len(bars) == 0 {
		return nil, false
	}
	note := "东财概念口径，成分股与通达信同名概念不完全一致"
	if how != "exact" && how != "stem" {
		note = fmt.Sprintf("东财按「%s」近似匹配到「%s」，口径有偏差", o.Name, emn)
	}
	tail := ""
	if how != "exact" {
		tail = "（近似名）"
	}
	return map[string]any{
		"name": o.Name, "src": "东财", "via": "em", "code": emc, "how": how, "kind": kind, "live": 0,
		"label": fmt.Sprintf("东财 %s %s%s", emc, emn, tail),
		"bars":  bars, "range": []int{bars[0].D, bars[len(bars)-1].D}, "note": note,
	}, true
}

// howOfKind 7709 成功行里标「这一行的指数码是从哪张板块表查到的」。
// 概念沿用 "gn"（与 Python 金标准夹具逐字节一致），"fg"/"hy" 是 2026-12-02 起
// 风格档与行业档的新维度（Python 侧没有对照，见 docs/GO_迁移结果.md）。
func howOfKind(kind string) string {
	switch kind {
	case KindStyle:
		return "fg"
	case KindIndustry:
		return "hy"
	}
	return "gn"
}

// ---- 分时 ----

// minuteSettledHM 「当日已定盘」的钟点线（HH:MM，含这一分钟）。
const minuteSettledHM = "15:05"

// MinuteClock 「现在」的取钟点。生产一律 `time.Now`；用例把它拨到 15:05 两侧才能钉住
// 收盘判据（墙上时钟没法冻，不注入就只能看跑测试的那一刻决定该测哪条）。
var MinuteClock = time.Now

// MinuteSettled 这一天（date=YYYYMMDD，0=今天）的板块分时是否已是**终值**：
//
//	date 比墙上今天旧（历史日 / `--date` 复盘）→ 是（一直如此，改前也是永久缓存）
//	就是今天 && 钟点已过 15:05               → 是（本条新增）
//	其余（盘中、午休、15:00–15:05、**盘前**） → 否
//	date 比今天还新（前端不会这么问）           → 否：不认识的将来日不给永久档
//
// 钟点选 **15:05**（`engine.monitor.poolImmutable`、`api.cycle_wire.cycleDayImmutable` 同一条线），
// 不选判定侧 `engine.minuteTTLSec` 的 15:00：收盘集合竞价那几分钟的落地晚于 15:00，
// 而这里一判「定盘」就是**永久**（没有 TTL 兜底），拿 15:00 会把尾部截成半成品并钉一整天。
// 盘前（<09:15）**不算定盘**，这一点与日线那族不同：当日根本没有分时，取一次只会走「回退到
// 最近交易日」拿到昨天整段，永久钉住会让一整个上午都画昨天 ⇒ 盘前照旧按短窗重取。
func MinuteSettled(date int) bool {
	now := MinuteClock()
	today, _ := strconv.Atoi(now.Format("20060102"))
	if date != 0 {
		if date != today {
			return date < today
		}
	}
	return now.Format("15:04") >= minuteSettledHM
}

// MinuteOpts block_minute 参数。
type MinuteOpts struct {
	Name string
	// Kind 同 KlineOpts.Kind：决定去概念/风格/行业哪张表找指数码（880xxx / 880xxx / 881xxx）。
	// 空按 concept，保持旧调用不变。
	Kind   string
	Date   *int
	Cli    BarsClient
	Market int
	Cache  *Cache
	// Data 同 KlineOpts.Data：调用方已有板块数据就直接给（省一次全量解析）。
	// 同样地，它只可能来自在线板块包。
	Data *blocks.Data
}

// BlockMinute 板块指数分时。found=false 表示取不到（包括这一档根本没有指数码的板块，
// 如实测 3 个没有指数码的风格板块：深港通SZ/融资融券/沪港通SH）。
func BlockMinute(o MinuteOpts) (map[string]any, bool) {
	code := indexCodeOf(o.Name, o.Data, o.Kind)
	if code == "" {
		return nil, false
	}
	today, _ := strconv.Atoi(MinuteClock().Format("20060102")) // 与 MinuteSettled 同一个钟，两侧不会分叉
	date := today
	if o.Date != nil {
		date = *o.Date
	}
	live := date == today
	// settled 「这一天的分时已经是终值」——缓存闸门用它，**不是** `live`。
	// 改前两处都用 `live`（date==今天），于是收盘之后走势页每 30 秒还发一个 0x0fb4，
	// 而那份分时自 15:00 起就不变了（判定侧同一份数据用的是 `engine.minuteTTLSec`，15:00 后永久）。
	// `live` 是**输出字段**（API.md §4.1 与 Python block_minute 同名同义：画的是不是当天），
	// 口径不动；只有「要不要跳缓存」这一判据换成 `MinuteSettled`（当日已过 15:05 / 历史日）。
	settled := MinuteSettled(date)
	wantDate := date

	// 先拿一次在线日线（0x052d）：既用来定**昨收**，也用来定「最近一个交易日」。
	// 后者是 2026-11-28 这次修的：周六/节假日打开界面时前端会拿「今天」来要分时，站点那天根本没有
	// 分时（0x0fb4 只认交易日）→ 板块分时整片画「取不到」。日线索末就是最近交易日，用它回退一次。
	nb := TdxBars(code, 12, o.Cli, o.Market, boolPtr(true), date, 8)
	lastTrade := 0
	if len(nb) > 0 {
		lastTrade = nb[len(nb)-1].D
	}

	pts, ok := o.Cache.minuteKeyPoints(code, date)
	// sameDaySettled 「已定盘的当日」：这一格两边（Python 共用文件 / Go 落盘）都没有，
	// 由上面那层内存缓存补；历史日仍归 `Cache.Kline` 管，口径一律不动。
	sameDaySettled := settled && date == today
	if !ok && sameDaySettled {
		pts, ok = netMinuteGet(code, date) // 已定盘：先吃内存那层（0 请求）
	}
	if !settled {
		pts, ok = nil, false // 未定盘（盘中/盘前）：与改前一致，不吃的缓存，直接问站点
	}
	if !ok {
		if o.Cli == nil {
			return nil, false
		}
		mp, err := o.Cli.MinuteAt(o.Market, code, date)
		if err != nil {
			// 连接失败不能证明当天休市，避免把旧交易日写入今天的缓存。
			return nil, false
		}
		pts = make([]MinutePoint, 0, len(mp))
		for _, p := range mp {
			pts = append(pts, MinutePoint{Time: p.Time, Price: p.Price, Vol: p.Vol})
		}
		if sameDaySettled && len(pts) > 0 {
			netMinutePut(code, date, pts) // 终值才进内存那层（空结果不算结论）
		}
		if !live && len(pts) > 0 {
			o.Cache.putMinute(code, date, pts) // **落盘口径不动**：Python `if not live and pts`
		}
	}
	if len(pts) == 0 && lastTrade != 0 && lastTrade < date {
		alt := lastTrade
		cached, cok := o.Cache.minuteKeyPoints(code, alt)
		if cok {
			pts = cached
		} else {
			mp, err := o.Cli.MinuteAt(o.Market, code, alt)
			if err != nil {
				mp = nil
			}
			pts = make([]MinutePoint, 0, len(mp))
			for _, p := range mp {
				pts = append(pts, MinutePoint{Time: p.Time, Price: p.Price, Vol: p.Vol})
			}
			if len(pts) > 0 {
				o.Cache.putMinute(code, alt, pts)
			}
		}
		if len(pts) > 0 {
			date, live = alt, false
		}
	}
	if len(pts) == 0 {
		return nil, false
	}
	// 昨收：**只问 7709 在线K线**（本机 vipdoc 日线已按要求撤掉）。
	// 原因（2026-11-28 储能 880730 现场）：本机那份 880xxx 日线止于客户端上次下载那天（实测 11-10），
	// 拿它当目标日的昨收会整体错出一大截 —— 11-27 的昨收变成 11-10 的 1523.9，而当日区间是
	// 1277~1376，于是分时图算出 -9.7%（实际 +7.8%），0% 线、涨幅标签、上下量程全歪。
	// 在线取不到就留空：前端按数据中值画，但不画涨幅、也不拿旧日线的收盘冒充昨收。
	var prev *float64
	prevSrc := ""
	for _, b := range nb {
		if b.D < date {
			v := b.C
			prev = &v
		}
	}
	if prev != nil {
		prevSrc = "7709在线K线"
	}
	lab := fmt.Sprintf("通达信 %s 分时(7709)", code)
	if prev != nil {
		lab += "，昨收取自" + prevSrc
	}
	if wantDate != date {
		// 回退到最近交易日必须写在脸上，别让人以为看的是当天
		lab += fmt.Sprintf("，%s 无分时（非交易日），已按最近交易日 %s 画", FmtD(wantDate), FmtD(date))
	}
	return map[string]any{
		"name": o.Name, "code": code, "date": date, "points": pts, "prev": prev,
		"prev_src": prevSrc, "stats": MinuteStats(pts, prev), "label": lab, "live": live,
	}, true
}

func (c *Cache) putMinute(code string, date int, pts []MinutePoint) {
	if c.Kline == nil {
		c.Kline = map[string]json.RawMessage{}
	}
	b, _ := json.Marshal(pts)
	c.Kline[fmt.Sprintf("min:%s:%d", code, date)] = b
}

// ---- 统计 ----

// TrendStats 一条日K -> 走势读数。输入 bars 是「已解码」的对象数组（与 Python 的 dict 对齐）。
func TrendStats(bars []any) map[string]any {
	if len(bars) == 0 {
		return map[string]any{}
	}
	getMap := func(v any) map[string]any {
		m, _ := v.(map[string]any)
		return m
	}
	num := func(m map[string]any, k string) float64 { return numOf(m[k]) }
	closes := make([]float64, 0, len(bars))
	for _, b := range bars {
		m := getMap(b)
		closes = append(closes, num(m, "c"))
	}
	n := len(closes)
	c0 := closes[n-1]
	c1 := c0
	if n > 1 {
		c1 = closes[n-2]
	}
	chg := func(k int) any {
		if n <= k {
			return nil
		}
		base := closes[n-k-1]
		if base == 0 {
			return nil
		}
		return (c0/base - 1.0) * 100.0
	}
	hi := math.Inf(-1)
	lo := math.Inf(1)
	for _, b := range bars {
		m := getMap(b)
		if v := num(m, "h"); v > hi {
			hi = v
		}
		if v := num(m, "l"); v < lo {
			lo = v
		}
	}
	ma := func(k int) any {
		if n < k {
			return nil
		}
		s := 0.0
		for i := n - k; i < n; i++ {
			s += closes[i]
		}
		return s / float64(k)
	}
	up := 0
	for i := n - 1; i > 0; i-- {
		if closes[i] >= closes[i-1] {
			up++
		} else {
			break
		}
	}
	down := 0
	for i := n - 1; i > 0; i-- {
		if closes[i] <= closes[i-1] {
			down++
		} else {
			break
		}
	}
	m20 := ma(20)
	var bd []map[string]any
	for _, b := range bars {
		m := getMap(b)
		if truthy(m["up"]) || truthy(m["down"]) {
			bd = append(bd, m)
		}
	}
	var upT, dnT any
	if len(bd) > 0 {
		last := bd[len(bd)-1]
		upT = orNone(last["up"])
		dnT = orNone(last["down"])
	}
	var brs []float64
	start := len(bd) - 20
	if start < 0 {
		start = 0
	}
	for _, m := range bd[start:] {
		u := numOf(m["up"])
		d := numOf(m["down"])
		if u+d != 0 {
			brs = append(brs, u*100.0/(u+d))
		}
	}
	breadth := any(nil)
	if len(brs) > 0 {
		s := 0.0
		for _, v := range brs {
			s += v
		}
		breadth = s / float64(len(brs))
	}
	above := any(nil)
	if m20f, ok := m20.(float64); ok && m20f != 0 {
		above = c0 >= m20f
	}
	first := getMap(bars[0])
	lastBar := getMap(bars[len(bars)-1])
	today := 0.0
	if c1 != 0 {
		today = (c0/c1 - 1.0) * 100.0
	}
	fromHi := 0.0
	if hi != 0 {
		fromHi = (c0/hi - 1.0) * 100.0
	}
	fromLo := 0.0
	if lo != 0 {
		fromLo = (c0/lo - 1.0) * 100.0
	}
	chgAll := 0.0
	if closes[0] != 0 {
		chgAll = (c0/closes[0] - 1) * 100.0
	}
	return map[string]any{
		"n": n, "last": c0,
		"today":      today,
		"up_today":   upT,
		"down_today": dnT,
		"breadth20":  breadth,
		"chg5":       chg(5), "chg20": chg(20), "chg60": chg(60),
		"chg": chgAll,
		"hi":  hi, "lo": lo,
		"from_hi": fromHi,
		"from_lo": fromLo,
		"ma5":     ma(5), "ma20": m20, "above_ma20": above,
		"up_run": up, "down_run": down, "new_hi": c0 >= hi*0.999,
		"range": fmt.Sprintf("%s~%s", FmtD(orNone(first["d"])), FmtD(orNone(lastBar["d"]))),
	}
}

// MinuteStats 分时点 -> 读数。prev 可为 nil。
func MinuteStats(points []MinutePoint, prev *float64) map[string]any {
	if len(points) == 0 {
		return map[string]any{}
	}
	ts := make([]float64, len(points))
	for i, p := range points {
		ts[i] = p.Price
	}
	n := len(ts)
	hiI, loI := 0, 0
	for i := 1; i < n; i++ {
		if ts[i] > ts[hiI] {
			hiI = i
		}
		if ts[i] < ts[loI] {
			loI = i
		}
	}
	half := n
	if half > 120 {
		half = 120
	}
	am, pm := ts[:half], ts[half:]
	avg := func(seg []float64) any {
		if len(seg) == 0 {
			return nil
		}
		s := 0.0
		for _, v := range seg {
			s += v
		}
		return s / float64(len(seg))
	}
	hasPrev := prev != nil && *prev != 0
	pct := func(v any) any {
		if !hasPrev {
			return nil
		}
		if v == nil {
			return nil
		}
		vf, ok := v.(float64)
		if !ok {
			return nil
		}
		return (vf/(*prev) - 1.0) * 100.0
	}
	var tail any
	if hasPrev && n > 31 {
		a := pct(ts[n-1])
		b := pct(ts[n-31])
		af, _ := a.(float64)
		bf, _ := b.(float64)
		tail = af - bf
	}
	vsum := 0.0
	aboveCnt := 0.0
	for _, p := range points {
		vsum += float64(p.Vol)
		if hasPrev && p.Price >= *prev {
			aboveCnt++
		}
	}
	above := any(nil)
	if hasPrev {
		above = aboveCnt / float64(n)
	}
	amAvg := avg(am)
	pmAvg := avg(pm)
	pmChg := any(nil)
	if len(pm) > 0 {
		pmChg = pct(pmAvg)
	}
	return map[string]any{
		"n": n, "t0": points[0].Time, "t1": points[n-1].Time,
		"open": ts[0], "close": ts[n-1],
		"high": ts[hiI], "high_t": points[hiI].Time,
		"low": ts[loI], "low_t": points[loI].Time,
		"chg": pct(ts[n-1]), "open_chg": pct(ts[0]),
		"high_chg": pct(ts[hiI]), "low_chg": pct(ts[loI]),
		"am_chg": pct(amAvg), "pm_chg": pmChg,
		"tail_chg": tail, "vsum": vsum, "above_prev": above,
	}
}

// ---- 纯函数 ----

// DaysBetween |d2-d1| 天数（按 yyyymmdd）；解析失败返回 9999。
func DaysBetween(d1, d2 int) int {
	a, err1 := time.Parse("20060102", strconv.Itoa(d1))
	b, err2 := time.Parse("20060102", strconv.Itoa(d2))
	if err1 != nil || err2 != nil {
		return 9999
	}
	d := int(b.Sub(a).Hours() / 24)
	if d < 0 {
		d = -d
	}
	return d
}

// FmtD 20261114 -> 2026-11-14；否则原样。
func FmtD(v any) string {
	var s string
	switch x := v.(type) {
	case int:
		s = strconv.Itoa(x)
	case int64:
		s = strconv.FormatInt(x, 10)
	case json.Number:
		s = x.String()
	case float64:
		s = strconv.Itoa(int(x))
	case string:
		s = x
	case nil:
		s = "None"
	default:
		s = fmt.Sprintf("%v", x)
	}
	if len(s) == 8 {
		return s[0:4] + "-" + s[4:6] + "-" + s[6:8]
	}
	return s
}

// ---- 小工具 ----

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func sliceLast(bars []Bar, n int) []Bar {
	if n > 0 && len(bars) > n {
		return bars[len(bars)-n:]
	}
	return bars
}

func trimSuffixRunes(s, suf string) string {
	if !strings.HasSuffix(s, suf) {
		return s
	}
	r := []rune(s)
	return string(r[:len(r)-utf8.RuneCountInString(suf)])
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// itoaQuick 小整数转字符串（缓存键用，不想为这个引 strconv 的格式化路径）。
func itoaQuick(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	buf := [20]byte{}
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// sortInts 升序（与 sortStrings 同一套插入排序：规模只有几十~几百）
func sortInts(a []int) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

func atoiSafe(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			break
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

func sortBarsByD(a []Bar) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j].D < a[j-1].D; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

func numOf(v any) float64 {
	switch n := v.(type) {
	case json.Number:
		f, _ := n.Float64()
		return f
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case json.Number:
		f, _ := x.Float64()
		return f != 0
	case float64:
		return x != 0
	case int:
		return x != 0
	case bool:
		return x
	case string:
		return x != ""
	}
	return false
}

func orNone(v any) any {
	if v == nil {
		return nil
	}
	if n, ok := v.(json.Number); ok {
		f, err := n.Float64()
		if err != nil {
			return n.String()
		}
		// 保持整数值不带小数点，避免与 Python int 对照出现 54 vs 54.0（goldcmp 数值相等，够用）
		return f
	}
	return v
}

func orZero(x float64) float64 { return x }
