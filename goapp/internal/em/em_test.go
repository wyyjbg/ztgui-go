package em

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "golden", name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Skipf("缺夹具 %s（%v）", p, err)
	}
	return b
}

// TestParseRealPageVsPython 用录下来的**真响应字节** + **Python 的解析结果**对拍：
// Go 解析出来的 code/mkt/换手/流通市值/东财行业 必须和 zt_monitor.em_clist 一模一样。
func TestParseRealPageVsPython(t *testing.T) {
	rows, total, err := Parse(fixture(t, "em_clist_page1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 100 {
		t.Fatalf("一页应是 100 条，得到 %d", len(rows))
	}
	if total <= 0 {
		t.Fatalf("total 解析不对：%d", total)
	}
	var py struct {
		MinChg  float64 `json:"min_chg"`
		MaxRows int     `json:"max_rows"`
		Rows    []struct {
			Code      string  `json:"code"`
			Mkt       int     `json:"mkt"`
			Chg       float64 `json:"chg"`
			Turnover  float64 `json:"turnover"`
			FloatMv   float64 `json:"float_mv"`
			Industry  string  `json:"em_industry"`
			Name      string  `json:"name"`
			PrevClose float64 `json:"prev_close"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(fixture(t, "em_clist_rows_20261113.json"), &py); err != nil {
		t.Fatal(err)
	}
	// Python 在同一条规则下停止：涨幅低于 min_chg 就停 → 取 Go 解析结果的前缀比较
	want := py.Rows
	got := 0
	for i, r := range rows {
		if r.Chg < py.MinChg {
			break
		}
		if i >= len(want) {
			t.Fatalf("Python 只有 %d 行，Go 第 %d 行还在阈值内", len(want), i)
		}
		w := want[i]
		if r.Code != w.Code || r.Mkt != w.Mkt {
			t.Fatalf("第 %d 行键不对：Go=%s/%d Python=%s/%d", i, r.Code, r.Mkt, w.Code, w.Mkt)
		}
		if r.Turnover != w.Turnover || r.FloatMv != w.FloatMv {
			t.Fatalf("%s 数值不对：Go 换手=%v 市值=%v / Python 换手=%v 市值=%v",
				r.Code, r.Turnover, r.FloatMv, w.Turnover, w.FloatMv)
		}
		if r.Industry != w.Industry {
			t.Fatalf("%s 东财行业不对：Go=%q Python=%q", r.Code, r.Industry, w.Industry)
		}
		got++
	}
	if got != len(want) {
		t.Fatalf("行数不一致：Go 阈值内 %d，Python %d", got, len(want))
	}
	t.Logf("对拍通过：%d 行的 code/mkt/换手/流通市值/东财行业 与 Python 完全一致（total=%d）", got, total)
}

// TestParseDashAndDictForm 东财两处坑：数值可能是 "-"，diff 可能是字典而不是数组。
func TestParseDashAndDictForm(t *testing.T) {
	raw := []byte(`{"data":{"total":2,"diff":{"0":{"f12":"600001","f13":1,"f3":"-",
		"f8":null,"f21":"12345.6","f100":"-\n"},"1":{"f12":"000002","f13":0,"f3":7.7,
		"f8":3.2,"f21":9.9e8,"f100":"房地产"}}}}`)
	rows, total, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("字典形态解析不对：total=%d rows=%d", total, len(rows))
	}
	if rows[0].Code != "600001" || rows[0].Chg != 0 || rows[0].Turnover != 0 {
		t.Fatalf("\"-\"/null 应清成 0：%+v", rows[0])
	}
	if rows[0].Industry != "" {
		t.Fatalf("\"-\" 行业应清成空串，得到 %q", rows[0].Industry)
	}
	if rows[0].FloatMv != 12345.6 {
		t.Fatalf("字符串数字应解析出来，得到 %v", rows[0].FloatMv)
	}
	if rows[1].Code != "000002" || rows[1].Chg != 7.7 {
		t.Fatalf("字典键排序不对（应按 0,1）：%+v", rows[1])
	}
}

// TestFetchStopsAtMinChgAndMaxRows 翻页、涨幅阈值停止、max_rows 上限。
func TestFetchStopsAtMinChgAndMaxRows(t *testing.T) {
	// 三页：每页 100 条，涨幅从 30% 递减；阈值 5 → 应该只收到 chg≥5 的那些
	pages := map[int]string{}
	for pn := 1; pn <= 3; pn++ {
		items := ""
		for i := 0; i < 100; i++ {
			chg := 30.0 - float64((pn-1)*100+i)*0.1
			if i > 0 {
				items += ","
			}
			items += `{"f12":"60` + pad(pn) + pad(i) + `","f13":1,"f3":` + ftos(chg) +
				`,"f8":1.5,"f21":1000,"f100":"X"}`
		}
		pages[pn] = `{"data":{"total":300,"diff":[` + items + `]}}`
	}
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pn := 1
		if v := r.URL.Query().Get("pn"); v != "" {
			pn = int(atof(v))
		}
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(pages[pn]))
	}))
	defer srv.Close()

	f := Fetcher{MinChg: 5.0, MaxRows: 1000, Base: srv.URL}
	rows, err := f.Fetch()
	if err != nil {
		t.Fatal(err)
	}
	// chg 从 30 递减 0.1：≥5 的一共 251 条，跨了三页 → 每页都收，最后一页也收（阈值内）
	for _, r := range rows {
		if r.Chg < 5.0 {
			t.Fatalf("收到了低于阈值的行：%+v", r)
		}
	}
	if len(rows) != 251 {
		t.Fatalf("应收 251 行，得到 %d（页请求 %d 次）", len(rows), hits)
	}

	f2 := Fetcher{MinChg: 5.0, MaxRows: 50, Base: srv.URL}
	rows2, err := f2.Fetch()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows2) != 50 {
		t.Fatalf("max_rows 上限没生效：%d", len(rows2))
	}
}

// TestFetchRetriesTransient502 东财偶尔回 502（2026-11-15 23:13 实测连吃两个）。
// 不重试的话整轮快照就白丢，界面上换手/市值/行业会空一片。
func TestFetchRetriesTransient502(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n <= 2 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"total":1,"diff":[{"f12":"000001","f13":0,"f3":9.9,` +
			`"f8":1.2,"f21":100000000,"f100":"银行"}]}}`))
	}))
	defer srv.Close()
	f := Fetcher{MinChg: 5, MaxRows: 100, Base: srv.URL}
	rows, err := f.Fetch()
	if err != nil {
		t.Fatalf("重试后应该成功：%v（请求 %d 次）", err, n)
	}
	if len(rows) != 1 || rows[0].Code != "000001" || rows[0].FloatMv != 1e8 {
		t.Fatalf("解析不对：%+v", rows)
	}
	if n != 3 {
		t.Fatalf("应在第 3 次成功，实际请求 %d 次", n)
	}
}

// TestFetchGivesUpAfterRetries 三次都失败要如实报错（上层保持上次值，不刷空界面）。
func TestFetchGivesUpAfterRetries(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	_, err := (&Fetcher{MinChg: 5, MaxRows: 100, Base: srv.URL}).Fetch()
	if err == nil {
		t.Fatal("一直 502 应该报错")
	}
	if n != 3 {
		t.Fatalf("重试次数不对：%d", n)
	}
}

func pad(i int) string {
	if i < 10 {
		return "0" + string(rune('0'+i))
	}
	return string(rune('0'+i/10)) + string(rune('0'+i%10))
}

func ftos(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func atof(s string) float64 {
	var f float64
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		f = f*10 + float64(c-'0')
	}
	return f
}
