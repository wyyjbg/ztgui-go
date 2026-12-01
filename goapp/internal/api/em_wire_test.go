package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dingpan/internal/em"
	"dingpan/internal/engine"
)

// failEM 永远失败的东财源（模拟 push2 的 HTTP 502）。
type failEM struct{ calls int }

func (f *failEM) EMCList(minChg float64, maxRows int) ([]engine.EMQuote, error) {
	f.calls++
	return nil, errors.New("HTTP 502")
}

// TestEMBackoffLadder 失败退避阶梯：90 → 180 → 360 → 600（封顶）。
func TestEMBackoffLadder(t *testing.T) {
	want := []time.Duration{90, 180, 360, 600, 600, 600}
	for i, w := range want {
		if got := emBackoff(i); got != w*time.Second {
			t.Fatalf("emBackoff(%d)=%v，期望 %v", i, got, w*time.Second)
		}
	}
}

// TestEMFailureThrottle 钉死「失败后不能每轮再去打」。
// 20261115 现场：emTS 只在成功时更新 → 502 之后每隔 2~3 秒重试一轮，两分钟累计 40+ 次，
// 对本机限流火上浇油。修：失败也记时刻，并按阶梯退避。
func TestEMFailureThrottle(t *testing.T) {
	eng := engine.New(engine.DefaultOptions())
	stub := &failEM{}
	eng.EM = stub

	s := &EngineSource{cfg: Config{EMMinChg: 2.0}}
	s.mu.Lock()
	s.eng = eng
	s.mu.Unlock()

	s.refreshEM(eng, "测试")
	if stub.calls != 1 {
		t.Fatalf("应当打了一次，实际 %d", stub.calls)
	}
	s.emMu.Lock()
	gap1, fails1, zero := s.emGap, s.emFails, s.emTS.IsZero()
	s.emMu.Unlock()
	if fails1 != 1 || zero {
		t.Fatalf("失败后没记时刻/次数：fails=%d emTS空=%v", fails1, zero)
	}
	if gap1 != 180*time.Second {
		t.Fatalf("第一次失败后退避应是 180s，得到 %v", gap1)
	}

	// 紧接着的定时刷新必须被挡掉（循环每 2~3 秒跑一次）
	for i := 0; i < 5; i++ {
		s.maybeEM()
	}
	if stub.calls != 1 {
		t.Fatalf("失败后没退避：又打了 %d 次", stub.calls-1)
	}

	// 退避窗口（180s）过去以后要能再试
	s.emMu.Lock()
	s.emTS = time.Now().Add(-4 * time.Minute)
	s.emMu.Unlock()
	s.maybeEM()
	if stub.calls != 2 {
		t.Fatalf("退避窗口过了应当重试，calls=%d", stub.calls)
	}
	s.emMu.Lock()
	if s.emGap != 360*time.Second {
		t.Fatalf("第二次失败后退避应涨到 360s，得到 %v", s.emGap)
	}
	s.emMu.Unlock()
}

// TestRefreshEMIndustriesFeedsPoolShortNames 钉 em_industry 的正源：**东财涨停池的 hybk 短名**。
//
// Python 那一列取自池（zt_monitor.merge_pool → row['em_industry'] = it.get('hybk')）；
// clist 的 f100 是全称、且只覆盖涨幅榜前 800 只（2026-11-28 实测 476 行里 124 行没值，
// Go 显示 '-' 而 Python 有短名）。Go 现在也从池取，但**仍然只在行内缺值时才写**。
func TestRefreshEMIndustriesFeedsPoolShortNames(t *testing.T) {
	var hits, ztHits, zbHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		uri := r.URL.RequestURI()
		if strings.Contains(uri, "getTopicZTPool") {
			ztHits++
			fmt.Fprint(w, `{"data":{"pool":[`+
				`{"c":"000026","m":0,"n":"飞乐音响","lbc":1,"hybk":"饰品"},`+
				`{"c":"000595","m":0,"n":"某股份","lbc":2,"hybk":"电力"}]}}`)
			return
		}
		zbHits++ // 炸板池这一路也拉（Python merge_pool 两路都拉），这里给空池就够
		fmt.Fprint(w, `{"data":{"pool":[]}}`)
	}))
	defer srv.Close()

	eng := engine.New(engine.DefaultOptions())
	eng.Opts.Date = "20261127"
	// clist 那一路给的是全称，用来验证优先级（池的短名必须赢）
	eng.SetEMRows([]engine.EMQuote{{Code: "000026", Turnover: 3, FloatMv: 2e9, Industry: "饰品Ⅱ"}})

	s := &EngineSource{cfg: Config{EMMinChg: 2.0}}
	s.emPool = SetupEMPoolWith(eng, &em.PoolFetcher{Base: srv.URL})
	s.refreshEMIndustries(eng, "测试")

	if ztHits == 0 || zbHits == 0 {
		t.Fatalf("涨停池与炸板池都要拉：ZT=%d ZB=%d", ztHits, zbHits)
	}
	if got := eng.EmIndustryOf("000026"); got != "饰品" {
		t.Fatalf("池里的 hybk 短名必须优先于 clist 全称，得到 %q", got)
	}
	if got := eng.EmIndustryOf("000595"); got != "电力" {
		t.Fatalf("池里有的短名应当能查到，得到 %q", got)
	}
	// 写进行为仍然受「只在缺值时填」约束（RoundQuote 那一层）
	q := &engine.Quote{Code: "000026", Mkt: 0, PrevClose: 10.0, Price: 10.5, Open: 10.1}
	eng.MergeRT(map[string]*engine.Quote{"000026": q}, nil)
	row := eng.RoundQuote(q, 0, false, eng.EmIndustryOf("000026"))
	if row.EmIndustry != "饰品" {
		t.Fatalf("这列没值时应写入池短名，得到 %q", row.EmIndustry)
	}
	row.EmIndustry = "电视广播" // 模拟 Python 已经写进 state 的短名
	again := eng.RoundQuote(&engine.Quote{Code: "000026", Mkt: 0, PrevClose: 10.0, Price: 10.6, Open: 10.1},
		0, false, "饰品")
	if again.EmIndustry != "电视广播" {
		t.Fatalf("已有短名绝不能被覆盖，得到 %q", again.EmIndustry)
	}

	// 节流：刚刷过就不该再打（一轮 = 涨停池 + 炸板池 两次请求）
	before := hits
	s.maybeEMPool(eng)
	if hits != before {
		t.Fatalf("300 秒窗口内又去抓池了（多打 %d 次）", hits-before)
	}
}

// TestRefreshEMIndustriesFailureBackoff 池取不到时：只影响显示列，按阶梯退避，别每轮去打。
func TestRefreshEMIndustriesFailureBackoff(t *testing.T) {
	var hits int
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer bad.Close()

	eng := engine.New(engine.DefaultOptions())
	eng.Opts.Date = "20261127"
	s := &EngineSource{cfg: Config{}}
	s.emPool = SetupEMPoolWith(eng, &em.PoolFetcher{Base: bad.URL, Tries: 1, Timeout: 2 * time.Second})
	s.refreshEMIndustries(eng, "测试")
	s.emMu.Lock()
	fails, gap := s.emPoolFails, s.emPoolGap
	s.emMu.Unlock()
	if fails != 1 || gap <= 0 {
		t.Fatalf("失败后没登记退避：fails=%d gap=%v", fails, gap)
	}
	if eng.EmIndustryOf("000026") != "" {
		t.Fatal("取不到池不该凭空造出行业名")
	}
	before := hits
	s.maybeEMPool(eng)
	if hits != before {
		t.Fatalf("退避窗口内又去打池了（多打 %d 次）", hits-before)
	}
}

// TestRefreshEMIndustriesMergesZBPool 钉「两路池都拉」：涨停池一页只有 300 条，
// Python 的 merge_pool 是 ('ZT', zt), ('ZB', zb) 两路都喂 hybk（zt_monitor.py:1555-1577），
// 同一 code 时 ZB 覆盖 ZT（dict 后写覆盖）。11-27 实测 476 行里 27 行只有炸板池带短名。
func TestRefreshEMIndustriesMergesZBPool(t *testing.T) {
	var ztHits, zbHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uri := r.URL.RequestURI()
		switch {
		case strings.Contains(uri, "getTopicZTPool"):
			ztHits++
			fmt.Fprint(w, `{"data":{"pool":[`+
				`{"c":"000026","m":0,"n":"甲","hybk":"饰品"},`+
				`{"c":"000595","m":0,"n":"乙","hybk":"电力"}]}}`)
		case strings.Contains(uri, "getTopicZBPool"):
			zbHits++
			fmt.Fprint(w, `{"data":{"pool":[`+
				`{"c":"001228","m":0,"n":"丙","zbc":2,"hybk":"电子化学"},`+
				`{"c":"000026","m":0,"n":"甲","zbc":1,"hybk":"饰品（炸板池）"}]}}`)
		}
	}))
	defer srv.Close()

	eng := engine.New(engine.DefaultOptions())
	eng.Opts.Date = "20261127"
	s := &EngineSource{}
	s.emPool = SetupEMPoolWith(eng, &em.PoolFetcher{Base: srv.URL})
	s.refreshEMIndustries(eng, "测试")

	if ztHits == 0 || zbHits == 0 {
		t.Fatalf("两路池都要拉：ZT=%d ZB=%d", ztHits, zbHits)
	}
	if got := eng.EmIndustryOf("001228"); got != "电子化学" {
		t.Fatalf("只在炸板池里的短名也要能拿到，得到 %q", got)
	}
	if got := eng.EmIndustryOf("000026"); got != "饰品（炸板池）" {
		t.Fatalf("同一 code 按 Python 的顺序应由炸板池覆盖涨停池，得到 %q", got)
	}
	if got := eng.EmIndustryOf("000595"); got != "电力" {
		t.Fatalf("涨停池独有的要保持，得到 %q", got)
	}
}

// TestRefreshEMIndustriesZBFailureKeepsZT：炸板池挂掉只记一笔，不能把涨停池那一路的结果带走，
// 也不能据此做整体退避（否则下次连涨停池都不试了）。
func TestRefreshEMIndustriesZBFailureKeepsZT(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RequestURI(), "getTopicZBPool") {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"data":{"pool":[{"c":"000595","m":0,"n":"乙","hybk":"电力"}]}}`)
	}))
	defer srv.Close()

	eng := engine.New(engine.DefaultOptions())
	eng.Opts.Date = "20261127"
	s := &EngineSource{}
	s.emPool = SetupEMPoolWith(eng, &em.PoolFetcher{Base: srv.URL, Tries: 1, Timeout: 2 * time.Second})
	s.refreshEMIndustries(eng, "测试")
	if got := eng.EmIndustryOf("000595"); got != "电力" {
		t.Fatalf("炸板池失败把涨停池结果带走了：%q", got)
	}
	s.emMu.Lock()
	fails, gap := s.emPoolFails, s.emPoolGap
	s.emMu.Unlock()
	if fails != 0 || gap != emPoolEverySec*time.Second {
		t.Fatalf("ZB 单独失败不该记整体退避（应回到常规 %ds）：fails=%d gap=%v", emPoolEverySec, fails, gap)
	}
}
