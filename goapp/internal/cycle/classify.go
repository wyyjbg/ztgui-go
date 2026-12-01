package cycle

// classify —— 日度指标序列（升序）→ 每根的相位。对应 sector_cycle.py 的 classify。
//
// 状态机变量逐个照搬（phase / phase_start / diverge_high / diverge_close / zt_peak /
// weak_streak / below_ma10_streak / up_low_streak / s1_start_i），不做任何「优化」。
//
// 20261113 重做（短剧游戏被判 S9 的教训）：
//   · S2 用「四条证据投票 ≥2」，不再靠单一指标；
//   · S9 只在「破 ma20 / 连续 2 天收在 ma10 下方 / 连续 2 天弱」时成立，单日弱一律不算；
//   · 断板率带样本量保护（昨日涨停 <5 只时改用绝对家数），4 只票的 100% 不再等于退潮；
//   · S3 四条硬条件 + 强度阈值 + 3 天超时；进出场用不同阈值（迟滞，防一天一跳）；
//   · 输出新增 strength / days_in_phase / evidence / provisional。

import (
	"math"
	"strings"
)

// fmtUp 对应 classify 里的 `fmt_up = lambda v: ('%.0f%%' % v) if v is not None else '-'`。
func fmtUp(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmtFloat(*v, 0) + "%"
}

// Classify 对应 classify(rows, cfg=None) -> list[dict]。
// 返回的每一行是 classify 的输出 dict（键：date/phase/prev/reason/strength/
// days_in_phase/evidence/provisional/members/zt_density/divergent）。
func Classify(rows []*Row, cfg map[string]any) []*Row {
	cfg = ResolveCfg(cfg)
	out := make([]*Row, 0, len(rows))
	phase := "S0"
	phaseStart := 0
	var divergeHigh *float64 // 分歧前高点（收盘）
	var divergeClose *float64
	ztPeak := int64(0) // 一阶段峰值涨停（S3 的「活口」基准）
	s1StartI := -1     // Python 里也是只赋值不使用，照搬保留
	weakStreak := 0
	belowMa10Streak := 0
	upLowStreak := 0

	for i, r := range rows {
		idx := r.Idx()
		zt := r.ZtN()
		lb := r.LbMax()
		broken := r.BrokenRate() // *float64，nil = Python None
		c := idx.Opt("close")
		up := idx.Opt("up_ratio")
		vr := idx.NumOr("vol_ratio", 1.0)
		chg := idx.NumOr("chg", 0.0)
		chg5 := idx.Opt("chg5")
		dd := idx.Opt("dd5")
		ma5 := idx.Opt("ma5")
		ma10 := idx.Opt("ma10")
		ma20 := idx.Opt("ma20")

		var prev *Row
		if i > 0 {
			prev = rows[i-1]
		}
		// Python: prev = rows[i-1] if i>0 else {}；后面全用 `if prev` 判真假
		prevOK := pyTruthy(prev)
		prevIdx := NewIdx()
		if prevOK {
			prevIdx = prev.Idx()
		}
		prevZt := zt
		if prevOK {
			prevZt = prev.ZtN()
		}
		prevChg := 0.0
		if prevOK {
			prevChg = prevIdx.NumOr("chg", 0.0)
		}
		var prevClose *float64
		if prevOK {
			prevClose = prevIdx.Opt("close")
		}

		// hist = [int(x.get('zt_n') or 0) for x in rows[max(0, i-20):i]]
		hLo := i - 20
		if hLo < 0 {
			hLo = 0
		}
		var ztAvg float64
		if i > hLo {
			var sum int64
			for _, x := range rows[hLo:i] {
				sum += x.ZtN()
			}
			ztAvg = float64(sum) / float64(i-hLo)
		} else {
			ztAvg = float64(zt)
		}
		ztRatio := float64(zt) / math.Max(3.0, ztAvg)
		strength := StrengthOf(idx, zt, lb, idx.Get("up_ratio"), ztAvg, cfg)
		var prevForEv *Row
		if prevOK {
			prevForEv = prev
		}
		ev := EvidenceOf(r, prevForEv, cfg)
		votes := ev.Votes()

		// 连续弱 / 连续破位（小样本保护：断板率只在昨日涨停足够多时才参与）
		weakPart1 := true
		if up != nil {
			weakPart1 = *up < cfgF(cfg, "s9_up")
		}
		weak := (weakPart1 && chg < 0) || ztRatio <= cfgF(cfg, "s9_zt_ratio")
		if weak {
			weakStreak++
		} else {
			weakStreak = 0
		}
		below10 := c != nil && ma10 != nil && *ma10 != 0 && *c < *ma10*0.98
		if below10 {
			belowMa10Streak++
		} else {
			belowMa10Streak = 0
		}
		upLow := up != nil && *up < cfgF(cfg, "s1_hold_up")
		if upLow {
			upLowStreak++
		} else {
			upLowStreak = 0
		}
		// 背离：涨停不少（相对自身均量 >=1.0）但宽度 <40% —— 少数票拉涨停、板块整体在跌
		divergent := ztRatio >= cfgF(cfg, "div_zt_ratio") && up != nil && *up < cfgF(cfg, "div_up")
		density := r.ZtDensity()
		doom := (c != nil && ma20 != nil && *ma20 != 0 && *c < *ma20*0.97) ||
			weakStreak >= int(cfgF(cfg, "s9_weak_streak")) ||
			belowMa10Streak >= int(cfgF(cfg, "s9_ma10_days"))
		if broken != nil && prevZt < cfgI(cfg, "s9_min_sample") {
			broken = nil // 小样本的断板率不可信，弃用
		}
		// 进分歧必须「真的回撤了」（E1）：只掉宽度/只断板但指数没回撤，是洗盘不是分歧
		belowMa10Hard := c != nil && ma10 != nil && *ma10 != 0 && *c < *ma10*0.985
		diverging := ev.E1 && votes >= int(cfgF(cfg, "s2_votes")) && !belowMa10Hard && !divergent
		reasons := []string{}
		nxt := phase

		if phase == "S1" {
			if zt > ztPeak {
				ztPeak = zt
			}
			// if diverge_high is None or (c or 0) > diverge_high: diverge_high = c
			cOr0 := 0.0
			if c != nil {
				cOr0 = *c
			}
			if divergeHigh == nil || cOr0 > *divergeHigh {
				divergeHigh = c
			}
			if diverging {
				nxt = "S2"
				divergeClose = c
				var hits []string
				for _, p := range ev.Pairs() {
					if p.Val {
						hits = append(hits, p.Key)
					}
				}
				ddVal := 0.0
				if dd != nil {
					ddVal = *dd
				}
				reasons = append(reasons, "分歧 "+fmtInt(int64(votes))+"/4 票("+
					strings.Join(hits, "/")+") 回撤 "+fmtFloat(ddVal, 1)+"% 涨停 "+
					fmtInt(prevZt)+"→"+fmtInt(zt)+" 宽度 "+fmtUp(up))
			} else if doom {
				nxt = "S9"
				brk := c != nil && ma20 != nil && *ma20 != 0 && *c < *ma20*0.97
				tag := "连续走弱"
				if brk {
					tag = "破 ma20"
				}
				reasons = append(reasons, "一阶段直接破位："+tag)
			} else if upLowStreak >= int(cfgF(cfg, "s1_hold_days")) {
				nxt = "S0"
				reasons = append(reasons, "宽度连续 "+fmtInt(int64(upLowStreak))+" 天 <"+
					fmtFloat(cfgF(cfg, "s1_hold_up"), 0)+"%，一阶段结束")
			} else if i-phaseStart >= int(cfgF(cfg, "s1_max_days")) {
				nxt = "S0"
				reasons = append(reasons, "一阶段走了 "+fmtInt(int64(i-phaseStart+1))+" 天，衰竭")
			}
		} else if phase == "S2" {
			var rec *float64
			if divergeHigh != nil && *divergeHigh != 0 && divergeClose != nil && *divergeClose != 0 &&
				c != nil && *c > *divergeClose {
				dh := *divergeHigh
				dc := *divergeClose
				span := dh - dc
				anchor := dc
				if anchor == 0 {
					anchor = 1
				}
				if span > 0 && absF(span) > absF(anchor)*0.01 {
					v := 100.0 * (*c - dc) / span
					rec = &v
				}
			}
			repairStruct := (rec != nil && *rec >= cfgF(cfg, "s3_recover")) ||
				(c != nil && *c != 0 && ma5 != nil && *ma5 != 0 && *c >= *ma5)
			ztNeed := maxI(cfgI(cfg, "s3_zt"),
				pyCeilInt(cfgF(cfg, "s3_zt_ratio")*float64(ztPeak)))
			okList := []struct {
				K string
				V bool
			}{
				{"结构", repairStruct},
				{"宽度", up == nil || *up >= cfgF(cfg, "s3_up")},
				{"量能", vr >= cfgF(cfg, "s3_vol")},
				{"涨停", zt >= ztNeed},
			}
			days := i - phaseStart
			allOK := true
			for _, o := range okList {
				if !o.V {
					allOK = false
					break
				}
			}
			densityOK := density == nil || *density >= cfgF(cfg, "zt_density_min")
			if allOK && strength >= cfgF(cfg, "s3_min_strength") &&
				days <= int(cfgF(cfg, "s3_max_days")) && !divergent && densityOK {
				nxt = "S3"
				var tags []string
				for _, o := range okList {
					tags = append(tags, o.K+"✓")
				}
				recOr0 := 0.0
				if rec != nil {
					recOr0 = *rec
				}
				reasons = append(reasons, "修复 4/4（"+strings.Join(tags, " ")+
					"）收复 "+fmtFloat(minF(recOr0, 100.0), 0)+"% 涨停 "+fmtInt(zt)+"/"+fmtInt(ztNeed)+
					" 宽度 "+fmtUp(up)+" 量比 "+fmtFloat(vr, 2)+" 强度 "+fmtFloat(strength, 0))
			} else if doom {
				nxt = "S9"
				reasons = append(reasons, "分歧之后继续走弱（破位/连续弱）")
			} else if days >= int(cfgF(cfg, "s2_max_days")) {
				nxt = "S0"
				reasons = append(reasons, "分歧 "+fmtInt(int64(days+1))+" 天没修复，按观察处理")
			} else if c != nil && ma10 != nil && *ma10 != 0 && *c < *ma10*0.985 {
				reasons = append(reasons, "分歧后破 ma10，继续观察")
			}
		} else if phase == "S3" {
			// ---- 维持门槛：新能源车 20261112/13 就是在这里漏掉的（指数跌、宽度 10% 还挂 S3）
			upOr0 := 0.0
			if up != nil {
				upOr0 = *up
			}
			type holdItem struct {
				K  string
				OK bool
				V  string
			}
			hold := []holdItem{
				{"宽度", up == nil || *up >= cfgF(cfg, "s3_hold_up"), fmtFloat(upOr0, 0) + "%"},
				{"结构", c != nil && *c != 0 && ma10 != nil && *ma10 != 0 &&
					*c >= *ma10*cfgF(cfg, "s3_hold_ma10"), "ma10"},
				{"强度", strength >= cfgF(cfg, "s3_hold_strength"), fmtFloat(strength, 0)},
				{"涨停", ztRatio >= cfgF(cfg, "s3_hold_zt_ratio"), fmtFloat(ztRatio, 2)},
				{"当日", chg >= cfgF(cfg, "s3_hold_chg"), fmtFloatSigned(chg, 1) + "%"},
			}
			var fails []string
			for _, h := range hold {
				if !h.OK {
					fails = append(fails, h.K+" "+h.V)
				}
			}
			if len(fails) > 0 {
				nxt = "S2"
				reasons = append(reasons, "修复失效（"+strings.Join(fails, "，")+"）→ 回分歧")
			} else if chg >= cfgF(cfg, "s4_chg") && zt >= cfgI(cfg, "s4_zt") &&
				(broken == nil || *broken < cfgF(cfg, "s4_broken")) {
				nxt = "S4"
				brk := "-"
				if broken != nil {
					brk = fmtFloat(*broken, 0) + "%"
				}
				reasons = append(reasons, "次日 "+fmtFloatSigned(chg, 1)+"% 涨停 "+fmtInt(zt)+
					" 只 断板率 "+brk)
			} else if doom {
				nxt = "S9"
				reasons = append(reasons, "修复后再度走弱")
			} else if strength < cfgF(cfg, "s3_exit_strength") {
				nxt = "S2"
				reasons = append(reasons, "修复强度掉到 "+fmtFloat(cfgF(cfg, "s3_exit_strength"), 0)+" 以下")
			} else if zt == 0 {
				nxt = "S2"
				reasons = append(reasons, "修复日没有涨停，修复被证伪，回到分歧")
			} else if i-phaseStart >= int(cfgF(cfg, "s3_max_days")) {
				nxt = "S2"
				reasons = append(reasons, "修复 "+fmtInt(int64(i-phaseStart+1))+" 天没走出二阶段，退回分歧")
			}
		} else if phase == "S4" {
			if doom {
				nxt = "S9"
				reasons = append(reasons, "二阶段走弱（破位/连续弱）")
			} else if c != nil && ma5 != nil && *ma5 != 0 && *c < *ma5*0.98 {
				nxt = "S2"
				reasons = append(reasons, "二阶段走弱（破 ma5）")
			} else if i-phaseStart >= int(cfgF(cfg, "s4_max_days")) {
				nxt = "S0"
				reasons = append(reasons, "二阶段走了 "+fmtInt(int64(i-phaseStart+1))+" 天，衰竭")
			}
		} else {
			// 不在周期里（S0/S9）：先看能不能进 S1，再看「昨日大涨→今日分歧」的快速分歧
			if phase == "S9" && c != nil && ma20 != nil && *ma20 != 0 && *c > *ma20 {
				reasons = append(reasons, "重新站上 ma20，退出退潮")
			}
			winLo := i - int(cfgI(cfg, "s1_window")) + 1
			if winLo < 0 {
				winLo = 0
			}
			var ztDays int64
			for _, x := range rows[winLo : i+1] {
				if x.ZtN() >= cfgI(cfg, "s1_zt_min") {
					ztDays++
				}
			}
			strong := (chg5 != nil && *chg5 >= cfgF(cfg, "s1_chg5")) ||
				(zt >= cfgI(cfg, "s1_zt_hot") && chg5 != nil && *chg5 >= cfgF(cfg, "s1_chg5_hot"))
			if strong && ztDays >= cfgI(cfg, "s1_zt_days") &&
				(up == nil || *up >= cfgF(cfg, "s1_up")) &&
				vr >= cfgF(cfg, "s1_vol") && lb >= cfgI(cfg, "s1_lb") &&
				strength >= cfgF(cfg, "s1_min_strength") && !divergent {
				nxt = "S1"
				divergeHigh = c
				ztPeak = zt
				s1StartI = i
				c5 := 0.0
				if chg5 != nil {
					c5 = *chg5
				}
				reasons = append(reasons, "5日"+fmtFloatSigned(c5, 1)+"% 涨停≥"+
					fmtInt(cfgI(cfg, "s1_zt_min"))+"的天数"+fmtInt(ztDays)+" 宽度 "+fmtUp(up)+
					" 量比"+fmtFloat(vr, 2)+" 最高"+fmtInt(lb)+"板 强度"+fmtFloat(strength, 0))
			} else if ev.E1 && diverging && prevChg >= cfgF(cfg, "s2_from_chg") &&
				prevClose != nil && *prevClose != 0 {
				// 快速分歧也必须真的回撤了（不能只靠宽度掉）
				nxt = "S2"
				divergeHigh = prevClose
				divergeClose = c
				if prevZt > ztPeak {
					ztPeak = prevZt
				}
				ddVal := 0.0
				if dd != nil {
					ddVal = *dd
				}
				reasons = append(reasons, "昨日 "+fmtFloatSigned(prevChg, 1)+"% 后回撤 "+
					fmtFloat(ddVal, 1)+"%：涨停 "+fmtInt(prevZt)+"→"+fmtInt(zt)+" 宽度 "+fmtUp(up))
			} else if phase == "S9" {
				nxt = "S0"
			}
		}
		_ = s1StartI // 与 Python 一致：只记录，不参与判定

		newRow := NewRow()
		if nxt != phase {
			newRow.Set("date", r.Date())
			newRow.Set("phase", nxt)
			newRow.Set("prev", phase)
			joined := strings.Join(reasons, "；")
			if joined == "" {
				joined = PhaseText[nxt]
			}
			newRow.Set("reason", joined)
			newRow.Set("strength", strength)
			newRow.Set("days_in_phase", 1)
			newRow.Set("evidence", ev)
			newRow.Set("provisional", r.Provisional())
			newRow.Set("members", r.Get("members"))
			newRow.Set("zt_density", densityAny(r))
			newRow.Set("divergent", divergent)
			out = append(out, newRow)
			phase = nxt
			phaseStart = i
		} else {
			newRow.Set("date", r.Date())
			newRow.Set("phase", phase)
			newRow.Set("prev", phase)
			newRow.Set("reason", "")
			newRow.Set("strength", strength)
			newRow.Set("days_in_phase", i-phaseStart+1)
			newRow.Set("evidence", ev)
			newRow.Set("provisional", r.Provisional())
			newRow.Set("members", r.Get("members"))
			newRow.Set("zt_density", densityAny(r))
			newRow.Set("divergent", divergent)
			out = append(out, newRow)
		}
	}
	return out
}

// densityAny 原样取 zt_density（保持数字格式，不转 float64）。
func densityAny(r *Row) any { return r.Get("zt_density") }
