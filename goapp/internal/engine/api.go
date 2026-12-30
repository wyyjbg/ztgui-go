package engine

import "time"

// ---------------------------------------------------------------------------
// api 层便捷出口（API.md §1 的契约）：字段名与 Python 行字典完全一致。
// ---------------------------------------------------------------------------

// Mode 运行模式：'live' 盯盘（做首封回补）、'replay' 复盘、'once' 单次快照。
// 语义来自 zt_monitor：one_round(live=True) 才回补首封；run_replay 用 load_replay + apply_precise。
func (m *Engine) SetMode(mode string) {
	switch mode {
	case "live", "replay", "once":
		m.Mode = mode
	default:
		if mode != "" {
			m.Mode = mode
		}
	}
}

// Live 当前是否盯盘模式（对应 one_round 的 live 参数）。
func (m *Engine) Live() bool { return m.Mode == "live" }

// Rows 当前输出行（等价 RowsJSON(RowsForOutput()) 的 map 形态，字段名 = FIELDS 列名）。
func (m *Engine) Rows() []map[string]any {
	rows := m.RowsForOutput()
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		cols := r.Columns()
		mm := make(map[string]any, len(FIELDS))
		for i, k := range FIELDS {
			mm[k] = cols[i]
		}
		out = append(out, mm)
	}
	return out
}

// HotConcepts 当日概念共现频次（rank_hot_blocks 的产物），前端做题材热度用。
func (m *Engine) HotConcepts() map[string]int {
	out := make(map[string]int, len(m.hotConcept))
	for k, v := range m.hotConcept {
		out[k] = v
	}
	return out
}

// Status 引擎健康度/统计，api 层直接推给前端的「状态条」。
// 字段名固定，新增字段只追加、不改名。
func (m *Engine) Status() map[string]any {
	rows := 0
	sealed, touch, fall := 0, 0, 0
	for _, r := range m.State {
		rows++
		switch r.Status {
		case "sealed":
			sealed++
		case "touch":
			touch++
		case "fall":
			fall++
		}
	}
	barsCodes := map[string]bool{}
	for k := range m.barsMem {
		barsCodes[k.code] = true
	}
	minCodes := map[string]bool{}
	for k := range m.minMem {
		minCodes[k.code] = true
	}
	tickCodes := map[string]bool{}
	for k := range m.tickSum {
		tickCodes[k.code] = true
	}
	m.poolMu.Lock()
	poolDates := make([]string, 0, len(m.poolCache))
	for d := range m.poolCache {
		poolDates = append(poolDates, d)
	}
	m.poolMu.Unlock()
	deadDates := m.DeadPoolDates()
	return map[string]any{
		"date":             m.Opts.Date,
		"mode":             orDash(m.Mode),
		"phase":            MarketPhase(m.nowT()),
		"round_no":         m.RoundNo,
		"watch":            len(m.State),
		"rows":             rows,
		"sealed":           sealed,
		"touch":            touch,
		"fall":             fall,
		"pool_src":         orDash(m.poolSource()),
		"tdx_dead":         m.TDXDead,
		"precise":          m.Opts.Precise,
		"bars_cached":      len(barsCodes),
		"minute_cached":    len(minCodes),
		"tick_cached":      len(tickCodes),
		"static_cached":    len(m.Static),
		"pool_dates":       poolDates,
		"pool_dead":        deadDates, // 交易日历判定「不是交易日」的池日期（复盘 §7-A5）
		"events":           len(m.Events),
		"bars_fetch_total": m.barsFetched,
		"clock":            m.nowT().Format(time.RFC3339),
	}
}

// SetCodeTable 注入「代码→市场号」表（本机通达信 tdxhy.cfg / 板块数据包，blocks 包负责读）。
func (m *Engine) SetCodeTable(t map[string]int) { m.CodeTable = t }
