package trend

// ---------------------------------------------------------------------------
// bars_disk_cache.go —— **7709 概念/指数日K（0x052d）的落盘缓存**
// （docs/扫尾清单.md §1.3-8；docs/GO_在线取数地图.md §5 缓存矩阵那一行自己写着
// 「概念日K/分时（trend）：… **7709 概念日K 从不落盘**」）。
//
// 现场：热的那层 `netBars`（trend.go:390）是**进程内**的，`ResetNetBars()` 每次 boot / 换会话
// 都把它清空（engine_source.go 里 `trend.ResetNetBars()` 那一行），于是重启一次就得把走势页
// 看过的 25 个概念各发一个 100 根的 0x052d（`tdxBarsWith` 每页下限 110 根，串行排在盯盘
// 同一把会话锁上）。2026-12-01 那轮「周期」这侧落了盘（`cycle_bars_cache.json`）⇒ 重启 0 请求，
// 走势这侧没跟上 —— 本文件补的就是这一格。
//
// **不与 Python 共用（新建 Go 专用文件 `trend_bars_cache.json`）**。核实到的证据：
//  1. 共用文件 `block_trend_cache.json` 的 `kline` 段**按天整段作废**：读侧
//     `api/trend_wire.go::loadTrendCache` 只在 `c.Ver==v1 && c.Date==今天` 时才吃 `kline`，
//     换天就丢掉（只保留 concepts）。7709 日K 是「100 根跨好几个月」的历史序列，
//     塞进那层 = 每天第一次 boot 全丢 ⇒ 达不到「跨 boot 不落空」这个目的。
//  2. Python 只往那层写两类键：em 日K `<code>:<days>`（`trend.go:187 emKey`）与历史分时
//     `min:<code>:<date>`（写入口径 Python `if not live and pts`，见 trend.go:424-427、829）。
//     §5 矩阵与 §7-B1 都明写「trend.Cache 里**没有 7709 日K 的键**」。
//  3. 「Python 会不会读我新加的键」这条**拿不出正面证据**：Python 版本体不在分发包里
//     （PROVENANCE.md「已知不在包里的东西」：只吃它们导出的夹具），本仓库里 `block_trend.py`
//     一份都没有（全仓搜过 `block_trend.py`/`block_trend_cache.json`：0 命中）。
//     没证据就不往对方会读的文件里写 —— §10.2 的 `tick_sum_<date>.json`（Go 重写后 Python
//     吃它就对不上，只能从对拍清单里剔掉）与 §10.4 的 `pool_dead`（Go 的推断，因此**不落进**
//     共用的 `zt_pool_bars_cache.json`）都是这条纪律的现成教训。
//  4. 记录里带的是 Go 自己的判据字段（`saved`/`first`/`last`/`target`），属于「Go 推断」那类，
//     更不该进 Python 会读的文件。
//
// 失效规则（一句话版）：**盘上那份只当种子，不参与 TTL 判定**。
//   - 历史日（target 比墙上今天旧）且覆盖到那天 → 永久命中，0 请求；
//   - 当日已过 15:05（`MinuteSettled` 那条线，与 poolImmutable 同源）且末根就是当日 → 永久命中；
//   - 当日盘中 → 吃种子但**一律先追尾部**（`netBarsPatchWin` 那 30 根的形状），不发整段；
//   - 没覆盖到目标日 / 根数不够这次要的 days → 不认（照旧整段取），绝不拿旧值冒充结论；
//   - 站点失败或回空 → 不写盘、不标脏、不吃旧值（与改前一致）；
//   - `ResetNetBars()`（boot / 换会话 / 换日期）只清热层；种子还在内存里，下次调用重新播回去，
//     但键里带 target、判据带 `MinuteSettled` ⇒ 换日期不会给出错数据。
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// BarsCacheFile 落盘文件名：**Go 专用**，不与 Python 共用（理由见文件头 1~4 条）。
const BarsCacheFile = "trend_bars_cache.json"

// BarsCacheVer 形态版本：读侧认不出来就当没有（宁可不省请求，也不吃错形状）。
const BarsCacheVer = "v1"

const (
	// barsDiskMaxRecords 兜底上限。界面上走这条路的是**三档热度榜各前 25**（概念/风格/行业
	// = 最多 75 个板块）+ 偶尔点开的其它板块；盘中热度榜会轮换，一天下来 distinct 码很容易过百。
	// 2026-12-02 走势页从 25 个概念扩成 75 个板块时把 400 提到 600（600 × ~12 KB ≈ 7 MB 封顶），
	// 免得轮换几天就把最旧的挤出去、重启又得整段重取。
	barsDiskMaxRecords = 600
	// barsDiskMaxBars 单条根数上限（合并「复盘不同日期」取回来的窗口时会增长，钳在这里）。
	barsDiskMaxBars = 260
)

// BarsDiskRec 一条序列的落盘形态。日期一律 YYYYMMDD 整数（与 Bar.D 同型）。
type BarsDiskRec struct {
	Code   string `json:"code"`
	Market int    `json:"market"`
	Index  bool   `json:"index"`
	// Target 最后一次取数对齐的目标日。**只是现场线索**（可用判据是 first/last/len(bars)），
	// 读回来时不拿它当键、也不拿它当有效期。
	Target int    `json:"target"`
	First  int    `json:"first"` // 覆盖范围：判「到没到目标日」的**一半**
	Last   int    `json:"last"`  // 判「当日那根追没追平」的那一半
	Saved  string `json:"saved"` // RFC3339：这条最后一次被网络刷新的一刻（现场线索，不参与 TTL）
	Bars   []Bar  `json:"bars"`  // 与 Cache.Kline 里的日K 同形状（d/o/h/l/c/a/v + up/down + net）
}

// BarsDiskFile trend_bars_cache.json 的整体形态。
// 键 = `code|market|index`：
//   - market 必须在：88 前缀那批是**按指数解包**（up/down 是涨跌家数），同号不同市场含义不同；
//   - index 必须在：同一个 code 用 index=true 与 index=false 解出来的字节含义不一样，
//     混了就会把「按个股解」的垃圾根当成指数序列（§1.4「不许混进 bars_cache」同源的问题）。
//   - 根数（days/count）**不进键**：它进记录（len(bars)），并作为可用判据 ——
//     要 250 根而盘上只有 100 根时不假装命中，照样整段取。
type BarsDiskFile struct {
	Ver   string                  `json:"ver"`
	Saved string                  `json:"saved"` // 整份写出的时刻（现场对账用）
	Bars  map[string]*BarsDiskRec `json:"bars"`
}

var (
	barsDiskMu    sync.Mutex
	barsDisk      = map[string]*BarsDiskRec{}
	barsDiskPath  string // 已装载/已尝试过的路径：同一路径只读一次
	barsDiskArmed bool   // 显式 LoadBarsDisk(非空路径) 之后才允许吃这份种子
	barsDiskDirty bool
)

// 落盘底座。生产就是 os 那三个；用例换掉它们，才能钉住「先 .tmp、再 rename」这一步
// （§10.5 纪律①）。同目录里 rename 是原子替换 ⇒ 读方只会看到「旧的完整」或「新的完整」。
var (
	barsDiskWrite  = os.WriteFile
	barsDiskRename = os.Rename
	barsDiskRemove = os.Remove
)

// BarsDiskKey 落盘/进程内那层的键。热层（netBars）的键还多一段 target，见 netBarsKey。
func BarsDiskKey(code string, market int, index bool) string {
	if code == "" {
		return ""
	}
	return code + "|" + strconv.Itoa(market) + "|" + btoa(index)
}

// BarsDiskPathIn 拼落盘路径（CacheDir 为空就落在工作目录，与 trendCachePath 同规矩）。
func BarsDiskPathIn(dir string) string {
	if dir == "" {
		return BarsCacheFile
	}
	return filepath.Join(dir, BarsCacheFile)
}

// LoadBarsDisk 读回落盘那份（幂等：同一路径只读一次；换路径重读）。
// 返回 (读回条数, 盘上的 saved, err)：`err` 只在**文件在而读不回**时非空 ——
// 没有这份文件是「第一次跑」，不是错误，调用方不必报警。
//
// 装进来的条目只当**种子**用（见文件头的失效规则），并且以记录自己带的
// code/market/index 为准重算键：手改过的、键与内容不一致的行直接丢掉。
func LoadBarsDisk(path string) (int, string, error) {
	if path == "" {
		return 0, "", nil
	}
	barsDiskMu.Lock()
	defer barsDiskMu.Unlock()
	if barsDiskPath == path {
		return len(barsDisk), barsDiskSavedLocked(), nil
	}
	barsDiskPath = path
	barsDiskArmed = true
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, "", nil
	}
	var f BarsDiskFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, f.Saved, err
	}
	if f.Ver != BarsCacheVer {
		return 0, f.Saved, nil // 不认的版本：整份当没有（行为退回改之前）
	}
	n := 0
	for _, rec := range f.Bars {
		if rec == nil || len(rec.Bars) == 0 {
			continue
		}
		k := BarsDiskKey(rec.Code, rec.Market, rec.Index)
		if k == "" || len(rec.Bars) < 2 {
			continue // 根数太少（连判据都撑不起来）的行不要
		}
		if old, ok := barsDisk[k]; ok && old.Last >= rec.Last {
			continue // 内存里那份覆盖得更远（可能刚追过当日），别被盘上的旧的顶掉
		}
		barsDisk[k] = rec
		n++
	}
	return n, f.Saved, nil
}

// ResetBarsDisk 丢掉进程内那份盘上镜像（用例之间隔离用）。
//
// **boot / 换会话不该调它**：跨 boot 活下来正是这份的目的。那一步是 `ResetNetBars()`
// 的活（它只清热层 netBars），种子留着，下一次调用会重新播回去 ⇒ 重启不再整段取。
func ResetBarsDisk() {
	barsDiskMu.Lock()
	barsDisk = map[string]*BarsDiskRec{}
	barsDiskPath = ""
	barsDiskArmed = false
	barsDiskDirty = false
	barsDiskMu.Unlock()
}

// BarsDiskStats 现场线索：装载了几条、这轮有没有脏（日志与用例读它）。
func BarsDiskStats() (int, bool) {
	barsDiskMu.Lock()
	defer barsDiskMu.Unlock()
	return len(barsDisk), barsDiskDirty
}

// barsDiskSavedLocked 内存里各条最新的 saved（调用方已持锁）。读回后日志用。
func barsDiskSavedLocked() string {
	best := ""
	for _, r := range barsDisk {
		if r.Saved > best {
			best = r.Saved
		}
	}
	return best
}

// filterBarsUpTo 按 target 截断（target==0 = 不截）。输入本来就是升序，保序输出。
func filterBarsUpTo(bs []Bar, target int) []Bar {
	if target == 0 {
		return bs
	}
	out := make([]Bar, 0, len(bs))
	for _, b := range bs {
		if b.D <= target {
			out = append(out, b)
		}
	}
	return out
}

// clipBarsTail 只留最后 n 根（合并多个复盘窗口时钳住单条体积）。
func clipBarsTail(bs []Bar, n int) []Bar {
	if n > 0 && len(bs) > n {
		return bs[len(bs)-n:]
	}
	return bs
}

// barsDiskSeed 把盘上那份变成热层的一条候选记录。
//
// `at` 给**零值**是刻意的：落盘那份**不参与 TTL 判定**，它只决定「这次要不要发整段 110 根」。
// 于是当日那一格永远先追尾部缺口（≤40 根的包），不会拿「上一次进程 5 分钟内存过」当凭据。
//
// 三档可用判据（顺序读）：
//  1. 根数不够这次要的 days → 不认（`len(rec.bars) >= days` 是热层既有闸门，这里先挡一次）；
//  2. 末根 == target → 认（历史日 = 永久命中；当日 = 交给 netBarsImmutable 判要不要追尾）；
//  3. 末根 < target 且 target 就是今天 → 认（跨天/跨会话重启：吃旧序列，只追尾部）；
//  4. 其它（复盘一个**没覆盖到**的历史日）→ 不认：热层对历史日是永久命中，
//     拿一份缺尾的旧序列进去会把「看不到那天」钉成结论，宁可整段取一次。
func barsDiskSeed(code string, market int, index bool, target, days, today int) (netBarsRec, bool) {
	barsDiskMu.Lock()
	armed := barsDiskArmed
	rec := barsDisk[BarsDiskKey(code, market, index)]
	barsDiskMu.Unlock()
	if !armed || rec == nil || len(rec.Bars) == 0 {
		return netBarsRec{}, false
	}
	bs := filterBarsUpTo(rec.Bars, target)
	if len(bs) < days || days <= 0 {
		return netBarsRec{}, false
	}
	last := barsLastDay(bs)
	switch {
	case last == target:
	case target == today:
	default:
		return netBarsRec{}, false
	}
	return netBarsRec{bars: bs, at: time.Time{}}, true
}

// barsDiskUpdate 真的从站点取到东西之后更新这份（失败/回空由调用方挡在外面，绝不标脏）。
//
// 合并而不是覆盖：热层传进来的可能只是「尾部 30 根」或「复盘某个过去的日期」，
// 直接覆盖会把盘上已有的长序列剪短。合并后按 `barsDiskMaxBars` 剪掉最前面那几根。
func barsDiskUpdate(code string, market int, index bool, target int, bs []Bar) {
	if code == "" || len(bs) == 0 {
		return
	}
	barsDiskMu.Lock()
	defer barsDiskMu.Unlock()
	if !barsDiskArmed {
		return // 没装载过落盘这层（离线用例 / 调用方没给路径）：不悄悄造文件
	}
	k := BarsDiskKey(code, market, index)
	var old []Bar
	if rec := barsDisk[k]; rec != nil {
		old = rec.Bars
	}
	merged := clipBarsTail(mergeBars(old, bs, 0), barsDiskMaxBars)
	if len(merged) == 0 {
		return
	}
	barsDisk[k] = &BarsDiskRec{
		Code: code, Market: market, Index: index, Target: target,
		First: merged[0].D, Last: merged[len(merged)-1].D,
		Saved: time.Now().Format(time.RFC3339), Bars: merged,
	}
	for len(barsDisk) > barsDiskMaxRecords {
		dropOldestBarsDiskLocked()
	}
	barsDiskDirty = true
}

// dropOldestBarsDiskLocked 丢 saved 最旧的一条（调用方已持锁）。
func dropOldestBarsDiskLocked() {
	oldestK, oldestSaved := "", ""
	for k, r := range barsDisk {
		if oldestK == "" || r.Saved < oldestSaved {
			oldestK, oldestSaved = k, r.Saved
		}
	}
	if oldestK != "" {
		delete(barsDisk, oldestK)
	}
}

// SaveBarsDisk 落盘。没脏 / 没数据 ⇒ 0 字节都不动（与 `saveCycleKline` 同一个规矩：
// 每 300 秒白写一份 ~300 KB 没必要）。
//
// **先写 `.tmp` 再 rename**（§10.5 纪律①；先例 `engine/cache.go::writeFile`、
// 今天刚改的 `api/cycle_wire.go::saveCycleKline`）：裸 WriteFile 被杀在中间 ⇒ 下一次读不回 ⇒
// 白打 25 个 110 根的 0x052d，这正是本文件要消灭的那笔开销。
// 失败时删掉 `.tmp`、**原文件不动**，脏标记保留（下次再试），调用方只打日志。
func SaveBarsDisk(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	barsDiskMu.Lock()
	if !barsDiskDirty || len(barsDisk) == 0 {
		barsDiskMu.Unlock()
		return false, nil
	}
	f := BarsDiskFile{
		Ver:   BarsCacheVer,
		Saved: time.Now().Format(time.RFC3339),
		Bars:  make(map[string]*BarsDiskRec, len(barsDisk)),
	}
	for k, v := range barsDisk {
		f.Bars[k] = v
	}
	barsDiskDirty = false
	body, err := json.Marshal(&f) // 紧凑：这份要给进程自己读，不是给人看的（indent 会把 300 KB 变 500 KB）
	barsDiskMu.Unlock()
	if err != nil {
		return false, err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return false, err
		}
	}
	tmp := path + ".tmp"
	if err := barsDiskWrite(tmp, body, 0o644); err != nil {
		_ = barsDiskRemove(tmp)
		return false, err
	}
	// Windows：目标被别的进程占着时 rename 会失败，先删一次（照 engine/cache.go::writeFile）
	_ = barsDiskRemove(path)
	if err := barsDiskRename(tmp, path); err != nil {
		_ = barsDiskRemove(tmp)
		return false, err
	}
	return true, nil
}

// BarsDiskPreview 一条记录的人话摘要（日志用）：几条、覆盖到哪天。
func BarsDiskPreview() string {
	barsDiskMu.Lock()
	defer barsDiskMu.Unlock()
	last, n := 0, len(barsDisk)
	for _, r := range barsDisk {
		if r.Last > last {
			last = r.Last
		}
	}
	if last == 0 {
		return strconv.Itoa(n) + " 条（空）"
	}
	return strconv.Itoa(n) + " 条（覆盖到 " + FmtD(last) + "）"
}
