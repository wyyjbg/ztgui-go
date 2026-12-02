package api

// 扫尾清单 §1.3-1 / §1.3-2 的钉子（改动都在 engine_source.go）：
//
//	① 当日已定盘（钟点过 15:05 / 目标日不是墙上今天 / 日历判死那一天）之后，
//	   候选全市场扫描**不再按节奏重跑**、watch 段**不再打站点五档**（吃最后一次取到的那份），
//	   但状态机、连板、末封、增量推送与页签快照照常走完（表还是要显示，只是数据不再变）；
//	② 候选刷新那一拍与 watch 段共用同一份价：只对**没覆盖到**的代码补取，站点批数不翻倍。
//
// 全离线：假的 engine.Source 只回五档并**数批数**（一批 = 一次 0x053e），不联网。

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// quoteCountingSrc 只答五档的假会话：记下每批发给了谁。
// `universe` 之外的代码故意不回包 —— 用来演「历史跟踪票已不在当前板块宇宙里」那一批。
type quoteCountingSrc struct {
	batches  [][]string
	universe map[string]bool
	onBars   func(code string) // 日历被问到时把手工预置那份顶回去（见 newSettledFixture 里）
	// broken 演「整条会话是死的」（2026-12-02 盘后现场：`wsasend` 报 established connection，
	// 一批都不回并带错误）：候选扫描这一拍必须判"没扫成"，不能把当天算成已扫过。
	broken bool
	// dropN 每批只回前 N 只，其余不回 —— 演「部分覆盖」（覆盖率低于下限同样不算扫成）。
	dropN int
}

func (s *quoteCountingSrc) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	if s.onBars != nil {
		s.onBars(code)
	}
	return nil, nil
}
func (s *quoteCountingSrc) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return nil, nil
}
func (s *quoteCountingSrc) HistoryTicks(market int, code string, date int, maxRows int) ([]tdx.Tick, error) {
	return nil, nil
}
func (s *quoteCountingSrc) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) {
	codes := make([]string, 0, len(pairs))
	out := make([]tdx.Quote, 0, len(pairs))
	for i, p := range pairs {
		codes = append(codes, p.Code)
		if s.universe != nil && !s.universe[p.Code] {
			continue // 站点不认这只
		}
		if s.dropN > 0 && i >= s.dropN {
			continue // 这一批后半截没回（会话被掐了一半）
		}
		// 昨收 10 / 现价 11（主板 +10% 压在涨停价上）、买一挂在涨停价、卖一空 ⇒ 判成封板
		out = append(out, tdx.Quote{
			Code: p.Code, Market: p.Market,
			LastClose: 10, Price: 11, Open: 10, High: 11, Low: 10,
			Vol: 12345, Amount: 1.2e6,
			Bid1: 11, BidVol1: 1000,
		})
	}
	s.batches = append(s.batches, codes)
	if s.broken {
		return nil, errors.New("tdx: 会话已死（wsasend: An established connection was aborted）")
	}
	return out, nil
}

// nBatch 累计发出的五档批数（= 站点请求数，0x053e 一批一次）。
func (s *quoteCountingSrc) nBatch() int { return len(s.batches) }

// askedTotal 各批请求的只数合计（用来抓「同一批代码被取了两遍」）。
func (s *quoteCountingSrc) askedTotal() int {
	n := 0
	for _, b := range s.batches {
		n += len(b)
	}
	return n
}

// askedDistinct 去重后的只数：与 askedTotal 相等就证明没有任何代码被取两遍。
func (s *quoteCountingSrc) askedDistinct() int {
	seen := map[string]bool{}
	for _, b := range s.batches {
		for _, c := range b {
			seen[c] = true
		}
	}
	return len(seen)
}

// todayAt 把「现在」定在**真实今天**的某个钟点：candTS 落的是墙上日期，
// 定盘判据比的也是日期，只有同一天才测得出「当日已扫过一次」这一半。
func todayAt(h, m int) time.Time {
	now := time.Now()
	return time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, time.Local)
}

func dayIntOf(t time.Time) int { return t.Year()*10000 + int(t.Month())*100 + t.Day() }

// newSettledFixture 造一台「已装载、可离线跑整轮 doRound」的 EngineSource：
// 假 Source + 代码表 N 只（600000…）+ 一只不在宇宙里的历史跟踪票 600999。
func newSettledFixture(t *testing.T, at time.Time, nUniv int, cal []int) (*EngineSource, *quoteCountingSrc, *[]string) {
	t.Helper()
	var logs []string
	emit := func(name string, payload any) {
		if name != "log:line" {
			return
		}
		if p, ok := payload.(map[string]any); ok {
			if txt, ok := p["text"].(string); ok {
				logs = append(logs, txt)
			}
		}
	}
	o := EngineOptions()
	o.CacheDir = t.TempDir()
	o.OutDir = t.TempDir()
	o.Fresh = true
	o.Batch = 80
	o.Date = "" // 生产形状：没传 --date（§1.2-1 的教训：这时"当日"来自 eng.Opts.Date）
	src := &quoteCountingSrc{universe: map[string]bool{}}
	eng := engine.New(o)
	eng.Src = src
	quiesceAsyncWriters(t, eng) // 后台池扫描要在 TempDir 清理前收手（见 async_quiesce_test.go）
	eng.Cal = cal
	// `Engine.TradeCalendar` 只在日历为空时才去取，但**带 force 的那一路会先清空再取**（晋级率/池都可能 force）。
	// 假源回不了日历，那份手工预置就会被抹掉 ⇒ 用例之间会互相影响。这里把它顶回去，
	// 演的是生产里「boot 已把日历取到位、再 force 也取回同一份」这个稳定态。
	src.onBars = func(code string) {
		if code == "000001" {
			eng.Cal = cal
		}
	}
	eng.Opts.Date = at.Format("20060102")
	table := map[string]int{}
	for i := 0; i < nUniv; i++ {
		code := fmt.Sprintf("60%04d", i) // 600000…：IsAShare/MarketOf 都走真代码那一路
		table[code] = 1
		src.universe[code] = true
		eng.Names.Set(1, code, "测试股")
	}
	eng.CodeTable = table
	s := &EngineSource{
		cfg:         Config{Mode: "full", MinChg: 5.0, CandSec: 20, Emit: emit},
		opts:        o,
		status:      map[string]any{},
		sig:         map[string]string{},
		mode:        "full",
		nowOverride: func() time.Time { return at },
	}
	s.mu.Lock()
	s.eng = eng
	s.cli = tdx.NewClient("fake-site", 7709, time.Second)
	s.mu.Unlock()
	// 一只「历史跟踪票」：还封着（keepTracked=true）但**不在代码表里** ——
	// 它就是 watch[code]=nil 那批占位，必须每轮单独补取一次行情。
	eng.RoundQuote(&engine.Quote{Code: "600999", Name: "老跟踪", Mkt: 1, PrevClose: 10, Price: 11,
		Open: 10, High: 11, Low: 10, Qtime: "14:56:00", LimitUp: 11, LimitDown: 9,
		Bid: [5]engine.PriceVol{{P: 11, V: 900}}}, 1, false, "")
	return s, src, &logs
}

// countLog 数日志里含某个片段有几行（用来钉「只打一次」）。
func countLog(logs []string, sub string) int {
	n := 0
	for _, l := range logs {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

// ① 已定盘：第二轮起候选扫描与 watch 五档都不再打站点，而表还在、行数不变。
func TestSettledRoundStopsMarketAndWatchQuotes(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, src, logs := newSettledFixture(t, todayAt(15, 20), 4, []int{today - 2, today - 1, today})
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第一轮失败：%v", err)
	}
	first := src.nBatch()
	rows1 := len(s.Rows())
	if first == 0 {
		t.Fatal("第一轮一个五档请求都没发，夹具不对")
	}
	if rows1 == 0 {
		t.Fatal("第一轮没造出行情行，后面测不到「表还在」")
	}
	for round := 2; round <= 4; round++ {
		before := src.nBatch()
		if err := s.doRound("full"); err != nil {
			t.Fatalf("第 %d 轮失败：%v", round, err)
		}
		if got := src.nBatch() - before; got != 0 {
			t.Errorf("已定盘的第 %d 轮又发了 %d 批站点五档（要 0：候选扫描与 watch 都不该再问）", round, got)
		}
		if rows := len(s.Rows()); rows != rows1 {
			t.Errorf("第 %d 轮表里的行数从 %d 变成 %d（定盘之后必须照常显示同一份）", round, rows1, rows)
		}
	}
	if n := countLog(*logs, "当日已定盘（目标日"); n != 1 {
		t.Errorf("「当日已定盘」说明日志打了 %d 行，要**只打一次**", n)
	}
	if n := countLog(*logs, "候选刷新："); n != 1 {
		t.Errorf("定盘之后候选刷新日志打了 %d 行，要只在真正扫的那一轮出现 1 行", n)
	}
	if !s.settledNow() {
		t.Errorf("settledNow()=false，与 doRound 里的判定不一致")
	}
}

// ① 盘中（15:00–15:05 的竞价尾段与连续竞价）：照旧全速，候选到期就重扫、watch 照旧取。
func TestIntradayRoundKeepsFullCadence(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, src, logs := newSettledFixture(t, todayAt(10, 30), 4, []int{today - 2, today - 1, today})
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第一轮失败：%v", err)
	}
	first := src.nBatch()
	// 把候选清单做旧，逼出下一轮的到期重扫（生产中是 --cand-sec 到点）
	s.candTS = time.Now().Add(-time.Hour)
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第二轮失败：%v", err)
	}
	if got := src.nBatch(); got <= first {
		t.Errorf("盘中第二轮站点批数没涨（%d→%d）：候选扫描或 watch 五档被误降级了", first, got)
	}
	if n := countLog(*logs, "当日已定盘"); n != 0 {
		t.Errorf("盘中打出 %d 行「当日已定盘」说明日志", n)
	}
	if s.settledNow() {
		t.Errorf("盘中 settledNow()=true，判据越界")
	}
}

// 15:00–15:05 的收盘集合竞价尾段必须仍全速（判据与 poolImmutable 一样取 15:05）。
func TestSettledClockLineIsFifteenOhFive(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	day := todayAt(0, 0).Format("20060102")
	s, src, _ := newSettledFixture(t, todayAt(15, 3), 4, []int{today - 2, today - 1, today})
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第一轮失败：%v", err)
	}
	s.candTS = time.Now().Add(-time.Hour) // 到期：这一轮该重扫
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第二轮失败：%v", err)
	}
	if src.nBatch() <= 1 {
		t.Errorf("15:03 就被降级了（批数 %d）：竞价尾段要仍全速", src.nBatch())
	}
	if s.settledNow() {
		t.Errorf("15:03 settledNow()=true（15:05 这条线要一致）")
	}
	if dayImmutableAt(day, todayAt(15, 4)) || !dayImmutableAt(day, todayAt(15, 5)) {
		t.Errorf("dayImmutableAt 的钟点线不在 15:05")
	}
	if dayImmutableAt(day, todayAt(9, 14)) == dayImmutableAt(day, todayAt(9, 15)) {
		t.Errorf("dayImmutableAt 的早段线不在 09:15")
	}
	if !dayImmutableAt("20261127", todayAt(10, 0)) {
		t.Errorf("目标日不是墙上今天时该判定盘")
	}
	if dayImmutableAt("", todayAt(10, 0)) {
		t.Errorf("日期为空时不该凭空判定盘")
	}
}

// ① 用户显式 `--date` 复盘历史日：主动要数据，**不降级**（与 paceNow 同一条例外）。
func TestReplayDatePinnedKeepsFullSpeed(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, src, logs := newSettledFixture(t, todayAt(15, 20), 4, []int{today - 2, today - 1, today})
	s.datePinned = true
	s.opts.Date = "20261127" // 钉住的历史日（≠ 墙上今天）
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第一轮失败：%v", err)
	}
	first := src.nBatch()
	s.candTS = time.Now().Add(-time.Hour)
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第二轮失败：%v", err)
	}
	if got := src.nBatch(); got <= first {
		t.Errorf("--date 复盘的第二轮没重取（%d→%d）：复盘被误降级", first, got)
	}
	if s.settledNow() {
		t.Errorf("--date 复盘 settledNow()=true")
	}
	if n := countLog(*logs, "当日已定盘"); n != 0 {
		t.Errorf("--date 复盘打出 %d 行「当日已定盘」", n)
	}
}

// ① 日历判死的那一天（周末/节假日）：问过**一次**就够了，不再每 10 分钟白问站点。
func TestKnownNonTradeDayStopsAskingSite(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	// 日历**覆盖到今天**、但集合里没有今天 ⇒ Engine.NonTradeDay(今天)=true（bars.go knownNonTradeDay）。
	// 区间必须盖住今天，否则 knownNonTradeDay 按「不覆盖」一律不判死（那是它的既有纪律）。
	s, src, _ := newSettledFixture(t, todayAt(12, 0), 4, []int{today - 4, today - 3, today - 2, today - 1, today + 1})
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第一轮失败：%v", err)
	}
	first := src.nBatch()
	if first == 0 {
		t.Fatal("第一轮应该扫一次（表要先有内容）")
	}
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第二轮失败：%v", err)
	}
	if got := src.nBatch() - first; got != 0 {
		t.Errorf("日历判死那天第二轮又发了 %d 批（要 0：这一天没有行情）", got)
	}
}

// ② 候选刷新那一拍：站点批数**不翻倍**（改动前 = 全市场一遍 + 候选∪跟踪再一遍）。
func TestCandidateRefreshDoesNotDoubleQuoteBatches(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	const nUniv = 200 // 80 只/批 ⇒ 候选扫描 3 批
	s, src, logs := newSettledFixture(t, todayAt(10, 30), nUniv, []int{today - 2, today - 1, today})
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第一轮失败：%v", err)
	}
	want := 3 + 1 // 全市场 3 批 + 不在宇宙里的历史跟踪票 600999 补 1 批
	if got := src.nBatch(); got != want {
		sizes := make([]int, 0, len(src.batches))
		for _, b := range src.batches {
			sizes = append(sizes, len(b))
		}
		t.Errorf("候选刷新这一拍发了 %d 批（每批只数 %v），要 %d 批（改动前会把候选∪跟踪再取一遍 ⇒ %d 批起）",
			got, sizes, want, want+3)
	}
	if src.askedTotal() != src.askedDistinct() {
		t.Errorf("同一只代码被取了两遍：合计 %d 只 / 去重 %d 只", src.askedTotal(), src.askedDistinct())
	}
	// 补取只发生在"没覆盖到"的那一只上
	if got := src.batches[len(src.batches)-1]; len(got) != 1 || got[0] != "600999" {
		t.Errorf("最后一批本该只补没覆盖到的历史跟踪票，实际要了 %d 只：%v", len(got), got)
	}
	// 复用要打进日志，现场才知道省了几只
	if n := countLog(*logs, "复用候选扫描那拍"); n == 0 {
		t.Errorf("「候选闸门」那行没写复用了几只，现场没法判断这轮到底取没取站点")
	}
}

// ② 非刷新轮（平时只盯候选∪已跟踪）照旧取一遍 —— 复用不能把这一路也省掉。
func TestNonRefreshRoundStillQuotesWatchList(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, src, _ := newSettledFixture(t, todayAt(10, 30), 4, []int{today - 2, today - 1, today})
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第一轮失败：%v", err)
	}
	first := src.nBatch()
	if err := s.doRound("full"); err != nil { // candTS 刚写 ⇒ 不刷新候选，只盯清单
		t.Fatalf("第二轮失败：%v", err)
	}
	if got := src.nBatch() - first; got == 0 {
		t.Errorf("盘中非刷新轮一个请求都没发：watch 清单被误冻住了")
	}
}

// 状态条只增键（API.md §2「status 的键只增不改」）：settled 让现场一眼看出
// 这一轮吃的是不是定盘那份；既有键一个都不能少。
func TestStatusGainsSettledKey(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, _, _ := newSettledFixture(t, todayAt(15, 20), 4, []int{today - 2, today - 1, today})
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第一轮失败：%v", err)
	}
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第二轮失败：%v", err)
	}
	if _, ok := s.status["settled"]; ok {
		t.Errorf("status.settled 由扫描循环写，夹具里不该预置")
	}
	s.setStatus(map[string]any{
		"running": true, "mode": "full", "scan_ms": 12, "round": s.round, "rows": len(s.Rows()),
		"site": "fake-site:7709", "obs_time": "15:20:00", "date": "", "settled": s.settledNow(),
	})
	st := s.Status()
	if st["settled"] != true {
		t.Errorf("已定盘时 status.settled 应为 true，得到 %v", st["settled"])
	}
	for _, k := range []string{"running", "mode", "scan_ms", "round", "rows", "site", "obs_time", "date"} {
		if _, ok := st[k]; !ok {
			t.Errorf("status 里少了既有键 %s（这些名字是 breaking change）", k)
		}
	}
}
