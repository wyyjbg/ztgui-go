package engine

import (
	"fmt"
	"strings"
)

// 末封（last_seal）的推算口径 —— 2026-11-28 按用户要求改，2026-12-01 用户重新定义，
// **这是有意偏离 Python 的一处数据口径**：
//
//	Python：`last_seal` 由状态机每轮用观察时刻 obs 覆盖（`zt_monitor.py:1305` 一段），
//	        于是「末封」实际是「最后一次看到这行还封着的轮询时刻」，粒度粗、还会被 poll 抖动改写。
//	用户要求（2026-12-01 原话）：
//	        「如果股票封涨停后就没有开板，则首封就是末封；
//	          如果开板过，则最后一次封板的时间就是末封。」
//	也就是：
//	        ① 当天没开过板（`open_times==0 && tick_opens==0`）→ **首封就是末封**；
//	        ② 开过板 → **最后一次封板动作的时刻**（回封过就是回封那一刻；
//	           开板后一直没回封，就是开板前最后一次封板那一刻，也就是首封）；
//	        ③ 只有一次例外：这行**从来没封过**（首封是 `-` 且当前也不封着，即 `touch` 触板未封）
//	           → `-`。2026-11-28 那条「开过板没回封就留空」已被上面这条**取代**（当时的理由
//	           是「避免歧义」，用户现在明确要的就是「最后一次封板的时间」，不留空）。
//
// 取数优先级：逐笔段序列 `_segs`（秒级、能看到段结构）→ 当日分时 0x0fb4（分钟）→ 首封兜底。
//
// **状态机那条 obs 写入不是权威**（monitor.go:497 每轮把 `last_seal` 覆盖成轮询时刻），
// 所以 `DeriveLastSeals` 的 memo 命中时也要把结论**写回去**，否则界面上看到的就是 poll 时间
// —— 这正是 2026-12-01 用户报「末封的逻辑不对」的形状（末封每轮跟着刷新）。
//
// 半死时**要不要跳过这条 0x0fb4**（2026-11-30 定调：**不跳**）：`Engine.TDXDead`（复盘 §7-D3）
// 只盖 `ApplyPrecise` 的逐只 0x0fb5，不盖这里。理由是末封时刻本身就是分时推算出来的，
// 跳过它等于整列变陈旧；而这条每行每轮最多一次、且失败也只是留空，不值得为它牺牲口径。
// 谁要改这条，先想清楚「宁可末封旧一点」还是「宁可多打一轮」，别顺手加闸门。
// 标注位置：GO_迁移结果.md §9、goapp\API.md §1；跨语言对拍里 `last_seal` 已列入
// tools\go_parity.py 的「有意偏离」列集（降级为 INFO，不算差异）。
//
// 调用点必须是**扫描 goroutine**（doRound 末尾、ApplyPrecise 之后）：这里会走 `MinutesFor`
// 打 7709，绑定线程绝不能碰（Engine 不是并发安全的，见 internal/engine/monitor.go:111）。

// rowMktOf 行上的市场编号：按 'SH/SZ/BJ' 标签反查，其次用取数时留下的 Mkt，最后按代码首位兜底。
func rowMktOf(r *Row) int {
	if mk, ok := MKTRev[r.Market]; ok {
		return mk
	}
	if r.Mkt == 0 || r.Mkt == 1 || r.Mkt == 2 {
		return r.Mkt
	}
	if len(r.Code) > 0 && strings.ContainsRune("5689", rune(r.Code[0])) {
		return 1
	}
	return 0
}

// DeriveLastSeals 按上面三条规则重写 rows 的 LastSeal，返回改动了多少行。
//
// **只对输入变了的行重算**（复盘 §7-B2）：以前盘中每个「开过板仍封着、且没有逐笔段」的行
// 每轮各发一个 0x0fb4（分时 TTL 5 秒 < 轮周期 2.9 秒 ⇒ 几乎每轮都发）。输入 = 日期/状态/首封/
// 开板次数/逐笔段/涨停价，这些没变就不可能改变末封，直接沿用上次的结论。
func (m *Engine) DeriveLastSeals(rows []*Row) int {
	changed := 0
	if m.lastSealMem == nil {
		m.lastSealMem = map[string]lastSealRec{}
	}
	ttl := m.minuteTTLSec(m.Opts.Date) // 盘后/历史日：永久；盘中：MinuteTTL
	if ttl < lastSealReuseSec {
		ttl = lastSealReuseSec
	}
	for _, r := range rows {
		if r == nil {
			continue
		}
		sig := m.lastSealSig(r)
		if rec, ok := m.lastSealMem[r.Code]; ok && rec.sig == sig && (m.now()-rec.at) < ttl {
			// 输入没变：不重算、也不打 7709。**但仍要把结论写回行上** ——
			// 状态机那侧每轮用观察时刻覆盖 `last_seal`（monitor.go:497，Python 的老口径），
			// 这里不写回，界面看到的就是「刚才那一轮轮询的时刻」，每轮跟着跳。
			if r.LastSeal != rec.val {
				r.LastSeal = rec.val
				changed++
			}
			continue
		}
		want := m.lastSealOf(r)
		m.lastSealMem[r.Code] = lastSealRec{sig: sig, val: want, at: m.now()}
		if want != r.LastSeal {
			r.LastSeal = want
			changed++
		}
	}
	return changed
}

// lastSealReuseSec 盘中同一行最多隔这么久才允许重算一次（秒）。
const lastSealReuseSec = 120.0

type lastSealRec struct {
	sig string
	val string
	at  float64
}

// lastSealSig 末封的输入指纹。注意**不含 LastSeal 自身**（含了就永远算「变过」）。
func (m *Engine) lastSealSig(r *Row) string {
	n := len(r.Segs)
	lastA := ""
	if n > 0 {
		lastA = r.Segs[n-1].A
	}
	return strings.Join([]string{
		m.Opts.Date, r.Status, r.FirstSeal,
		itoa(r.OpenTimes), itoa(r.TickOpens), itoa(n), lastA,
		fmt.Sprintf("%.3f", r.LimitUp),
	}, "|")
}

// lastSealOf 单行末封。返回值是 'HH:MM:SS' 或 '-'。
func (m *Engine) lastSealOf(r *Row) string {
	// ③ 唯一留空的情况：**从来没封住过**（首封是 '-' 且此刻也不封着，即只是触板）。
	//    现在没封住不等于没有末封 —— 用户 2026-12-01 的规则是「开板过就用最后一次封板
	//    的时间」，炸板后一直没回封的那一次封板本身就是最后一次（2026-11-28 那条
	//    「开过板没回封 → 留空」已被这条取代）。
	if r.Status != "sealed" && isDash(r.FirstSeal) {
		return "-"
	}
	// ① 当天没开过板 → 首封即末封
	if r.OpenTimes == 0 && r.TickOpens == 0 && !isDash(r.FirstSeal) {
		return r.FirstSeal
	}
	// ② 开过板：逐笔段优先 —— 最后一段的起点 = 最后一次封板动作
	if len(r.Segs) > 0 {
		if len(r.Segs) == 1 && !isDash(r.FirstSeal) {
			return r.FirstSeal // 只有一段，就是从首封连续封到收盘
		}
		if hm := NormHHMMSS(r.Segs[len(r.Segs)-1].A); hm != "-" {
			return hm
		}
	}
	// ① 退到当日分时：从后往前找最后一个「站在涨停价上」的连续段，取它的起点
	if r.LimitUp > 0 {
		pts, _ := m.MinutesFor(r.Code, rowMktOf(r), MinutesOpts{Date: m.dateInt(), UseSrc: true})
		if n := len(pts); n > 0 {
			i := n - 1
			for i >= 0 && pts[i].Price < r.LimitUp-PriceEPS {
				i--
			}
			if i >= 0 {
				j := i
				for j-1 >= 0 && pts[j-1].Price >= r.LimitUp-PriceEPS {
					j--
				}
				if j == 0 && !isDash(r.FirstSeal) {
					// 分时从头就站在涨停价上：与首封一致更自洽（首封可能来自竞价 09:25）
					return r.FirstSeal
				}
				if hm := NormHHMMSS(pts[j].Time); hm != "-" {
					return hm
				}
			}
		}
	}
	// 兜底：当前确实封着，但没有段也没有分时（收盘后接口不返数据等）→ 用首封，宁可少改也不错报
	if !isDash(r.FirstSeal) {
		return r.FirstSeal
	}
	return "-"
}
