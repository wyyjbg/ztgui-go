package engine

// ---------------------------------------------------------------------------
// 连板晋级率（摘要 + 分钟级曲线）的对拍与单测。
//
// 夹具 testdata/golden/promo_20261113.json 由 tools\gen_go_golden_promo.py 从 Python 本体导出：
//
//	promo      = Monitor.promotion_stats()      （zt_monitor.py:2632）
//	curve      = Monitor.promo_curve_points()   （zt_monitor.py:2734，242 点，live_now=None）
//	intervals  = Monitor.sealed_intervals(r)    （zt_monitor.py:2706，逐只）
//	grid       = Monitor.grid_minutes()         （242 个 HH:MM）
//
// 昨日涨停池（分母）用同一目录下的 cache_pool_bars.json（= zt_pool_bars_cache.json 的夹具副本）：
// 20261112 那天 37 只就是夹具里的分母，20261113 那天 38 只给的是今日连板数（fill_lianban 同源）。
// ---------------------------------------------------------------------------

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"dingpan/internal/goldcmp"
)

// promoFixturePath 夹具路径（与 internal/em/em_test.go 的 fixture() 同一写法）。
func promoFixturePath(name string) string {
	return filepath.Join("..", "..", "testdata", "golden", name)
}

func promoFixtureBytes(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(promoFixturePath(name))
	if err != nil {
		t.Fatalf("读夹具 %s：%v", promoFixturePath(name), err)
	}
	return b
}

// promoFixture 读夹具（数字留 json.Number，交给 goldcmp 做数值容差）。
func promoFixture(t *testing.T, name string) map[string]any {
	t.Helper()
	var v any
	dec := json.NewDecoder(bytes.NewReader(promoFixtureBytes(t, name)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("解析夹具 %s：%v", name, err)
	}
	mm, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("夹具 %s 顶层不是 object", name)
	}
	return mm
}

// promoPoolDate 从 cache_pool_bars.json 取某天的全市场日线涨停池。
func promoPoolDate(t *testing.T, date string) map[string]*LianbanInfo {
	t.Helper()
	var f struct {
		Gap    int                                `json:"gap"`
		Window int                                `json:"window"`
		Pool   map[string]map[string]*LianbanInfo `json:"pool"`
	}
	if err := json.Unmarshal(promoFixtureBytes(t, "cache_pool_bars.json"), &f); err != nil {
		t.Fatalf("解析 cache_pool_bars.json：%v", err)
	}
	if f.Gap != PoolGap || f.Window != PoolWindow {
		t.Fatalf("夹具池口径 gap=%d window=%d，与默认 %d/%d 不符", f.Gap, f.Window, PoolGap, PoolWindow)
	}
	pool, ok := f.Pool[date]
	if !ok || len(pool) == 0 {
		t.Fatalf("夹具池里没有 %s（或为空）", date)
	}
	return pool
}

// promoEngine 用夹具搭出 Python 当时那一轮的引擎状态：
//
//	昨日池   ：cache_pool_bars.json 的 20261112（37 只，带名称/昨日板数）→ SetPoolCache
//	今日行   ：夹具 intervals 的 48 只（逐笔段 _segs = 夹具给的区间），
//	           今日连板数取 20261113 池的 lianban（与 fill_lianban 同一个 7709 日线口径）
//	日历     ：只需让 PrevTradeDay('20261113') = '20261112'
func promoEngine(t *testing.T) (*Engine, map[string]any, map[string]*LianbanInfo, map[string]*LianbanInfo) {
	t.Helper()
	doc := promoFixture(t, "promo_20261113.json")
	prevPool := promoPoolDate(t, "20261112")
	todayPool := promoPoolDate(t, "20261113")

	m := newEngineFor("20261113", nil, nil)
	m.Cal = []int{20261110, 20261111, 20261112, 20261113}
	m.SetPoolCache(map[string]map[string]*LianbanInfo{"20261112": prevPool})

	ivRaw, _ := doc["intervals"].(map[string]any)
	if len(ivRaw) == 0 {
		t.Fatalf("夹具 intervals 为空")
	}
	codes := make([]string, 0, len(ivRaw))
	for c := range ivRaw {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	for _, c := range codes {
		var ivs [][2]string
		reMarshal(t, ivRaw[c], &ivs)
		r := m.Blank(c, "", 0)
		r.Status = "sealed"
		for _, iv := range ivs {
			r.Segs = append(r.Segs, LimitSeg{A: iv[0], B: iv[1], N: 1})
		}
		lb := 0
		if v, ok := todayPool[c]; ok && v != nil {
			lb = v.Lianban
		}
		r.Lianban = lb
		if v, ok := prevPool[c]; ok && v != nil {
			r.Name = v.Name
		}
		m.State[c] = r
		m.stateOrder = append(m.stateOrder, c)
	}
	return m, doc, prevPool, todayPool
}

// ---------------------------------------------------------------------------
// 1) 242 点栅格 + 逐只 sealed_intervals
// ---------------------------------------------------------------------------

func TestPromoGridIs242(t *testing.T) {
	doc := promoFixture(t, "promo_20261113.json")
	gold, _ := doc["grid"].([]any)
	if len(gold) != 242 {
		t.Fatalf("夹具 grid 应为 242 点，得到 %d", len(gold))
	}
	m := newEngineFor("20261113", nil, nil)
	got := make([]string, 0, 242)
	for _, mm := range m.gridMinutes() {
		got = append(got, fmt.Sprintf("%02d:%02d", mm/60, mm%60))
	}
	eq(t, "grid 242 点", gold, goldcmp.Marshal(got))
	// 缓存路径（Python 的 self._grid）：第二次必须拿到同一份
	if len(m.gridMinutes()) != 242 {
		t.Fatalf("grid 缓存后长度变了")
	}
}

func TestPromoGoldenIntervals(t *testing.T) {
	m, doc, _, _ := promoEngine(t)
	ivRaw, _ := doc["intervals"].(map[string]any)
	codes := make([]string, 0, len(ivRaw))
	for c := range ivRaw {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	segN := 0
	for _, c := range codes {
		got := m.SealedIntervals(m.State[c])
		eq(t, fmt.Sprintf("intervals[%s]", c), ivRaw[c], got)
		segN += len(got)
	}
	t.Logf("sealed_intervals 对拍：%d 只 / %d 段全等（夹具 %d 只）", len(codes), segN, len(ivRaw))
}

// ---------------------------------------------------------------------------
// 2) 晋级率摘要 promotion_stats
// ---------------------------------------------------------------------------

// promoFailPairs 把 groups[n].fails 摊成 "名称|今日板数" 的列表（顺序保留）。
func promoFailPairs(g map[string]any) []string {
	out := []string{}
	fails, _ := g["fails"].([]any)
	for _, f := range fails {
		arr, ok := f.([]any)
		if !ok || len(arr) != 2 {
			continue
		}
		out = append(out, fmt.Sprintf("%v|%v", arr[0], arr[1]))
	}
	return out
}

// promoFailList 直接把 fails / fails_full 的数组摊成 "名称|今日板数" 列表。
func promoFailList(v any) []string {
	out := []string{}
	list, _ := v.([]any)
	for _, f := range list {
		arr, ok := f.([]any)
		if !ok || len(arr) != 2 {
			continue
		}
		out = append(out, fmt.Sprintf("%v|%v", arr[0], arr[1]))
	}
	return out
}

// promoWithoutFails 把 promo 里的 fails 明细抹成空数组，其余字段原样（用于「除明细外全等」）。
func promoWithoutFails(x map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range x {
		if k != "groups" {
			out[k] = v
			continue
		}
		gm, _ := v.(map[string]any)
		patched := map[string]any{}
		for nk, nv := range gm {
			nmm, _ := nv.(map[string]any)
			one := map[string]any{}
			for kk, vv := range nmm {
				if kk == "fails" {
					one[kk] = []any{}
				} else {
					one[kk] = vv
				}
			}
			patched[nk] = one
		}
		out[k] = patched
	}
	return out
}

func TestPromoGoldenPromotion(t *testing.T) {
	m, doc, prevPool, todayPool := promoEngine(t)
	gold, _ := doc["promo"].(map[string]any)
	if gold == nil {
		t.Fatalf("夹具没有 promo 节点")
	}
	res := m.PromotionStats()
	if res == nil {
		t.Fatalf("PromotionStats 返回 nil（昨日池应当来自 7709 日线池）")
	}
	got, ok := goldcmp.Marshal(res).(map[string]any)
	if !ok {
		t.Fatalf("PromotionStats 序列化后不是 object")
	}

	// 契约键集合：API.md §4.1 的 11 个键，一字不差
	gk := make([]string, 0, len(got))
	for k := range got {
		gk = append(gk, k)
	}
	sort.Strings(gk)
	want := []string{"groups", "ladder_now", "lines", "ok", "orphans", "prev_date",
		"rate", "src", "tier_of", "total", "y_total"}
	eq(t, "promo 键集合", goldcmp.Marshal(want), goldcmp.Marshal(gk))
	// 夹具那侧：11 个契约键必须都在（夹具可能带对拍用的额外元数据，例如 promo.fails_full）
	for _, k := range want {
		if _, ok := gold[k]; !ok {
			t.Errorf("夹具 promo 缺契约键 %s", k)
		}
	}
	extra := []string{}
	for k := range gold {
		found := false
		for _, w := range want {
			if k == w {
				found = true
				break
			}
		}
		if !found {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		t.Logf("夹具 promo 里不属于 wire 契约的额外元数据：%v（Go 不输出，也不参与对拍）", extra)
	}

	// 除 fails 明细之外的每一个字段/数组/对象都必须全等
	// （fails_full 是夹具给对拍脚本用的元数据，不属于 wire 契约，Go 不输出）
	goldNoFails := promoWithoutFails(gold)
	delete(goldNoFails, "fails_full")
	eq(t, "promo（除 fails 明细）", goldNoFails, promoWithoutFails(got))

	// fails 明细：条数、元素形状、以及「落选集合」本身
	goldG, _ := gold["groups"].(map[string]any)
	gotG, _ := got["groups"].(map[string]any)
	if len(goldG) != len(gotG) {
		t.Fatalf("groups 档数不同 夹具=%d Go=%d", len(goldG), len(gotG))
	}
	// 期望的落选全集（夹具那侧与 Go 这侧都必须从它里面出）
	fullSet := map[int]map[string]bool{}
	{
		codes := make([]string, 0, len(prevPool))
		for c := range prevPool {
			codes = append(codes, c)
		}
		sort.Strings(codes)
		for _, c := range codes {
			v := prevPool[c]
			if v == nil {
				continue
			}
			n := v.Lianban
			if n == 0 {
				n = 1 // Python: int(it.get('lbc') or 1)
			}
			lb := 0
			if t2, ok2 := todayPool[c]; ok2 && t2 != nil {
				lb = t2.Lianban
			}
			if lb >= n+1 {
				continue
			}
			nm := v.Name
			if nm == "" {
				nm = c
			}
			key := fmt.Sprintf("%s|%d", nm, lb)
			if fullSet[n] == nil {
				fullSet[n] = map[string]bool{}
			}
			fullSet[n][key] = true
		}
	}
	tierKeys := make([]string, 0, len(goldG))
	for k := range goldG {
		tierKeys = append(tierKeys, k)
	}
	sort.Strings(tierKeys)
	// 夹具里的 promo.fails_full（有的话）：每一档**全部**落选 (名称, 今日板数)，不受 8 条截断影响。
	// 有了它就能硬断言「Go 算出来的落选全集 == Python 的落选全集」，截断只影响留哪 8 条。
	failFullRaw, hasFailFull := gold["fails_full"].(map[string]any)
	nFull := 0
	if hasFailFull {
		for _, k := range tierKeys {
			ff := promoFailList(failFullRaw[k])
			nFull += len(ff)
			n := atoiQuick(k)
			if len(ff) != len(fullSet[n]) {
				t.Errorf("groups[%d]：夹具 fails_full=%d 条，Go 落选全集=%d 条（对不上）",
					n, len(ff), len(fullSet[n]))
			}
			for _, x := range ff {
				if !fullSet[n][x] {
					t.Errorf("夹具 fails_full[%d] 里 %q 不在 Go 算出的落选全集里", n, x)
				}
			}
		}
	} else {
		t.Logf("夹具没有 promo.fails_full：截断档（total-ok>8）只能断言成员合法 + 条数，" +
			"落选全集由测试自己按昨日池/今日连板算出来")
	}
	nFail := 0
	for _, k := range tierKeys {
		gg, _ := goldG[k].(map[string]any)
		gt, _ := gotG[k].(map[string]any)
		if gg == nil || gt == nil {
			t.Fatalf("groups[%s] 不是 object", k)
		}
		gf := promoFailPairs(gg)
		tf := promoFailPairs(gt)
		nFail += len(tf)
		n := atoiQuick(k)
		wantLen := len(fullSet[n])
		if wantLen > PromoFailLimit {
			wantLen = PromoFailLimit
		}
		if len(tf) != wantLen {
			t.Errorf("groups[%d].fails 条数=%d 应为 min(%d,%d)", n, len(tf), PromoFailLimit, len(fullSet[n]))
		}
		// 长度与夹具一致
		if len(gf) != len(tf) {
			t.Errorf("groups[%d].fails 条数与夹具不一致 夹具=%d Go=%d", n, len(gf), len(tf))
		}
		// 两侧都必须落在落选全集里（顺序无关）
		for _, x := range gf {
			if !fullSet[n][x] {
				t.Errorf("夹具 groups[%d].fails 里 %q 不在落选全集里", n, x)
			}
		}
		seenGo := map[string]bool{}
		for _, x := range tf {
			if !fullSet[n][x] {
				t.Errorf("Go groups[%d].fails 里 %q 不在落选全集里", n, x)
			}
			if seenGo[x] {
				t.Errorf("Go groups[%d].fails 里 %q 重复", n, x)
			}
			seenGo[x] = true
		}
		// 集合相等 + 长度相等（**不按顺序断言**：夹具那侧的顺序 = Python 代码表插入序，
		// Go 按代码升序，只影响截断时留哪 8 条。见 promo.go 的 YesterdayPool 注释。）
		a := append([]string{}, gf...)
		b := append([]string{}, tf...)
		sort.Strings(a)
		sort.Strings(b)
		if len(fullSet[n]) <= PromoFailLimit {
			// 没被截断：必须同集合
			eq(t, fmt.Sprintf("groups[%d].fails 与夹具同集合（未截断）", n),
				goldcmp.Marshal(a), goldcmp.Marshal(b))
		} else {
			t.Logf("groups[%d].fails：落选 %d 条截到 %d 条，留哪几条由池顺序决定"+
				"（夹具=Python 代码表插入序，Go=代码升序），断言成员合法 + 条数一致",
				n, len(fullSet[n]), PromoFailLimit)
		}
	}
	t.Logf("promotion_stats 对拍：prev=%v y_total=%v total=%v ok=%v rate=%v ladder_now=%v src=%v "+
		"lines=%d 档 tier_of=%d 只 fails=%d 条（截断后）落选全集 %d 档/%d 条（夹具 fails_full=%v）",
		got["prev_date"], got["y_total"], got["total"], got["ok"], got["rate"], got["ladder_now"],
		got["src"], len(got["lines"].([]any)), len(got["tier_of"].(map[string]any)), nFail,
		len(tierKeys), nFull, hasFailFull)
}

// ---------------------------------------------------------------------------
// 3) 242 点曲线
// ---------------------------------------------------------------------------

func TestPromoGoldenCurve(t *testing.T) {
	m, doc, _, _ := promoEngine(t)
	gold, _ := doc["curve"].([]any)
	if len(gold) != 242 {
		t.Fatalf("夹具 curve 应为 242 点，得到 %d", len(gold))
	}
	if res := m.PromotionStats(); res == nil {
		t.Fatalf("先算 promotion_stats 才能出曲线")
	}
	// 夹具是 promo_curve_points()（live_now=None）出的；当时时钟 15:30（休市）→ Go 也取到空串
	if ln := m.PromoLiveNow(); ln != "" {
		t.Fatalf("夹具时刻应当 live_now=空串，得到 %q", ln)
	}
	pts := m.PromoCurvePoints("")
	if len(pts) != 242 {
		t.Fatalf("Go 曲线应为 242 点，得到 %d", len(pts))
	}
	eq(t, "curve 242 点（t/zt/ok/tiers 逐点）", gold, goldcmp.Marshal(pts))
	// 抽样几个关键点，日志里给出对拍的锚点数字
	first := pts[0]
	last := pts[241]
	t.Logf("curve：09:30 {zt=%d ok=%d tiers=%v}；15:00 {zt=%d ok=%d tiers=%v}；共 242 点 ×(t,zt,ok,tiers×%d) 全等",
		first.ZT, first.Ok, first.Tiers, last.ZT, last.Ok, last.Tiers, len(first.Tiers))
	// 夹具首点/末点（人肉核对过的锚点）
	eq(t, "curve[0]", gold[0], goldcmp.Marshal(first))
	eq(t, "curve[241]", gold[241], goldcmp.Marshal(last))
}

// ---------------------------------------------------------------------------
// 4) sealed_intervals 的各条形如（逐笔段 / 文本 / 近似 / 14:56 截尾）
// ---------------------------------------------------------------------------

func iv(pairs ...[2]string) []PromoInterval {
	out := make([]PromoInterval, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, PromoInterval{A: p[0], B: p[1]})
	}
	return out
}

func TestPromoSealedIntervalsVariants(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)

	// ① 逐笔段优先（_segs），秒级后缀统一被 _hm 截成 HH:MM；有 _segs 时文本不参与
	a := m.Blank("000001", "A", 0)
	a.Status = "sealed"
	a.Segs = []LimitSeg{{A: "09:31:00", B: "10:11:00", N: 3}, {A: "11:10", B: "15:00", N: 9}}
	a.SealSegments = "13:00-13:05"
	eq(t, "_segs 优先", goldcmp.Marshal(iv([2]string{"09:31", "10:11"}, [2]string{"11:10", "15:00"})),
		goldcmp.Marshal(m.SealedIntervals(a)))

	// ② status != sealed：段尾统一 min(b,'14:56')，且 a>'14:56' 的段丢掉
	b := m.Blank("000002", "B", 0)
	b.Status = "touch"
	b.Segs = []LimitSeg{{A: "10:00", B: "15:00", N: 1}, {A: "14:57", B: "15:00", N: 1}}
	eq(t, "未封住截到 14:56", goldcmp.Marshal(iv([2]string{"10:00", "14:56"})),
		goldcmp.Marshal(m.SealedIntervals(b)))

	// ③ seal_segments 文本：Python 是 `txt.replace('…',' ').split()`，**只按空白切**
	//    （segs_text 也是 ' '.join，见 zt_monitor.py:2511）；'…' 先去掉。
	c := m.Blank("000003", "C", 0)
	c.Status = "fall"
	c.SealSegments = "09:51-10:21 10:23-10:23 13:00-13:00…"
	eq(t, "文本段", goldcmp.Marshal(iv([2]string{"09:51", "10:21"}, [2]string{"10:23", "10:23"},
		[2]string{"13:00", "13:00"})), goldcmp.Marshal(m.SealedIntervals(c)))

	// ③b 顿号不是分隔符：整段 len(b)!=5 直接被丢，于是退回近似分支（fall 没有近似 → 空）
	c2 := m.Blank("000033", "C2", 0)
	c2.Status = "fall"
	c2.SealSegments = "09:51-10:21、10:23-10:23"
	if got := m.SealedIntervals(c2); len(got) != 0 {
		t.Fatalf("Python 的 split() 不按顿号切，应当解析不出段，得到 %v", got)
	}
	c3 := m.Blank("000034", "C3", 0)
	c3.Status = "sealed"
	c3.SealSegments = "09:51-10:21、10:23-10:23"
	c3.FirstSeal = "10:23:00"
	eq(t, "顿号段解析不出→退回近似", goldcmp.Marshal(iv([2]string{"10:23", "15:00"})),
		goldcmp.Marshal(m.SealedIntervals(c3)))

	// ④ 近似：sealed + first_seal → [首封, 15:00]
	d := m.Blank("000004", "D", 0)
	d.Status = "sealed"
	d.FirstSeal = "09:25:00"
	d.SealSegments = "-"
	eq(t, "sealed 近似到收盘", goldcmp.Marshal(iv([2]string{"09:25", "15:00"})),
		goldcmp.Marshal(m.SealedIntervals(d)))

	// ⑤ 近似：touch + first_touch → [触板, last_open]
	e := m.Blank("000005", "E", 0)
	e.Status = "touch"
	e.FirstTouch = "10:05:00"
	e.LastOpen = "13:40:00"
	e.SealSegments = "-"
	eq(t, "touch 触板到最近开板", goldcmp.Marshal(iv([2]string{"10:05", "13:40"})),
		goldcmp.Marshal(m.SealedIntervals(e)))

	// ⑥ 近似：touch 且 last_open='-' → Python 的 _hm('-') 是真值，段尾就是 '-'（照搬），
	//    这一区间在曲线里因 hm2min 抛 ValueError 被跳过
	f := m.Blank("000006", "F", 0)
	f.Status = "touch"
	f.FirstTouch = "10:05:00"
	f.LastOpen = "-"
	f.SealSegments = "-"
	eq(t, "touch 无 last_open", goldcmp.Marshal(iv([2]string{"10:05", "-"})),
		goldcmp.Marshal(m.SealedIntervals(f)))

	// ⑦ fall 且没有段/文本 → 无区间（Python 近似只有 sealed/touch 两支）
	g := m.Blank("000007", "G", 0)
	g.Status = "fall"
	g.FirstTouch = "10:05:00"
	g.FirstSeal = "10:05:00"
	g.SealSegments = "-"
	if got := m.SealedIntervals(g); len(got) != 0 {
		t.Fatalf("fall 行不该有近似区间，得到 %v", got)
	}

	// ⑧ 空 _segs 也算「没有逐笔段」（Python: if segs: 空列表为假）
	h := m.Blank("000008", "H", 0)
	h.Status = "sealed"
	h.Segs = []LimitSeg{}
	h.FirstSeal = "14:58:00"
	h.SealSegments = "-"
	eq(t, "空 _segs 走近似分支（sealed 段尾仍 15:00）", goldcmp.Marshal(iv([2]string{"14:58", "15:00"})),
		goldcmp.Marshal(m.SealedIntervals(h)))
}

// ---------------------------------------------------------------------------
// 5) 小工具与口径细节
// ---------------------------------------------------------------------------

func TestPromoHM2MinStrict(t *testing.T) {
	cases := []struct {
		s   string
		v   int
		okT bool
	}{
		{"10:09", 609, true},
		{"09:30:00", 570, true}, // _hm 之后是 HH:MM，这里直接吃整串（s[3:5]）
		{"14:56", 896, true},
		{"-", 0, false},
		{"", 0, false},
		{"10:6x", 0, false},
		{"ab:cd", 0, false},
	}
	for _, c := range cases {
		v, ok := hm2MinStrict(c.s)
		if ok != c.okT {
			t.Errorf("hm2MinStrict(%q) ok=%v 期望 %v", c.s, ok, c.okT)
			continue
		}
		if ok && v != c.v {
			t.Errorf("hm2MinStrict(%q)=%d 期望 %d", c.s, v, c.v)
		}
	}
	if len(GridMinutes()) != 242 {
		t.Fatalf("GridMinutes 应 242 点，得到 %d", len(GridMinutes()))
	}
	if GridMinutes()[0] != 570 || GridMinutes()[241] != 900 {
		t.Fatalf("栅格端点不对：%d %d", GridMinutes()[0], GridMinutes()[241])
	}
}

// TestPromoFailCapAndOrder groups[n].fails 只留 8 条（Python: elif len(fails) < 8），
// 元素是 [名称或代码, 今日板数]。
func TestPromoFailCapAndOrder(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	m.Cal = []int{20261112, 20261113}
	pool := map[string]*LianbanInfo{}
	for i := 1; i <= 10; i++ {
		code := fmt.Sprintf("6000%02d", i)
		nm := ""
		if i != 3 { // 第 3 只没名字 → fails 里应回落到代码
			nm = fmt.Sprintf("名称%02d", i)
		}
		pool[code] = &LianbanInfo{Code: code, Name: nm, Lianban: 1}
	}
	m.SetPoolCache(map[string]map[string]*LianbanInfo{"20261112": pool})
	for i := 1; i <= 10; i++ { // 今日一只都没晋级
		nm := fmt.Sprintf("名称%02d", i)
		if i == 3 {
			nm = "" // 行与池子都没名字 → fails 里回落到代码
		}
		r := m.Blank(fmt.Sprintf("6000%02d", i), nm, 1)
		r.Status = "sealed"
		r.Lianban = "" // 没拿到日线：按 0 计
		m.State[r.Code] = r
		m.stateOrder = append(m.stateOrder, r.Code)
	}
	res := m.PromotionStats()
	if res == nil {
		t.Fatalf("PromotionStats 不该返回 nil")
	}
	g := res.Groups[1]
	if g == nil {
		t.Fatalf("groups[1] 不存在")
	}
	if g.Total != 10 || g.Ok != 0 {
		t.Fatalf("total/ok=%d/%d 期望 10/0", g.Total, g.Ok)
	}
	if len(g.Fails) != PromoFailLimit {
		t.Fatalf("fails 应截到 %d 条，得到 %d", PromoFailLimit, len(g.Fails))
	}
	want := []string{"名称01|0", "名称02|0", "600003|0", "名称04|0", "名称05|0",
		"名称06|0", "名称07|0", "名称08|0"}
	got := []string{}
	for _, f := range g.Fails {
		got = append(got, fmt.Sprintf("%s|%d", f.Name, f.Lb))
	}
	eq(t, "fails 前 8 条（代码升序 + 无名回落到代码）", goldcmp.Marshal(want), goldcmp.Marshal(got))
	if res.Lines[0] != "1进2 0/10=0.0%" {
		t.Fatalf("lines[0]=%q", res.Lines[0])
	}
	if res.Rate != 0.0 || res.LadderNow != 0 {
		t.Fatalf("rate/ladder=%v/%v 期望 0/0", res.Rate, res.LadderNow)
	}
	if res.Src != "7709日线" {
		t.Fatalf("src=%q 期望 7709日线", res.Src)
	}
	if len(res.TierOf) != 10 || res.TierOf["600003"] != 1 {
		t.Fatalf("tier_of 不对：%v", res.TierOf)
	}
}

// TestPromoOrphansAndLianbanKinds orphans / 今日板数缺失 / lbc=0 当 1 / 非 sealed 不进分子。
func TestPromoOrphansAndLianbanKinds(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	m.Cal = []int{20261112, 20261113}
	pool := map[string]*LianbanInfo{
		"000010": {Code: "000010", Name: "晋1", Lianban: 1},
		"000011": {Code: "000011", Name: "落1", Lianban: 0}, // lbc 0 → 按 1 档
		"000012": {Code: "000012", Name: "炸2", Lianban: 2},
	}
	m.SetPoolCache(map[string]map[string]*LianbanInfo{"20261112": pool})
	add := func(code, name, status string, lb any) {
		r := m.Blank(code, name, 0)
		r.Status = status
		r.Lianban = lb
		m.State[code] = r
		m.stateOrder = append(m.stateOrder, code)
	}
	add("000010", "晋1", "sealed", 2)     // 1进2 成功
	add("000011", "落1", "sealed", "abc") // int() 抛 → 按 0 计，不晋级
	add("000012", "炸2", "touch", 3)      // status 不是 sealed：不进 today，也不进 ladder
	add("000013", "孤3", "sealed", 3)     // 今日 3 板但不在昨日池 → orphans
	add("000014", "名板", "sealed", "2")   // 数字字符串：int('2')=2，也在昨日池里没有 → orphan
	res := m.PromotionStats()
	if res == nil {
		t.Fatalf("PromotionStats 不该返回 nil")
	}
	if res.Total != 3 || res.Ok != 1 || res.YTotal != 3 {
		t.Fatalf("total/ok/y_total=%d/%d/%d 期望 3/1/3", res.Total, res.Ok, res.YTotal)
	}
	if res.Rate != 100.0/3.0 {
		t.Fatalf("rate=%v 期望 %v", res.Rate, 100.0/3.0)
	}
	if res.LadderNow != 3 { // 000010(2) + 000013(3) + 000014(2)；000012 是 touch 不计、000011 按 0
		t.Fatalf("ladder_now=%d 期望 3", res.LadderNow)
	}
	if len(res.Lines) != 2 || res.Lines[0] != "1进2 1/2=50.0%" || res.Lines[1] != "2进3 0/1=0.0%" {
		t.Fatalf("lines=%v", res.Lines)
	}
	if len(res.Orphans) != 2 || res.Orphans[0].Code != "000013" || res.Orphans[0].Lb != 3 ||
		res.Orphans[1].Code != "000014" || res.Orphans[1].Name != "名板" || res.Orphans[1].Lb != 2 {
		t.Fatalf("orphans=%+v", res.Orphans)
	}
	if res.TierOf["000011"] != 1 {
		t.Fatalf("lbc=0 应当按 1 档，得到 %v", res.TierOf["000011"])
	}
	if _, ok := res.TierOf["000013"]; ok {
		t.Fatalf("不在昨日池的行不该进 tier_of")
	}
	// JSON 形态：orphans/fails 都是数组（与夹具一致）
	eq(t, "orphans JSON", goldcmp.Marshal([][]any{{"000013", "孤3", 3}, {"000014", "名板", 2}}),
		goldcmp.Marshal(res.Orphans))
}

// ---------------------------------------------------------------------------
// 6) 空态与熔断（可控时钟）
// ---------------------------------------------------------------------------

// promoFailHook 东财池钩子：前 failN 次抛错，之后返回 items。
type promoFailHook struct {
	calls  int
	failN  int
	items  map[string][]YPoolItem
	errStr string
}

func (h *promoFailHook) EMZTPool(date string) ([]YPoolItem, error) {
	h.calls++
	if h.calls <= h.failN {
		return nil, fmt.Errorf("%s", h.errStr)
	}
	if h.items == nil {
		return nil, fmt.Errorf("东财 %s 无数据", date)
	}
	return h.items[date], nil
}

func TestPromoEmptyStateWithoutPool(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	cur := time.Date(2026, 11, 13, 15, 30, 0, 0, time.Local)
	m.Now = func() time.Time { return cur }
	m.Opts.PoolSrc = "em" // 直接走东财那一路（不接钩子 = Python 的 em_pool 抛异常）
	if res := m.PromotionStats(); res != nil {
		t.Fatalf("取不到昨日池时 PromotionStats 应返回 nil，得到 %+v", res)
	}
	if pts := m.PromoCurvePoints(m.PromoLiveNow()); len(pts) != 0 {
		t.Fatalf("没有 _last_promo 时曲线应为空，得到 %d 点", len(pts))
	}
	st := m.PromoStatus()
	if st["has_promo"] != false || st["prev_date"] != "" {
		t.Fatalf("PromoStatus=%v", st)
	}
	// 连续 3 次取不到 → 900 秒熔断
	if st["fails"] != 3 {
		t.Fatalf("连续失败计数应为 3，得到 %v", st["fails"])
	}
	if st["paused_sec"].(float64) <= 899 {
		t.Fatalf("熔断剩余应为 900 秒左右，得到 %v", st["paused_sec"])
	}
	if res := m.PromotionStats(); res != nil {
		t.Fatalf("熔断期内仍然取不到池，应返回 nil")
	}
	cur = cur.Add(901 * time.Second)
	// 过了熔断点：接上钩子就能取到池（已记为空的 20261112/11/10 不再重取）
	hook := &promoFailHook{items: map[string][]YPoolItem{
		"20261109": {{C: "000010", N: "甲", Lbc: 1}},
	}}
	m.SetEMPoolSource(hook)
	res := m.PromotionStats()
	if res == nil {
		t.Fatalf("熔断解除后应当取到东财池")
	}
	if res.PrevDate != "20261109" || res.Src != "东财涨停池" || res.YTotal != 1 {
		t.Fatalf("res=%+v", res)
	}
	if hook.calls != 1 {
		t.Fatalf("已记为空的日期不该再取，钩子调用次数=%d", hook.calls)
	}
	if st := m.PromoStatus(); st["fails"] != 0 {
		t.Fatalf("取到池之后失败计数应清零：%v", st)
	}
	if pts := m.PromoCurvePoints(""); len(pts) != 242 {
		t.Fatalf("有了摘要之后曲线应为 242 点，得到 %d", len(pts))
	}
}

// TestPromoBreakerKeepsStalePool 熔断期内 Python 回吐「上次成功的那份池」，
// 所以晋级率照旧（用的是旧分母），不是空态。
func TestPromoBreakerKeepsStalePool(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	cur := time.Date(2026, 11, 13, 15, 30, 0, 0, time.Local)
	m.Now = func() time.Time { return cur }
	m.Opts.PoolSrc = "em"
	hook := &promoFailHook{items: map[string][]YPoolItem{
		"20261112": {{C: "000010", N: "甲", Lbc: 1}},
	}}
	m.SetEMPoolSource(hook)
	if res := m.PromotionStats(); res == nil || res.PrevDate != "20261112" {
		t.Fatalf("第一次就该取到东财池：%+v", res)
	}
	r := m.Blank("000010", "甲", 0)
	r.Status = "sealed"
	r.Lianban = 2
	r.FirstSeal = "10:00:00"
	m.State["000010"] = r
	m.stateOrder = append(m.stateOrder, "000010")

	// 把成功那天从缓存里删掉，换成必失败的钩子 → 连续 3 次失败进熔断
	p := m.promo()
	delete(p.ypoolCache, "20261112")
	m.SetEMPoolSource(&promoFailHook{errStr: "502"})
	if res := m.PromotionStats(); res == nil {
		t.Fatalf("熔断触发当次返回的是旧池，不该是 nil")
	} else if res.PrevDate != "20261112" {
		t.Fatalf("应当回吐旧池：%+v", res)
	}
	if st := m.PromoStatus(); st["fails"] != 3 || st["paused_sec"].(float64) <= 899 {
		t.Fatalf("应进入 900 秒熔断：%v", st)
	}
	cur = cur.Add(300 * time.Second)
	if res := m.PromotionStats(); res == nil || res.PrevDate != "20261112" {
		t.Fatalf("熔断期内应回吐旧池：%+v", res)
	}
}

// TestPromoPoolNotReadyFallsBackToEM 7709 那份还在后台扫（poolCache 里还没有上一交易日）：
// **顶上东财那份分母**。这就是 `SetEMPoolSource` 注释里「7709 不可用退回东财」那条退路 ——
// 以前这条从来没接上（`yesterday_pool` 直接返回空日期），界面整页「取不到上一交易日涨停池」，
// 而现场最要命的是：全市场 5,500+ 只日线的扫描在慢站点上根本扫不完（见 engine/pool_scan.go）。
//
// 2026-12-01 改口径前这条叫 `TestPromoPoolNotReadyNoBreaker`，钉的是「不碰东财、返回 nil」。
// 保留的语义：仍然**不进熔断**（东财一次就成功，失败计数不涨）。
func TestPromoPoolNotReadyFallsBackToEM(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	m.Cal = []int{20261112, 20261113}
	m.SetPoolCache(map[string]map[string]*LianbanInfo{}) // 7709 那份还没有
	var logs []string
	m.SetPromoLog(func(s string) { logs = append(logs, s) })
	hook := &promoFailHook{items: map[string][]YPoolItem{
		"20261112": {{C: "000010", N: "甲", Lbc: 1}, {C: "000011", N: "乙", Lbc: 2}},
	}}
	m.SetEMPoolSource(hook)

	res := m.PromotionStats()
	if res == nil {
		t.Fatalf("7709 池没准备好时应当用东财顶上，却返回 nil")
	}
	if res.PrevDate != "20261112" || res.YTotal != 2 {
		t.Errorf("分母应当是东财那天的 2 只：%+v", res)
	}
	if !strings.Contains(res.Src, "东财涨停池") || !strings.Contains(res.Src, "7709池未扫出") {
		t.Errorf("分母来源要写明是**顶上**的，得 %q", res.Src)
	}
	if hook.calls != 1 {
		t.Errorf("东财池应当只取一次（之后走 ypoolCache），调用 %d 次", hook.calls)
	}
	if st := m.PromoStatus(); st["fails"] != 0 || st["paused_sec"].(float64) != 0 {
		t.Fatalf("不该进熔断：%v", st)
	}
	if pts := m.PromoCurvePoints(""); len(pts) == 0 {
		t.Errorf("有了分母就该有点，得 %d", len(pts))
	}
	// 再跑一轮：顶上这件事只说一次，别每轮刷日志。
	m.PromotionStats()
	n := 0
	for _, s := range logs {
		if strings.Contains(s, "先用东财涨停池顶上") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("那条说明应当只打一次，打了 %d 次：%v", n, logs)
	}
}

// TestPromoEMEmptyShellIsRetried 东财回「成功但 0 条」的空壳：按失败计、**不缓存**，
// 下一轮还会再问。缓存住空就等于把这一天的分母永久关掉（2026-12-01 现场：界面那次 0 条、
// 命令行同一天 226 条，就是被这种空壳钉死的）。
func TestPromoEMEmptyShellIsRetried(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	cur := time.Date(2026, 11, 13, 15, 30, 0, 0, time.Local)
	m.Now = func() time.Time { return cur }
	m.Cal = []int{20261112, 20261113}
	m.SetPoolCache(map[string]map[string]*LianbanInfo{}) // 7709 那份没有 → 走东财顶位
	var logs []string
	m.SetPromoLog(func(s string) { logs = append(logs, s) })
	hook := &promoFailHook{items: map[string][]YPoolItem{"20261112": {}}} // 不报错，但 0 条
	m.SetEMPoolSource(hook)

	if res := m.PromotionStats(); res != nil {
		t.Fatalf("空壳不该算有分母：%+v", res)
	}
	if hook.calls < 2 {
		t.Errorf("没缓存住就应该继续回找，东财只被调了 %d 次", hook.calls)
	}
	p := m.promo()
	if _, ok := p.ypoolCache["20261112"]; ok {
		t.Errorf("空壳不许缓存成「这天没有涨停」")
	}
	if st := m.PromoStatus(); st["fails"] == 0 {
		t.Errorf("空壳要按失败计数：%v", st)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "0 条") {
		t.Errorf("日志要说清是 0 条的空壳，得 %v", logs)
	}
}

// TestPromoPoolBackToTDXWhenReady 东财顶过之后，7709 那份一到位就换回主口径
// （每轮都先试 7709；换回来要说一声，因为分母来源变了、数字会跟着变）。
func TestPromoPoolBackToTDXWhenReady(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	m.Cal = []int{20261112, 20261113}
	m.SetPoolCache(map[string]map[string]*LianbanInfo{})
	var logs []string
	m.SetPromoLog(func(s string) { logs = append(logs, s) })
	m.SetEMPoolSource(&promoFailHook{items: map[string][]YPoolItem{
		"20261112": {{C: "000010", N: "甲", Lbc: 1}},
	}})
	if res := m.PromotionStats(); res == nil || !strings.Contains(res.Src, "东财") {
		t.Fatalf("第一轮应当用东财顶上：%+v", res)
	}
	m.SetPoolCache(map[string]map[string]*LianbanInfo{"20261112": {
		"000010": {Code: "000010", Name: "甲", Lianban: 1},
		"000012": {Code: "000012", Name: "丙", Lianban: 1},
	}})
	res := m.PromotionStats()
	if res == nil {
		t.Fatalf("7709 池到位后不该返回 nil")
	}
	if res.Src != "7709日线" {
		t.Errorf("要换回主口径，src=%q", res.Src)
	}
	if res.YTotal != 2 {
		t.Errorf("7709 那份是 2 只，得 %d", res.YTotal)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "换回 7709 日线自算") {
		t.Errorf("换回主口径要打日志，实际日志：%v", logs)
	}
}

// ---------------------------------------------------------------------------
// 7) live_now / live_seal（Python zt_monitor.py:2759-2762）
// ---------------------------------------------------------------------------

func TestPromoLiveSealAccumulates(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	m.Cal = []int{20261112, 20261113}
	m.SetPoolCache(map[string]map[string]*LianbanInfo{"20261112": {
		"000010": {Code: "000010", Name: "甲", Lianban: 1},
		"000011": {Code: "000011", Name: "乙", Lianban: 1},
	}})
	// 甲：逐笔段只覆盖 10:00-10:05，且当前仍封板 → 11:00 也算封住
	a := m.Blank("000010", "甲", 0)
	a.Status = "sealed"
	a.Lianban = 2
	a.Segs = []LimitSeg{{A: "10:00", B: "10:05", N: 5}}
	// 乙：同样有段，但现在 status=fall（L1 判定没封住）→ 不补 live 分钟
	b := m.Blank("000011", "乙", 0)
	b.Status = "fall"
	b.Lianban = 0
	b.Segs = []LimitSeg{{A: "10:00", B: "10:05", N: 5}}
	for _, r := range []*Row{a, b} {
		m.State[r.Code] = r
		m.stateOrder = append(m.stateOrder, r.Code)
	}
	if res := m.PromotionStats(); res == nil {
		t.Fatalf("PromotionStats 不该返回 nil")
	}
	at := func(pts []PromoPoint, hhmm string) PromoPoint {
		for _, pt := range pts {
			if pt.T == hhmm {
				return pt
			}
		}
		t.Fatalf("找不到 %s 这一点", hhmm)
		return PromoPoint{}
	}
	pts := m.PromoCurvePoints("11:00")
	q11 := at(pts, "11:00")
	if q11.ZT != 1 || q11.Ok != 1 || q11.Tiers["1"] != 1 {
		t.Fatalf("11:00 应当只有甲封住（live）： %+v", q11)
	}
	// 10:03：两只都在逐笔段里（乙虽是 fall，段尾 ≤14:56 不受截断影响），
	// 而两只都在昨日池里 → ok 也是 2（ok 只问「在不在昨日池的某一档」，不问今天有没有晋级）
	if p2 := at(pts, "10:03"); p2.ZT != 2 || p2.Ok != 2 || p2.Tiers["1"] != 2 {
		t.Fatalf("10:03 应当两只都封住且都在昨日池：%+v", p2)
	}
	if p3 := at(pts, "13:30"); p3.ZT != 0 || p3.Ok != 0 {
		t.Fatalf("13:30 应当没有封板：%+v", p3)
	}
	// live_seal 已记下 11:00（当日第 660 分钟），下一轮不带 live_now 也算封住
	st := m.promo()
	if _, ok := st.liveSeal["000010"][660]; !ok {
		t.Fatalf("live_seal 没记下 11:00：%v", st.liveSeal)
	}
	if _, ok := st.liveSeal["000011"]; ok {
		t.Fatalf("status != sealed 的行不该进 live_seal：%v", st.liveSeal)
	}
	pts2 := m.PromoCurvePoints("")
	if q := at(pts2, "11:00"); q.ZT != 1 || q.Ok != 1 {
		t.Fatalf("live_seal 应当在后续轮次里继续生效：%+v", q)
	}
	// 段尾 m1<m0 会被对调（Python: if m1 < m0: m0, m1 = m1, m0）
	a.Segs = []LimitSeg{{A: "14:30", B: "10:00", N: 1}}
	pts3 := m.PromoCurvePoints("")
	if q := at(pts3, "11:00"); q.ZT != 1 {
		t.Fatalf("反段应对调后覆盖 10:00-14:30：%+v", q)
	}
	// 栅格外（12:00 午休）不进任何点，但 live_seal 会记（与 Python 一致）
	pts4 := m.PromoCurvePoints("12:00")
	if len(pts4) != 242 {
		t.Fatalf("点数应保持 242：%d", len(pts4))
	}
	if _, ok := m.promo().liveSeal["000010"][720]; !ok {
		t.Fatalf("午休分钟 Python 也会记进 live_seal")
	}
}

// TestPromoLiveNowFollowsModeAndSession live_now：replay/once 与休市给空串，live 盘中给 HH:MM。
func TestPromoLiveNowFollowsModeAndSession(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	m.Now = func() time.Time { return time.Date(2026, 11, 13, 10, 30, 0, 0, time.Local) }
	if got := m.PromoLiveNow(); got != "10:30" {
		t.Fatalf("live 盘中应给 10:30，得到 %q", got)
	}
	m.SetMode("replay")
	if got := m.PromoLiveNow(); got != "" {
		t.Fatalf("replay 应给空串，得到 %q", got)
	}
	m.SetMode("once")
	if got := m.PromoLiveNow(); got != "" {
		t.Fatalf("once 应给空串，得到 %q", got)
	}
	m.SetMode("live")
	m.Now = func() time.Time { return time.Date(2026, 11, 14, 10, 30, 0, 0, time.Local) } // 周日
	if got := m.PromoLiveNow(); got != "" {
		t.Fatalf("周末应给空串，得到 %q", got)
	}
	m.Now = func() time.Time { return time.Date(2026, 11, 13, 12, 0, 0, 0, time.Local) } // 午休
	if got := m.PromoLiveNow(); got != "" {
		t.Fatalf("午休应给空串，得到 %q", got)
	}
	m.Now = func() time.Time { return time.Date(2026, 11, 13, 15, 30, 0, 0, time.Local) } // 盘后
	if got := m.PromoLiveNow(); got != "" {
		t.Fatalf("盘后应给空串，得到 %q", got)
	}
}
