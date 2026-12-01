package engine

// EMQuote 东财 clist 里**显示用**的三项：换手率、流通市值、东财行业。
//
// 为什么要有这个钩子：Python 版这三项来自腾讯静态快照（self.static → merge_rt），
// Go 版按既定方案不走 HTTP，所以当天没有 `static_cache_<日期>.json` 时，
// 界面上「换手率 / 流通市值 / 东财行业」三列全空，连带「封成比」(=封单/流通市值) 也算不出来。
// 这个钩子只补这三列的显示，**绝不参与涨停判定**：
// 涨/跌停价仍然只由 7709 昨收推算（DeriveLimits），封板/炸板判定只看 7709 五档盘口。
type EMQuote struct {
	Code     string
	Turnover float64 // f8 换手率 %
	FloatMv  float64 // f21 流通市值（元）
	Industry string  // f100 东财行业（对应行上的 em_industry 列）
}

// EMSource 可注入的东财快照源（api 层用 internal/em 实现）。
// 拿不到就返回 error，引擎保持原样显示（不会因为外网抖动影响主链路）。
type EMSource interface {
	EMCList(minChg float64, maxRows int) ([]EMQuote, error)
}

// SetEMRows 收下一次快照，返回收到的条数。空列表不清旧数据
// （外网偶尔抽风，别把已经显示出来的列刷成空白）。
func (m *Engine) SetEMRows(rows []EMQuote) int {
	if len(rows) == 0 {
		return 0
	}
	if m.emSnap == nil {
		m.emSnap = map[string]*EMQuote{}
	}
	n := 0
	for i := range rows {
		r := rows[i]
		if r.Code == "" {
			continue
		}
		cp := r
		m.emSnap[r.Code] = &cp
		n++
	}
	m.emAt = m.now()
	return n
}

// EMOf 查一只票的东财显示数据（没有返回 nil）。
func (m *Engine) EMOf(code string) *EMQuote {
	if m.emSnap == nil {
		return nil
	}
	return m.emSnap[code]
}

// SetEMIndustries 收东财**涨停池**的 `hybk` 行业短名（code → 短名）。
//
// 为什么单独一路：Python 的 `em_industry` 来自涨停池 `hybk`（短名，如「电力」），
// 而 clist 的 `f100` 是**全称**（「电力Ⅱ」）且只覆盖涨幅榜前 800 只 —— 两个都是东财字段但不等价
// （2026-11-16 实测 47 只重叠代码里 13 只不同；2026-11-28 实测 476 行里 124 行 clist 没覆盖到，
//
//	Go 侧那几行就成了 '-'，而 Python 有短名）。所以池里的短名优先、clist 只兜底。
//
// 仍然**只在行内没有值时**才写进 em_industry（RoundQuote 那一层保证，绝不覆盖已有短名）。
// 空表不清旧数据：外网抽风时别把已经显示出来的列刷成空白。
func (m *Engine) SetEMIndustries(byCode map[string]string) int {
	if len(byCode) == 0 {
		return 0
	}
	if m.emHybk == nil {
		m.emHybk = map[string]string{}
	}
	n := 0
	for code, name := range byCode {
		if code == "" || name == "" || name == "-" {
			continue
		}
		m.emHybk[code] = name
		n++
	}
	m.emHybkAt = m.now()
	return n
}

// EMIndustryOfPool 只查池里的短名（诊断/测试用）。
func (m *Engine) EMIndustryOfPool(code string) string { return m.emHybk[code] }

// EmIndustryOf 东财行业列（em_industry）：**池 hybk 短名优先，clist f100 兜底**。
func (m *Engine) EmIndustryOf(code string) string {
	if v := m.emHybk[code]; v != "" {
		return v
	}
	if e := m.EMOf(code); e != nil {
		return e.Industry
	}
	return ""
}

// EMIndustryCoverage 有多少 tracked 代码拿不到东财行业（诊断用）。
func (m *Engine) EMIndustryCoverage(codes []string) (have, miss int) {
	for _, c := range codes {
		if m.EmIndustryOf(c) != "" {
			have++
		} else {
			miss++
		}
	}
	return
}

// EMIndustryStaleSeconds 上次成功刷新涨停池行业短名距今多少秒（没刷过返回 -1）。
func (m *Engine) EMIndustryStaleSeconds() float64 {
	if m.emHybkAt == 0 {
		return -1
	}
	return m.now() - m.emHybkAt
}

// EMCoverage 有多少 tracked 代码还没有东财数据（诊断用，写进日志别让人误会列是坏的）。
func (m *Engine) EMCoverage(codes []string) (have, miss int) {
	for _, c := range codes {
		if e := m.EMOf(c); e != nil && (e.Turnover != 0 || e.FloatMv != 0) {
			have++
		} else {
			miss++
		}
	}
	return
}

// EMStaleSeconds 上次成功刷新距今多少秒（没刷过返回 -1）。
func (m *Engine) EMStaleSeconds() float64 {
	if m.emAt == 0 {
		return -1
	}
	return m.now() - m.emAt
}
