package engine

// minute_mkt_key_test.go —— 分时缓存的键里**必须有市场号**。
// 现场（2026-12-01）：界面把沪市的票按深市去问（行上 market 字段是字符串 "SH"，
// 被 `intOf` 当成 0），站点回的是**空**而不是错误 → 引擎把「这天没有分时」当结论缓存
// （minuteEmptyTTL：今天 120 秒、历史日永久），于是同一只票按沪市再问也拿不到。
// 用户看到的就是一句「603306 读不到数据」。

import (
	"fmt"
	"testing"

	"dingpan/internal/tdx"
)

// onlyOneMarket 只有**对的** market 才给数据，错的一律回空行（不报错）——这是 7709 的真实行为。
type onlyOneMarket struct {
	want  int
	calls map[string]int
}

func (f *onlyOneMarket) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[fmt.Sprintf("%d:%s:%d", market, code, date)]++
	if market != f.want {
		return nil, nil // 错市场：答了，但没给行
	}
	return minutePts(240), nil
}
func (f *onlyOneMarket) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	return nil, nil
}
func (f *onlyOneMarket) HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error) {
	return nil, nil
}
func (f *onlyOneMarket) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) { return nil, nil }

func TestMinuteCacheKeyHasMarket(t *testing.T) {
	e := New(DefaultOptions())
	src := &onlyOneMarket{want: 1}
	e.Src = src
	e.Cal = []int{20261126, 20261127}
	const date = 20261127 // 历史日：空结论的 TTL 是永久，最能暴露这个问题

	// 先按**错的市场**问一次：应当是空。
	pts, _, _ := e.MinutesForAt("603306", 0, MinutesOpts{Date: date, UseSrc: true})
	if len(pts) != 0 {
		t.Fatalf("错市场本该空，得到 %d 点", len(pts))
	}
	// 再按**对的市场**问：不能被上面那条空结论挡住。
	pts, srcTag, used := e.MinutesForAt("603306", 1, MinutesOpts{Date: date, UseSrc: true})
	if len(pts) != 240 {
		t.Fatalf("对的市场被错市场的空结论挡住了：n=%d src=%q used=%d calls=%v", len(pts), srcTag, used, src.calls)
	}
	if src.calls["1:603306:20261127"] != 1 {
		t.Errorf("沪市那次没真发过请求，calls=%v", src.calls)
	}
	// 反过来也成立：先对后错，错的那次仍应空（缓存不能把真数据串给错市场）。
	e2 := New(DefaultOptions())
	e2.Src = &onlyOneMarket{want: 1}
	e2.Cal = []int{20261126, 20261127}
	if got, _, _ := e2.MinutesForAt("603306", 1, MinutesOpts{Date: date, UseSrc: true}); len(got) != 240 {
		t.Fatalf("先按沪市问就该有 240 点")
	}
	if got, _, _ := e2.MinutesForAt("603306", 0, MinutesOpts{Date: date, UseSrc: true}); len(got) != 0 {
		t.Errorf("深市那次串到了沪市的数据：%d 点", len(got))
	}
	// 同市场同码：第二次必须命中缓存（别把这次改动变成「每拍都问站点」）。
	e3 := New(DefaultOptions())
	s3 := &onlyOneMarket{want: 1}
	e3.Src = s3
	e3.Cal = []int{20261126, 20261127}
	for i := 0; i < 3; i++ {
		if got, _, _ := e3.MinutesForAt("603306", 1, MinutesOpts{Date: date, UseSrc: true}); len(got) != 240 {
			t.Fatalf("第 %d 次取空了", i+1)
		}
	}
	if n := s3.calls["1:603306:20261127"]; n != 1 {
		t.Errorf("同市场同码应当只问一次，实际问了 %d 次（calls=%v）", n, s3.calls)
	}
}
