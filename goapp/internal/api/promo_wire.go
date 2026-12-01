package api

// ---------------------------------------------------------------------------
// 晋级率两个绑定（API.md §4.1）：字段名一字不差照 Python：
//
//	Promotion()  = Monitor.promotion_stats()   zt_monitor.py:2632
//	PromoCurve() = Monitor.promo_curve_points() zt_monitor.py:2734（242 点栅格）
//
// 引擎侧的实现全在 internal/engine/promo.go；这里只做「契约形态 + 每轮快照 + 空态」，
// 不产生任何新口径。
//
// 数据流（与 Python 的 publish() 同构，见 panes_snapshot.go）：
//
//	doRound 末尾（扫描 goroutine） → promoPanesSnapshot() → PromoBridge.Snapshot()
//		→ eng.PromotionStats() + eng.PromoCurvePoints(eng.PromoLiveNow())
//		→ 缓存成 promoSnap（payload 已 wireMap）
//	绑定（前端按需拉 / --dump-panels） → EngineSource.Promotion()/PromoCurve()
//		→ **只读那份快照**，绝不与扫描循环并发读 Engine
//
// 没有快照（还没跑过一轮 / 引擎重建了）时：Promotion() 返回 {"prev_date":"","total":0}、
// PromoCurve() 返回 {"points":[]}（前端显示「晋级率：取不到上一交易日涨停池」，
// 与 Python 的空态一致）。SetPromoProvider(...) 是留给离线/测试的第二条接线口。
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"dingpan/internal/em"
	"dingpan/internal/engine"
)

// PromotionProvider 能算晋级率的取数器（EngineSource 接上引擎后即可实现）。
type PromotionProvider interface {
	// Promotion 连板晋级率摘要；取不到昨日池 → {"prev_date":"","total":0}。
	Promotion() map[string]any
	// PromoCurve 分钟级晋级率曲线（固定 242 点）；没有摘要 → {"points":[]}。
	PromoCurve() map[string]any
}

var (
	promoFallbackMu sync.RWMutex
	promoFallback   PromotionProvider
)

// SetPromoProvider 注册晋级率后备源（取数器本身没实现 PromotionProvider 时用）。
func SetPromoProvider(p PromotionProvider) {
	promoFallbackMu.Lock()
	promoFallback = p
	promoFallbackMu.Unlock()
}

// promoProvider 先找取数器，再找后备。
func (a *App) promoProvider() PromotionProvider {
	if a != nil && a.src != nil {
		if p, ok := a.src.(PromotionProvider); ok {
			return p
		}
	}
	promoFallbackMu.RLock()
	defer promoFallbackMu.RUnlock()
	return promoFallback
}

// emptyPromotion 取不到昨日涨停池的空态（API.md §4.1：只有这两个键）。
func emptyPromotion() map[string]any {
	return map[string]any{"prev_date": "", "total": 0}
}

// wireMap 把引擎结果过一遍 JSON，保证送到前端的键名/数组形态与夹具完全一致
// （groups 的 int 键转字符串、fails/orphans 是数组而不是对象，都由 engine 那边的 MarshalJSON 定）。
func wireMap(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		return emptyPromotion()
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return emptyPromotion()
	}
	return out
}

// PromoBridge 把 engine.Engine 的晋级率算成契约 payload，并缓存最近一轮的结果。
//
// **两条路要分清**（这是这次快照改造的核心）：
//   - 算法（Promotion/PromoCurve/Snapshot）会直接读 Engine，而 Engine 非并发安全
//     （internal/engine/monitor.go:111）→ 只允许在**扫描 goroutine**（doRound 末尾的
//     runPanesSnapshots，与 Python `publish()` 同构）里调；
//   - 绑定（App / EngineSource 的 Promotion/PromoCurve）只读 Cached 那两份，绝不碰 Engine。
//     否则就是以前 NameMap 那次「concurrent map read and map write」的同款形状。
//
// 锁仍在：mu 同时护着「算」（串行化对引擎的访问）与「读快照」。
type PromoBridge struct {
	mu   sync.Mutex
	eng  *engine.Engine
	snap *promoSnap // 最近一轮的 payload；只换指针、旧值不再改，所以读到的一定是完整一轮
}

// promoSnap 一轮的晋级率 payload（已经 wireMap 过，绑定直接回给前端）。
type promoSnap struct {
	promo map[string]any
	curve map[string]any
	round uint64
	at    time.Time
}

// NewPromoBridge 构造。eng 为 nil 时两个绑定都只回空态。
func NewPromoBridge(eng *engine.Engine) *PromoBridge { return &PromoBridge{eng: eng} }

// promotionLocked 复刻 promotion_stats()：无昨日池 → 空态。调用方必须已持锁。
func (b *PromoBridge) promotionLocked(eng *engine.Engine) map[string]any {
	if eng == nil {
		return emptyPromotion()
	}
	res := eng.PromotionStats()
	if res == nil {
		return emptyPromotion()
	}
	return wireMap(res)
}

// curveLocked 复刻 promo_curve_points()。调用方必须已持锁。
//
// live_now 的取法照 Python GUI（zt_gui.py:310-312）：每轮 stats 里先 promotion_stats()、
// 再 promo_curve_points(live_now = None if mode=='replay' else now('%H:%M'))，
// 所以调用前要先算摘要（备好 _last_promo），再由 Engine.PromoLiveNow() 自己取当前分钟
// （复盘/once/休市 → 空串）。live_seal 之类跨轮状态都在引擎里。
func (b *PromoBridge) curveLocked(eng *engine.Engine) map[string]any {
	if eng == nil {
		return map[string]any{"points": []any{}}
	}
	pts := eng.PromoCurvePoints(eng.PromoLiveNow())
	if pts == nil {
		pts = []engine.PromoPoint{}
	}
	return map[string]any{"points": pts}
}

// Snapshot 每轮末尾在扫描 goroutine 里调一次：算出摘要 + 曲线并缓存（Python 的 publish 同构）。
// 返回刚存下的那份，便于调用方记日志/测试。
func (b *PromoBridge) Snapshot(eng *engine.Engine) *promoSnap {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	promo := b.promotionLocked(eng) // 先算摘要（_last_promo 备好）
	curve := b.curveLocked(eng)
	snap := &promoSnap{promo: promo, curve: curve, at: time.Now()}
	if eng != nil {
		snap.round = uint64(eng.RoundNo)
	}
	b.snap = snap
	return snap
}

// PromotionCached 绑定用的读路径：只拿最近一轮的快照，绝不碰 Engine。没有快照 → 空态。
// 返回的 map 是只读的（下一轮换的是新 map，不会就地改旧 map）。
func (b *PromoBridge) PromotionCached() map[string]any {
	if b == nil {
		return emptyPromotion()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.snap == nil || b.snap.promo == nil {
		return emptyPromotion()
	}
	return b.snap.promo
}

// PromoCurveCached 同上，曲线那份。没有快照 → {"points":[]}。
func (b *PromoBridge) PromoCurveCached() map[string]any {
	if b == nil {
		return map[string]any{"points": []any{}}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.snap == nil || b.snap.curve == nil {
		return map[string]any{"points": []any{}}
	}
	return b.snap.curve
}

// snapInfo 快照指纹的一部分：最近一轮是第几轮、多久之前。**只读、不碰引擎**，给日志用。
// 没有快照 → ok=false（界面那句「取不到上一交易日涨停池」到底是「还没算过」还是「算空了」，就靠这个分）。
func (b *PromoBridge) snapInfo() (round uint64, ago string, ok bool) {
	if b == nil {
		return 0, "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.snap == nil {
		return 0, "", false
	}
	return b.snap.round, time.Since(b.snap.at).Round(time.Second).String(), true
}

// Promotion 连板晋级率摘要（1进2/2进3… 各档 + 今日连板梯队）。
//
// 注意：这是**直接算**的版本（会读引擎）。绑定走的是 EngineSource 上的快照读；
// 这个方法留着给快照函数、以及没接扫描循环的场合（单测、--once 手工 dump）。
func (b *PromoBridge) Promotion() map[string]any {
	if b == nil {
		return emptyPromotion()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.promotionLocked(b.eng)
}

// PromoCurve 分钟级晋级率曲线（直接算：先 promotion_stats 备好 _last_promo，再取曲线）。
// 与 Promotion 一样，绑定不用这条，只有快照函数/离线场合用。
func (b *PromoBridge) PromoCurve() map[string]any {
	if b == nil {
		return map[string]any{"points": []any{}}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.promotionLocked(b.eng)
	return b.curveLocked(b.eng)
}

// ---------------- 每轮快照：写只在扫描 goroutine，读在绑定 ----------------

// promoPanesSnapshot 注册给 panes_snapshot.go 的快照函数：每轮 doRound 末尾跑一次
// （对应 Python zt_gui.py:303-317 的 publish：'promo' + 'curve'）。
// 只有扫描 goroutine 会调它 —— 这是唯一允许直接读 Engine 的地方。
func promoPanesSnapshot(s *EngineSource, eng *engine.Engine) {
	if s == nil || eng == nil {
		return
	}
	b := s.promoBridgeFor(eng) // 引擎换了就换桥：别让旧引擎的状态继续被读
	if b == nil {
		return
	}
	snap := b.Snapshot(eng)
	if snap == nil {
		return
	}
	// **只在内容变了的时候打一行**（每轮都打就是刷屏）。
	// 这条是「晋级率为什么空、什么时候才有数」唯一的现场证据：以前 publish 一声不响，
	// 界面那句「取不到上一交易日涨停池」到底是分母没到、还是曲线没点，全看不出来。
	key, line := promoPubSummary(snap)
	s.mu.Lock()
	changed := key != s.promoPub
	if changed {
		s.promoPub = key
	}
	s.mu.Unlock()
	if changed {
		s.logf("晋级率快照：%s（第 %d 轮）", line, snap.round)
	}
}

// promoPubSummary 把一轮快照压成「指纹 + 一行说明」。指纹只含界面在乎的那几项，
// 所以「一直同样空着」不会每轮刷屏，而「空 → 有分母」「分母换来源」「曲线 0 点 → 有点」都会打出来。
func promoPubSummary(snap *promoSnap) (string, string) {
	prev, _ := snap.promo["prev_date"].(string)
	src, _ := snap.promo["src"].(string)
	total, ytotal := promoPubInt(snap.promo["total"]), promoPubInt(snap.promo["y_total"])
	pts := 0
	switch v := snap.curve["points"].(type) {
	case []engine.PromoPoint:
		pts = len(v)
	case []any:
		pts = len(v)
	}
	key := fmt.Sprintf("%s|%d|%d|%s|%d", prev, total, ytotal, src, pts)
	if prev == "" || total == 0 {
		return key, fmt.Sprintf("还是空：上一交易日=%q 连板分母 total=%d、昨日涨停 y_total=%d 只、来源=%q（界面就是「取不到上一交易日涨停池」那句）",
			prev, total, ytotal, src)
	}
	// total 与 y_total 要分开打：界面那句摘要认的是 **total**（各档分母之和），
	// y_total 只是昨日池条数。现场就出过一次「日志只打 y_total=226、看着像有分母，
	// 而 total 其实是 0」的误判（2026-12-01 13:35 那张空白曲线页）。
	return key, fmt.Sprintf("上一交易日 %s，连板分母 total=%d 只（昨日涨停 y_total=%d 只，来源 %s），曲线 %d 点", prev, total, ytotal, src, pts)
}

func promoPubInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

func init() { RegisterPanesSnapshot(promoPanesSnapshot) }

// promoBridgeFor 取（并按需重建）某个引擎的晋级率桥 —— **算**的那条路（快照函数用）。
// s.mu 只保护 promo/promoEng 两个字段，不在锁里调引擎（不和 doRound 的锁顺序缠在一起）。
func (s *EngineSource) promoBridgeFor(eng *engine.Engine) *PromoBridge {
	if s == nil || eng == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.promo == nil || s.promoEng != eng {
		s.promo = NewPromoBridge(eng)
		s.promoEng = eng
	}
	return s.promo
}

// promoBridgeCur 只取**现有**的桥（绑定用的读路径：不建桥、不要求引擎还在）。
func (s *EngineSource) promoBridgeCur() *PromoBridge {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.promo
}

// Promotion 连板晋级率摘要 —— **只读最近一轮的快照**，绝不直接读 Engine
// （Engine 非并发安全，doRound 在扫描 goroutine 里不持锁地改 State/池缓存/live_seal；
// 直接读就是以前 NameMap 那次 concurrent map read and map write 的同款形状）。
// 还没跑过一轮（或引擎重建后还没跑）→ 契约空态 {"prev_date":"","total":0}。
func (s *EngineSource) Promotion() map[string]any {
	b := s.promoBridgeCur()
	promo := b.PromotionCached()
	s.promoServedLog(b, promo, b.PromoCurveCached())
	return promo
}

// PromoCurve 分钟级晋级率曲线 —— 同上，只读快照；没有快照 → {"points":[]}。
func (s *EngineSource) PromoCurve() map[string]any {
	b := s.promoBridgeCur()
	return b.PromoCurveCached()
}

// promoServedLog 绑定这一侧的现场账：**界面读到的是哪一份**。
//
// 它与 publish 那条「晋级率快照：…」是一对：两条内容一样 ⇒ 链路通；
// publish 那边明明有分母、绑定这边却读到空态 ⇒ 断在桥上（引擎换了桥跟着换、
// 或者快照根本没跑过几轮）——这正是现场最难分的两种「曲线整页空白」。
// 每拍都会读，所以只在读到的东西**变了**的时候打一行。
func (s *EngineSource) promoServedLog(b *PromoBridge, promo, curve map[string]any) {
	if s == nil {
		return
	}
	key, line := promoPubSummary(&promoSnap{promo: promo, curve: curve})
	if round, ago, ok := b.snapInfo(); ok {
		line += fmt.Sprintf("（快照第 %d 轮，%s 前算的）", round, ago)
	} else {
		key += "|nosnap"
		line += "（桥里**没有快照**：扫描循环还没跑过一轮，或者引擎换了、桥跟着换）"
	}
	s.mu.Lock()
	changed := key != s.promoServed
	if changed {
		s.promoServed = key
	}
	s.mu.Unlock()
	if changed {
		s.logf("晋级率绑定：%s", line)
	}
}

// EngineSource 就是 PromotionProvider：App 的两个绑定经 a.src 断言命中它，
// 而它只读快照。
var _ PromotionProvider = (*EngineSource)(nil)

// Promotion 连板晋级率摘要（1进2/2进3… 各档 + 今日连板梯队）。
func (a *App) Promotion() map[string]any {
	if p := a.promoProvider(); p != nil {
		if m := p.Promotion(); m != nil {
			return m
		}
	}
	return emptyPromotion()
}

// PromoCurve 分钟级晋级率曲线（固定 242 点：09:30-11:30 + 13:00-15:00）。
func (a *App) PromoCurve() map[string]any {
	if p := a.promoProvider(); p != nil {
		if m := p.PromoCurve(); m != nil {
			return m
		}
	}
	return map[string]any{"points": []any{}}
}

// ---------------- 东财涨停池兜底（只喂晋级率的分母） ----------------

// empoolSource 把 internal/em 的 getTopicZTPool 适配成 engine.EMPoolSource。
// 映射就是 Python 统一的池子形状 {'c','n','lbc'}；顺序保持东财回的顺序（sort=fbt:asc），
// 与 Python 那边 self._ypool_cache[d] = em_pool(...) 完全一致。
type empoolSource struct{ f *em.PoolFetcher }

// EMZTPool 抓某天的东财涨停池。返回 error 时引擎按「取不到」处理
// （计一次失败、这天记空池、连续 3 次进 900 秒熔断），与 Python 同构。
func (s empoolSource) EMZTPool(date string) ([]engine.YPoolItem, error) {
	rows, err := s.f.ZTPool(date)
	if err != nil {
		return nil, err
	}
	out := make([]engine.YPoolItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, engine.YPoolItem{C: r.Code, N: r.Name, Lbc: r.Lianban})
	}
	return out, nil
}

// NewEMPoolSource 构造东财池源。f 为 nil 时用默认参数（6 秒超时、2 次尝试，
// 即 Python 的 em_pool('ZT', d, timeout=6.0, tries=2)）。
func NewEMPoolSource(f *em.PoolFetcher) engine.EMPoolSource {
	if f == nil {
		f = &em.PoolFetcher{}
	}
	return empoolSource{f: f}
}

// SetupEMPool 给引擎接上东财涨停池兜底 —— lead 在 boot 里与 setupEM 同一处调一行即可：
//
//	SetupEMPool(eng)              // 默认站点/超时
//	SetupEMPoolWith(eng, f)       // 要改 Base/Timeout/Tries（测试、代理）时用这个
//
// **只喂晋级率分母**：这是「7709 不可用 / --pool-src em」时昨日池的回退源，
// 涨停判定、涨/跌停价、连板数一概不从这里来（照旧只用 7709）。
// 完全离线的场合（--no-em-static 那类）别调它：没接钩子时引擎会把东财这一路当「取不到」，
// 走 3 次失败 → 900 秒熔断，不会白等外网。
func SetupEMPool(eng *engine.Engine) *em.PoolFetcher {
	return SetupEMPoolWith(eng, &em.PoolFetcher{})
}

// SetupEMPoolWith 用指定抓取器接上东财池，返回该抓取器（便于测试注入 httptest 的 Base）。
func SetupEMPoolWith(eng *engine.Engine, f *em.PoolFetcher) *em.PoolFetcher {
	if eng == nil {
		return nil
	}
	if f == nil {
		f = &em.PoolFetcher{}
	}
	eng.SetEMPoolSource(empoolSource{f: f})
	return f
}
