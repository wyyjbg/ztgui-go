package engine

import (
	"encoding/json"

	"dingpan/internal/tdx"
)

// LimitSeg 一段「封在涨停价上」的时间线 [起, 止, 笔数]。
// MarshalJSON 输出数组，和 Python analyze_limit_ticks 返回的元组序列一致。
type LimitSeg struct {
	A string
	B string
	N int
}

func (s LimitSeg) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{s.A, s.B, s.N})
}

func (s *LimitSeg) UnmarshalJSON(b []byte) error {
	var v []any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if len(v) >= 1 {
		s.A = normCell(v[0])
	}
	if len(v) >= 2 {
		s.B = normCell(v[1])
	}
	if len(v) >= 3 {
		s.N = int(ofFloat(v[2]))
	}
	return nil
}

// LimitResult 逐笔重建的涨停段时间线，对应 analyze_limit_ticks 的五元组
// (首次触板, 首次封住, 开板次数, 封板分钟数, [(起,止,笔数),...])；
// JSON 形态就是数组，便于与金标准对拍、也便于直接进 tick_sum_YYYYMMDD.json。
type LimitResult struct {
	FirstTouch string // '' = Python 的 None
	FirstSeal  string // '' = Python 的 None
	Opens      int
	Minutes    int
	Segs       []LimitSeg
}

func (r LimitResult) MarshalJSON() ([]byte, error) {
	ft := any(nil)
	if r.FirstTouch != "" {
		ft = r.FirstTouch
	}
	fs := any(nil)
	if r.FirstSeal != "" {
		fs = r.FirstSeal
	}
	segs := r.Segs
	if segs == nil {
		segs = []LimitSeg{}
	}
	return json.Marshal([]any{ft, fs, r.Opens, r.Minutes, segs})
}

func (r *LimitResult) UnmarshalJSON(b []byte) error {
	var v []any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if len(v) >= 1 {
		r.FirstTouch = normCell(v[0])
	}
	if len(v) >= 2 {
		r.FirstSeal = normCell(v[1])
	}
	if len(v) >= 3 {
		r.Opens = int(ofFloat(v[2]))
	}
	if len(v) >= 4 {
		r.Minutes = int(ofFloat(v[3]))
	}
	if len(v) >= 5 {
		l, _ := v[4].([]any)
		for _, it := range l {
			var s LimitSeg
			bs, err := json.Marshal(it)
			if err != nil {
				continue
			}
			if err := json.Unmarshal(bs, &s); err == nil {
				r.Segs = append(r.Segs, s)
			}
		}
	}
	return nil
}

// DefaultTickOpts 逐笔参数（已按东财涨停池标定：hold>=2、break>=4）。
func DefaultTickOpts() tdx.LimitOpts { return tdx.DefaultLimitOpts() }

// AnalyzeLimitTicks 复用 tdx 包（P0 已字节级对拍），只做类型转换。
func AnalyzeLimitTicks(ticks []tdx.Tick, limit float64, o tdx.LimitOpts) LimitResult {
	if o.HoldCnt == 0 && o.BreakCnt == 0 && o.Eps == 0 {
		o = DefaultTickOpts()
	}
	return FromTDX(tdx.AnalyzeLimitTicksOpts(ticks, limit, o))
}

// FromTDX 把 tdx.LimitTicks 换成 engine.LimitResult（Segs 元素类型不同）。
func FromTDX(l tdx.LimitTicks) LimitResult {
	out := LimitResult{FirstTouch: l.FirstTouch, FirstSeal: l.FirstSeal,
		Opens: l.Opens, Minutes: l.Minutes, Segs: make([]LimitSeg, 0, len(l.Segs))}
	for _, s := range l.Segs {
		out.Segs = append(out.Segs, LimitSeg{A: normCell(s[0]), B: normCell(s[1]),
			N: int(ofFloat(s[2]))})
	}
	return out
}
