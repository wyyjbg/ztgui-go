// Package em 只干一件事：东财 clist 全市场快照（按涨幅降序）。
//
// **显示列专用**：换手率(f8)、流通市值(f21)、东财行业(f100)。
// 不参与涨停判定 —— 涨/跌停价仍然由 7709 的昨收推算（engine.DeriveLimits），
// 涨停与否的判定也只看 7709 五档。加这个钩子的唯一目的，是补上
// 「当天没有 static_cache_<日期>.json 时，换手/流通市值/东财行业（以及由流通市值
// 算出来的封成比）在界面上全是空」这一段显示缺口（Python 版那几列来自腾讯静态快照）。
//
// 口径逐字段对齐 zt_monitor.em_clist：同一个 URL、同一个 ut、同样的 pz=100 翻页
// 与「涨幅低于 min_chg 就停」的停止条件（Python 还多取一些字段，我们只要这四项）。
package em

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	ut        = "7eea3edcaed734bea9cbfc24409ed989"
	fs        = "m:0+t:6,m:0+t:80,m:1+t:2,m:1+t:23,m:0+t:81+s:2048"
	fids      = "f2,f3,f8,f12,f13,f21,f100"
	userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/124.0 Safari/537.36"
	pageSize = 100 // 东财这个接口每页最多 100 条，必须按 total 翻页，否则漏股票
	maxPages = 8   // 显示用途：8 页=800 只足够覆盖涨幅榜前列与炸板票，再多就是浪费时间
)

// Row 一行快照。字段语义与 Python em_clist 的 dict 一一对应。
type Row struct {
	Code     string
	Mkt      int
	Name     string
	Price    float64
	Chg      float64
	Turnover float64 // f8 换手率 %
	FloatMv  float64 // f21 流通市值（元，不是亿）
	Industry string  // f100 东财行业（Python 行上的 em_industry 就是这一列）
}

// Fetcher 一次快照的抓取参数。零值可用：MinChg=2、MaxRows=800、Timeout=6s。
type Fetcher struct {
	MinChg  float64
	MaxRows int
	Timeout time.Duration
	Client  *http.Client
	Base    string // 覆盖 URL 前缀（测试注入用）
}

func (f *Fetcher) minChg() float64 {
	if f.MinChg == 0 {
		return 2.0
	}
	return f.MinChg
}
func (f *Fetcher) maxRows() int {
	if f.MaxRows <= 0 {
		return pageSize * maxPages
	}
	if f.MaxRows > pageSize*maxPages {
		return pageSize * maxPages
	}
	return f.MaxRows
}
func (f *Fetcher) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	to := f.Timeout
	if to <= 0 {
		to = 6 * time.Second
	}
	return &http.Client{Timeout: to}
}

// Fetch 抓一页页快照，直到涨幅低于 MinChg / 到达 MaxRows / 没有更多页。
func (f *Fetcher) Fetch() ([]Row, error) {
	base := f.Base
	if base == "" {
		base = "https://push2.eastmoney.com/api/qt/clist/get"
	}
	rows := make([]Row, 0, 128)
	total := -1
	var lastErr error
	for pn := 1; pn <= maxPages; pn++ {
		u := fmt.Sprintf("%s?ut=%s&pn=%d&pz=%d&po=1&np=1&fltt=2&invt=2&fid=f3&fs=%s&fields=%s",
			base, ut, pn, pageSize, fs, fids)
		var page []Row
		var t int
		// 和 Python 的 http_get(tries=3) 一样：东财偶尔回 502/超时，退避重试两次再放弃。
		// 实测 2026-11-15 23:13 就连吃了两个 502 —— 不重试的话这几列整轮都是空的。
		for attempt := 1; attempt <= 3; attempt++ {
			page, t, lastErr = f.getPage(u)
			if lastErr == nil {
				break
			}
			if attempt < 3 {
				time.Sleep(time.Duration(attempt) * 400 * time.Millisecond)
			}
		}
		if lastErr != nil {
			break
		}
		if total < 0 {
			total = t
		}
		if len(page) == 0 {
			break
		}
		stop := false
		for _, r := range page {
			if r.Chg < f.minChg() { // 按涨幅降序：低于阈值后面都不用看了
				stop = true
				break
			}
			rows = append(rows, r)
			if len(rows) >= f.maxRows() {
				stop = true
				break
			}
		}
		if stop {
			break
		}
		if total > 0 && pn*pageSize >= total {
			break
		}
		time.Sleep(120 * time.Millisecond) // 和 Python 一样，别把人家接口打急
	}
	if len(rows) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return rows, nil
}

// getPage 抓并解析一页。
func (f *Fetcher) getPage(u string) ([]Row, int, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "*/*")
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	rows, total, err := Parse(body)
	return rows, total, err
}

// Parse 解析一页响应（纯函数，测试直接吃录下来的原始 JSON）。
//
// 东财的 diff 有两种形态：新的是数组，老的是 {"0":{...},"1":{...}} 字典
// （Python 也两种都处理）。数值字段可能是 "-"（停牌/无数据）→ 当 0。
func Parse(raw []byte) ([]Row, int, error) {
	var top struct {
		Data struct {
			Total json.Number     `json:"total"`
			Diff  json.RawMessage `json:"diff"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, 0, fmt.Errorf("东财 clist JSON 解析失败：%w", err)
	}
	total, _ := top.Data.Total.Int64()
	items, err := diffItems(top.Data.Diff)
	if err != nil {
		return nil, int(total), err
	}
	out := make([]Row, 0, len(items))
	for _, it := range items {
		out = append(out, Row{
			Code:     emStr(it["f12"]),
			Mkt:      int(emNum(it["f13"])),
			Name:     emStr(it["f14"]),
			Price:    emNum(it["f2"]),
			Chg:      emNum(it["f3"]),
			Turnover: emNum(it["f8"]),
			FloatMv:  emNum(it["f21"]),
			Industry: emStr(it["f100"]),
		})
	}
	return out, int(total), nil
}

func diffItems(raw json.RawMessage) ([]map[string]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var arr []map[string]any
	if err := json.Unmarshal(raw, &arr); err == nil {
		return arr, nil
	}
	var m map[string]map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("东财 clist diff 结构不认识：%w", err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sortKeysNumeric(keys)
	out := make([]map[string]any, 0, len(m))
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out, nil
}

// sortKeysNumeric 按数字序排 diff 字典的键（Python 那边是 sorted(key, key=to_float)）。
func sortKeysNumeric(keys []string) {
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && emNum(keys[j]) < emNum(keys[j-1]); j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
}

func emStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		t = strings.TrimSpace(t)
		if t == "-" {
			return ""
		}
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	}
	return ""
}

// emNum 兼容 "-"、字符串数字、json.Number；非法值当 0（与 Python to_float 一致）。
// 另外 NaN 也要清成 0：东财对停牌票偶尔给 NaN，而 NaN != 0 会让 float64 字段一路串到界面。
func emNum(v any) float64 {
	var f float64
	switch t := v.(type) {
	case nil:
		return 0
	case float64:
		f = t
	case int64:
		f = float64(t)
	case bool:
		return 0
	case string:
		t = strings.TrimSpace(t)
		if t == "-" || t == "" {
			return 0
		}
		f, _ = strconv.ParseFloat(t, 64)
	case json.Number:
		f, _ = t.Float64()
	default:
		return 0
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}
