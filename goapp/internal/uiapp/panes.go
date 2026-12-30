package uiapp

// panes.go —— 各页表格**上方那一行**（旧口 .panehead：index.html:58-61、110-111）。
//
// 为什么单独一个文件并且值得写：这行看着像装饰，其实缺了它界面就少一把钥匙——
// 整行按状态着色在 MyGo 口默认是**关**的（没有行级样式钩子，逐格套盒子实测 view +34%/heap +50%，
// 见 theme.go::rowTintOf），于是旧口靠「红底 + 图例」传达的状态分类，这边只剩红底。
// A/B 截图时这一点最显眼（旧口 241 只 + 封板/触板·跌回 三色块）。

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"dingpan/internal/present"
)

// legendItem 图例一小格：色块 + 标签（tooltip 抄旧口 index.html:59-61 的 title，一个字没改）。
type legendItem struct {
	col   s.Color
	label string
	tip   string
}

// legendLine 画「meta 句子 ………… 图例 [tail]」一行；图例靠右（旧口 `.panehead .legend{margin-left:auto}`）。
// meta 由调用方给：涨停页是「N 只」，相位页是「周期 20261130（20 个交易日）· 44 个概念」。
// tail 是跟在图例后面的那截纯文字（相位页的 `!=背离`，index.html:111 末尾的 `<b>!</b>=背离`）——
// 必须和图例同排：第一版把它写在 legendLine 外面，结果它掉到下一行，看着像另一句说明。
func legendLine(meta string, items []legendItem, tail string) {
	ui.Row().Style(s.Gap(10), s.Padding(4, 6), s.NoShrink(true)).Children(func() {
		ui.Text(meta).Style(s.TextColor(s.Palette.TextMuted), s.FontSize(12))
		ui.Row().Style(s.Grow(1)) // 占位：把后面的图例推到最右
		for _, it := range items {
			ui.Row().Style(s.Gap(4), s.NoShrink(true)).Children(func() {
				// **色块与标签都必须 Shrink(0)**：默认可以被挤，于是行一窄，9 DIP 的方块就被压成
				// 一两个 DIP（headless 像素测试实测过：三个图例里中间那个只剩 13 个像素）。
				// 图例被挤 = 读不懂红底，比少一行文字更糟。

				box := ui.Box().Style(s.Width(9), s.Height(9), s.Radius(2), s.NoShrink(true), s.Background(it.col))
				txt := ui.Text(it.label).Style(s.TextColor(s.Palette.TextMuted), s.FontSize(12), s.SingleLine(true), s.NoShrink(true))
				if it.tip != "" {
					// 旧口把判据写在 title 里（「现价=涨停价且卖一无量」这类），
					// 现场要能问到，否则三色块就是三个猜谜。
					box.Tooltip(it.tip)
					txt.Tooltip(it.tip)
				}
			})
		}
		if tail != "" {
			ui.Text(tail).Style(s.TextColor(s.Palette.Text), s.FontSize(12), s.SingleLine(true), s.NoShrink(true))
		}
	})
}

// rowLegend 涨停列表页头：「N 只」+ 封板/触板·炸板/跌回。
// N 用**渲染出来的行数**（与状态条那个「行 N」同口径，见 uiRuntime.presentBits 的注释），
// 三色取自 style.css:46（注意 `.k.fall` 是 #8a6f4a，与文字色的 #c08a5a 不是一个值）。
func (u *uiRuntime) rowLegend() {
	legendLine(fmt.Sprintf("%d 只", u.m.grid.Visible()), []legendItem{
		{LegSealed, "封板", "现价=涨停价且卖一无量"},
		{LegTouch, "触板/炸板", "现价仍在涨停价上、但卖一有量：曾封过=炸板，从未封住=触板"},
		{LegFall, "跌回", "现价跌破涨停价：曾封过=跌回，从未封住=触板回落"},
	}, "")
}

// phaseMetaText 相位页头那句（抽成纯函数是为了能测：见 panes_test.go）。
// **没有快照时写「周期：未刷新」**——这不是凑字数，是旧口 index.html:110 里 phaseMeta 的初始文案；
// 有快照之后的句子形状抄 app.js:659（「周期 YYYYMMDD（N 个交易日）· M 个概念」）。
// M **用模型行数**（旧口那里就是 c.rows.length），与状态条那个「相位 N」
// （present.FootRight 的口径）各自算各自的，别顺手统一掉。
func phaseMetaText(m *Model) string {
	if m.cycle == nil {
		return "周期：未刷新"
	}
	date, days := present.Str(m.cycle["date"]), intOf(m.cycle["days"])
	return fmt.Sprintf("周期 %s（%d 个交易日）· %d 个概念", orDash(date), days, m.phaseGrid.Count())
}

// phaseLegend 周期相位页头：meta 句子 + S1/S2/S3/S4/S9 色块 + 「!=背离」。
func (u *uiRuntime) phaseLegend() {
	legendLine(phaseMetaText(u.m), []legendItem{
		{LegS1, "S1 一致", ""},
		{LegS2, "S2 分歧", ""},
		{LegS3, "S3 承接修复", ""},
		{LegS4, "S4 二阶段", ""},
		{LegS9, "S9 退潮", ""},
	}, "!=背离")
}
