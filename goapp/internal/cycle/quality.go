package cycle

// quality_score / time_decay —— 对应 sector_cycle.py 的同名函数。

import "math"

// QualityWeights 是 quality_score 里的因子权重（**顺序就是 used 的顺序**，不能改）。
var QualityWeights = []struct {
	Key string
	W   float64
}{
	{"缩量", 0.25},
	{"不破位", 0.25},
	{"龙头回封", 0.25},
	{"低位抗跌", 0.15},
	{"大单净额", 0.10},
}

// Quality 是 quality_score 的返回值（score/parts/used/text）。
type Quality struct {
	Score float64            `json:"score"`
	Parts map[string]float64 `json:"parts"`
	Used  []string           `json:"used"`
	Text  string             `json:"text"`
}

// QualityScore 对应 quality_score(row, cfg=None)：
// 分歧日（S2）的「承接质量分」0~100：缩量 / 不破位 / 龙头回封 / 低位抗跌 / 大单净额。
//
// 缺项的因子自动剔除并把权重归一化（宁可少算，不瞎补）。
func QualityScore(row *Row, cfg map[string]any) *Quality {
	_ = ResolveCfg(cfg) // Python 里 cfg 合并了但没被使用，照搬
	idx := row.Idx()
	parts := map[string]float64{}

	vr := idx.Get("vol_ratio")
	if pyTruthy(vr) {
		v, _ := pyNum(vr)
		parts["缩量"] = math.Max(0.0, math.Min(1.0, 1.0-(v-0.8)/0.5))
	}
	c := idx.Opt("close")
	ma5 := idx.Opt("ma5")
	ma10 := idx.Opt("ma10")
	if c != nil && *c != 0 && ma5 != nil && *ma5 != 0 && ma10 != nil && *ma10 != 0 {
		if *c < *ma10 {
			parts["不破位"] = 0.0
		} else {
			span := *ma5 - *ma10
			if span == 0 {
				span = 1e-9
			}
			parts["不破位"] = math.Max(0.0, math.Min(1.0, (*c-*ma10)/span))
		}
	}
	if rs := row.Get("leader_resealed"); rs != nil {
		keep := row.Get("seal_keep")
		base := 0.0
		if pyTruthy(rs) {
			base = 1.0
		}
		kv := 1.0 // (keep or 1.0)
		if pyTruthy(keep) {
			kv, _ = pyNum(keep)
		}
		parts["龙头回封"] = base * (0.6 + 0.4*math.Max(0.0, math.Min(1.0, kv/0.6)))
	}
	if lbAny := row.Get("low_beat"); lbAny != nil {
		lbv := 0.0
		if pyTruthy(lbAny) {
			lbv, _ = pyNum(lbAny)
		}
		parts["低位抗跌"] = math.Max(0.0, math.Min(1.0, lbv/2.0))
	}
	if bnAny := row.Get("big_net_ratio"); bnAny != nil {
		bnv := 0.0
		if pyTruthy(bnAny) {
			bnv, _ = pyNum(bnAny)
		}
		parts["大单净额"] = math.Max(0.0, math.Min(1.0, bnv/10.0))
	}

	used := make([]string, 0, len(QualityWeights))
	wmap := map[string]float64{}
	for _, w := range QualityWeights {
		wmap[w.Key] = w.W
		if _, ok := parts[w.Key]; ok {
			used = append(used, w.Key)
		}
	}
	var tot float64
	var acc float64
	for _, k := range used {
		tot += wmap[k]
	}
	if tot == 0 {
		tot = 1.0
	}
	for _, k := range used {
		acc += parts[k] * wmap[k]
	}
	score := 100.0 * acc / tot

	rounded := make(map[string]float64, len(parts))
	for k, v := range parts {
		rounded[k] = pyRound(v, 3)
	}
	text := ""
	for i, k := range used {
		if i > 0 {
			text += " "
		}
		// 注意：Python 用的是**未取整**的 parts[k]（round(v,3) 只作用于返回的 parts 字典）
		text += k + fmtFloat(parts[k]*100, 0) + "%"
	}
	if text == "" {
		text = "无因子"
	}
	return &Quality{Score: pyRound(score, 1), Parts: rounded, Used: used, Text: text}
}

// TimeDecay 对应 time_decay(days_since_s1, cfg=None)：
// 距 S1 启动的时间衰减（0~1）：越久二阶段成功率越低。
func TimeDecay(daysSinceS1 any, cfg map[string]any) float64 {
	cfg = ResolveCfg(cfg)
	if daysSinceS1 == nil {
		return 1.0
	}
	d, ok := pyNum(daysSinceS1)
	if !ok {
		return 1.0 // Python 这里会 TypeError；夹具里不会出现
	}
	if d <= 0 {
		return 1.0
	}
	return math.Pow(0.5, d/float64(cfgF(cfg, "decay_half_days")))
}
