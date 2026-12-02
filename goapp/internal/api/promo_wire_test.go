package api

// ---------------------------------------------------------------------------
// promo_wire.go 的契约测试：只验「字段名/形态/空态」，口径本身由
// internal/engine/promo_test.go 拿金标准夹具硬对拍。
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dingpan/internal/em"
	"dingpan/internal/engine"
)

// 绑定签名必须与 panels_dump.go 的接口断言一致（缺一个 --dump-panels 就报「三页签绑定缺失」）。
var (
	_ promotionAPI  = (*App)(nil)
	_ promoCurveAPI = (*App)(nil)
	// PromoBridge 就是 PromotionProvider 的实现，EngineSource 接线时直接嵌它。
	_ PromotionProvider = (*PromoBridge)(nil)
)

// promoWireKeys API.md §4.1 规定的 Promotion() 键集合。
var promoWireKeys = []string{"groups", "ladder_now", "lines", "ok", "orphans", "prev_date",
	"rate", "src", "tier_of", "total", "y_total"}

func promoWireSortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// promoWireNum 取数字：过一遍 JSON 的是 float64，空态那个 total 是 Go 的 int —— 别硬断言类型。
func promoWireNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

// promoMustNum 取 payload 里的数字字段（不是数字就直接 Fail）。
func promoMustNum(t *testing.T, m map[string]any, k string) float64 {
	t.Helper()
	v, ok := promoWireNum(m[k])
	if !ok {
		t.Fatalf("%s 不是数字：%#v", k, m[k])
	}
	return v
}

// promoWireEngine 只用导出 API 搭一个最小状态：昨日池两只（1 板、2 板）、今日一只晋级、一只炸板。
func promoWireEngine() *engine.Engine {
	o := EngineOptions()
	o.Date = "20261113"
	m := engine.New(o)
	m.SetMode("live")
	m.Now = func() time.Time { return time.Date(2026, 11, 13, 10, 30, 0, 0, time.Local) }
	m.Cal = []int{20261112, 20261113}
	m.SetPoolCache(map[string]map[string]*engine.LianbanInfo{"20261112": {
		"000010": {Code: "000010", Name: "甲", Lianban: 1},
		"000011": {Code: "000011", Name: "乙", Lianban: 2},
	}})
	mk := func(code, name, status string, lb int, firstSeal string) {
		r := m.Blank(code, name, 0)
		r.Status = status
		r.Lianban = lb
		r.FirstSeal = firstSeal
		r.SealSegments = "-"
		m.State[code] = r
	}
	mk("000010", "甲", "sealed", 2, "10:00:00") // 1进2 成功，10:00 起封到收盘
	mk("000011", "乙", "touch", 2, "10:00:00")  // 现在没封住（炸板）：不进今日分子
	return m
}

// noCalPromoEngine 没有交易日历的引擎：昨日池必然取不到（东财钩子也没接）→ 快照应为空态。
func noCalPromoEngine() *engine.Engine {
	m := promoWireEngine()
	m.Cal = nil
	return m
}

func TestPromotionWireShape(t *testing.T) {
	b := NewPromoBridge(promoWireEngine())
	got := b.Promotion()
	if k := promoWireSortedKeys(got); len(k) != len(promoWireKeys) {
		t.Fatalf("Promotion() 键数不对：%v", k)
	} else {
		for i := range promoWireKeys {
			if k[i] != promoWireKeys[i] {
				t.Fatalf("Promotion() 键集合应为 %v，得到 %v", promoWireKeys, k)
			}
		}
	}
	if got["prev_date"] != "20261112" {
		t.Fatalf("prev_date=%v", got["prev_date"])
	}
	for _, k := range []string{"y_total", "total", "ok", "ladder_now"} {
		if v, ok := promoWireNum(got[k]); !ok || v == 0 {
			t.Fatalf("%s 应为非零数字，得到 %#v", k, got[k])
		}
	}
	num := func(k string) float64 {
		v, ok := promoWireNum(got[k])
		if !ok {
			t.Fatalf("%s 不是数字：%#v", k, got[k])
		}
		return v
	}
	if num("ok") != 1 || num("total") != 2 || num("y_total") != 2 {
		t.Fatalf("ok/total/y_total = %v/%v/%v 期望 1/2/2", got["ok"], got["total"], got["y_total"])
	}
	if num("rate") != 50.0 {
		t.Fatalf("rate=%v 期望 50", got["rate"])
	}
	if num("ladder_now") != 1 { // 只有甲今天封住且 ≥2 板
		t.Fatalf("ladder_now=%v 期望 1", got["ladder_now"])
	}
	if got["src"] != "7709日线" {
		t.Fatalf("src=%v", got["src"])
	}
	lines, _ := got["lines"].([]any)
	if len(lines) != 2 || lines[0] != "1进2 1/1=100.0%" || lines[1] != "2进3 0/1=0.0%" {
		t.Fatalf("lines=%v", lines)
	}
	groups, _ := got["groups"].(map[string]any)
	if len(groups) != 2 {
		t.Fatalf("groups=%v", groups)
	}
	g1, _ := groups["1"].(map[string]any)
	g2, _ := groups["2"].(map[string]any)
	if g1 == nil || g2 == nil {
		t.Fatalf("groups 的键必须是字符串档位：%v", groups)
	}
	if f, _ := g1["fails"].([]any); len(f) != 0 {
		t.Fatalf("1 进 2 全晋级，fails 应为空数组：%v", f)
	}
	f2, _ := g2["fails"].([]any)
	if len(f2) != 1 {
		t.Fatalf("2 进 3 应有一条 fails：%v", g2)
	}
	pair, _ := f2[0].([]any)
	if len(pair) != 2 || pair[0] != "乙" {
		t.Fatalf("fails 元素应为 [名称, 今日板数]，得到 %v", f2[0])
	}
	if v, ok := promoWireNum(pair[1]); !ok || v != 0 {
		t.Fatalf("fails 第二元应为今日板数 0，得到 %#v", pair[1])
	}
	tierOf, _ := got["tier_of"].(map[string]any)
	if len(tierOf) != 2 {
		t.Fatalf("tier_of=%v", tierOf)
	}
	if v, ok := promoWireNum(tierOf["000010"]); !ok || v != 1 {
		t.Fatalf("tier_of[000010]=%#v 期望 1", tierOf["000010"])
	}
	if v, ok := promoWireNum(tierOf["000011"]); !ok || v != 2 {
		t.Fatalf("tier_of[000011]=%#v 期望 2", tierOf["000011"])
	}
	if orphans, ok := got["orphans"].([]any); !ok || len(orphans) != 0 {
		t.Fatalf("orphans 应为空数组：%#v", got["orphans"])
	}
	// 送进 Wails 的 JSON 形态（groups 键是字符串、fails/orphans 是数组）
	bb, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	t.Logf("Promotion() JSON：%s", string(bb))
}

func TestPromoCurveWireShape(t *testing.T) {
	b := NewPromoBridge(promoWireEngine())
	got := b.PromoCurve()
	keys := promoWireSortedKeys(got)
	if len(keys) != 1 || keys[0] != "points" {
		t.Fatalf("PromoCurve() 只应有 points 一个键，得到 %v", keys)
	}
	pts, ok := got["points"].([]engine.PromoPoint)
	if !ok {
		t.Fatalf("points 类型不对：%T", got["points"])
	}
	if len(pts) != 242 {
		t.Fatalf("曲线应为 242 点，得到 %d", len(pts))
	}
	// 10:30：甲封着（近似区间 10:00-15:00）且 live_now 也是 10:30；乙 status=touch 没有区间
	var at1030, at0930 engine.PromoPoint
	for _, p := range pts {
		switch p.T {
		case "10:30":
			at1030 = p
		case "09:30":
			at0930 = p
		}
	}
	if at1030.ZT != 1 || at1030.Ok != 1 || at1030.Tiers["1"] != 1 || at1030.Tiers["2"] != 0 {
		t.Fatalf("10:30 点不对：%+v", at1030)
	}
	if at0930.ZT != 0 || at0930.Ok != 0 {
		t.Fatalf("09:30 点应为空：%+v", at0930)
	}
	bb, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if len(bb) == 0 {
		t.Fatal("空 JSON")
	}
	// tiers 必须是对象、键是档位字符串（前端 promo(canvas, points) 直接下标取）
	var doc struct {
		Points []struct {
			T     string         `json:"t"`
			ZT    int            `json:"zt"`
			Ok    int            `json:"ok"`
			Tiers map[string]int `json:"tiers"`
		} `json:"points"`
	}
	if err := json.Unmarshal(bb, &doc); err != nil {
		t.Fatalf("PromoCurve() 的 JSON 不符合契约：%v", err)
	}
	if len(doc.Points) != 242 {
		t.Fatalf("JSON 里 points=%d", len(doc.Points))
	}
	if p0 := doc.Points[0]; p0.T != "09:30" || len(p0.Tiers) != 2 {
		t.Fatalf("首点不对：%+v", p0)
	}
	if last := doc.Points[241]; last.T != "15:00" || last.ZT != 1 || last.Ok != 1 {
		t.Fatalf("末点应为「甲仍封到收盘」：%+v", last)
	}
}

func TestPromotionAndCurveEmptyWithoutEngine(t *testing.T) {
	b := NewPromoBridge(nil)
	got := b.Promotion()
	if len(got) != 2 || got["prev_date"] != "" {
		t.Fatalf("空态应为 {\"prev_date\":\"\",\"total\":0}，得到 %#v", got)
	}
	if v, ok := promoWireNum(got["total"]); !ok || v != 0 {
		t.Fatalf("空态 total=%#v 期望 0", got["total"])
	}
	if keys := promoWireSortedKeys(got); len(keys) != 2 || keys[0] != "prev_date" || keys[1] != "total" {
		t.Fatalf("空态键集合=%v", keys)
	}
	c := b.PromoCurve()
	bb, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if string(bb) != `{"points":[]}` {
		t.Fatalf("空曲线 JSON=%s", string(bb))
	}
}

// TestEMPoolFallbackThroughEngine 东财涨停池兜底的端到端：
// 夹具 em_pool_zt_20261113.json → em.ParseZTPool → NewEMPoolSource/SetupEMPoolWith →
// engine.PromotionStats（src 标 '东财涨停池'），并验证「同一天只取一次」（Python 的 _ypool_cache）。
// 全程走 httptest，不连外网。
func TestEMPoolFallbackThroughEngine(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "em_pool_zt_20261113.json"))
	if err != nil {
		t.Fatalf("缺夹具 em_pool_zt_20261113.json：%v", err)
	}
	hits := 0
	var lastURI string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		lastURI = r.URL.RequestURI()
		fmt.Fprintf(w, `{"data":{"pool":%s}}`, string(raw))
	}))
	defer srv.Close()

	o := EngineOptions()
	o.Date = "20261113"
	o.PoolSrc = "em" // 直接按东财口径取昨日池（7709 不可用时引擎也会自动走到这一路）
	m := engine.New(o)
	m.SetMode("live")
	m.Now = func() time.Time { return time.Date(2026, 11, 13, 15, 30, 0, 0, time.Local) }
	if SetupEMPoolWith(m, &em.PoolFetcher{Base: srv.URL}) == nil {
		t.Fatal("SetupEMPoolWith 返回 nil")
	}

	res := m.PromotionStats()
	if res == nil {
		t.Fatalf("东财池应当取到（夹具 37 条）")
	}
	if res.PrevDate != "20261112" {
		t.Fatalf("prev_date=%q 期望 20261112（回找第一天）", res.PrevDate)
	}
	if res.Src != "东财涨停池" || m.PoolSrc != "东财涨停池" {
		t.Fatalf("src=%q / PoolSrc=%q 期望 东财涨停池", res.Src, m.PoolSrc)
	}
	if res.YTotal != 37 || res.Total != 37 || res.Ok != 0 || res.LadderNow != 0 {
		t.Fatalf("y_total/total/ok/ladder=%d/%d/%d/%d 期望 37/37/0/0",
			res.YTotal, res.Total, res.Ok, res.LadderNow)
	}
	// 档位分布来自夹具的 lbc：1:30 / 2:4 / 3:2 / 4:1；今日没有封板行 → 各档 0 晋级
	wantLines := []string{"1进2 0/30=0.0%", "2进3 0/4=0.0%", "3进4 0/2=0.0%", "4进5 0/1=0.0%"}
	if len(res.Lines) != len(wantLines) {
		t.Fatalf("lines=%v", res.Lines)
	}
	for i := range wantLines {
		if res.Lines[i] != wantLines[i] {
			t.Fatalf("lines[%d]=%q 期望 %q", i, res.Lines[i], wantLines[i])
		}
	}
	// fails：每档 min(8, 落选数) 条，元素 [名称, 0]
	wantFails := map[string]int{"1": 8, "2": 4, "3": 2, "4": 1}
	got := wireMap(res)
	gg, _ := got["groups"].(map[string]any)
	if len(gg) != 4 {
		t.Fatalf("groups=%v", gg)
	}
	for k, wl := range wantFails {
		g, _ := gg[k].(map[string]any)
		f, _ := g["fails"].([]any)
		if len(f) != wl {
			t.Errorf("groups[%s].fails 条数=%d 期望 %d", k, len(f), wl)
		}
		for _, it := range f {
			arr, _ := it.([]any)
			v, okNum := promoWireNum(arr[1])
			if len(arr) != 2 || arr[0] == "" || !okNum || v != 0 {
				t.Errorf("fails 元素不对：%v", it)
				break
			}
		}
	}
	// tier_of 37 条 + orphans 空
	if len(res.TierOf) != 37 || len(res.Orphans) != 0 {
		t.Fatalf("tier_of=%d orphans=%d", len(res.TierOf), len(res.Orphans))
	}
	// URL 与 Python em_pool 一致（date 落在回找的第一天）
	wantURI := "/getTopicZTPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt" +
		"&Pageindex=0&pagesize=300&sort=fbt:asc&date=20261112"
	if lastURI != wantURI {
		t.Fatalf("URL：\n  Go    =%s\n  期望=%s", lastURI, wantURI)
	}
	// 再来一次：那天已缓存（Python 的 _ypool_cache），不该再打东财
	if res2 := m.PromotionStats(); res2 == nil || res2.PrevDate != "20261112" {
		t.Fatalf("第二次应当用缓存的池：%+v", res2)
	}
	if hits != 1 {
		t.Fatalf("东财请求次数=%d 期望 1", hits)
	}
	if st := m.PromoStatus(); st["fails"] != 0 {
		t.Fatalf("取到池就不该有失败计数：%v", st)
	}
	// 曲线也出来了（242 点、档位键 1..4）
	c := NewPromoBridge(m).PromoCurve()
	if pts, ok2 := c["points"].([]engine.PromoPoint); !ok2 || len(pts) != 242 {
		t.Fatalf("曲线点数不对：%T", c["points"])
	} else if len(pts[0].Tiers) != 4 {
		t.Fatalf("tiers 档数=%d 期望 4：%v", len(pts[0].Tiers), pts[0].Tiers)
	}
	t.Logf("东财兜底端到端：hits=%d uri=%s y_total=%d lines=%v src=%s", hits, lastURI, res.YTotal, res.Lines, res.Src)
}

// ---------------------------------------------------------------------------
// 每轮快照（runPanesSnapshots，与 Python publish() 同构）：
// 写只在扫描 goroutine，绑定只读快照 —— 绑定绝不直接读 Engine。
// ---------------------------------------------------------------------------

func TestPromoSnapshotUpdatesEachRound(t *testing.T) {
	eng := promoWireEngine()
	s := &EngineSource{}
	s.eng = eng

	// 还没跑过一轮：绑定必须给契约空态
	if got := s.Promotion(); len(got) != 2 || got["prev_date"] != "" {
		t.Fatalf("第一轮前 Promotion() 应是空态：%#v", got)
	}
	if bb, _ := json.Marshal(s.PromoCurve()); string(bb) != `{"points":[]}` {
		t.Fatalf("第一轮前 PromoCurve()=%s", string(bb))
	}

	// 第 1 轮
	s.runPanesSnapshots(eng)
	p1 := s.Promotion()
	if p1["prev_date"] != "20261112" || promoMustNum(t, p1, "ok") != 1 ||
		promoMustNum(t, p1, "ladder_now") != 1 {
		t.Fatalf("第 1 轮快照=%v", p1)
	}
	c1, _ := s.PromoCurve()["points"].([]engine.PromoPoint)
	if len(c1) != 242 {
		t.Fatalf("第 1 轮曲线点数=%d", len(c1))
	}
	last1 := c1[241] // 15:00：只有甲封到收盘

	// 第 2 轮：乙回封并且 3 板 → 摘要与曲线都要变
	eng.RoundNo = 1
	if r := eng.State["000011"]; r != nil {
		r.Status = "sealed"
		r.Lianban = 3
	}
	s.runPanesSnapshots(eng)
	p2 := s.Promotion()
	if promoMustNum(t, p2, "ok") != 2 || promoMustNum(t, p2, "ladder_now") != 2 {
		t.Fatalf("第 2 轮快照没更新（ok/ladder）：%v", p2)
	}
	c2, _ := s.PromoCurve()["points"].([]engine.PromoPoint)
	if len(c2) != 242 {
		t.Fatalf("第 2 轮曲线点数=%d", len(c2))
	}
	last2 := c2[241]
	if last1.ZT != 1 || last2.ZT != 2 || last2.Ok != 2 {
		t.Fatalf("曲线 15:00 点应随轮次变：第1轮=%+v 第2轮=%+v", last1, last2)
	}
	t.Logf("快照逐轮更新：ok %v→%v、ladder %v→%v、15:00 zt %d→%d（round=%d）",
		p1["ok"], p2["ok"], p1["ladder_now"], p2["ladder_now"], last1.ZT, last2.ZT, eng.RoundNo)

	// 引擎重建 → 换桥 → 旧快照作废（不能继续读旧引擎的状态）。
	// 这里第二台引擎故意没有交易日历（昨日池取不到）→ 快照应当变成空态。
	s.runPanesSnapshots(noCalPromoEngine())
	if got := s.Promotion(); len(got) != 2 || got["prev_date"] != "" {
		t.Fatalf("换引擎后不该读到旧引擎的快照：%#v", got)
	}
	if bb, _ := json.Marshal(s.PromoCurve()); string(bb) != `{"points":[]}` {
		t.Fatalf("换引擎后曲线应回到空态：%s", string(bb))
	}
}

func TestPromoBindingsNeverTouchEngine(t *testing.T) {
	eng := promoWireEngine()
	s := &EngineSource{}
	s.eng = eng
	s.runPanesSnapshots(eng)
	want := s.Promotion()
	wantCurve, _ := s.PromoCurve()["points"].([]engine.PromoPoint)
	if len(wantCurve) != 242 {
		t.Fatalf("快照曲线点数=%d", len(wantCurve))
	}

	// 引擎被收走（重连/停机）：绑定必须仍然返回上一份快照，且不 panic
	s.eng = nil
	got := s.Promotion()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("绑定应当只读快照：\n  之前=%v\n  现在=%v", want, got)
	}
	gotCurve, _ := s.PromoCurve()["points"].([]engine.PromoPoint)
	if len(gotCurve) != len(wantCurve) || !reflect.DeepEqual(gotCurve[241], wantCurve[241]) {
		t.Fatalf("曲线快照不一致：%d vs %d", len(gotCurve), len(wantCurve))
	}
	// App 层同样（src 就是这个 EngineSource）
	a := NewApp(nil, s)
	if a.Promotion()["prev_date"] != "20261112" {
		t.Fatalf("App.Promotion() 在 eng=nil 后=%#v", a.Promotion())
	}
	if pts, ok := a.PromoCurve()["points"].([]engine.PromoPoint); !ok || len(pts) != 242 {
		t.Fatalf("App.PromoCurve() 在 eng=nil 后=%#v", a.PromoCurve())
	}
	// 绑定不会顺手建桥/建快照：新 EngineSource 上没有任何快照就是空态
	fresh := &EngineSource{}
	if len(fresh.Promotion()) != 2 || len(fresh.PromoCurve()) != 1 {
		t.Fatalf("新 EngineSource 的绑定应给空态")
	}
}

// promoCheckPayloadInvariants 校验一份 payload 是「完整一轮」的结果（不是读了一半）。
// 没有 -race 的机器上，这就是快照读写安全性的替代证据：并发读到的每一份都必须自洽。
func promoCheckPayloadInvariants(t *testing.T, p, c map[string]any) {
	t.Helper()
	if len(p) == 2 { // 空态：只有 prev_date/total 两个键，曲线只应有 points
		if p["prev_date"] != "" {
			t.Errorf("空态 prev_date 应为空串，得到 %v", p["prev_date"])
		}
		if _, ok := c["points"]; !ok || len(c) != 1 {
			t.Errorf("空态曲线形状不对，键=%d：%v", len(c), promoWireSortedKeys(c))
		}
		return
	}
	if len(p) != len(promoWireKeys) {
		t.Errorf("promo 键数=%d 期望 %d（读半份？）：%v", len(p), len(promoWireKeys), p)
		return
	}
	total := promoMustNum(t, p, "total")
	yTotal := promoMustNum(t, p, "y_total")
	ok := promoMustNum(t, p, "ok")
	ladder := promoMustNum(t, p, "ladder_now")
	if total != yTotal { // 昨日池当分母：total 必须等于 y_total
		t.Errorf("total=%v != y_total=%v（读半份？）", total, yTotal)
	}
	if ok > total || ok > ladder {
		t.Errorf("ok=%v 不该大于 total=%v / ladder_now=%v", ok, total, ladder)
	}
	if orphans, _ := p["orphans"].([]any); orphans == nil {
		t.Errorf("orphans 不是数组：%#v", p["orphans"])
	}
	if tierOf, _ := p["tier_of"].(map[string]any); len(tierOf) != int(yTotal) {
		t.Errorf("tier_of=%d 条 != y_total=%v（读半份？）", len(tierOf), yTotal)
	}
	pts, okPts := c["points"].([]engine.PromoPoint)
	if !okPts || len(pts) != 242 {
		t.Errorf("curve points=%d（应 242）：%T", len(pts), c["points"])
		return
	}
	// 引擎自己的不变式：每个点 ok == sum(tiers)
	for _, pt := range pts {
		s := 0
		for _, v := range pt.Tiers {
			s += v
		}
		if pt.Ok != s {
			t.Errorf("%s ok=%d != Σtiers=%d（读半份？）", pt.T, pt.Ok, s)
			break
		}
		if pt.ZT < pt.Ok {
			t.Errorf("%s zt=%d < ok=%d（读半份？）", pt.T, pt.ZT, pt.Ok)
			break
		}
	}
}

// TestPromoSnapshotRaceWithBindings 模拟「扫描 goroutine 每轮写快照」+「前端并发读绑定」，
// 并逐份校验快照自洽（读半份一定挂在 invariant 上）。
// 有 C 编译器的机器上这条配 -race 跑：go test -race ./internal/api -run TestPromoSnapshotRace -v
func TestPromoSnapshotRaceWithBindings(t *testing.T) {
	eng := promoWireEngine()
	s := &EngineSource{}
	s.eng = eng
	a := NewApp(nil, s)

	var wg sync.WaitGroup
	var reads int64
	stop := make(chan struct{})
	// 读：8 个并发绑定（前端按需拉 + --dump-panels）
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				p := a.Promotion()
				c := a.PromoCurve()
				if c == nil {
					t.Error("PromoCurve() 返回 nil")
					return
				}
				promoCheckPayloadInvariants(t, p, c)
				atomic.AddInt64(&reads, 1)
			}
		}()
	}
	// 写：扫描 goroutine 每轮末尾算快照（runPanesSnapshots 就在那条线程上）
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			eng.RoundNo = i
			s.runPanesSnapshots(eng)
		}
		close(stop)
	}()
	wg.Wait()
	t.Logf("并发读绑定 %d 次 × 每轮快照 60 轮：全部自洽（无读半份）", atomic.LoadInt64(&reads))
	if got := s.Promotion(); got["prev_date"] != "20261112" {
		t.Fatalf("并发之后快照应还在：%#v", got)
	}
}

func TestAppPromotionFallbacks(t *testing.T) {
	SetPromoProvider(nil)
	a := NewApp(nil, nil) // StubSource：没接引擎，也没注册晋级率后备
	if got := a.Promotion(); len(got) != 2 || got["prev_date"] != "" {
		t.Fatalf("没接线时 Promotion() 应给空态，得到 %#v", got)
	}
	bb, err := json.Marshal(a.PromoCurve())
	if err != nil {
		t.Fatal(err)
	}
	if string(bb) != `{"points":[]}` {
		t.Fatalf("没接线时 PromoCurve() JSON=%s", string(bb))
	}

	// 注册后备（lead 接线方式 2）：App 的两个绑定必须原样转调
	bridge := NewPromoBridge(promoWireEngine())
	SetPromoProvider(bridge)
	defer SetPromoProvider(nil)
	got := a.Promotion()
	if got["prev_date"] != "20261112" || got["src"] != "7709日线" {
		t.Fatalf("走后备后 Promotion()=%#v", got)
	}
	if pts, ok := a.PromoCurve()["points"].([]engine.PromoPoint); !ok || len(pts) != 242 {
		t.Fatalf("走后备后 PromoCurve() 点数不对")
	}
}

// ---------------- --dump-panels 的产物（panels_dump.go）----------------

// dumpStub 只喂 panels_dump.go 那四个接口断言要的方法（不联网、不碰引擎），
// 让「落盘那份 JSON 的形状」能被单独钉住。
type dumpStub struct {
	hot   map[string][]map[string]any
	trend []map[string]any
}

func (d dumpStub) Promotion() map[string]any  { return map[string]any{"prev_date": "20261112"} }
func (d dumpStub) PromoCurve() map[string]any { return map[string]any{"points": []any{}} }
func (d dumpStub) HotBlocks(kind string) []map[string]any {
	return d.hot[kind]
}
func (d dumpStub) BlockTrend(days int, src string, online bool) []map[string]any { return d.trend }

// TestPanelsDumpHotHasThreeKinds 对拍落盘文件里 `hot` 必须带 **concept/style/industry 三键**。
//
// 现场问题：`--dump-panels` 是 tools\go_panels_parity.py 唯一的输入。加第三档那天，
// 如果这份 dump 还只写两键，Go 侧的界面明明算出了三档、对拍文件里却看不见 ⇒
// 「行业榜算了但没人核对」会一路漂到发布。反过来，三键也不能是三份概念榜的复制
// （每键都得是对应 kind 调出来的那份）。
func TestPanelsDumpHotHasThreeKinds(t *testing.T) {
	hot := map[string][]map[string]any{}
	for _, kind := range hotKinds {
		hot[kind] = []map[string]any{{"name": "榜-" + kind, "cnt": 1, "codes": "甲"}}
	}
	path := filepath.Join(t.TempDir(), "panels.json")
	if err := DumpPanels(dumpStub{hot: hot,
		trend: []map[string]any{{"key": "concept|聚氨酯", "kind": KindConcept, "name": "聚氨酯"}},
	}, path, 100, "auto", false); err != nil {
		t.Fatalf("DumpPanels：%v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读回 %s：%v", filepath.Base(path), err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("dump 不是合法 JSON：%v", err)
	}
	hotOut, ok := out["hot"].(map[string]any)
	if !ok {
		t.Fatalf("out[\"hot\"] 不是 object：%#v", out["hot"])
	}
	if len(hotOut) != len(hotKinds) {
		t.Errorf("hot 有 %d 键（要 %d 键）：%v", len(hotOut), len(hotKinds), keysOf(hotOut))
	}
	for _, kind := range hotKinds {
		rows, ok := hotOut[kind].([]any)
		if !ok || len(rows) != 1 {
			t.Errorf("hot.%s 应为 1 行的数组，得 %#v", kind, hotOut[kind])
			continue
		}
		row, _ := rows[0].(map[string]any)
		if row["name"] != "榜-"+kind {
			t.Errorf("hot.%s 的内容是 %v，不是这一档自己调出来的那份（三键不许是同一张榜的复制）", kind, row)
		}
	}
	// trend 段原样透传（对拍的另一半，别在这里改形态）
	if tr, ok := out["trend"].([]any); !ok || len(tr) != 1 {
		t.Errorf("out[\"trend\"] 应为 1 行的数组，得 %#v", out["trend"])
	}

	// 缺绑定时必须**不落盘**并在 error 里点名（对拍脚本不能读到半份文件）
	path2 := filepath.Join(t.TempDir(), "half.json")
	if err := DumpPanels(dumpNoHot{}, path2, 100, "auto", false); err == nil {
		t.Error("缺 App.HotBlocks 时 DumpPanels 应当报错，却没报")
	}
	if _, err := os.Stat(path2); !os.IsNotExist(err) {
		t.Errorf("缺绑定时不该写出 %s（对拍会读到半份文件）", filepath.Base(path2))
	}
}

// dumpNoHot 少一个 HotBlocks 的桩：钉 panels_dump.go 的 `missing` 那条路。
type dumpNoHot struct{}

func (dumpNoHot) Promotion() map[string]any                                     { return map[string]any{} }
func (dumpNoHot) PromoCurve() map[string]any                                    { return map[string]any{} }
func (dumpNoHot) BlockTrend(days int, src string, online bool) []map[string]any { return nil }
