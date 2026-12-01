package api

// ---------------------------------------------------------------------------
// locked_net.go —— **一条会话、一把锁**（复盘 §7-C2）
//
// 引擎那侧的 7709 流量走 `engine.TDXSource`（内部有互斥锁，见 internal/engine/bars.go:147-156），
// 但周期快照、板块绑定（BlockTrend/BlockMinute）、`ChartDay` 以前都是直接拿 `s.cli` 裸发，
// 只被另一把 `trendNetMu` 保护 —— 而 `tdx.Client` 的注释写得很清楚：「非并发安全」。
// 现场症状就是日志里反复出现的「候选扫描不完整：tdx: 响应体不完整 / 响应头不完整」。
//
// 这一层把上面那些路径全部并到 TDXSource 的同一把锁上。指数解包（0x052d 响应里那 4 个
// 涨跌家数字节）由 `engine.IsIndexBarCode` 判：`88xxxx` / `399xxx` / 沪市 `000xxx` ——
// 与这些调用点原先显式传 `index=true` 的结果一致（周期快照取 000001、板块取 880xxx 都覆盖到了）。
// ---------------------------------------------------------------------------

import (
	"fmt"

	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// src 取引擎当前那条加锁会话（没连上就返回 false）。
//
// `eng.Src` 要在 s.mu 里读：轻连（reconnect.go::reconnectLight）会在扫描 goroutine 里
// 换掉这个字段，而这里是绑定/后台 goroutine 在读 —— Engine 非并发安全，跨 goroutine 就靠这把锁。
func (s *EngineSource) src() (engine.Source, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eng == nil || s.eng.Src == nil {
		return nil, false
	}
	return s.eng.Src, true
}

// srcBars 走 TDXSource 的 0x052d（自动判指数解包）。
func (s *EngineSource) srcBars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	src, ok := s.src()
	if !ok {
		return nil, fmt.Errorf("未连接行情站")
	}
	return src.Bars(market, code, category, start, count)
}

// srcMinute 走 TDXSource 的 0x0fb4。
func (s *EngineSource) srcMinute(market int, code string, date int) ([]tdx.MinutePoint, error) {
	src, ok := s.src()
	if !ok {
		return nil, fmt.Errorf("未连接行情站")
	}
	return src.MinuteAt(market, code, date)
}

// lockedBarsClient 给 internal/trend 用的加锁客户端（形状 = trend.BarsClient）。
// 传进来的 `index` 参数被忽略：解包与否一律按 IsIndexBarCode 判，避免调用点各写各的。
type lockedBarsClient struct{ s *EngineSource }

func (c lockedBarsClient) Bars(market int, code string, category, start, count int, index *bool) ([]tdx.Bar, error) {
	return c.s.srcBars(market, code, category, start, count)
}

func (c lockedBarsClient) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return c.s.srcMinute(market, code, date)
}

// DayBar 0x0fb5 单页。trend 的 `FillOnline`（本机日线 + 分笔补根）已在 §12 的取数清理里撤掉，
// 生产路径不会走到这里；留个明确错误，别让人以为还能用。
func (c lockedBarsClient) DayBar(market int, code string, date, maxRows int) (*tdx.BarOHLC, error) {
	src, ok := c.s.src()
	if !ok {
		return nil, fmt.Errorf("未连接行情站")
	}
	tk, err := src.HistoryTicks(market, code, date, maxRows)
	if err != nil || len(tk) == 0 {
		return nil, fmt.Errorf("没有逐笔")
	}
	ohlc := &tdx.BarOHLC{}
	for _, t := range tk {
		if t.Price <= 0 {
			continue
		}
		if ohlc.O == 0 {
			ohlc.O = t.Price
		}
		ohlc.C = t.Price
		if t.Price > ohlc.H {
			ohlc.H = t.Price
		}
		if ohlc.L == 0 || t.Price < ohlc.L {
			ohlc.L = t.Price
		}
		ohlc.N++
	}
	return ohlc, nil
}
