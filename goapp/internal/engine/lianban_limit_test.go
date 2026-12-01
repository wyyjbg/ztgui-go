package engine

// 连板判定要用**权威涨停价**（7709 五档给的、或东财/腾讯静态里的 `limit_up`），不能只按
// 「昨收×(1+档位)」反推。现场 2026-11-28：920092 汉鑫科技（北交所 30%）—— 11-26 收 18.92，
// 18.92×1.3=24.596，交易所给的涨停价是 **24.59**（截断），而 `LimitPrice` 的「+0.5 截断」给
// 24.60，于是收盘 24.59 被判成「今日未封」、连板清成 0（Python 侧接着被东财池的 1 顶掉，
// 来源还标成「东财池(7709缺日线)」，其实日线在）。

import (
	"testing"

	"dingpan/internal/tdx"
)

func bars920092() []Bar {
	raw := []tdx.Bar{
		{D: "20261125", O: 19.89, H: 20.39, L: 19.12, C: 19.12},
		{D: "20261126", O: 19.51, H: 19.55, L: 18.61, C: 18.92},
		{D: "20261127", O: 19.27, H: 24.59, L: 19.27, C: 24.59},
	}
	return NormBars(raw)
}

func TestLianbanKnownLimitBeatsComputedOne(t *testing.T) {
	bars := bars920092()
	if lp := LimitPrice(18.92, 0.30); lp != 24.60 {
		t.Fatalf("LimitPrice(18.92,0.30)=%v，希望 24.60（这条用例的前提）", lp)
	}
	plain := LianbanFromBars(bars, "920092", 2, "汉鑫科技", 20261127, PoolGap, PoolWindow)
	if plain == nil {
		t.Fatalf("没拿到连板信息")
	}
	if plain.LuToday {
		t.Errorf("按比例反推时居然判成涨停（Limit=%v），前提变了", plain.Limit)
	}
	if plain.Lianban != 0 {
		t.Errorf("按比例反推时连板=%d，希望 0（这就是现场那个错）", plain.Lianban)
	}

	fixed := LianbanFromBarsLimit(bars, "920092", 2, "汉鑫科技", 20261127, PoolGap, PoolWindow, 24.59)
	if fixed == nil {
		t.Fatalf("带权威涨停价时没拿到连板信息")
	}
	if !fixed.LuToday {
		t.Errorf("权威涨停价 24.59 下应判封住，got Lu=false（Limit=%v）", fixed.Limit)
	}
	if fixed.Lianban != 1 {
		t.Errorf("连板=%d，希望 1（首板）", fixed.Lianban)
	}
	if fixed.NDayNBoard != "1天1板" {
		t.Errorf("N天M板=%q，希望 1天1板", fixed.NDayNBoard)
	}
	if fixed.RatioSrc != "7709涨停价" {
		t.Errorf("ratio_src=%q，希望标出用了权威涨停价", fixed.RatioSrc)
	}
	if fixed.Limit != 24.59 {
		t.Errorf("limit=%v，希望 24.59", fixed.Limit)
	}
}

// 引擎接线：FillLianban 会把行上的 LimitUp 传下去（不传就等于退回按比例反推）。
func TestFillLianbanUsesRowLimitUp(t *testing.T) {
	m := newTestEngine(t, "20261127")
	src := newFakeSrc()
	src.bars = map[string][]tdx.Bar{"920092": {
		{D: "20261125", O: 19.89, H: 20.39, L: 19.12, C: 19.12},
		{D: "20261126", O: 19.51, H: 19.55, L: 18.61, C: 18.92},
		{D: "20261127", O: 19.27, H: 24.59, L: 19.27, C: 24.59},
	}}
	m.Src = src
	rows := []*Row{{Code: "920092", Name: "汉鑫科技", Market: "BJ", Status: "sealed", LimitUp: 24.59}}
	m.FillLianban(rows, nil)
	if rows[0].Lianban != 1 {
		t.Errorf("行上带了权威涨停价却没生效：lianban=%v，希望 1", rows[0].Lianban)
	}
	if rows[0].LianbanSrc != "7709日线" {
		t.Errorf("lianban_src=%q，希望「7709日线」（不再误标今日未封）", rows[0].LianbanSrc)
	}
}
