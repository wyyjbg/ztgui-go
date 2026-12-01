// stprobe —— 现场问一句：名字里带 ST 的票，7709 给的**价格数据**支持哪一档涨跌幅？
//
// 起因（2026-12-01）：涨停列表里若干 *ST 股「既无首封又无末封」。
// 状态 dump 显示它们的 涨停价 全是 昨收×1.05（`DeriveLimits` 按名字里的 ST 取 5% 档），
// 可其中几只 现价 = 昨收×1.10、涨幅 10.15% —— 名字与价格**互相矛盾**。
// 这个探针就把两边的证据都摊开：昨收/现价（0x053e）、日K 里单日幅度（0x052d）、
// 当日分时的最高最低（0x0fb4），然后按 5% 与 10% 两档各数一遍「有没有封住」。
//
// 用法：go run -tags production ./debug/stprobe [sh603378 sz002542 ...]
package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"dingpan/internal/tdx"
)

const (
	host  = "116.128.203.70"
	port  = 7709
	today = 20261201
)

func main() {
	codes := os.Args[1:]
	if len(codes) == 0 {
		codes = []string{"sh603378", "sz002542", "sh603398", "sh600340", "sh600759", "sh603272", "sz000610", "sz002856", "sz300010", "sh688066"}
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
		fmt.Printf("=== %s（market=%d）===\n", code, mkt)

		q, err := c.QuoteOne(mkt, code)
		if err != nil || q == nil {
			fmt.Printf("  五档 0x053e 失败：%v\n", err)
		} else {
			fmt.Printf("  五档：现价 %.2f 昨收 %.2f 开 %.2f 高 %.2f 低 %.2f  涨幅 %+.2f%%\n",
				q.Price, q.LastClose, q.Open, q.High, q.Low, (q.Price/q.LastClose-1)*100)
		}

		bars, err := c.Bars(mkt, code, 9, 0, 130, nil)
		if err != nil || len(bars) < 3 {
			fmt.Printf("  日K 0x052d 失败：%v（%d 根）\n", err, len(bars))
		} else {
			var maxUp, maxDn float64
			n55, n95 := 0, 0
			// 越出 5% 档的根数按**当日最高/最低**算（收盘价会漏掉「冲高 11% 又回落」那种）
			nOut5 := 0
			for i := 1; i < len(bars); i++ {
				p := bars[i-1].C
				if p <= 0 {
					continue
				}
				up := (bars[i].H/p - 1) * 100
				dn := (bars[i].L/p - 1) * 100
				if c2 := (bars[i].C/p - 1) * 100; c2 > maxUp {
					maxUp = c2
				}
				if c2 := (bars[i].C/p - 1) * 100; c2 < maxDn {
					maxDn = c2
				}
				if up > 5.5 {
					n55++
				}
				if up > 9.5 {
					n95++
				}
				if up > 5.6 || dn < -5.6 {
					nOut5++
				}
			}
			fmt.Printf("  日K %d 根：最大涨 %+.2f%% 最大跌 %+.2f%%；冲高>5.5%% 的 %d 根、>9.5%% 的 %d 根；**越出±5.6%% 的 %d 根**\n",
				len(bars), maxUp, maxDn, n55, n95, nOut5)
			for i := len(bars) - 3; i < len(bars); i++ {
				chg := 0.0
				if i > 0 && bars[i-1].C > 0 {
					chg = (bars[i].C/bars[i-1].C - 1) * 100
				}
				fmt.Printf("    %s C=%.2f 高=%.2f %+.2f%%\n", bars[i].D, bars[i].C, bars[i].H, chg)
			}
		}

		prev := 0.0
		if q != nil {
			prev = q.LastClose
		}
		if prev <= 0 && len(bars) >= 2 {
			prev = bars[len(bars)-2].C
		}
		mp, err := c.MinuteAt(mkt, code, today)
		if err != nil || len(mp) == 0 {
			fmt.Printf("  分时 %d：%d 个点 err=%v\n", today, len(mp), err)
			fmt.Println()
			continue
		}
		hi, lo := mp[0].Price, mp[0].Price
		hiAt := mp[0].Time
		for _, p := range mp {
			if p.Price > hi {
				hi, hiAt = p.Price, p.Time
			}
			if p.Price < lo {
				lo = p.Price
			}
		}
		fmt.Printf("  分时 %d：%d 个点，最高 %.2f（%s）最低 %.2f 末点 %.2f\n", today, len(mp), hi, hiAt, lo, mp[len(mp)-1].Price)
		for _, r := range []float64{1.05, 1.10, 1.20} {
			lim := round2(prev * r)
			segs := segsOf(mp, lim)
			fmt.Printf("    按 %+.0f%% 档（昨收 %.2f → 涨停 %.2f）：%s\n", (r-1)*100, prev, lim, describe(segs, mp[len(mp)-1].Price >= lim-0.005))
		}
		fmt.Println()
	}
}

// segsOf 按「价 ≥ 涨停价」数封住的段（与 engine.minuteBoardOf 同一读法，只为探针自证）。
func segsOf(mp []tdx.MinutePoint, limit float64) [][2]string {
	var out [][2]string
	var cur [2]string
	on := false
	for _, p := range mp {
		at := p.Price >= limit-0.005
		if at && !on {
			cur = [2]string{p.Time, p.Time}
			on = true
		}
		if at && on {
			cur[1] = p.Time
		}
		if !at && on {
			out = append(out, cur)
			on = false
		}
	}
	if on {
		out = append(out, cur)
	}
	return out
}

func describe(segs [][2]string, sealedNow bool) string {
	if len(segs) == 0 {
		return "一次没封住"
	}
	parts := make([]string, 0, len(segs))
	for _, s := range segs {
		parts = append(parts, s[0]+"-"+s[1])
	}
	now := "现在没封"
	if sealedNow {
		now = "现在封着"
	}
	return fmt.Sprintf("%d 段：%s（%s）", len(segs), strings.Join(parts, " "), now)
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

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}
