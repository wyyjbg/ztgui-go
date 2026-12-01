package api

// ---------------------------------------------------------------------------
// promo_probe.go —— 命令行核实「晋级率」这条链（main.go 的 `--probe-minute promo`）。
//
// 为什么要有这条：2026-12-01 现场界面写「晋级率：取不到上一交易日涨停池」，曲线页整页空白，
// 但**为什么**取不到，日志里一个字都没有：
//   - `Engine.SetPromoLog` 从来没被调过（晋级率状态机自己的解释全丢了）；
//   - 昨日池靠「全市场 5,593 只 × 0x052d 日线」现扫（engine/bars.go:505 串行 threads=1），
//     墙钟 `--pool-wall`（默认 240 秒）到点就标 partial，而 partial 的池**整个丢掉**
//     （engine/monitor.go:1878）→ 界面永远看到「取不到」，且每次都是从头再扫。
// 这条链有四五个环节（日历→上一交易日→代码表→全市场扫描→分母），光看界面分不出断在哪一环，
// 所以把它逐环打印：每环都给出「有没有、多少个、多久、什么错」。
//
// **只能在没有盯盘循环的场合调**（`--probe-minute`、`--once`）：这里直接读 Engine，
// 而 Engine 非并发安全（internal/engine/monitor.go:111）。绑定路径一律只读每轮快照，
// 那个规矩见 promo_wire.go 的 PromoBridge 注释——这条不例外，只是命令行。
// ---------------------------------------------------------------------------

import (
	"time"

	"dingpan/internal/engine"
)

// PromoProbe 逐环核实晋级率的分母（昨日涨停池）与曲线。
// 返回的键就是打印顺序，值全部是可直读的数；不修改任何判定口径。
func (s *EngineSource) PromoProbe() map[string]any {
	s.mu.Lock()
	eng := s.eng
	s.mu.Unlock()
	res := map[string]any{}
	if eng == nil {
		res["断点"] = "引擎没起来（boot 失败或 --stub）"
		return res
	}
	res["mode"] = eng.Mode
	res["date"] = eng.Opts.Date
	res["pool_src"] = eng.Opts.PoolSrc
	res["pool_wall_sec"] = eng.Opts.PoolWall
	res["pool_count"] = eng.Opts.PoolCount
	res["有7709会话"] = eng.Src != nil

	// 环 1：交易日历（上一交易日靠它，不在这里打网络）。
	cal := eng.TradeCalendar(false, 0)
	res["日历根数"] = len(cal)
	if n := len(cal); n > 0 {
		lo := n - 4
		if lo < 0 {
			lo = 0
		}
		res["日历尾部"] = cal[lo:]
	}
	// 环 2：上一交易日。空串 = 日历没取到或日期落在日历头之前 → 晋级率直接不算。
	prev := eng.PrevTradeDay("")
	res["上一交易日"] = prev
	// 环 3：代码表规模（全市场扫描的请求数）。
	res["代码表只数"] = len(eng.AllCodes())
	res["已判死的池日期"] = eng.DeadPoolDates()
	if meta, ok := eng.PoolMetaFor(prev); ok {
		res["本轮前已有meta"] = meta
	}
	// 环 4：真去扫一遍（Wait=true 同步等，命令行场合就该等到底，别拿半份糊弄诊断）。
	t0 := time.Now()
	pools := eng.PoolBars(engine.PoolQuery{Dates: []string{prev}, Wait: true})
	res["扫描耗时"] = time.Since(t0).Round(100 * time.Millisecond).String()
	res["池只数"] = len(pools[prev])
	if meta, ok := eng.PoolMetaFor(prev); ok {
		res["meta"] = meta // codes/got/no_bar/lu/partial/secs/threads/err
	}
	// 环 5：有了分母才有的摘要与曲线。
	if st := eng.PromotionStats(); st != nil {
		res["晋级率"] = map[string]any{
			"prev_date": st.PrevDate, "昨日只数": st.YTotal, "晋级": st.Ok, "分母": st.Total,
			"梯队≥2板": st.LadderNow, "分母来源": st.Src, "各档": st.Lines,
		}
	} else {
		res["晋级率"] = "PromotionStats 返回 nil（上一交易日为空 → 与界面同一断点）"
	}
	liveNow := eng.PromoLiveNow()
	pts := eng.PromoCurvePoints(liveNow)
	res["曲线"] = map[string]any{"live_now": liveNow, "点数": len(pts)}
	res["晋级率internals"] = eng.PromoStatus() // prev_date/src/fails/paused_sec/live_codes/has_promo
	return res
}
