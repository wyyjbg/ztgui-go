// Command gencharts 造两份**带图表数据**的分时夹具，只为一件事：
// 在真窗口里把分时那两条轴画出来看（截图取证），而不是只在 headless 测试里数像素。
//
// 用法（在 goapp 目录下）：
//
//	go run ./debug/gencharts -in debug\fixture_rows_241.json -out debug\fixture_minute_bal.json -shape bal
//	go run ./debug/gencharts -in debug\fixture_rows_241.json -out debug\fixture_minute_lup.json -shape lup
//
// -shape bal：先跌 4% 再拉 5.6%（上下都有内容，看「以昨收为零轴、上下均衡」正常时长什么样）。
// -shape lup：早盘回落一下然后**一字拉板封死**（+10%）——这是「均衡」的代价的样子：
//
//	线贴在上方、下半屏空。回滚口(Wails)自 2026-11-28 起对这种票改用上下不对称（charts.js:501-522），
//	MyGo 口按这次「上下区间均衡」的要求仍是对称。两份图放一起，这个取舍一眼能比。
//
// 夹具的 `charts` 段会被 FixtureSource 原样给出（api/fixture_source.go:216-235），
// 于是界面走的是**同一条取数与画图路径**，不是给截图专门做的假货。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"strings"
)

// seg 分段线性：在 [a,b] 上从 pa 走到 pb；超出范围就停在端点值。
func seg(pts [][2]float64, i int) float64 {
	for k := 0; k+1 < len(pts); k++ {
		a, b := pts[k], pts[k+1]
		if float64(i) <= b[0] {
			if float64(i) < a[0] {
				return a[1]
			}
			if b[0] == a[0] {
				return b[1]
			}
			t := (float64(i) - a[0]) / (b[0] - a[0])
			return a[1] + (b[1]-a[1])*t
		}
	}
	return pts[len(pts)-1][1]
}

// sessLabel 连续竞价第 i 分钟的时间戳（午休没有点）：照 tdx.MinLabel，commands.go:533-542。
func sessLabel(i int) string {
	m := 9*60 + 30 + i
	if i >= 120 {
		m = 13*60 + (i - 120)
	}
	return fmt.Sprintf("%02d:%02d", m/60, m%60)
}

func main() {
	in := flag.String("in", "debug/fixture_rows_241.json", "行夹具（--dump-rows 那种）")
	out := flag.String("out", "", "写出的新夹具")
	shape := flag.String("shape", "bal", "bal=先跌后拉（上下都有内容）| lup=回落一下然后封死涨停")
	prevFlag := flag.Float64("prev", 0, "昨收；0=用第一行的 prev_close")
	flag.Parse()
	if *out == "" {
		fmt.Fprintln(os.Stderr, "要 -out")
		os.Exit(2)
	}

	raw, err := os.ReadFile(*in)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读行夹具失败:", err)
		os.Exit(1)
	}
	var src struct {
		Rows   []map[string]any `json:"rows"`
		Status map[string]any   `json:"status"`
	}
	if err := json.Unmarshal(raw, &src); err != nil {
		fmt.Fprintln(os.Stderr, "解行夹具失败:", err)
		os.Exit(1)
	}
	if len(src.Rows) == 0 {
		fmt.Fprintln(os.Stderr, "行夹具里没有行")
		os.Exit(1)
	}
	rows := src.Rows
	if len(rows) > 5 {
		rows = rows[:5] // 截图只要几行，表别太长，侧栏才看得清
	}
	prev := *prevFlag
	if prev == 0 {
		if v, ok := rows[0]["prev_close"].(float64); ok && v > 0 {
			prev = v
		} else {
			prev = 10
		}
	}

	var anchors [][2]float64
	switch *shape {
	case "bal":
		anchors = [][2]float64{{0, prev}, {24, prev * 0.96}, {24, prev * 0.96}, {150, prev * 1.056}, {150, prev * 1.056}, {239, prev * 1.035}}
	case "lup":
		// 回落到 -1.1%，然后一路拉到涨停（+10%）并封死到收盘。
		limit := math.Round(prev*1.1*100) / 100
		anchors = [][2]float64{{0, prev}, {20, prev * 0.989}, {20, prev * 0.989}, {90, limit}, {90, limit}, {239, limit}}
	default:
		fmt.Fprintln(os.Stderr, "-shape 只认 bal|lup")
		os.Exit(2)
	}

	var b strings.Builder
	b.WriteString(`{"prev":`)
	fmt.Fprintf(&b, "%g", prev)
	b.WriteString(`,"date":20261130,"src":"夹具","points":[`)
	hi, lo := math.Inf(-1), math.Inf(1)
	for i := 0; i < 240; i++ {
		p := math.Round(seg(anchors, i)*100) / 100
		hi, lo = math.Max(hi, p), math.Min(lo, p)
		v := 200 + (i*37)%600
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"t":%q,"p":%.2f,"v":%d}`, sessLabel(i), p, v)
	}
	b.WriteString("]}")
	minuteJSON := b.String()

	var k strings.Builder
	k.WriteString(`{"date":20261130,"src":"夹具","bars":[`)
	c := prev * 0.88
	for i := 0; i < 30; i++ {
		o := c
		c = c + prev*0.004 + float64((i*13)%9)/100.0*0.6
		h := math.Max(o, c) + prev*0.006
		l := math.Min(o, c) - prev*0.005
		v := 120000 + i*3000
		if i > 0 {
			k.WriteByte(',')
		}
		fmt.Fprintf(&k, `{"d":%d,"o":%.2f,"h":%.2f,"l":%.2f,"c":%.2f,"v":%d,"a":%.0f}`, 20261001+i, o, h, l, c, v, float64(v)*c)
	}
	k.WriteString("]}")
	dayJSON := k.String()

	rowsJSON, err := json.Marshal(rows)
	if err != nil {
		fmt.Fprintln(os.Stderr, "编行失败:", err)
		os.Exit(1)
	}
	doc := fmt.Sprintf(`{"rows":%s,"charts":{"minute":%s,"day":%s}}`, rowsJSON, minuteJSON, dayJSON)
	if err := os.WriteFile(*out, []byte(doc), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "写失败:", err)
		os.Exit(1)
	}
	fmt.Printf("%s：%d 行 · 分时 240 点（高 %.2f / 低 %.2f，昨收 %.2f → 上下各 %.2f%%）· 日K 30 根\n",
		*out, len(rows), hi, lo, prev, (hi-prev)/prev*100)
}
