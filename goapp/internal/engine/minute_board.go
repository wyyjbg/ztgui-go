package engine

// minute_board.go —— 盘中「开板次数/封板段」的分时兜底。
//
// 为什么需要这一条（2026-12-01 用户报「涨停列表 开板（逐笔）数字有误」）：
//
//	ApplyPrecise 那一支靠 7709 历史逐笔 0x0fb5 重建段序列，而**本站点盘中对「当天」返回 0 笔**
//	（同一时刻昨天的能给。现场探针 goapp/debug/tickprobe，14:56~14:57：
//	 逐笔·当天 603306/002281/002668/600758/002943 全 0 笔、err=nil、20~30ms 就回包；
//	 逐笔·昨日同口径 1,823 / 3,842 / 3,190 / 2,374 / 4,149 笔；分时·当天 237~238 个点正常）。
//	于是 TickSummary 每行都 `ok2=false` → `continue` → 行上的 `tick_opens` 保持 Blank 里的 0。
//
//	而 0 在界面上的读法是「今天一次没开过板」——**这不是数据，是假话**。反例就挂在同一个界面上：
//	002281 光迅科技 首封 09:34、末封 14:41（这两个时刻本身就是从当日分时推出来的，见 lastseal.go ①），
//	说明它开过板又回封过，可那一列写 0；同一份分时里能数出 4 次「封住→掉下涨停价」。
//
// 所以补一条与末封**同源同口径**的兜底：当日 1 分钟分时 0x0fb4 重建涨停段，段与段之间就是一次开板。
// 粒度只有 1 分钟 ⇒ 一分钟内开了又回封的看不见 ⇒ 这是**下限**；来源写进行上的内部列
// `_opens_src='minute'`（41 列契约不动）。收盘后逐笔一到（0x0fb5 开始给当天的），
// 秒级那份自动取代它——ApplyPrecise 的逐笔支就在前面，并写 `_opens_src='tick'`。
//
// 三条不能踩的线：
//   - 段的 A/B 用 'HH:MM'（5 个字符）。`promo.go::SealedIntervals` 解析 `seal_segments` 文本时
//     要求每段正好 `HH:MM-HH:MM`，写成 HH:MM:SS 会被丢掉、退回首封→15:00 那条近似。
//   - 只填显示四件套（tick_opens / seal_minutes / seal_segments / _segs），**不动 `tick_first_seal`**：
//     那一列顾名思义只吃逐笔；首封那列本来就有 minute7709 回补（`BackfillFirstSeal`）。
//   - 必须节流：逐只 0x0fb4 不能每轮发。memo 的 TTL 与末封那条（`lastSealReuseSec`=120s）取齐，
//     而且吃的就是 `MinutesFor` 那一份缓存 ⇒ 实际新增请求 ≈ 0（末封本来就在打这条）。

// unknownOpens 「今天开过几次板」**不知道**的取值：逐笔和分时都没给东西。
// 界面/CSV 印成 `-`（present 的 Sem="opens"），不能留 0 —— 0 的读法是"数过了，一次没开"。
const unknownOpens = -1

// minuteBoard 当日分时重建出来的涨停时间线。
type minuteBoard struct {
	segs    []LimitSeg // 封在涨停价上的区间，A/B 都是 'HH:MM'
	opens   int        // 开板次数 = 段数-1（炸板未回封再补一次，见 applyMinuteBoard）
	minutes int        // 封板分钟 = Σ(段尾-段首+1)
	pts     int        // 吃了几个分时点：0 = 站点没给分时 ⇒ 结论无效，别写行
}

// hmOf 分时点的时间 → 'HH:MM'。0x0fb4 给的本来就是 HH:MM（`MinLabel`），
// 但 HTTP 兜底/夹具可能带秒；认不出来的返回空串，调用方跳过这个点（造假段比少一个点更坏）。
func hmOf(t string) string {
	switch len(t) {
	case 5:
		if t[2] == ':' {
			return t
		}
	case 8:
		if t[2] == ':' && t[5] == ':' {
			return t[:5]
		}
	}
	return ""
}

// minuteBoardOf 用当日分时数一只票今天的封板段。limit<=0 或没有分时点 → 零值（pts=0）。
//
// 「站在涨停价上」的判定与 lastseal.go 完全一致：`价 >= limit-PriceEPS`。
// 与逐笔那一支的差别只在噪声：逐笔一秒一笔，要 HoldCnt/BreakCnt 过滤抖动；
// 分时一分钟只有一个点，一个点掉下去就是一次真开板，不需要过滤。
func (m *Engine) minuteBoardOf(code string, mkt int, limit float64) minuteBoard {
	var out minuteBoard
	if limit <= 0 {
		return out
	}
	pts, _ := m.MinutesFor(code, mkt, MinutesOpts{Date: m.dateInt(), UseSrc: true})
	out.pts = len(pts)
	if out.pts == 0 {
		return out
	}
	var cur *LimitSeg
	for _, p := range pts {
		hm := hmOf(p.Time)
		if hm == "" {
			continue
		}
		if p.Price >= limit-PriceEPS {
			if cur == nil {
				cur = &LimitSeg{A: hm, B: hm}
			}
			cur.B = hm
			continue
		}
		if cur != nil {
			out.segs = append(out.segs, *cur)
			cur = nil
		}
	}
	if cur != nil {
		out.segs = append(out.segs, *cur)
	}
	if len(out.segs) == 0 {
		return out // 全天没站上涨停价：开板次数无从谈起（这种行本来也进不了涨停列表）
	}
	out.opens = len(out.segs) - 1
	for _, s := range out.segs {
		d := hmMin(s.B) - hmMin(s.A) + 1
		if d < 1 {
			d = 1
		}
		out.minutes += d
	}
	return out
}

// applyMinuteBoard 把分时的结论写进行里；返回 false = **分时也没给东西**（调用方决定怎么标）。
//
// 注意两种"没有段"是两回事（现场 2026-12-01 15:03 的 CSV 里就有一行 603078 江化微：
// 首封/末封都是 `-`，全天没站上涨停价过）：
//   - pts==0：站点没给分时 ⇒ 没数过 ⇒ 返回 false，调用方标 unknownOpens；
//   - pts>0 但没段：全天没封过 ⇒ **这就是数出来的 0**（一次没开板，因为根本没封过），
//     照样写行、来源写 minute，不能标成"没数过"。
//
// 「炸板未回封要补一次开板」这条与 ApplyPrecise 逐笔那一支**逐字对齐**（monitor.go:1226-1231），
// 否则同一个票在"逐笔到不到货"的两种情况下开板次数会差一次。
func (m *Engine) applyMinuteBoard(r *Row, mb minuteBoard) bool {
	if mb.pts == 0 {
		return false
	}
	opens := mb.opens
	if r.Status != "sealed" && !isDash(r.FirstTouch) && len(mb.segs) > 0 &&
		mb.segs[len(mb.segs)-1].B < "14:56" {
		if opens < 1 {
			opens = 1
		}
	}
	r.TickOpens = opens
	r.SealMinutes = mb.minutes
	r.OpensSrc = "minute" // 内部列 `_opens_src`：借 `open_times_src` 会被 poll 状态机改写成假标签
	if len(mb.segs) > 0 {
		r.Segs = mb.segs
		r.SealSegments = segsText(mb.segs)
	}
	return true
}

// ---------------- 节流 memo（与 tickSum 那一份同形） ----------------

// minBoardReuseSec 同一只票的分时结论至少隔这么久才重算一次。
// 取 120 秒与末封那条（lastSealReuseSec）对齐：两条打的是**同一个** MinutesFor 缓存，
// 所以这个数只会让 0x0fb4 更少，不会更多。
const minBoardReuseSec = 120.0

type minBoardRec struct {
	limit float64
	at    float64
	mb    minuteBoard
}

// minuteBoardCached 带 memo 的 minuteBoardOf；涨停价变了（除权/修正）自动作废。
// 盘后与历史日取分时的 TTL 本身就是永久，跟着它走，别每两轮再重算一遍。
func (m *Engine) minuteBoardCached(r *Row) minuteBoard {
	if m.minBoard == nil {
		m.minBoard = map[string]*minBoardRec{}
	}
	ttl := minBoardReuseSec
	if f := m.minuteTTLSec(m.Opts.Date); f > ttl {
		ttl = f
	}
	if rec, ok := m.minBoard[r.Code]; ok && rec.limit == r.LimitUp && (m.now()-rec.at) < ttl {
		return rec.mb
	}
	mb := m.minuteBoardOf(r.Code, rowMktOf(r), r.LimitUp)
	m.minBoard[r.Code] = &minBoardRec{limit: r.LimitUp, at: m.now(), mb: mb}
	return mb
}

// hmMin 'HH:MM' → 从 00:00 起的分钟数。
func hmMin(s string) int {
	if len(s) < 5 {
		return 0
	}
	return int(s[0]-'0')*600 + int(s[1]-'0')*60 + int(s[3]-'0')*10 + int(s[4]-'0')
}
