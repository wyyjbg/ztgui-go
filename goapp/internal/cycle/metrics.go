package cycle

// 纯函数：从日 K / 日度指标算相位（对应 sector_cycle.py 的 _pct / session_progress /
// index_metrics / strength_of / evidence_of）。

import (
	"encoding/json"
	"math"
	"strings"
	"time"
)

// pct 对应 _pct(a, b)：`(a/b - 1.0) * 100.0 if b else 0.0`。
// 注意 Python 的 `if b` 是假值判断：0、0.0、None 都走 0.0 分支。
func pct(a, b float64) float64 {
	if b == 0 {
		return 0.0
	}
	return (a/b - 1.0) * 100.0
}

// pctOf 对应 _pct 但入参可空（b 为 nil/假 → 0.0）。
func pctOf(a any, b any) float64 {
	av, ok := pyNum(a)
	if !ok {
		av = 0
	}
	if !pyTruthy(b) {
		return 0.0
	}
	bv, _ := pyNum(b)
	return pct(av, bv)
}

// SessionProgressHM 对应 session_progress(now)：当日已交易分钟 / 240（0.05~1.0）。
//
// 20261113 短剧游戏的事故：12:38 时当天成交额只有半天，直接和 20 日「全天」均量比
// 得到 0.9，S3 的量能条件（≥1.0）就永远过不了，修复被漏判。
//
// hm 是 Python 里 `now.strftime('%H%M')` 的结果（4 位），也接受 'HH:MM'（去掉冒号）。
func SessionProgressHM(hm string) float64 {
	hm = strings.ReplaceAll(hm, ":", "")
	if len(hm) < 4 {
		hm = hm + strings.Repeat("0", 4-len(hm)) // 兜底，Python 的 strftime 一定给 4 位
	}
	h, _ := pyInt(hm[:2])
	mi, _ := pyInt(hm[2:4])
	m := int(h)*60 + int(mi)
	var mins float64
	switch {
	case m < 9*60+30:
		mins = 5.0
	case m <= 11*60+30:
		mins = float64(m - (9*60 + 30))
	case m < 13*60:
		mins = 120.0
	case m <= 15*60:
		mins = 120.0 + float64(m-13*60)
	default:
		mins = 240.0
	}
	return math.Max(0.05, math.Min(1.0, mins/240.0))
}

// SessionProgress 对应 `session_progress(now)`（now 为零值时取当前时间，
// 等同 Python 的 `now = now or dt.datetime.now()`）。
func SessionProgress(now time.Time) float64 {
	if now.IsZero() {
		now = time.Now()
	}
	return SessionProgressHM(now.Format("1504"))
}

// IndexMetrics 对应 index_metrics(bars, idx=-1, vol_win=20, progress=1.0)。
// 返回空 Idx（JSON 里就是 {}）表示数据不足。
//
// Python 里的 `highs = [b['h'] for b in bars]` 算出来没用上，这里同样不保留（不读 H）。
func IndexMetrics(bars []Bar, idx int, volWin int, progress float64) *Idx {
	if len(bars) < 2 {
		return NewIdx()
	}
	if idx < 0 {
		idx = len(bars) + idx
	}
	if idx < 1 || idx >= len(bars) {
		return NewIdx()
	}
	closes := make([]float64, len(bars))
	amts := make([]float64, len(bars))
	for i, b := range bars {
		closes[i] = b.C
		amts[i] = b.A // Python: b.get('a') or 0.0（缺失/null → 0）
	}
	c := closes[idx]
	prev := closes[idx-1]
	chg := pct(c, prev)
	// ma(k) = sum(closes[max(0, idx-k+1):idx+1]) / min(k, idx+1)
	ma := func(k int) float64 {
		lo := idx - k + 1
		if lo < 0 {
			lo = 0
		}
		var sum float64
		for _, v := range closes[lo : idx+1] {
			sum += v
		}
		div := k
		if idx+1 < div {
			div = idx + 1
		}
		return sum / float64(div)
	}
	ma5, ma10, ma20 := ma(5), ma(10), ma(20)
	lo := idx - volWin
	if lo < 0 {
		lo = 0
	}
	var base []float64
	for _, a := range amts[lo:idx] {
		if a > 0 {
			base = append(base, a)
		}
	}
	var volRatio float64
	if len(base) > 0 && amts[idx] != 0 {
		var sum float64
		for _, a := range base {
			sum += a
		}
		volRatio = amts[idx] / (sum / float64(len(base)))
	} else {
		volRatio = 1.0
	}
	if progress != 0 && progress < 1.0 { // 盘中：按已交易时间折算成「全天口径」
		volRatio /= math.Max(0.2, progress)
	}
	b := bars[idx]
	var up, dn float64
	if b.Up != nil {
		up = *b.Up
	}
	if b.Down != nil {
		dn = *b.Down
	}
	var upRatio *float64
	if up+dn != 0 {
		v := 100.0 * up / (up + dn)
		upRatio = &v
	}
	wLo := idx - 4
	if wLo < 0 {
		wLo = 0
	}
	window := closes[wLo : idx+1]
	hi5 := c
	for _, v := range window {
		if v > hi5 {
			hi5 = v
		}
	}
	dd5 := pct(c, hi5)
	out := NewIdx()
	out.Set("close", numJSON(c))
	out.Set("chg", numJSON(chg))
	if idx >= 5 {
		out.Set("chg5", numJSON(pct(c, closes[idx-5])))
	} else {
		out.Set("chg5", nil)
	}
	out.Set("ma5", numJSON(ma5))
	out.Set("ma10", numJSON(ma10))
	out.Set("ma20", numJSON(ma20))
	out.Set("above5", c >= ma5)
	out.Set("above10", c >= ma10)
	out.Set("above20", c >= ma20)
	out.Set("vol_ratio", numJSON(volRatio))
	if upRatio == nil {
		out.Set("up_ratio", nil)
	} else {
		out.Set("up_ratio", numJSON(*upRatio))
	}
	out.Set("dd5", numJSON(dd5))
	out.Set("hi5", numJSON(hi5))
	out.Set("amount", numJSON(amts[idx]))
	return out
}

// numJSON 把 float64 放进 map（NaN/Inf 按 null，避免 json.Marshal 报错）。
// Go 的 float64 序列化是最短可还原形式，与 Python 的 float repr 同规则。
func numJSON(f float64) any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return f
}

// StrengthOf 对应 strength_of(idx, zt_n, lb, up, zt_avg=None, cfg=None)：
// 板块当前「健康度」0~100（跨相位可比，用于排序/过滤，也是 S3 的第二道闸）。
//
// 成分（注意 docstring 写的是 30/20/20/15/15，代码实际是 0.30/0.20/0.25/0.125/0.125，
// 以代码为准）：涨停相对 20 日均量 + 最高连板 + 宽度 + 量能 + 均线位置。
//
// up / ztAvg 传 any 是为了复刻 Python 的 `up is not None` 与 `zt_avg or 3.0`
// （zt_avg==0.0 时按 3.0 算）。cfg 在 Python 里没被用到，保留入参以对齐签名。
func StrengthOf(idx *Idx, ztN int64, lb int64, up any, ztAvg any, cfg map[string]any) float64 {
	_ = cfg
	den, ok := pyNum(ztAvg)
	if !ok || den == 0 { // float(zt_avg or 3.0)
		den = 3.0
	}
	ztRatio := float64(ztN) / math.Max(3.0, den)

	var maScore float64
	c := idx.Opt("close")
	ma5 := idx.Opt("ma5")
	ma10 := idx.Opt("ma10")
	ma20 := idx.Opt("ma20")
	switch {
	case c != nil && *c != 0 && ma5 != nil && *ma5 != 0 && *c >= *ma5:
		maScore = 1.0
	case c != nil && *c != 0 && ma10 != nil && *ma10 != 0 && *c >= *ma10:
		maScore = 0.6
	case c != nil && *c != 0 && ma20 != nil && *ma20 != 0 && *c >= *ma20:
		maScore = 0.2
	}
	volRatio := idx.Get("vol_ratio")
	vol := minF(1.0, pyOr(volRatio, 0)/1.5)
	breadth := 50.0
	if up != nil {
		if s, ok2 := up.(string); ok2 && s == "" {
			breadth = 0 // float('') 在 Python 会抛；夹具里不会出现
		} else {
			f, _ := pyNum(up)
			breadth = f
		}
	}
	breadth /= 100.0
	raw := 100.0 * (0.30*minF(1.0, ztRatio) + 0.20*minF(1.0, float64(lb)/4.0) +
		0.25*breadth + 0.125*vol + 0.125*maScore)
	return pyRound(raw, 1)
}

// Evidence 对应 evidence_of 返回的四条证据（键名固定，顺序也固定，
// classify 的 reason 里 `'/'.join(k for k, v in ev.items() if v)` 依赖这个顺序）。
type Evidence struct {
	E1 bool `json:"E1回撤"`
	E2 bool `json:"E2涨停衰减"`
	E3 bool `json:"E3宽度掉"`
	E4 bool `json:"E4高度断板"`
}

// Keys 是 evidence 的键顺序（Python dict 插入序）。
var EvidenceKeys = []string{"E1回撤", "E2涨停衰减", "E3宽度掉", "E4高度断板"}

// Pairs 按插入顺序给出键值（供 reason 拼接）。
func (e Evidence) Pairs() []struct {
	Key string
	Val bool
} {
	return []struct {
		Key string
		Val bool
	}{
		{"E1回撤", e.E1},
		{"E2涨停衰减", e.E2},
		{"E3宽度掉", e.E3},
		{"E4高度断板", e.E4},
	}
}

// Votes 对应 `sum(1 for v in ev.values() if v)`。
func (e Evidence) Votes() int {
	n := 0
	for _, p := range e.Pairs() {
		if p.Val {
			n++
		}
	}
	return n
}

func (e Evidence) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, p := range e.Pairs() {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		b.WriteString(p.Key)
		b.WriteString(`":`)
		if p.Val {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

func (e *Evidence) UnmarshalJSON(data []byte) error {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	e.E1 = pyTruthy(m["E1回撤"])
	e.E2 = pyTruthy(m["E2涨停衰减"])
	e.E3 = pyTruthy(m["E3宽度掉"])
	e.E4 = pyTruthy(m["E4高度断板"])
	return nil
}

// EvidenceOf 对应 evidence_of(row, prev, cfg=None)：把「分歧」的四条证据算出来。
// prev 传 nil 等价 Python 的 prev=None 或 prev={}（假值）。
func EvidenceOf(row *Row, prev *Row, cfg map[string]any) Evidence {
	cfg = ResolveCfg(cfg)
	idx := row.Idx()
	var pidx *Idx
	prevOK := pyTruthy(prev)
	if prevOK {
		pidx = prev.Idx()
	} else {
		pidx = NewIdx()
	}
	_ = pidx // Python 里 pidx 也是算了不用（prev.get('idx') or {}），照搬
	zt := row.ZtN()
	pzt := zt
	if prevOK {
		pzt = prev.ZtN()
	}
	lb := row.LbMax()
	plb := lb
	if prevOK {
		plb = prev.LbMax()
	}
	dd := idx.Opt("dd5")
	up := idx.Opt("up_ratio")

	e1 := false
	if dd != nil {
		// -cfg['s2_dd_hi'] <= dd <= -cfg['s2_dd_lo']
		lo := -cfgF(cfg, "s2_dd_hi")
		hi := -cfgF(cfg, "s2_dd_lo")
		e1 = *dd >= lo && *dd <= hi
	}
	e2 := (pzt >= 3 && float64(zt) <= float64(pzt)*(1-cfgF(cfg, "s2_zt_drop"))) ||
		(pzt >= 3 && zt <= pzt-3)
	e3 := false
	if up != nil {
		e3 = *up < cfgF(cfg, "s2_up")
	}
	e4 := plb >= 2 && lb < plb
	return Evidence{E1: e1, E2: e2, E3: e3, E4: e4}
}
