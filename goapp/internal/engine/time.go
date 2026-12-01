package engine

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// PriceEPS 价格比较容差（分级别）—— 对应 Python 的 PRICE_EPS。
const PriceEPS = 0.004

// 池/连板口径常量，与 zt_monitor.py 完全同名同值。
const (
	PoolCount  = 45  // POOL_COUNT：每只票取多少根日线（够 30 个交易日回看）
	PoolWindow = 30  // POOL_WINDOW：N天M板 最长回看交易日数
	PoolGap    = 4   // POOL_GAP：波段里允许连续几根非涨停日仍算同一段
	MinuteTTL  = 5.0 // MINUTE_TTL：盘中分时缓存有效期（秒）
	StMaxMove  = 0.055
	TickPage   = 1800 // 协议侧一页分笔数（与 tdx.TickPage 同值，这里只是文档化）
)

// ASharePrefix 对应 Python 的 A_SHARE_PREFIX。
var ASharePrefix = []string{"60", "68", "00", "30", "43", "83", "87", "92"}

// IsAShare 只要 A 股：沪 60/68、深 00/30、北交所 43/83/87/92。
func IsAShare(code string) bool {
	if len(code) < 2 {
		return false
	}
	for _, p := range ASharePrefix {
		if code[:2] == p {
			return true
		}
	}
	return false
}

// MarketOf 代码 → 通达信市场号（0=深 1=沪 2=北交所），对应 block_trend.market_of。
func MarketOf(code string) int {
	c := strings.TrimSpace(code)
	if c == "" {
		return 1
	}
	switch c[0] {
	case '0', '1', '2', '3':
		return 0
	}
	if len(c) >= 2 {
		switch c[:2] {
		case "43", "83", "87", "92":
			return 2
		}
	}
	return 1
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// NormHHMMSS 把各种时间写法统一成 HH:MM:SS（20261110161453 / 161453 / 1614 / 16:14 / 16:14:53）。
// 对应 zt_monitor.norm_hhmmss。取不到返回 '-'。
//
// 20261112 的坑：涨停列表里首封时间格式不统一（有的带秒、有的不带），CSV/GUI 里「有的带秒有的
// 不带」就是这里没兜住，所有输出一律走它补齐成 HH:MM:SS。
//
// 与 Python 的唯一已知差异：'16:14:xx' 这类「秒位不是数字」的串，Python 会抛 ValueError，
// Go 按 0 处理（引擎内部不会产生这种输入，故不作为对拍用例）。
func NormHHMMSS(v string) string {
	s := strings.TrimSpace(v)
	if s == "" || s == "-" {
		return "-"
	}
	if len(s) >= 14 && isDigits(s) {
		return s[8:10] + ":" + s[10:12] + ":" + s[12:14]
	}
	if len(s) == 6 && isDigits(s) {
		return s[0:2] + ":" + s[2:4] + ":" + s[4:6]
	}
	if len(s) == 4 && isDigits(s) {
		return s[0:2] + ":" + s[2:4] + ":00"
	}
	if strings.Contains(s, ":") {
		parts := strings.Split(s, ":")
		for len(parts) < 3 {
			parts = append(parts, "00")
		}
		if len(parts) >= 2 && isDigits(parts[0]) && isDigits(parts[1]) {
			h, _ := strconv.Atoi(parts[0])
			mi, _ := strconv.Atoi(parts[1])
			sec := 0
			if parts[2] != "" {
				sec, _ = strconv.Atoi(parts[2])
			}
			return fmt.Sprintf("%02d:%02d:%02d", h, mi, sec)
		}
	}
	return s
}

// HHMMToHMS 把 'HH:MM' / 'HHMM' / 'HH:MM:SS' 统一成 'HH:MM:00'（分钟级时刻）。
// 对应 zt_monitor._hhmm_to_hms；拿不到返回 ”（注意不是 '-'，调用方按空串判失败）。
func HHMMToHMS(t string) string {
	v := strings.ReplaceAll(t, ":", "")
	if len(v) > 4 {
		v = v[:4]
	}
	if len(v) >= 4 {
		return v[0:2] + ":" + v[2:4] + ":00"
	}
	return ""
}

// ClampSessionHMS 把时间夹到 09:15~15:00 之内（逗号/午休也夹）。
//
// 20261112 的坑：夜间/收盘后跑批时行情快照的 qtime 是「现在」（比如 22:13），
// 不夹就会写出「晚上 10 点封板」这种脏数据；午休（11:30~13:00）也要夹到 11:30:00。
func ClampSessionHMS(t string) string {
	s := NormHHMMSS(t)
	if s == "-" {
		return s
	}
	if s < "09:15:00" {
		return "09:15:00"
	}
	if s > "15:00:00" {
		return "15:00:00"
	}
	if s > "11:30:00" && s < "13:00:00" {
		return "11:30:00"
	}
	return s
}

// HHMM 把 'HH:MM' / 'HH:MM:SS' 变成「当日第几分钟」，对应 Monitor.hm2min。
func HHMM(s string) int {
	s = normCell(s)
	return atoiQuick(firstN(s, 2))*60 + atoiQuick(slice(s, 3, 5))
}

// HM 把时间字符串统一到 HH:MM（源里可能是 HH:MM 或 HH:MM:SS），对应 Monitor._hm。
func HM(s string) string {
	s = normCell(s)
	if len(s) >= 5 {
		return s[:5]
	}
	return s
}

// GridMinutes 连续竞价分钟栅格：09:30-11:30、13:00-15:00，共 242 个点。
func GridMinutes() []int {
	g := make([]int, 0, 242)
	for _, ab := range [2][2]int{{9*60 + 30, 11*60 + 30}, {13 * 60, 15 * 60}} {
		for m := ab[0]; m <= ab[1]; m++ {
			g = append(g, m)
		}
	}
	return g
}

// MarketPhase 交易时段标签，对应 zt_monitor.market_phase：
// weekend / pre / auction / open / break / closed_auction / after。
func MarketPhase(now time.Time) string {
	if now.Weekday() == time.Saturday || now.Weekday() == time.Sunday {
		return "weekend"
	}
	t := now.Format("1504")
	switch {
	case t < "0910":
		return "pre"
	case t < "0915":
		return "auction"
	case t <= "0925":
		return "auction"
	case t <= "1130":
		return "open"
	case t < "1300":
		return "break"
	case t <= "1505":
		if t >= "1457" {
			return "closed_auction"
		}
		return "open"
	}
	return "after"
}

// IsTradingTime 是 Python 侧没有、api 层要的便捷判定：
// 是否处在「有实时行情」的时段（集合竞价 / 连续竞价 / 收盘竞价），即 phase ∉
// {weekend, pre, break, after}。语义完全由 MarketPhase 推出来，不另立规矩。
func IsTradingTime(now time.Time) bool {
	switch MarketPhase(now) {
	case "weekend", "pre", "break", "after":
		return false
	}
	return true
}

// TempLabel 情绪温度 0~100 → 一行话，对应 zt_monitor.temp_label（分档文案逐字照搬）。
func TempLabel(v float64) string {
	if v < 20 {
		return "冰点（只做超跌修复）"
	}
	if v < 40 {
		return "退潮（轻仓/观望）"
	}
	if v < 60 {
		return "温和（可正常做修复）"
	}
	if v < 80 {
		return "亢奋（做龙头、控回撤）"
	}
	return "过热（只减不加）"
}

// ---------------- 小工具 ----------------

func firstN(s string, n int) string {
	if len(s) < n {
		return s
	}
	return s[:n]
}

func slice(s string, a, b int) string {
	if len(s) < a {
		return ""
	}
	if len(s) < b {
		return s[a:]
	}
	return s[a:b]
}

func atoiQuick(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			break
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

// normCell 把「可能是 nil」的单元格取成字符串：nil→""，其余原样。
// Python 行字典里的时间列全是字符串，这里只为兼容 nil 而存在。
func normCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int:
		return strconv.Itoa(x)
	}
	return fmt.Sprintf("%v", v)
}

// pyFloat 对应 Python 的 `or 0` / `float(x or 0)` 语义（空/0 都当 0）。
func pyFloat(v float64) float64 { return v }
