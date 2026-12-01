package tdx

import (
	"sort"
	"strings"
)

// LimitTicks 用逐笔成交重建的涨停段时间线（移植 analyze_limit_ticks）。
// MarshalJSON 输出 [首次触板, 首次封住, 开板次数, 封板分钟数, [[起,止,笔数],...]]，
// 与 Python 版返回的元组一一对应，便于对拍。
type LimitTicks struct {
	FirstTouch string
	FirstSeal  string
	Opens      int
	Minutes    int
	Segs       [][3]any // [起, 止, 笔数]
}

func (l LimitTicks) MarshalJSON() ([]byte, error) {
	ft := any(nil)
	if l.FirstTouch != "" {
		ft = l.FirstTouch
	}
	fs := any(nil)
	if l.FirstSeal != "" {
		fs = l.FirstSeal
	}
	return marshalArray([]any{ft, fs, l.Opens, l.Minutes, l.Segs})
}

// hhmm 把 'HH:MM' 变成分钟数。
func hhmm(s string) int {
	if len(s) < 5 {
		return 0
	}
	return atoiQuick(s[:2])*60 + atoiQuick(s[3:5])
}

func atoiQuick(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			break
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

// LimitOpts 是 AnalyzeLimitTicks 的参数；零值不代表「用默认」，要默认请用 DefaultLimitOpts。
type LimitOpts struct {
	HoldCnt  int
	BreakCnt int
	Eps      float64
	Cutoff   string
}

// DefaultLimitOpts 参数已按东财涨停池标定（README §参数）。
func DefaultLimitOpts() LimitOpts {
	return LimitOpts{HoldCnt: 2, BreakCnt: 4, Eps: 0.004, Cutoff: "15:01"}
}

// AnalyzeLimitTicks 用默认参数。
func AnalyzeLimitTicks(ticks []Tick, limit float64) LimitTicks {
	return AnalyzeLimitTicksOpts(ticks, limit, DefaultLimitOpts())
}

// AnalyzeLimitTicksOpts 用逐笔成交重建涨停段时间线。
func AnalyzeLimitTicksOpts(ticks []Tick, limit float64, o LimitOpts) LimitTicks {
	holdCnt, breakCnt, eps := o.HoldCnt, o.BreakCnt, o.Eps
	cutoff := o.Cutoff
	if cutoff == "" {
		cutoff = "15:01"
	}
	seq := make([]Tick, 0, len(ticks))
	for _, t := range ticks {
		if t.Vol > 0 && t.Time < cutoff {
			seq = append(seq, t)
		}
	}
	type seg struct {
		a, b string
		n    int
	}
	var segs []seg
	var cur *seg
	lowRun := 0
	for _, t := range seq {
		if t.Price >= limit-eps {
			if cur == nil {
				cur = &seg{a: t.Time, b: t.Time, n: 0}
			} else if lowRun >= breakCnt {
				segs = append(segs, *cur)
				cur = &seg{a: t.Time, b: t.Time, n: 0}
			}
			cur.b = t.Time
			cur.n++
			lowRun = 0
		} else if cur != nil {
			lowRun++
			if lowRun >= breakCnt {
				segs = append(segs, *cur)
				cur = nil
				lowRun = 0
			}
		}
	}
	if cur != nil {
		segs = append(segs, *cur)
	}

	res := LimitTicks{}
	if len(segs) > 0 {
		res.FirstTouch = segs[0].a
	}
	for _, s := range segs {
		if s.n >= holdCnt || s.b != s.a {
			res.FirstSeal = s.a
			break
		}
	}
	res.Opens = len(segs) - 1
	if res.Opens < 0 {
		res.Opens = 0
	}
	minutes := 0
	for _, s := range segs {
		a := hhmm(s.a)
		b := hhmm(s.b)
		d := b - a + 1
		if d < 1 {
			d = 1
		}
		minutes += d
	}
	res.Minutes = minutes
	res.Segs = make([][3]any, 0, len(segs))
	for _, s := range segs {
		res.Segs = append(res.Segs, [3]any{s.a, s.b, s.n})
	}
	return res
}

// SortTicksByTime 稳定按时间排序（不同站点翻页顺序不一致，Python 版也这么做）。
func SortTicksByTime(ticks []Tick) {
	sort.SliceStable(ticks, func(i, j int) bool { return ticks[i].Time < ticks[j].Time })
}

// IsBoardCode 判断是不是「板块/指数」代码（88 开头）。
func IsBoardCode(code string) bool { return strings.HasPrefix(code, "88") }
