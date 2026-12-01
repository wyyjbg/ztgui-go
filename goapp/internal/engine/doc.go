// Package engine 是 zt_monitor.py 里「引擎核心」的 Go 移植（P2）。
//
// 移植范围（与 Python 一一对应，语义以 zt_monitor.py 为准，测试见 test_engine.py）：
//
//	时间/价格   norm_hhmmss→NormHHMMSS  _hhmm_to_hms→HHMMToHMS  clamp_session_hms→ClampSessionHMS
//	            hm2min→HHMM  _hm→HM  market_phase→MarketPhase  limit_ratio→LimitRatio
//	            limit_price→LimitPrice  is_limit_bar→IsLimitBar  board_type→BoardType
//	涨停判定    is_at_limit→IsAtLimit  is_sealed→IsSealed  seal_amount→SealAmount
//	            has_book→HasBook  rt_compare→RTCompare  analyze_limit_ticks→AnalyzeLimitTicks（复用 tdx 包）
//	日K/连板    norm_bars→NormBars  board_ratio→BoardRatio  lu_flags→LUFlags  streak→Streak
//	            wave→Wave  lianban_from_bars→LianbanFromBars  fetch_bars→FetchBars
//	            market_zt_pool→MarketZTPool  trade_calendar→TradeCalendar
//	状态机      Monitor.update_from_quote→Engine.UpdateFromQuote
//	            Monitor._backfill_first_seal→Engine.BackfillFirstSeal（含 _bf_cache「结果缓存」语义）
//	            Monitor.minutes_for→Engine.MinutesFor  Monitor.bars_for→Engine.BarsFor（五档零请求更新最后一根）
//	            Monitor.fill_lianban→Engine.FillLianban  Monitor.pool_bars→Engine.PoolBars（wait=True 必 merge 缓存日期）
//	输出        Monitor.rows_for_output→Engine.RowsForOutput（含 fall 行）  Monitor.apply_precise→Engine.ApplyPrecise
//	            Monitor.rank_hot_blocks→Engine.RankHotBlocks  temp_label→TempLabel
//	缓存        bars_cache_YYYYMMDD.json / static_cache_YYYYMMDD.json / zt_pool_bars_cache.json
//	            tick_sum_YYYYMMDD.json / state_YYYYMMDD.json（字段名与 Python 写出的完全一致，Go 可读可写）
//
// ---------------------------------------------------------------------------
// 对外契约（api 层 / 前端直接序列化，字段名 = Python 行字典的键名）
// ---------------------------------------------------------------------------
//
// Row 的 41 个输出列（顺序就是 Python 的 Monitor.FIELDS，也是 CSV/XLSX 的列序）：
//
//	date, code, name, market, status, limit_up, price, chg_pct,
//	first_touch, first_seal, last_seal, last_open, open_times, board_type,
//	seal_vol_hand, seal_amount, max_seal_amount, seal_pct_floatmv, turnover_pct,
//	float_mv, amount, lianban, n_day_n_board, lianban_src,
//	style_blocks, style_blocks_full, style_count, concept_blocks, concept_blocks_full,
//	concept_hot, tdx_industry, em_industry,
//	tick_first_touch, tick_first_seal, tick_opens, seal_minutes, seal_segments,
//	open_times_src, first_seal_src, obs_time, reason
//
// 行内另外三个「非输出列」（Python 也是这么放的，不进 CSV/FIELDS）：
//
//	prev_close  float64   昨收（涨跌停推算、chg_pct 要用）
//	mkt         int       通达信市场号 0=深 1=沪 2=北交所
//	open_price  float64   今开（竞价一字板校正、board_type 要用）
//	_segs / _barsinfo / _t_old  引擎内部（逐笔段、日线明细、上次首触留底）
//
// status 取值原样保留：'sealed'（封住）/ 'touch'（在涨停价上但卖一有量）/ 'fall'（跌破涨停价）。
// 时间列一律 'HH:MM:SS' 或 '-'；lianban 是 int 或 ”（Python 同款联合类型）；
// *_src 是来源标签（'tick' / 'poll' / 'minute7709' / 'minute' / 'minute_close' / 'open' /
// '7709日线' / '7709日线(今日未封)' / '东财池…' / '-'），前端按它决定要不要显示「参考值」角标。
//
// api 层推荐用法：
//
//	rows := e.RowsForOutput()
//	b, _ := json.Marshal(engine.RowsJSON(rows))   // 字段名与 Python 完全一致（41 列，按 FIELDS 序）
//
// 也可以直接用引擎上挂好的出口：
//
//	e.Rows()      []map[string]any   41 列的 map（列名同上）
//	engine.RowsJSON(rows)            给 json.Marshal 用（走 Row.MarshalJSON，按 FIELDS 序）
//	e.Status()    map[string]any     状态条：date/mode/phase/round_no/watch/rows/sealed/touch/
//	                                 fall/pool_src/tdx_dead/precise/*_cached/pool_dates/events
//	e.SetMode("live"|"replay"|"once")
//	e.HotConcepts() map[string]int   当日概念共现频次
//
// 板块情绪周期（CycleSnapshot/CycleExplain/CycleThresholds…）不在本包：那是 internal/cycle
// 的职责，engine 只负责「涨停池 + 状态机 + 输出行」这一层。
//
// ---------------------------------------------------------------------------
// 需要外部实现的两件事（本包不碰网络、不碰板块文件）
// ---------------------------------------------------------------------------
//
//	Source        7709 取数（Bars / MinuteAt / HistoryTicks / Quotes），NewTDXSource(*tdx.Client) 已实现
//	BlocksProvider 代码→风格/概念/行业（internal/blocks 包实现；未接时概念/风格列为空占位）
//	HTTPMinute    可选：东财 1 分钟K / 腾讯分时的回补兜底（HTTP 源本身属 P3，未移植）
package engine
