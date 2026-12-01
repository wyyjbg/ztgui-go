package em

// ---------------------------------------------------------------------------
// 东财涨停池（getTopicZTPool）的离线对拍与降级/重试测试。
// 夹具 testdata/golden/em_pool_zt_20261113.json 是 Python em_pool('ZT', …) 的返回值本体
// （pool 列表 37 条）；Python 读的响应信封是 {"data":{"pool":[…]}}，测试里照它包一层。
// 联网测试用 EM_NET=1 门控（沿用 internal/tdx 里 TDX_NET=1 那套风格），默认 SKIP 不 FAIL。
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func poolFixture(t *testing.T, name string) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "golden", name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("缺夹具 %s（%v）", p, err) // 这里不能 Skip：晋级率兜底源必须有硬对拍
	}
	return b
}

// pyPoolRow 按 Python em_pool 返回的字段读一遍夹具，作为对拍的「标准答案」。
type pyPoolRow struct {
	C      string  `json:"c"`
	M      int     `json:"m"`
	N      string  `json:"n"`
	P      float64 `json:"p"`
	Zdp    float64 `json:"zdp"`
	Amount float64 `json:"amount"`
	Ltsz   float64 `json:"ltsz"`
	Tshare float64 `json:"tshare"`
	HS     float64 `json:"hs"`
	Lbc    int     `json:"lbc"`
	Fbt    int     `json:"fbt"`
	Lbt    int     `json:"lbt"`
	Fund   float64 `json:"fund"`
	Zbc    int     `json:"zbc"`
	Hybk   string  `json:"hybk"`
	Zttj   struct {
		Days int `json:"days"`
		Ct   int `json:"ct"`
	} `json:"zttj"`
}

func TestParseZTPoolGolden(t *testing.T) {
	raw := poolFixture(t, "em_pool_zt_20261113.json")
	var py []pyPoolRow
	if err := json.Unmarshal(raw, &py); err != nil {
		t.Fatalf("夹具本体解析失败：%v", err)
	}
	if len(py) != 37 {
		t.Fatalf("夹具应有 37 条，得到 %d", len(py))
	}
	doc, err := json.Marshal(map[string]any{"data": map[string]any{"pool": json.RawMessage(raw)}})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := ParseZTPool(doc)
	if err != nil {
		t.Fatalf("ParseZTPool：%v", err)
	}
	if len(rows) != len(py) {
		t.Fatalf("条数不同 Go=%d Python=%d", len(rows), len(py))
	}
	bad := 0
	for i := range py {
		g, w := rows[i], py[i]
		// 晋级率真正用到的三个字段单独点名（c / n / lbc），顺序也必须一致（sort=fbt:asc）
		if g.Code != w.C {
			t.Errorf("[%d] c: Go=%q Python=%q", i, g.Code, w.C)
			bad++
		}
		if g.Name != w.N {
			t.Errorf("[%d] n: Go=%q Python=%q", i, g.Name, w.N)
			bad++
		}
		if g.Lianban != w.Lbc {
			t.Errorf("[%d] lbc: Go=%d Python=%d", i, g.Lianban, w.Lbc)
			bad++
		}
		// 其余字段也逐一对齐（单位别搞错：p 是分、ltsz/tshare 是元）
		if g.Mkt != w.M || g.PriceFen != int(w.P) || g.ChgPct != w.Zdp ||
			g.Amount != w.Amount || g.FloatMv != w.Ltsz || g.TotalMv != w.Tshare ||
			g.Turnover != w.HS || g.Fbt != w.Fbt || g.Lbt != w.Lbt || g.Fund != w.Fund ||
			g.Zbc != w.Zbc || g.Industry != w.Hybk || g.ZtDays != w.Zttj.Days ||
			g.ZtCt != w.Zttj.Ct {
			t.Errorf("[%d] 其余字段不一致：Go=%+v Python=%+v", i, g, w)
			bad++
		}
	}
	// 档位分布（昨日/今日池的 lbc 直方图，晋级率分母就是这个）
	hist := map[int]int{}
	for _, r := range rows {
		hist[r.Lianban]++
	}
	t.Logf("涨停池夹具对拍：%d 条 × 16 字段，差异=%d；lbc 分布=%v；样本 %s(%s,lbc=%d)",
		len(rows), bad, hist, rows[0].Code, rows[0].Name, rows[0].Lianban)
	if bad > 0 {
		t.Fatalf("涨停池解析对拍失败 %d 处", bad)
	}
}

func TestParseZTPoolDegrade(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		rows  int
		wantL int    // 第一行的 lbc
		wantN string // 第一行的 n
		errOK bool
	}{
		{name: "顶层空对象", body: `{}`, rows: 0},
		{name: "data 为 null（Python 的 or {}）", body: `{"data": null}`, rows: 0},
		{name: "pool 为 null（Python 的 or []）", body: `{"data": {"pool": null}}`, rows: 0},
		{name: "pool 为空数组", body: `{"data": {"pool": []}}`, rows: 0},
		{name: "缺字段", body: `{"data": {"pool": [{"c": "600000"}]}}`, rows: 1, wantN: ""},
		// 东财对停牌/无数据偶尔回 "-"：Python 走 to_float → 0，str 字段 → 空
		{name: "横杠占位", body: `{"data": {"pool": [{"c": "600000", "n": "-", "lbc": "-"}]}}`,
			rows: 1, wantN: ""},
		{name: "JSON 坏了", body: `{"data": {"pool": [`, errOK: true},
	}
	for _, c := range cases {
		rows, err := ParseZTPool([]byte(c.body))
		if c.errOK {
			if err == nil {
				t.Errorf("%s：应当报错", c.name)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s：不该报错：%v", c.name, err)
			continue
		}
		if len(rows) != c.rows {
			t.Errorf("%s：条数=%d 期望 %d", c.name, len(rows), c.rows)
			continue
		}
		if c.rows > 0 {
			if rows[0].Name != c.wantN || rows[0].Lianban != c.wantL {
				t.Errorf("%s：n=%q lbc=%d 期望 %q/%d", c.name, rows[0].Name, rows[0].Lianban,
					c.wantN, c.wantL)
			}
		}
	}
}

func TestZTPoolURLByteForByte(t *testing.T) {
	var gotURI, gotUA, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURI = r.URL.RequestURI()
		gotUA = r.Header.Get("User-Agent")
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":{"pool":[{"c":"000001","m":0,"n":"A","lbc":1}]}}`)
	}))
	defer srv.Close()
	f := &PoolFetcher{Base: srv.URL}
	rows, err := f.ZTPool("20261113")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows=%d", len(rows))
	}
	want := "/getTopicZTPool?ut=" + ut + "&dpt=wz.ztzt&Pageindex=0&pagesize=300&sort=fbt:asc&date=20261113"
	if gotURI != want {
		t.Fatalf("URL 与 Python em_pool 不一致：\n  Go    =%s\n  期望=%s", gotURI, want)
	}
	if gotUA == "" || gotAccept != "*/*" {
		t.Fatalf("请求头不对：UA=%q Accept=%q", gotUA, gotAccept)
	}
	// Base 为空时用真站点的 URL 前缀（照 Python 的字面量）
	full := (&PoolFetcher{}).PoolURL("20261113")
	wantFull := "https://push2ex.eastmoney.com/getTopicZTPool?ut=" + ut +
		"&dpt=wz.ztzt&Pageindex=0&pagesize=300&sort=fbt:asc&date=20261113"
	if full != wantFull {
		t.Fatalf("默认 URL 不对：%s", full)
	}
}

func TestZBPoolURLByteForByte(t *testing.T) {
	// Python merge_pool 两路都拉：em_pool('ZT'…) 与 em_pool('ZB'…)，只有接口名不同
	var gotURI string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURI = r.URL.RequestURI()
		fmt.Fprint(w, `{"data":{"pool":[{"c":"000026","m":0,"n":"A","lbc":0,"zbc":3,"hybk":"饰品"}]}}`)
	}))
	defer srv.Close()
	rows, err := (&PoolFetcher{Base: srv.URL}).ZBPool("20261127")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Industry != "饰品" || rows[0].Zbc != 3 {
		t.Fatalf("炸板池解析不对：%+v", rows)
	}
	want := "/getTopicZBPool?ut=" + ut + "&dpt=wz.ztzt&Pageindex=0&pagesize=300&sort=fbt:asc&date=20261127"
	if gotURI != want {
		t.Fatalf("炸板池 URL 与 Python em_pool('ZB',…) 不一致：\n  Go    =%s\n  期望=%s", gotURI, want)
	}
	full := (&PoolFetcher{}).PoolURLFor(poolAPIZB, "20261127")
	wantFull := "https://push2ex.eastmoney.com" + want
	if full != wantFull {
		t.Fatalf("默认炸板池 URL 不对：%s", full)
	}
}

func TestZTPoolRetryAndGiveUp(t *testing.T) {
	// ① 一次 502、第二次成功：tries=2 够用（Python http_get(tries=2) 也是两次）
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"data":{"pool":[{"c":"600000","m":1,"n":"浦发银行","lbc":3}]}}`)
	}))
	defer srv.Close()
	rows, err := (&PoolFetcher{Base: srv.URL}).ZTPool("20261113")
	if err != nil {
		t.Fatalf("重试后应当成功：%v", err)
	}
	if n != 2 || len(rows) != 1 || rows[0].Lianban != 3 {
		t.Fatalf("n=%d rows=%+v", n, rows)
	}

	// ② 一直 502：tries 用完就报错（yesterday_pool 据此计一次失败、连续 3 次熔断）
	n = 0
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer bad.Close()
	if _, err := (&PoolFetcher{Base: bad.URL}).ZTPool("20261112"); err == nil {
		t.Fatal("tries 用完应当报错")
	}
	if n != PoolTries {
		t.Fatalf("尝试次数=%d 应为 PoolTries=%d", n, PoolTries)
	}

	// ③ 空池不算错误（Python 的 `or []`）
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":null}`)
	}))
	defer empty.Close()
	rows, err = (&PoolFetcher{Base: empty.URL}).ZTPool("20260101")
	if err != nil || len(rows) != 0 {
		t.Fatalf("空池应返回 0 条无错误：%v %+v", err, rows)
	}
}

// TestZTPoolLive 只在 EM_NET=1 时连真站点（默认 SKIP，不让 CI 依赖外网）。
//
//	run:  set EM_NET=1 && go test ./internal/em -run TestZTPoolLive -v
func TestZTPoolLive(t *testing.T) {
	if os.Getenv("EM_NET") == "" {
		t.Skip("设 EM_NET=1 才连东财真站点")
	}
	f := &PoolFetcher{}
	for _, d := range []string{"20261113", "20261112"} {
		rows, err := f.ZTPool(d)
		if err != nil {
			t.Errorf("%s：%v", d, err)
			continue
		}
		hist := map[int]int{}
		for _, r := range rows {
			hist[r.Lianban]++
		}
		t.Logf("东财 %s 涨停池：%d 条，lbc 分布=%v", d, len(rows), hist)
	}
}
