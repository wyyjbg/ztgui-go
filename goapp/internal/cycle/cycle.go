// Package cycle 是 sector_cycle.py（板块情绪周期）的 Go 移植。
//
// 相位语义：一致(S1) → 分歧(S2) → 承接修复(S3) → 二阶段(S4) / 退潮(S9)，S0 = 观察。
//
// 移植范围（逐函数对应，见 golden 测试）：
//
//	Python                Go
//	CYCLE_DEFAULTS        Defaults
//	PHASE_TEXT            PhaseText
//	ID_DIMS               IDDims
//	ID_MODE_BOOST         IDModeBoost
//	_pct                  pct
//	session_progress      SessionProgress / SessionProgressHM
//	index_metrics         IndexMetrics
//	strength_of           StrengthOf
//	evidence_of           EvidenceOf
//	classify              Classify
//	quality_score         QualityScore
//	time_decay            TimeDecay
//	_rank1                rank1
//	identity_scores       IdentityScores
//	attach_pool           AttachPool
//	phase_table           PhaseTable
//
// 不移植的两个函数（有 IO，交给 engine/api 取数层）：
//   - trade_days(cli, count)  ：取交易日历（上证指数日线），需要 TDX 连接；
//   - build_series(...)       ：取板块指数 880xxx 日K（block_trend.block_kline）
//     并逐日 IndexMetrics，同样是网络/文件 IO。
//     它们产出的就是本包的输入：升序的「日度指标序列」（[]*Row，键名与 Python 一致）。
//
// 移植纪律：
//   - 所有 round(x, n) 走十进制就近、**平局取偶**：直接复用 internal/tdx.PyRound
//     （全项目统一实现，见 py.go 的 pyRound 薄封装）；
//   - 所有 '%.Nf' / '%+.Nf' 格式化用 fmt.Sprintf 的同名动词（Go/Python 都是 ties-to-even）；
//   - classify 的 reason 中文串逐字节对齐，状态机变量逐个照搬、不做「优化」；
//   - JSON 字段名与 Python 完全一致（date/idx/zt_n/lb_max/broken_rate/zt_density/members/
//     provisional/ladder/leader/leader_lb/strength/days_in_phase/evidence/reason/prev/
//     divergent/chg/chg5/up_ratio/vol_ratio/dd5/hi5/amount/close/ma5/ma10/ma20），
//     前端与 Python 侧按这些名字对齐。
package cycle

// Defaults 对应 CYCLE_DEFAULTS（全部参数，逐键照搬）。
var Defaults = map[string]any{
	// S1 一致主升
	"s1_chg5":     6.0, // 5 日累计涨幅 %
	"s1_zt_days":  2,   // 窗口内 zt_n>=s1_zt_min 的天数
	"s1_zt_min":   3,
	"s1_up":       60.0, // 上涨家数占比 %
	"s1_vol":      1.0,  // 成交额 / 20 日均额（只要不放量萎缩）
	"s1_lb":       2,    // 最高连板
	"s1_window":   5,
	"s1_max_days": 8,   // 一阶段最多持续几天（超过就衰竭，否则会永远挂在 S1）
	"s1_zt_hot":   8,   // 旁路：单日涨停极多（>=8）时，5 日涨幅要求降到 s1_chg5_hot
	"s1_chg5_hot": 2.0, // 旁路里的 5 日涨幅下限（大市值拖累指数时仍能识别）
	// S2 分歧（证据投票：4 条里 ≥2 条）
	"s2_dd_lo":    2.0,  // 自 5 日高点回撤的下限 %
	"s2_dd_hi":    10.0, // 上限（放宽到 10%，深分歧也可能是分歧而不是退潮）
	"s2_zt_drop":  0.6,  // zt_n 相对前一日下降比例
	"s2_up":       55.0, // 宽度掉到多少算一条证据
	"s2_votes":    2,    // 需要几条证据才进 S2
	"s2_max_days": 4,    // 分歧最多持续几天（超过就转 S0/S9）
	"s2_from_chg": 4.0,  // 没进过 S1 的板块：昨日涨幅≥这个数 + 今日回撤 → 直接分歧
	// S3 修复（四条硬条件全必须）
	"s3_recover":       50.0, // 收复分歧日跌幅的比例 %
	"s3_zt":            2,    // 修复日涨停家数下限
	"s3_zt_ratio":      0.3,  // 还要 ≥ 一阶段峰值涨停的 30%（修复要有活口）
	"s3_up":            55.0,
	"s3_vol":           1.0,
	"s3_max_days":      3,    // 修复最多看几天，走不出二阶段就退回分歧
	"s3_min_strength":  45.0, // 进 S3 的强度下限
	"s3_exit_strength": 30.0, // 掉到这个强度以下才退出 S3（迟滞，防抖）
	// S3 维持门槛（每天检查，任一不满足就回 S2）——新能源车 20261112/13 事故的修法
	"s3_hold_up":       45.0,  // 宽度：上涨家数占比不能低于 45%
	"s3_hold_ma10":     0.995, // 结构：收盘不能跌破 ma10×0.995
	"s3_hold_strength": 45.0,  // 强度不能低于进场门槛
	"s3_hold_zt_ratio": 0.4,   // 涨停相对自身 20 日均量不能 <40%
	"s3_hold_chg":      -1.0,  // 修复日不能是大阴线
	"zt_density_min":   0.3,   // 涨停密度（涨停/成分×100）下限 %
	// S4 二阶段
	"s4_chg":    1.0,
	"s4_zt":     3,
	"s4_broken": 40.0,
	// S9 退潮（破位 或 连续走弱；单日弱一律不算）
	"s9_weak_streak":  2, // 连续几天「涨停占比≤25% + 宽度<40% + 下跌」才算退潮
	"s9_zt_ratio":     0.25,
	"s9_up":           40.0,
	"s9_ma10_days":    2, // 连续几天收在 ma10 下方 2% 才认破位
	"s9_min_sample":   5, // 断板率只有在昨日涨停 ≥5 只时才可信（小样本用绝对家数）
	"s9_zt":           1,
	"s1_min_strength": 40.0, // 进 S1 的强度下限
	"s1_hold_up":      45.0, // 宽度掉到 45% 以下算走弱
	"s1_hold_days":    2,    // 连续几天宽度走弱就退出 S1
	"div_zt_ratio":    1.0,  // 背离：涨停相对均量 ≥1.0
	"div_up":          40.0, //        但宽度 <40% → "涨停多、板块在跌"，否决 S1/S3 进入
	"s4_max_days":     6,
	// 时间衰减：距 S1 启动越久，二阶段成功率越低
	"decay_half_days": 8.0,
}

// PhaseText 对应 PHASE_TEXT。
var PhaseText = map[string]string{
	"S1": "一致主升",
	"S2": "分歧",
	"S3": "承接修复",
	"S4": "二阶段",
	"S9": "退潮",
	"S0": "观察",
}

// Dim 是 ID_DIMS 的一行（权重 = 「在该维度排板块第一」的加分）。
type Dim struct {
	Name   string
	Weight float64
}

// IDDims 对应 ID_DIMS（顺序就是 dims 输出与打分累加的顺序，不能变）。
var IDDims = []Dim{
	{"身位", 2.0}, // 板块内最高连板（并列取最早封）
	{"时间", 1.8}, // 一阶段/修复日首个涨停
	{"资金", 1.8}, // 封成比 or 大单净买额 第一
	{"属性", 1.5}, // 唯一 20cm/30cm/次新/低价/国资
	{"记忆", 1.2}, // 该概念历史龙头
	{"抗跌", 1.0}, // 分歧日跌幅最小
	{"纯正", 0.7}, // 概念数最少 + 主概念置信度最高
}

// IDModeBoost 对应 ID_MODE_BOOST。
var IDModeBoost = map[string]map[string]float64{
	"leader2": {"身位": 1.5, "时间": 1.5, "记忆": 1.5},
	"newlead": {"资金": 1.5, "抗跌": 1.5, "属性": 1.5},
}

// ResolveCfg 对应 Python 的 `cfg = dict(CYCLE_DEFAULTS, **(cfg or {}))`。
func ResolveCfg(over map[string]any) map[string]any {
	cfg := make(map[string]any, len(Defaults)+len(over))
	for k, v := range Defaults {
		cfg[k] = v
	}
	for k, v := range over {
		if v == nil {
			continue // Python **{None} 会 TypeError；这里按「不覆盖」处理，夹具里不会出现
		}
		cfg[k] = v
	}
	return cfg
}
