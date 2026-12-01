package em

// ---------------------------------------------------------------------------
// 东财涨停池 getTopicZTPool —— **只喂晋级率的分母**：对应 Python
// Monitor.yesterday_pool 里「7709 不可用 / --pool-src em」那条兜底路
// （zt_monitor.py:2613 `em_pool('ZT', d, timeout=6.0, tries=2)`）。
//
// 判定链路一律不碰：涨/跌停价仍只由 7709 昨收推算（engine.DeriveLimits），
// 涨停与否的判定也只看 7709 五档（API.md §1 的方针）。
//
// URL、参数、翻页参数、解析路径逐字节照 zt_monitor.em_pool（zt_monitor.py:804-811）：
//
//	https://push2ex.eastmoney.com/getTopicZTPool?ut=<EM_UT>&dpt=wz.ztzt
//	  &Pageindex=0&pagesize=300&sort=fbt:asc&date=<YYYYMMDD>
//	json.loads(...).get('data') or {}).get('pool') or []
// ---------------------------------------------------------------------------

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	poolBase     = "https://push2ex.eastmoney.com"
	poolDPT      = "wz.ztzt"
	poolPageSize = 300 // em_pool 的 page_size 默认值（一页就是全池，东财这个接口不分页）
	// 池种：Python `em_pool(kind, …)` 里 kind→接口名 的映射（zt_monitor.py:807）
	poolAPIZT = "getTopicZTPool"
	poolAPIZB = "getTopicZBPool"
	// PoolTimeout / PoolTries：yesterday_pool 调 em_pool 时显式给的两个参数
	PoolTimeout = 6 * time.Second // timeout=6.0
	PoolTries   = 2               // tries=2
)

// PoolRow 涨停池的一条（data.pool 的元素）。字段名照东财原字段，含义写在后面。
//
// 晋级率只用到三个：Code(c) / Name(n) / Lianban(lbc)（Python 把池统一成 {'c','n','lbc'}）。
// 其余字段原样带出来，别的地方（复盘、审计）要用时不必再猜单位。
type PoolRow struct {
	Code     string  // c     六位代码
	Mkt      int     // m     0=深 1=沪
	Name     string  // n     名称
	PriceFen int     // p     现价，单位**分**（东财这个接口是 26640 = 26.64）
	ChgPct   float64 // zdp   涨跌幅 %
	Amount   float64 // amount 成交额（元）
	FloatMv  float64 // ltsz  流通市值（元）
	TotalMv  float64 // tshare 总市值（元）
	Turnover float64 // hs    换手率 %
	Lianban  int     // lbc   连板数（晋级率的分母档位）
	Fbt      int     // fbt   首次封板时刻 HHMMSS
	Lbt      int     // lbt   最后封板时刻 HHMMSS
	Fund     float64 // fund  封单额（元）
	Zbc      int     // zbc   炸板次数
	Industry string  // hybk  东财行业短名（Python 行上的 em_industry 就是这一列）
	ZtDays   int     // zttj.days N 天
	ZtCt     int     // zttj.ct   M 板
}

// ParseZTPool 解析 getTopicZTPool 的响应（纯函数：测试直接吃录下来的 JSON）。
//
// 与 Python 完全同构：`((data.get('data') or {}).get('pool')) or []`
// —— data 缺失、data 为 null、pool 为 null/空数组都算「空池」（返回 0 条、无错误）；
// 只有 JSON 本身坏了或 pool 元素不是对象才算错误。顺序保持东财回的顺序（sort=fbt:asc）。
func ParseZTPool(raw []byte) ([]PoolRow, error) {
	var top struct {
		Data struct {
			Pool []map[string]any `json:"pool"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("东财涨停池 JSON 解析失败：%w", err)
	}
	if len(top.Data.Pool) == 0 {
		return []PoolRow{}, nil
	}
	out := make([]PoolRow, 0, len(top.Data.Pool))
	for _, it := range top.Data.Pool {
		if it == nil {
			continue // Python 那边是 dict，异常元素进不来；这里防御性地跳过
		}
		zttj, _ := it["zttj"].(map[string]any)
		out = append(out, PoolRow{
			Code:     emStr(it["c"]),
			Mkt:      int(emNum(it["m"])),
			Name:     emStr(it["n"]),
			PriceFen: int(emNum(it["p"])),
			ChgPct:   emNum(it["zdp"]),
			Amount:   emNum(it["amount"]),
			FloatMv:  emNum(it["ltsz"]),
			TotalMv:  emNum(it["tshare"]),
			Turnover: emNum(it["hs"]),
			Lianban:  int(emNum(it["lbc"])),
			Fbt:      int(emNum(it["fbt"])),
			Lbt:      int(emNum(it["lbt"])),
			Fund:     emNum(it["fund"]),
			Zbc:      int(emNum(it["zbc"])),
			Industry: emStr(it["hybk"]),
			ZtDays:   int(emNum(zttj["days"])),
			ZtCt:     int(emNum(zttj["ct"])),
		})
	}
	return out, nil
}

// PoolFetcher 涨停池的抓取参数。零值可用：Base=push2ex、Timeout=6s、Tries=2
// （与 yesterday_pool 的 em_pool('ZT', d, timeout=6.0, tries=2) 一致）。
type PoolFetcher struct {
	Base    string        // 覆盖 URL 前缀（httptest 注入用）
	Timeout time.Duration // 单次请求超时（Python 的 timeout）
	Tries   int           // 总尝试次数（Python http_get 的 tries）
	Client  *http.Client
}

func (p *PoolFetcher) base() string {
	if p != nil && p.Base != "" {
		return p.Base
	}
	return poolBase
}

func (p *PoolFetcher) timeout() time.Duration {
	if p != nil && p.Timeout > 0 {
		return p.Timeout
	}
	return PoolTimeout
}

func (p *PoolFetcher) tries() int {
	if p != nil && p.Tries > 0 {
		return p.Tries
	}
	return PoolTries
}

func (p *PoolFetcher) client() *http.Client {
	if p != nil && p.Client != nil {
		return p.Client
	}
	return &http.Client{Timeout: p.timeout()}
}

// PoolURL 拼涨停池请求 URL（除了 Base 可换，其余与 Python 一字不差）。
func (p *PoolFetcher) PoolURL(date string) string {
	return p.PoolURLFor(poolAPIZT, date)
}

// PoolURLFor 按池种拼 URL：ZT=涨停池、ZB=炸板池（Python `em_pool(kind, …)` 的 kind）。
// 炸板池这一路 Python 也拉（`merge_pool` 里 ('ZT', zt), ('ZB', zb)），
// 它的 `hybk` 同样喂 `em_industry`（zt_monitor.py:1555-1577）—— 涨停票超过一页 300 只时，
// 多出来的那部分只有 ZB/别的池里有短名（2026-11-28 实测 476 行里 27 行只有 Python 有值）。
func (p *PoolFetcher) PoolURLFor(api, date string) string {
	if api == "" {
		api = poolAPIZT
	}
	return fmt.Sprintf("%s/%s?ut=%s&dpt=%s&Pageindex=0&pagesize=%d&sort=fbt:asc&date=%s",
		p.base(), api, ut, poolDPT, poolPageSize, date)
}

// ZTPool 抓某天的涨停池。所有尝试都失败才返回 error —— 对应 Python http_get 抛异常，
// yesterday_pool 那一路据此「计一次失败、把这天记成空池、连续 3 次进 900 秒熔断」。
func (p *PoolFetcher) ZTPool(date string) ([]PoolRow, error) { return p.fetch(poolAPIZT, date) }

// ZBPool 抓某天的炸板池（getTopicZBPool）。只为 em_industry 的短名服务；
// 拿不到就退回涨停池 + clist，判定链路一概不受影响。
func (p *PoolFetcher) ZBPool(date string) ([]PoolRow, error) { return p.fetch(poolAPIZB, date) }

// fetch 带 tries 重试的抓取（Python http_get 的退避：0.4*i 秒，Go 这边不加随机以便测试可预期）。
func (p *PoolFetcher) fetch(api, date string) ([]PoolRow, error) {
	u := p.PoolURLFor(api, date)
	var last error
	n := p.tries()
	for i := 1; i <= n; i++ {
		rows, err := p.getOnce(u)
		if err == nil {
			return rows, nil
		}
		last = err
		if i < n {
			time.Sleep(time.Duration(i) * 400 * time.Millisecond)
		}
	}
	return nil, last
}

// getOnce 一次请求 + 解析。gzip 由 net/http 透明处理（Python 那边手工 gzip.decompress）。
func (p *PoolFetcher) getOnce(u string) ([]PoolRow, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "*/*")
	resp, err := p.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return ParseZTPool(body)
}
