package engine

// 晋级率的**纯计算**开销（现场问：曲线出来那么慢，是不是运算量大？）。
//
// 这里把「算」与「取」分开：昨日池（分母）用假源一次给足、当日行直接塞进 State，
// 于是这两条 benchmark 里没有任何网络。量级按 2026-12-01 真机：昨日池 226 只、
// 当日跟踪 350 行（其中一半 sealed，每行 2~4 段逐笔段）、栅格 242 点。
//
// 跑法：go test -tags production ./internal/engine -bench 'Promo' -benchtime 20x -run '^$'

import (
	"fmt"
	"testing"
)

func promoBenchEngine(tb *testing.B) *Engine {
	tb.Helper()
	m := newEngineFor("20261201", nil, nil)
	m.Cal = []int{20261130, 20261201}
	m.SetPoolCache(map[string]map[string]*LianbanInfo{}) // 7709 自算那份没有 → 用假东财源
	yp := make([]YPoolItem, 0, 226)
	for i := 0; i < 226; i++ {
		yp = append(yp, YPoolItem{C: fmt.Sprintf("60%04d", i), N: fmt.Sprintf("甲%d", i), Lbc: i%5 + 1})
	}
	m.SetEMPoolSource(&promoFailHook{items: map[string][]YPoolItem{"20261130": yp}})

	for i := 0; i < 350; i++ {
		code := fmt.Sprintf("60%04d", i)
		seg := []LimitSeg{{A: "09:35", B: "10:12", N: 1}, {A: "10:20", B: "11:02", N: 2}}
		if i%3 == 0 {
			seg = append(seg, LimitSeg{A: "13:05", B: "14:20", N: 3})
		}
		status := "sealed"
		if i%2 == 1 {
			status = "fall"
		}
		r := &Row{Code: code, Name: fmt.Sprintf("票%d", i), Status: status,
			FirstTouch: "09:31", FirstSeal: "09:35", LastOpen: "11:03", LastSeal: "10:20",
			Lianban: i%4 + 1, Segs: seg}
		m.State[code] = r
		m.stateOrder = append(m.stateOrder, code)
	}
	return m
}

// BenchmarkPromotionStats 每轮的聚合（分母已缓存）：350 行 × 226 只池。
func BenchmarkPromotionStats(tb *testing.B) {
	m := promoBenchEngine(tb)
	if res := m.PromotionStats(); res == nil || res.Total == 0 {
		tb.Fatalf("夹具没造出分母：%+v", res)
	}
	tb.ResetTimer()
	for i := 0; i < tb.N; i++ {
		res := m.PromotionStats()
		if res == nil {
			tb.Fatal("分母丢了")
		}
	}
}

// BenchmarkPromoCurvePoints 每轮的曲线：242 点栅格 × 350 行的封板区间。
func BenchmarkPromoCurvePoints(tb *testing.B) {
	m := promoBenchEngine(tb)
	if res := m.PromotionStats(); res == nil {
		tb.Fatal("先要有分母")
	}
	tb.ResetTimer()
	for i := 0; i < tb.N; i++ {
		pts := m.PromoCurvePoints("15:00")
		if len(pts) != 242 {
			tb.Fatalf("栅格不是 242 点：%d", len(pts))
		}
	}
}
