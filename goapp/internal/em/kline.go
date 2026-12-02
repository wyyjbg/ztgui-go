package em

// kline.go —— 东财**板块指数**（BKxxxx）日K 与概念板块表。
//
// 对应 Python `block_trend.py`：
//
//	EM_LIST / EM_KLINE / http_json  block_trend.py:39-44 / 128-131
//	_fetch_concepts()               block_trend.py:249-259（翻页上限 8 页）
//	em_concepts() 的取数部分         block_trend.py:224-246（缓存语义在调用方 trend.Cache 里）
//	em_bars() 的取数部分             block_trend.py:280-296
//
// **显示专用**：这块只服务「板块走势」页的 `src=em` 数据源（2026-12-02 起只对**概念档**开），
// 不参与涨停判定（判定只用 7709 昨收推算，见 em.go 顶部注释）。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// 概念表/日K 的请求头：照 Python 的 EM_HEADERS 原样（Referer 是东财反爬要看的）。
const (
	emListBase   = "https://push2.eastmoney.com/api/qt/clist/get"
	emKlineBase  = "https://push2his.eastmoney.com/api/qt/stock/kline/get"
	emReferer    = "https://quote.eastmoney.com/"
	emListUA     = "Mozilla/5.0" // block_trend.py:39 就是这个短 UA，与 clist 快照的长 UA 不同
	emListQuery  = "?pn=%d&pz=100&po=1&np=1&fltt=2&invt=2&fid=f3&fs=m:90+t:3&fields=f12,f14,f3,f8"
	emKlineQuery = "?secid=90.%s&klt=101&fqt=1&lmt=%d&end=20500101" +
		"&fields1=f1,f2,f3,f4,f5,f6&fields2=f51,f52,f53,f54,f55,f56,f57,f58"
	// emPages 概念表翻页上限：Python `_fetch_concepts` 是 range(1,9) → 8 页 × 100 条。
	emPages = 8
	// emPageSize 概念表每页条数（pz=100）。
	emPageSize = 100
)

// Concept 东财概念板块表一条（`em_concepts` 的元素）。Pct 保留 JSON 原值（数字或 "-"）。
type Concept struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Pct  any    `json:"pct"`
}

// KBar 东财板块指数一根日K。键名与 Python em_bars 的 dict 一致（d/o/c/h/l/v/a）。
type KBar struct {
	D int     `json:"d"`
	O float64 `json:"o"`
	C float64 `json:"c"`
	H float64 `json:"h"`
	L float64 `json:"l"`
	V float64 `json:"v"`
	A float64 `json:"a"`
}

// KlineFetcher 东财板块日K/概念表的取数器。零值可用（真站、10 秒超时）。
type KlineFetcher struct {
	ListBase  string // 覆盖概念表 URL（测试注入）
	KlineBase string // 覆盖日K URL（测试注入）
	Timeout   time.Duration
	Client    *http.Client
}

func (f *KlineFetcher) listBase() string {
	if f.ListBase != "" {
		return f.ListBase
	}
	return emListBase
}

func (f *KlineFetcher) klineBase() string {
	if f.KlineBase != "" {
		return f.KlineBase
	}
	return emKlineBase
}

func (f *KlineFetcher) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	to := f.Timeout
	if to <= 0 {
		to = 10 * time.Second // Python http_json(timeout=10.0)
	}
	return &http.Client{Timeout: to}
}

// getJSON 取一个 URL 并按 UTF-8 解析 JSON（对应 Python 的 http_json）。
func (f *KlineFetcher) getJSON(u string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", emListUA)
	req.Header.Set("Referer", emReferer)
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("东财 %s HTTP %d", u, resp.StatusCode)
	}
	var probe any
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil, fmt.Errorf("东财 JSON 解析失败：%w", err)
	}
	return body, nil
}

// Concepts 东财概念板块表（`em_concepts` 里真正联网的那一段：翻页 + 过滤 f12/f14）。
// 失败直接往外抛——沿用上次成功的概念表是调用方（trend.Cache）的职责，
// 与 Python `em_concepts` 的兜底顺序一致。
func (f *KlineFetcher) Concepts() ([]Concept, error) {
	var lastErr error
	items := []map[string]any{}
	total := 0
	for pn := 1; pn <= emPages; pn++ {
		u := fmt.Sprintf("%s"+emListQuery, f.listBase(), pn)
		raw, err := f.getJSON(u)
		if err != nil {
			lastErr = err
			break
		}
		pageItems, t, perr := parseListPage(raw)
		if perr != nil {
			lastErr = perr
			break
		}
		total = t
		items = append(items, pageItems...)
		if len(items) >= total || len(pageItems) == 0 {
			break
		}
	}
	if len(items) == 0 {
		if lastErr == nil {
			lastErr = fmt.Errorf("东财概念表为空")
		}
		return nil, lastErr
	}
	out := make([]Concept, 0, len(items))
	for _, it := range items {
		code := emStr(it["f12"])
		name := emStr(it["f14"])
		if code == "" || name == "" {
			continue // Python: if r.get('f12') and r.get('f14')
		}
		out = append(out, Concept{Code: code, Name: name, Pct: it["f3"]})
	}
	return out, nil
}

// parseListPage 解析概念表一页（diff 可能是数组也可能是数字键字典，复用 diffItems）。
func parseListPage(raw []byte) ([]map[string]any, int, error) {
	var top struct {
		Data struct {
			Total json.Number     `json:"total"`
			Diff  json.RawMessage `json:"diff"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, 0, fmt.Errorf("东财概念表 JSON 解析失败：%w", err)
	}
	total64, _ := top.Data.Total.Int64()
	items, err := diffItems(top.Data.Diff)
	return items, int(total64), err
}

// Bars 东财板块指数日K（`em_bars` 里真正联网的那一段：klt=101、fqt=1、lmt=n）。
// 缓存（key='<code>:<n>'）由调用方写进 trend.Cache，与 Python 的 block_trend_cache.json 同构。
func (f *KlineFetcher) Bars(code string, n int) ([]KBar, error) {
	if code == "" {
		return nil, fmt.Errorf("东财板块代码为空")
	}
	if n <= 0 {
		n = 100
	}
	u := fmt.Sprintf("%s"+emKlineQuery, f.klineBase(), code, n)
	raw, err := f.getJSON(u)
	if err != nil {
		return nil, err
	}
	return ParseKline(raw)
}

// ParseKline 解析东财 kline 响应（纯函数，测试可直接吃录下来的 JSON）。
// 行的拆法与 Python 一致：逗号分隔、**至少 7 列**才要，依次是 日期/开/收/高/低/量/额。
func ParseKline(raw []byte) ([]KBar, error) {
	var top struct {
		Data struct {
			Klines []string `json:"klines"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("东财日K JSON 解析失败：%w", err)
	}
	out := make([]KBar, 0, len(top.Data.Klines))
	for _, line := range top.Data.Klines {
		f := splitKlineLine(line)
		if len(f) < 7 { // Python: if len(f) < 7: continue
			continue
		}
		out = append(out, KBar{
			D: int(emNum(dateCellInt(f[0]))),
			O: emNum(f[1]), C: emNum(f[2]), H: emNum(f[3]), L: emNum(f[4]),
			V: emNum(f[5]), A: emNum(f[6]),
		})
	}
	return out, nil
}

// Concepts 用默认取数器取概念表。
func Concepts() ([]Concept, error) { return (&KlineFetcher{}).Concepts() }

// Kline 用默认取数器取板块日K。
func Kline(code string, n int) ([]KBar, error) { return (&KlineFetcher{}).Bars(code, n) }

// splitKlineLine 一行拆成列（Python line.split(',')）。
func splitKlineLine(line string) []string { return strings.Split(line, ",") }

// dateCellInt 日K 第一列 '2026-06-18' -> '20260618'（Python f[0].replace('-', ”)）。
func dateCellInt(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "-", "") }
