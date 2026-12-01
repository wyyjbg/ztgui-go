package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"dingpan/internal/tdx"
)

// ---------------------------------------------------------------------------
// 磁盘缓存：文件名与字段结构逐字照搬 Python 写出来的样子，Go 读 Python 的缓存文件
// （P2 对拍的基础），也写回同样格式（ensure_ascii=False 的 UTF-8）。
// ---------------------------------------------------------------------------

func joinPath(dir, name string) string {
	if dir == "" {
		return name
	}
	return filepath.Join(dir, name)
}

func readFile(p string) ([]byte, error) { return os.ReadFile(p) }

// writeMu 把本进程内的所有落盘串行化。看着多余，实际不是：
// `PoolBars(Wait=false)` 会把全市场日线扫描丢到后台 goroutine，它末尾直接 `savePoolCache()`；
// 而扫描 goroutine 的周期落盘（FlushCachesIfDue）也可能写同一个文件。两个写者共用
// 同一个 `<name>.tmp` 就会互相踩。写入本身都是低频小动作（几十 KB~几 MB），串行没代价。
var writeMu sync.Mutex

// writeFile 原子落盘：**先写 .tmp 再 rename**（同 internal/api/panels_dump.go）。
// 为什么必须这样：这些文件与 Python 侧共用，进程被杀/断电时留下的半截 JSON
// 会让下一次启动直接读不回缓存（`json.Unmarshal` 失败 → 静默丢掉当天几 MB 的数据）。
// rename 在同目录里是原子替换，读方永远只会看到「旧的完整文件」或「新的完整文件」。
func writeFile(p string, b []byte) error {
	if dir := filepath.Dir(p); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	// Windows 上 rename 到已存在的目标一般能直接替换，但老文件被别的进程（编辑器/杀软）
	// 占着时 MoveFileEx 会失败；先 Remove 一次是这仓库既有的做法，照抄。
	_ = os.Remove(p)
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// marshalNoEscape = Python 的 json.dump(..., ensure_ascii=False)：中文不转义。
func marshalNoEscape(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// decodeObjectOrdered 按文件里的出现顺序读出对象的键（Python 字典是插入序，
// rows_for_output 的稳定排序、state 文件的落盘顺序都要靠它）。
func decodeObjectOrdered(raw []byte) ([]string, map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	t, err := dec.Token()
	if err != nil {
		return nil, nil, err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return nil, nil, fmt.Errorf("期望 object，得到 %v", t)
	}
	keys := make([]string, 0, 8)
	out := map[string]json.RawMessage{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return keys, out, err
		}
		k, ok := kt.(string)
		if !ok {
			return keys, out, fmt.Errorf("键不是字符串")
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return keys, out, err
		}
		keys = append(keys, k)
		out[k] = v
	}
	if _, err := dec.Token(); err != nil {
		return keys, out, err
	}
	return keys, out, nil
}

func isoNow(t time.Time) string { return t.Format("2006-01-02T15:04:05") }

// ---------------- bars_cache_YYYYMMDD.json ----------------

type barsCacheFile struct {
	Date string             `json:"date"`
	Bars map[string][]Bar   `json:"bars"`
	TS   map[string]float64 `json:"ts"`
}

func (m *Engine) barsCachePath() string {
	return joinPath(m.Opts.CacheDir, "bars_cache_"+m.Opts.Date+".json")
}

// LoadBarsCache 盘中重启时把当天已取过的日K读回来（省掉逐个 11 毫秒的请求）。
func (m *Engine) LoadBarsCache() error {
	if m.Opts.NoBarsCache {
		return nil
	}
	raw, err := readFile(m.barsCachePath())
	if err != nil {
		return nil
	}
	var f barsCacheFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil
	}
	if f.Date != m.Opts.Date {
		return nil
	}
	ts := nowSec()
	for code, bars := range f.Bars {
		if len(bars) == 0 {
			continue
		}
		key := barKey{m.Opts.Date, code}
		m.barsMem[key] = bars
		v, ok := f.TS[code]
		if !ok {
			v = ts
		}
		m.barsTS[key] = v
	}
	return nil
}

// SaveBarsCache 落盘日K缓存（只写 dirty 的，其它原样保留）。
func (m *Engine) SaveBarsCache(onlyDirty bool) error {
	if len(m.barsMem) == 0 {
		return nil
	}
	keep := map[string][]Bar{}
	for k, bars := range m.barsMem {
		if k.date != m.Opts.Date {
			continue
		}
		if onlyDirty && !m.barsDirty[k] {
			continue
		}
		keep[k.code] = bars
	}
	if len(keep) == 0 {
		return nil
	}
	fp := m.barsCachePath()
	old := map[string][]Bar{}
	if onlyDirty {
		if raw, err := readFile(fp); err == nil {
			var prev barsCacheFile
			if json.Unmarshal(raw, &prev) == nil && prev.Date == m.Opts.Date {
				old = prev.Bars
			}
		}
		if old == nil {
			old = map[string][]Bar{}
		}
	}
	for c, b := range keep {
		old[c] = b
	}
	tss := map[string]float64{}
	for c := range old {
		v := m.barsTS[barKey{m.Opts.Date, c}]
		if v == 0 {
			v = nowSec()
		}
		tss[c] = tdx.PyRound(v, 7)
	}
	if err := writeFile(fp, marshalNoEscape(barsCacheFile{Date: m.Opts.Date, Bars: old, TS: tss})); err != nil {
		return err
	}
	m.barsDirty = map[barKey]bool{}
	return nil
}

// ---------------- static_cache_YYYYMMDD.json ----------------

// staticKeys 是 save_static_cache 允许的字段（Python 按「rec 里有才写」）。
var staticKeys = []string{"name", "price", "prev_close", "limit_up", "limit_down",
	"float_mv_yi", "turnover", "amount_wan", "src"}

func (m *Engine) staticCachePath() string {
	return joinPath(m.Opts.CacheDir, "static_cache_"+m.Opts.Date+".json")
}

// LoadStaticCache 读回当天已经取过的静态快照（名称/涨停价/流通市值/换手），省掉首轮 1 秒腾讯请求。
func (m *Engine) LoadStaticCache() error {
	if m.Opts.NoStaticCache {
		return nil
	}
	raw, err := readFile(m.staticCachePath())
	if err != nil {
		return nil
	}
	keys, objs, err := decodeObjectOrdered(raw)
	if err != nil {
		return nil
	}
	_ = keys
	var top struct {
		Date string `json:"date"`
	}
	if json.Unmarshal(raw, &top) != nil || top.Date != m.Opts.Date {
		return nil
	}
	stRaw, ok := objs["static"]
	if !ok {
		return nil
	}
	skeys, sobjs, err := decodeObjectOrdered(stRaw)
	if err != nil {
		return nil
	}
	for _, code := range skeys {
		var rec map[string]any
		if json.Unmarshal(sobjs[code], &rec) != nil {
			continue
		}
		if ofFloat(rec["limit_up"]) == 0 {
			continue
		}
		if _, seen := m.Static[code]; seen {
			continue // Python: setdefault，已有的不覆盖
		}
		m.Static[code] = quoteFromStatic(rec)
		m.staticRaw[code] = rec
	}
	return nil
}

// quoteFromStatic 把静态快照记录（Python 的 tx_quotes 字典）转成 Quote。
func quoteFromStatic(rec map[string]any) *Quote {
	q := &Quote{
		PrevClose: ofFloat(rec["prev_close"]),
		LimitUp:   ofFloat(rec["limit_up"]),
		LimitDown: ofFloat(rec["limit_down"]),
		FloatMvYi: ofFloat(rec["float_mv_yi"]),
		Turnover:  ofFloat(rec["turnover"]),
		AmountWan: ofFloat(rec["amount_wan"]),
		Price:     ofFloat(rec["price"]),
	}
	if v, ok := rec["name"]; ok {
		q.Name = normCell(v)
	}
	if v, ok := rec["src"]; ok {
		q.Src = normCell(v)
	}
	if v, ok := rec["code"]; ok {
		q.Code = normCell(v)
	}
	if v, ok := rec["qtime"]; ok {
		q.Qtime = normCell(v)
	}
	// bid/ask 在静态快照文件里不落盘（save_static_cache 只留 9 个字段），
	// 内存里的 static（本轮 tx_quotes 给的）才有，由 Quote.Bid/Ask 直接带上。
	return q
}

// SaveStaticCache 把 dirty 的静态快照写回（未 dirty 的记录原样保留）。
func (m *Engine) SaveStaticCache() error {
	if len(m.staticDirty) == 0 {
		return nil
	}
	fp := m.staticCachePath()
	oldKeys := []string{}
	old := map[string]map[string]any{}
	if raw, err := readFile(fp); err == nil {
		var top struct {
			Date string `json:"date"`
		}
		if json.Unmarshal(raw, &top) == nil && top.Date == m.Opts.Date {
			if _, objs, err := decodeObjectOrdered(raw); err == nil {
				if stRaw, ok := objs["static"]; ok {
					if ks, so, err := decodeObjectOrdered(stRaw); err == nil {
						for _, c := range ks {
							var rec map[string]any
							if json.Unmarshal(so[c], &rec) == nil {
								old[c] = rec
								oldKeys = append(oldKeys, c)
							}
						}
					}
				}
			}
		}
	}
	for code := range m.staticDirty {
		q := m.Static[code]
		if q == nil || q.LimitUp == 0 {
			continue
		}
		if rec, ok := m.staticRaw[code]; ok {
			old[code] = rec
		} else {
			old[code] = map[string]any{
				"name": q.Name, "price": q.Price, "prev_close": q.PrevClose,
				"limit_up": q.LimitUp, "limit_down": q.LimitDown,
				"float_mv_yi": q.FloatMvYi, "turnover": q.Turnover,
				"amount_wan": q.AmountWan, "src": orDash(q.Src),
			}
		}
		if !containsStr(oldKeys, code) {
			oldKeys = append(oldKeys, code)
		}
	}
	if err := writeFile(fp, marshalNoEscape(map[string]any{"date": m.Opts.Date, "static": old})); err != nil {
		return err
	}
	m.staticDirty = map[string]bool{}
	return nil
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// ---------------- zt_pool_bars_cache.json ----------------

type poolCacheFile struct {
	Gap    int                                `json:"gap"`
	Window int                                `json:"window"`
	Saved  string                             `json:"saved"`
	Pool   map[string]map[string]*LianbanInfo `json:"pool"`
}

func (m *Engine) poolCachePath() string {
	return joinPath(m.Opts.CacheDir, POOLCacheFile)
}

// POOLCacheFile 缓存文件名（Python 的 POOL_CACHE_FILE）。
const POOLCacheFile = "zt_pool_bars_cache.json"

// LoadPoolCache 读回上次算过的全市场日线涨停池（跨重启省 20~60 秒，复盘/对拍也能离线跑）。
// 口径参数（gap/window）变了就整体作废，免得新旧混在一起。
func (m *Engine) LoadPoolCache() error {
	if m.Opts.NoPoolCache {
		return nil
	}
	raw, err := readFile(m.poolCachePath())
	if err != nil {
		return nil
	}
	var f poolCacheFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil
	}
	if f.Gap != m.Opts.BoardGap || f.Window != m.Opts.PoolWindow {
		return nil
	}
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	if m.poolCache == nil {
		m.poolCache = map[string]map[string]*LianbanInfo{}
	}
	for d, pool := range f.Pool {
		if pool == nil {
			continue
		}
		if _, seen := m.poolCache[d]; !seen { // setdefault
			m.poolCache[d] = pool
		}
	}
	return nil
}

func (m *Engine) savePoolCache() error {
	// 读缓存必须在 poolMu 里：`PoolBars(Wait=false)` 的后台那一遍扫完会往 poolCache 上贴
	// 新的一天（见 monitor.go 里 poolMu 字段的注释），这里裸遍历就是 concurrent map iteration。
	// marshal 与写盘都在锁外做。
	pool := m.poolCacheForSave()
	return writeFile(m.poolCachePath(), marshalNoEscape(poolCacheFile{
		Gap: m.Opts.BoardGap, Window: m.Opts.PoolWindow, Saved: isoNow(m.nowT()), Pool: pool}))
}

// ---------------- zt_pool_scan_state.json（Go 侧的续扫账本，不与 Python 共用）----------------
//
// 为什么单独一份文件：`zt_pool_bars_cache.json` 是两侧共用的，语义是「**完整**某一天的池」；
// 半份池塞进去，Python 那边（以及我们的 PoolBars 读侧）就会把残缺当结论。
// 续扫账本只描述「问过哪些代码、暂时问到什么」，删了也不影响任何口径。
//
// 为什么只在**每遍结束**时写（scanPool 里）：那是最新鲜的账，且写的时候持 poolScanMu，
// 不必为它另加锁、也不会与并行的那一遍抢同一张 map。代价：进程被硬杀最多丢**一遍**（实测 240 秒）。

const poolScanStateFileName = "zt_pool_scan_state.json"

type poolScanStateFile struct {
	Gap    int                       `json:"gap"`
	Window int                       `json:"window"`
	Saved  string                    `json:"saved"`
	Runs   map[string]*poolRunOnDisk `json:"runs"`
}

// poolRunOnDisk 一组日期（通常就是上一交易日）的续扫进度。
type poolRunOnDisk struct {
	Dates   []string                           `json:"dates"`
	Scanned []string                           `json:"scanned"`
	Got     map[string]map[string]*LianbanInfo `json:"got"`
	Passes  int                                `json:"passes"`
	Seconds float64                            `json:"seconds"` // 已累计墙钟，重启后接着算
}

func (m *Engine) poolScanStatePath() string {
	return joinPath(m.Opts.CacheDir, poolScanStateFileName)
}

// LoadPoolScanState 读回续扫账本。gap/window 与本次不符就整体作废（与 LoadPoolCache 同规矩），
// 日期不是今天也丢掉 —— 昨天的进度对今天没用，留着只会让日志里的「第 N 遍」说不清。
// 只在 boot（单线程）里调。
func (m *Engine) LoadPoolScanState() error {
	if m.Opts.NoPoolCache {
		return nil
	}
	raw, err := readFile(m.poolScanStatePath())
	if err != nil {
		return nil
	}
	var f poolScanStateFile
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	if f.Gap != m.Opts.BoardGap || f.Window != m.Opts.PoolWindow {
		return nil
	}
	if m.poolProg == nil {
		m.poolProg = map[string]*poolProgRec{}
	}
	n := 0
	for key, run := range f.Runs {
		if run == nil || len(run.Dates) == 0 || !poolRunsForDate(run.Dates, m.Opts.Date) {
			continue
		}
		rec := &poolProgRec{dates: run.Dates, scanned: map[string]struct{}{},
			got: map[string]map[string]*LianbanInfo{}, passes: run.Passes,
			started: nowSec() - run.Seconds, resumed: true}
		for _, d := range run.Dates {
			rec.got[d] = map[string]*LianbanInfo{}
		}
		for _, c := range run.Scanned {
			rec.scanned[c] = struct{}{}
		}
		for d, pool := range run.Got {
			if rec.got[d] == nil {
				rec.got[d] = map[string]*LianbanInfo{}
			}
			for c, info := range pool {
				rec.got[d][c] = info
			}
		}
		m.poolProg[key] = rec
		n += len(rec.scanned)
	}
	if n > 0 {
		m.note("涨停池续扫账本：读回 %d 个代码的进度（下次启动不重问）", n)
	}
	return nil
}

// poolRunsForDate 账本里的日期是不是**今天**这次盯盘该用的：上一交易日的选择随日期变，
// 昨天的进度留着只会让「第 N 遍」与代码集都对不上。m.Opts.Date 为空（=今天）时不做这道校验。
func poolRunsForDate(dates []string, optDate string) bool {
	if optDate == "" {
		return true
	}
	for _, d := range dates {
		if d == optDate {
			return false // 扫的是当天自己：这份进度属于上一次运行，重来
		}
	}
	return true
}

// savePoolScanStateLocked 写账本。调用方必须已持 poolScanMu（scanPool 里就是），
// 这样 m.poolProg 不会与正在跑的那一遍对撞。扫完的那一遍会在 scanPool 里把条目删掉。
func (m *Engine) savePoolScanStateLocked() {
	f := poolScanStateFile{Gap: m.Opts.BoardGap, Window: m.Opts.PoolWindow,
		Saved: isoNow(m.nowT()), Runs: map[string]*poolRunOnDisk{}}
	for key, prog := range m.poolProg {
		if prog == nil || len(prog.dates) == 0 {
			continue
		}
		run := &poolRunOnDisk{Dates: prog.dates, Got: prog.got, Passes: prog.passes,
			Seconds: tdxRound(nowSec() - prog.started)}
		run.Scanned = make([]string, 0, len(prog.scanned))
		for c := range prog.scanned {
			run.Scanned = append(run.Scanned, c)
		}
		sort.Strings(run.Scanned)
		f.Runs[key] = run
	}
	if err := writeFile(m.poolScanStatePath(), marshalNoEscape(f)); err != nil && !m.poolProgWarned {
		m.poolProgWarned = true
		m.note("涨停池续扫账本写不下去（只报一次）：%v", err)
	}
}

// poolCacheForSave 锁内拷一份要落盘的池。
// 日历判死的空池是 Go 侧的**推断**（§7-A5），不写进与 Python 共用的
// zt_pool_bars_cache.json：那份文件两侧都读，别把推断当成对方的取数结果传过去。
func (m *Engine) poolCacheForSave() map[string]map[string]*LianbanInfo {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	pool := make(map[string]map[string]*LianbanInfo, len(m.poolCache))
	for d, v := range m.poolCache {
		if m.poolDead[d] {
			continue
		}
		pool[d] = v
	}
	return pool
}

// SavePoolCache 对外版本。
func (m *Engine) SavePoolCache() error { return m.savePoolCache() }

// ---------------- tick_sum_YYYYMMDD.json ----------------

type tickCacheFile struct {
	Date string                 `json:"date"`
	Sum  map[string]*tickSumRec `json:"sum"`
}

// MarshalJSON 输出 [涨停价, 结论五元组, 取数时间, 来源]，与 Python 写出的完全一致。
func (r tickSumRec) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{r.Limit, r.Res, r.TS, r.Src})
}

// UnmarshalJSON 读回 [limit, [ft,fs,opens,mins,segs], ts, src]。
func (r *tickSumRec) UnmarshalJSON(b []byte) error {
	var v []any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if len(v) < 4 {
		return nil // Python 也只认 len(rec)==4
	}
	r.Limit = ofFloat(v[0])
	bs, err := json.Marshal(v[1])
	if err != nil {
		return err
	}
	var res LimitResult
	if err := json.Unmarshal(bs, &res); err != nil {
		return err
	}
	r.Res = res
	r.TS = ofFloat(v[2])
	r.Src = normCell(v[3])
	return nil
}

func (m *Engine) tickSumPath() string {
	return joinPath(m.Opts.CacheDir, "tick_sum_"+m.Opts.Date+".json")
}

// LoadTickCache 盘中重启时把当天已分析过的逐笔结论读回来（省掉 36 毫秒/只的分笔请求）。
// 注意 Python 这里判的是 args.no_bars_cache（不是 no_tick_cache），照搬别改。
func (m *Engine) LoadTickCache() error {
	if m.Opts.NoBarsCache {
		return nil
	}
	raw, err := readFile(m.tickSumPath())
	if err != nil {
		return nil
	}
	var f tickCacheFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil
	}
	if f.Date != m.Opts.Date {
		return nil
	}
	for code, rec := range f.Sum {
		if rec == nil {
			continue
		}
		m.tickSum[tickKey{m.Opts.Date, code}] = rec
	}
	return nil
}

// SaveTickCache 落盘逐笔结论（合并旧文件，不清空别的代码）。
func (m *Engine) SaveTickCache() error {
	if !m.tickSumDirty {
		return nil
	}
	keep := map[string]*tickSumRec{}
	for k, v := range m.tickSum {
		if k.date == m.Opts.Date {
			keep[k.code] = v
		}
	}
	if len(keep) == 0 {
		return nil
	}
	fp := m.tickSumPath()
	old := map[string]*tickSumRec{}
	if raw, err := readFile(fp); err == nil {
		var prev tickCacheFile
		if json.Unmarshal(raw, &prev) == nil && prev.Date == m.Opts.Date {
			old = prev.Sum
		}
	}
	if old == nil {
		old = map[string]*tickSumRec{}
	}
	for c, v := range keep {
		old[c] = v
	}
	if err := writeFile(fp, marshalNoEscape(tickCacheFile{Date: m.Opts.Date, Sum: old})); err != nil {
		return err
	}
	m.tickSumDirty = false
	return nil
}

// LoadAllCaches 按 Python __init__ 的顺序读四份缓存：pool → bars → tick → static。
// 后面挂一份 Go 自己的续扫账本（不属于 Python 那四份，也不与它共用文件）。
func (m *Engine) LoadAllCaches() {
	m.LoadPoolCache()
	m.LoadPoolScanState()
	m.LoadBarsCache()
	m.LoadTickCache()
	m.LoadStaticCache()
}

// SaveAllCaches 对应 one_round 里每 20 轮 + finalize 的落盘三连。
func (m *Engine) SaveAllCaches() {
	m.SaveBarsCache(true)
	m.SaveTickCache()
	m.SaveStaticCache()
}

// ---------------- 周期落盘（复盘 §7-E1）----------------

// DefaultCacheFlushGap 周期落盘的最小间隔（秒）。
//
// 为什么是 45 秒：这条的用途是「进程被杀也别丢当天」。Python 那边的节奏是**每 20 轮**
// （`one_round`），而 Go 的轮周期是可配的 `--interval`（默认 2 秒）—— 照抄 20 轮就等于
// 把落盘频率绑在节奏上：--interval 500 时每 10 秒写一次 3.8 MB 的 state，--interval 5000
// 时 100 秒才写一次，两头都不是我们要的。按墙钟定死一个数，代价就与 --interval 解耦：
//   - 45 秒 → 最坏丢约 45 秒的观察（一天里 bars/tick/static 的重取成本 ≈ 每只一次请求）；
//   - 一次全量写 ≈ 5 MB（state 3.8 MB + 三份缓存），摊到 45 秒 ≈ 110 KB/秒，机械盘也扛得住；
//   - 再小（10 秒）就把「兜底落盘」变成了主要 IO，盘中每轮的日志会被写盘挤慢。
const DefaultCacheFlushGap = 45.0

// CacheFlushReport 一次「该不该落、落了什么」的结论（api 层直接打进日志，现场能数）。
type CacheFlushReport struct {
	Wrote  bool   // 这一轮真的写盘了
	Kind   string // 分类：off/init/clean/wait/wrote/failed —— 日志按它去重（Reason 里带数字，每轮都变）
	Reason string // 没写的原因，或写了几样东西的摘要
	Bars   int    // 落盘的日K 条数（dirty）
	Tick   int    // 逐笔结论：1=有落盘
	Static int    // 静态快照条数（dirty）
	State  bool   // 断点状态 state_<date>.json 有没有跟着写
}

// cacheFlushGap 周期落盘的间隔；Options.CacheFlushSec 可配。
//   - 0    → DefaultCacheFlushGap
//   - <0   → 负数：关掉周期落盘（回到旧行为，只在 Stop() 写）
func (m *Engine) cacheFlushGap() time.Duration {
	sec := m.Opts.CacheFlushSec
	if sec == 0 {
		sec = int(DefaultCacheFlushGap)
	}
	if sec < 0 {
		return -1
	}
	return time.Duration(sec) * time.Second
}

// cachesDirty 现在有几样东西是「改了但还没落盘」的。
// 涨停池（zt_pool_bars_cache.json）**不在这里**：`runPool` 每次算完新池就当场
// `savePoolCache()`，从来不会留着等周期落盘（复盘 §7-E1 里唯一已经落盘的一份）。
func (m *Engine) cachesDirty() (bars, tick, static int, state bool) {
	bars = len(m.barsDirty)
	if m.tickSumDirty {
		tick = 1
	}
	static = len(m.staticDirty)
	// state 的脏判据用轮次：一轮扫描必然动过 State（哪怕只是价格列），
	// 比给每行加脏标记便宜得多，也不会漏 —— 代价只是「有轮次就写一次」，而这件事本身已经被
	// 时间闸门限制成最多每 gap 一次。
	state = m.RoundNo != m.stateSavedRound
	return bars, tick, static, state
}

// FlushCachesIfDue 周期落盘（复盘 §7-E1）。**只在扫描 goroutine 里调**：
// Engine 按契约不是并发安全的（barsDirty/staticDirty/tickSum 都是裸 map），
// 落盘要读它们，所以调用方必须是那个唯一在改它们的人 —— 见 api.EngineSource.loop。
//
// 两条闸门，缺一不可：
//  1. **有脏数据**（cachesDirty）：没脏就一个字节都不写（别让它每轮都写盘）；
//  2. **距上次落盘 ≥ Options.CacheFlushSec**（默认 45 秒）：脏了但没到点就等下一轮。
//
// 第一次调用只记基准时刻（刚启动那会儿缓存是刚从盘上读回来的，写回去是纯浪费）。
func (m *Engine) FlushCachesIfDue() CacheFlushReport {
	gap := m.cacheFlushGap()
	if gap < 0 {
		return CacheFlushReport{Kind: "off", Reason: "周期落盘已关（CacheFlushSec<0）"}
	}
	now := m.now()
	if !m.cacheFlushInit {
		m.cacheFlushInit = true
		m.cacheLastFlush = now
		return CacheFlushReport{Kind: "init", Reason: "记下周期落盘基准时刻"}
	}
	bars, tick, static, state := m.cachesDirty()
	if bars+tick+static == 0 && !state {
		return CacheFlushReport{Kind: "clean", Reason: "没有脏数据"}
	}
	wait := float64(gap) / float64(time.Second)
	if now-m.cacheLastFlush < wait {
		return CacheFlushReport{Kind: "wait", Reason: fmt.Sprintf("脏了但没到点（距上次 %.1fs < %.0fs）",
			now-m.cacheLastFlush, wait)}
	}
	rep := CacheFlushReport{Wrote: true, Kind: "wrote", Bars: bars, Tick: tick, Static: static, State: state}
	m.SaveBarsCache(true)
	m.SaveTickCache()
	m.SaveStaticCache()
	if state {
		if err := m.SaveState(); err != nil {
			rep.Kind = "failed"
			rep.Reason = fmt.Sprintf("落盘 bars=%d tick=%d static=%d state=失败:%v", bars, tick, static, err)
			m.cacheLastFlush = now // 写失败也要推进基准，否则每轮重试一个坏掉的路径
			return rep
		}
	}
	m.cacheLastFlush = now
	rep.Reason = fmt.Sprintf("已落盘 bars=%d tick=%d static=%d state=%v", bars, tick, static, state)
	return rep
}
