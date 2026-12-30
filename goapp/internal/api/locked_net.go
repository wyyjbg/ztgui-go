package api

// 各页读取复用串行化的行情源。主连接失效时单独建立只读连接，
// 不在界面线程替换扫描器使用的客户端，也不依赖下一轮五档扫描恢复。

import (
	"fmt"
	"strconv"
	"time"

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

// 调用方持有 paneMu。
func (s *EngineSource) dropPaneSpare() {
	if s.paneSpare != nil {
		_ = s.paneSpare.Close()
		s.paneSpare = nil
	}
}

// paneRead 只在传输失败时重试一次。正常的空结果（例如停牌）不会触发换站。
// 多个页面同时失败也只拨一条连接，整站断网时限制重拨频率。
func paneRead[T any](s *EngineSource, op string, read func(engine.Source) ([]T, error)) ([]T, error) {
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	if s.closed {
		return nil, fmt.Errorf("行情连接已关闭")
	}
	s.mu.Lock()
	eng, cli := s.eng, s.cli
	var src engine.Source
	if eng != nil {
		src = eng.Src
	}
	s.mu.Unlock()
	if src == nil {
		return nil, fmt.Errorf("未连接行情站")
	}
	if s.paneOwner != eng {
		s.dropPaneSpare()
		s.paneOwner = eng
		s.paneRetryAt = time.Time{}
	}
	if s.paneSpare != nil {
		src = s.paneSpare
	}
	rows, err := read(src)
	if err == nil {
		return rows, nil
	}
	if _, ok := src.(*engine.TDXSource); !ok {
		return nil, err
	}
	s.dropPaneSpare()
	if time.Now().Before(s.paneRetryAt) {
		return nil, err
	}
	s.logf("图表 %s 请求失败（%v），尝试独立连接", op, err)
	c, err := s.dialPane(cli)
	if c != nil && err == nil {
		s.paneSpare = engine.NewTDXSource(c)
		rows, err = read(s.paneSpare)
		if err == nil {
			s.logf("图表独立连接恢复，%s 返回 %d 条", op, len(rows))
			return rows, nil
		}
		s.dropPaneSpare()
	}
	if err == nil {
		err = fmt.Errorf("未获得可用连接")
	}
	s.paneRetryAt = time.Now().Add(10 * time.Second)
	s.logf("图表 %s 重试失败（%v），10 秒后可重连", op, err)
	return nil, err
}

func (s *EngineSource) dialPane(main *tdx.Client) (*tdx.Client, error) {
	if s.dial == nil && main != nil && main.Host != "" {
		c, err := tdx.Dial(main.Host, strconv.Itoa(main.Port), 4*time.Second)
		if err == nil || s.cfg.Host != "" {
			return c, err
		}
	}
	return s.dialNow()
}

type chartSource struct {
	engine.Source
	s *EngineSource
}

func (c chartSource) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	return c.s.srcBars(market, code, category, start, count)
}
func (c chartSource) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return c.s.srcMinute(market, code, date)
}

func (s *EngineSource) srcBars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	return paneRead(s, "日K "+code, func(src engine.Source) ([]tdx.Bar, error) {
		return src.Bars(market, code, category, start, count)
	})
}

func (s *EngineSource) srcMinute(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return paneRead(s, "分时 "+code, func(src engine.Source) ([]tdx.MinutePoint, error) {
		return src.MinuteAt(market, code, date)
	})
}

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
	tk, err := paneRead(c.s, "逐笔 "+code, func(src engine.Source) ([]tdx.Tick, error) {
		return src.HistoryTicks(market, code, date, maxRows)
	})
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
