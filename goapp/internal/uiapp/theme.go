package uiapp

// theme.go —— present 的样式 token → MyGo 颜色，以及**整窗主题染成旧界面的深色**。
//
// 色值不自己调，全部抄 style.css:2-8（前端功能清单 §2.8）：换 UI 前后肉眼要分不出主次。
// present 只管「这格是什么语义」（class 里有 up/down/mono/dim、mark 里有 sealed/touch/fall/S1…、
// 整行 rk-sealed/rk-touch/rk-fall），**颜色归界面**：这张映射表就是 MyGo 口的实现，
// 与旧口 style.css 对齐，两边改色值要一起改，别单边漂移。

import (
	"math"
	"strconv"
	"strings"
	"sync"

	"dingpan/internal/present"

	"github.com/egoist/mygo/ui"
)

// hex 把 "#rrggbb" 变成 ui.Color（MyGo 没有公开的 hex 解析口，自己写一个，别猜 API）。
func hex(s string) ui.Color {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "#"), "0x"))
	if len(s) != 6 {
		return ui.RGB(0xD8, 0xDE, 0xE9) // 认不出来就退回正文色，绝不返回透明
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return ui.RGB(0xD8, 0xDE, 0xE9)
	}
	return ui.RGB(byte(v>>16), byte(v>>8), byte(v))
}

// 页面主色（style.css:2-8）
var (
	ColBG    = hex("#12151a") // --bg
	ColBG2   = hex("#171b22") // --bg2
	ColBG3   = hex("#1b1f26") // --bg3
	ColLine  = hex("#2b3240") // --line
	ColFG    = hex("#d8dee9") // --fg
	ColDim   = hex("#8b95a5") // --dim
	ColUp    = hex("#e0483f") // --up 涨/红
	ColDown  = hex("#1fa860") // --down 跌/绿
	ColAcc   = hex("#5aa9e6") // 强调蓝：页签选中、排序箭头、辨识度分数
	ColPromo = hex("#ffd166") // promoLbl
	ColNote  = hex("#9aa3ad") // promoNote / note
	ColWarn  = hex("#e5a13c") // 触板/警示（--s2）
	ColInfo  = hex("#4fc3f7") // 图表 MA10 / 一般信息线
)

// 图例色（style.css:46-48 的 `.k.*` 方块）。**不要**拿 badgeColors 顶替：
// 旧 CSS 里同一个「跌回」有两个色——文字 `.fall` 是 #c08a5a（style.css:102，badgeColors 用的是这个），
// 图例方块 `.k.fall` 是 #8a6f4a（:46）。抄错就是「图例和表里对不上」这种查半天的假 bug。
var (
	LegSealed = hex("#e0483f") // .k.sealed = var(--up)
	LegTouch  = hex("#e5a13c") // .k.touch
	LegFall   = hex("#8a6f4a") // .k.fall
	LegS1     = hex("#e0483f") // .k.s1 = var(--s1)
	LegS2     = hex("#e5a13c") // .k.s2
	LegS3     = hex("#3fb27f") // .k.s3
	LegS4     = hex("#7cc4e8") // .k.s4
	LegS9     = hex("#6b7280") // .k.s9
)

// 徽章配色（style.css:99-101，相位 S1…S9）
var badgeColors = map[string]string{
	"S1": "#e0483f", "S2": "#e5a13c", "S3": "#3fb27f",
	"S4": "#7cc4e8", "S9": "#6b7280", "S0": "#3a4250",
	"sealed": "#e0483f", "touch": "#e5a13c", "fall": "#c08a5a", "!": "#e5a13c",
}

// brand 是我们的深色主题，**进程内只造一次**（同一指针每帧交给 SetTheme）。
// 为什么必须每次现造一次、又必须**每帧**都调 SetTheme：
// MyGo 的 `Theme()` 返回的是「这一帧的主题」，每帧开头都被重置回跟随系统的外观
// （context.go:132 `c.theme = c.rt.defaultTheme()`；context.go:344「the theme of the frame」）。
// 只在第一帧染一次 = 从第二帧起又变回浅色 —— 真窗口截图就是这么骗过肉眼的（白底、字发暗）。
// 指针保持稳定还有第二个好处：MyGo 用 `c.theme == c.window` 比身份，每帧换一个新指针等于每帧全表重染。
var (
	brand     ui.Theme
	brandOnce sync.Once
)

// applyBrandTheme 把这一帧的主题染成旧界面的深色。**每帧调用**。
// 拿当前主题改字段而不是新建 Theme：MyGo 的节奏/字号/滚动条这些默认值不该被我们抹掉。
func applyBrandTheme(c *ui.Context) {
	brandOnce.Do(func() {
		t := *c.Theme()
		t.Dark = true
		t.Background = ColBG
		t.Surface = ColBG2
		t.SurfaceHover = ColBG3
		t.SurfacePressed = ColBG3
		t.Border = ColLine
		t.Text = ColFG
		t.TextMuted = ColDim
		t.Accent = ColAcc
		t.InactiveAccent = hex("#3a4250")
		t.Danger = ColUp
		t.Warning = ColWarn
		t.Success = ColDown
		t.Selection = hex("#2b4a63") // 选中行底色（style.css:89）
		t.Focus = ColAcc
		t.Inverse = ColBG3
		t.InverseText = ColFG
		brand = t
	})
	c.SetTheme(&brand)
}

// colorOfClass 单元格 class → 文字色。认不出的 token 一律退回主题正文色（**不许猜色**：
// 猜错就是「某些列莫名变色」这种查半天的病）。
func colorOfClass(class string, c *ui.Context) ui.Color {
	t := c.Theme()
	switch {
	case strings.Contains(class, "up"):
		return ColUp
	case strings.Contains(class, "down"):
		return ColDown
	case strings.Contains(class, "sealed"):
		return hex("#e0483f")
	case strings.Contains(class, "touch"):
		return ColWarn
	case strings.Contains(class, "fall"):
		return hex("#c08a5a")
	case strings.Contains(class, "dim"), strings.Contains(class, "muted"):
		return t.TextMuted
	case strings.Contains(class, "warn"):
		return ColWarn
	}
	return t.Text
}

// badgeOf 语义徽章底色（present 的 mark：sealed/touch/fall/S1…S6/"!"）。
// MyGo 没有「徽章」这种 widget，承接方式是「带底色的盒子包住文本」——
// 这就是架构评估里那条勉强项，代价按格计（只对 mark 非空的格生效，量级可控）。
func badgeOf(mark string, c *ui.Context) ui.Color {
	if v, ok := badgeColors[mark]; ok {
		return hex(v)
	}
	if strings.HasPrefix(mark, "S") { // 相位档位（S5…S8 不在 CSS 里，给中性色）
		return hex("#6b7280")
	}
	return ui.RGBA(0x8A, 0x90, 0x99, 0.18)
}

// heatOf 「今日%」那种**动态色块**的底色（2026-12-01 用户要求：涨红跌绿、深浅随幅度）。
//
// 连续变、不分档：0 → heatMinA 的不透明度，±heatFullPct 及以上 → heatMaxA。
//   - 下限不是好看：±0.05 这种微小值也得看得出方向，否则色块等于没有。
//   - 上限是为了别把数字压住（再深就该换字色了，而字色我们故意留正文色）。
//   - **非数（空、缺字段）给全透明**：没有数就不许有色块，那会被读成「持平」。
//   - 正好 0.00 给中性灰：站不出方向，就不站。
//
// 色值仍取 --up/--down（style.css:2-8），与「状态徽章」「涨幅」同色系，不另调一套。
//
// 认数走 present.Coerce 而不是 Num：这一列的值到界面上时**多半是带符号的字符串**
// （present.TrendRows 里 PySigned 过，"+0.50"），Num 只认数 → 一整列都会透明。
const (
	heatFullPct = 6.0 // 到这个幅度就涂满（概念指数日内 ±6% 已属极端）
	heatMinA    = 0.16
	heatMaxA    = 0.78
)

func heatOf(v any) ui.Color {
	// **没数一律透明**（A=0）。这一格印出来是 "-"（DefFmt：nil/缺字段/空串都到 "-"），
	// 所以取色也必须"没有"。两个 JS 遗留口径在这儿会骗人，都得挡掉：
	//   - present.Coerce(nil) = 0（Number(null)===0）→ 会画成"持平"；
	//   - present.Coerce("")  = 0（Number('')===0）  → 同上。
	if v == nil {
		return ui.Color{}
	}
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
		return ui.Color{}
	}
	n, ok := present.Coerce(v) // 缺失哨兵（present 的 undef）在这儿给 ok=false → 也透明
	if !ok {
		return ui.Color{}
	}
	base := ColUp
	switch {
	case n > 0:
	case n < 0:
		base = ColDown
	default:
		return ui.RGBA(0x8a, 0x90, 0x99, 0.12)
	}
	m := math.Abs(n)
	if m > heatFullPct {
		m = heatFullPct
	}
	a := float32(heatMinA + (heatMaxA-heatMinA)*(m/heatFullPct))
	return ui.RGBA(base.R, base.G, base.B, a)
}

// monoFont 数字/代码列用等宽，避免每拍刷新时列宽跳动（与旧口 .mono 同一动机：
// style.css:90 的 tabular-nums 在 MyGo 里对应 FontFeatures("tnum")，两者都上）。
const monoFont = "Consolas"

func isMono(class string) bool { return strings.Contains(class, "mono") }
