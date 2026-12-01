// tickprobe —— 现场问一句：7709 的 0x0fb5 在**盘中**到底给不给当天的逐笔？
//
// 起因（2026-12-01）：涨停列表「开板(逐笔)」整列都是 0。engine/monitor.go:1109 那条注释
// 说的是「盘中（含午休）0x0fb5 对『当天』返回 0 笔，要收盘后才给」——
// 如果这条成立，那个 0 就是「没数据」被当成了「今天一次没开板」，是假的；
// 如果不成立（是我们请求参数错了），那就是另一回事。
//
// 用法：go run -tags production ./debug/tickprobe [sh603306 sz002668 ...]
package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"dingpan/internal/tdx"
)

const (
	host  = "116.128.203.70"
	port  = 7709
	today = 20261201
	yday  = 20261130
)

func main() {
	codes := os.Args[1:]
	if len(codes) == 0 {
		codes = []string{"sh603306", "sz002668", "sz002281", "sh600758", "sz002943"}
	}
	c := tdx.NewClient(host, port, 6*time.Second)
	t0 := time.Now()
	if err := c.Connect(); err != nil {
		fmt.Printf("连不上 %s:%d：%v\n", host, port, err)
		os.Exit(1)
	}
	defer c.Close()
	fmt.Printf("已连 %s:%d（%v），现在 %s\n\n", host, port, time.Since(t0).Round(time.Millisecond), time.Now().Format("15:04:05"))

	for _, spec := range codes {
		mkt, code := splitSpec(spec)
		limit, prev := limitOf(c, mkt, code)
		fmt.Printf("=== %s（market=%d，昨收 %.2f → 涨停价 %.2f）===\n", code, mkt, prev, limit)
		for _, d := range []int{today, yday} {
			t1 := time.Now()
			tk, err := c.HistoryTicks(mkt, code, d, 0)
			fmt.Printf("  逐笔 %d：%4d 笔 err=%v（%v）", d, len(tk), err, time.Since(t1).Round(10*time.Millisecond))
			if len(tk) > 0 {
				fmt.Printf("  首=%s 末=%s", fmtTick(tk[0]), fmtTick(tk[len(tk)-1]))
			}
			fmt.Println()
		}
		mp, err := c.MinuteAt(mkt, code, today)
		fmt.Printf("  分时 %d：%d 个点 err=%v\n", today, len(mp), err)
		if limit > 0 && len(mp) > 0 {
			fmt.Printf("  按分时数开板：%s\n", opensFromMinutes(mp, limit))
		}
		fmt.Println()
	}
}

func splitSpec(s string) (int, string) {
	if len(s) > 2 {
		switch strings.ToLower(s[:2]) {
		case "sh":
			return 1, s[2:]
		case "sz":
			return 0, s[2:]
		case "bj":
			return 2, s[2:]
		}
	}
	return 0, s
}

func fmtTick(t tdx.Tick) string {
	return fmt.Sprintf("%s @%.2f x%d", t.Time, t.Price, t.Vol)
}

// limitOf 昨收 + 主板涨停价（+10%，四舍五入到分）。只为探针自己判断，不参与产品口径。
func limitOf(c *tdx.Client, mkt int, code string) (float64, float64) {
	bars, err := c.Bars(mkt, code, 9, 0, 12, nil) // 9 = 日K
	if err != nil || len(bars) < 2 {
		return 0, 0
	}
	prev := bars[len(bars)-1].C
	if barDay(bars[len(bars)-1]) == today {
		prev = bars[len(bars)-2].C
	}
	return round2(prev * 1.1), prev
}

func barDay(b tdx.Bar) int {
	n, _ := strconv.Atoi(strings.ReplaceAll(b.D, "-", ""))
	return n
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}

// opensFromMinutes 用 1 分钟分时数「开板次数」：从封住（≥涨停价）落到没封住（<涨停价）算一次。
func opensFromMinutes(mp []tdx.MinutePoint, limit float64) string {
	sealed := false
	opens := 0
	var ev []string
	for _, p := range mp {
		at := p.Price >= limit-0.005
		if sealed && !at {
			opens++
			ev = append(ev, fmt.Sprintf("开@%s(%.2f)", p.Time, p.Price))
		}
		if !sealed && at {
			ev = append(ev, fmt.Sprintf("封@%s(%.2f)", p.Time, p.Price))
		}
		sealed = at
	}
	last := mp[len(mp)-1]
	return fmt.Sprintf("%d 次，末点 %s=%.2f（%s）探针现在 %s；序列：%v",
		opens, last.Time, last.Price, yesno(sealed), time.Now().Format("15:04:05"), ev)
}

func yesno(b bool) string {
	if b {
		return "封着"
	}
	return "没封"
}
