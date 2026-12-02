package api

// present_wire_test.go —— P2b 绑定的口径用例 + 与前端兜底副本对拍的夹具生成。
//
// 两件事：
//  1. 钉住绑定自己的输出（单元格文本/类名、PromoText、TrendView、EventRows 的 __k、
//     StatusBits 的 pre/bold/post、SideInfo、IdentCards、PlaceholderRows、ViewColumns）；
//  2. TestPresentWireFixture 把「同一批桩数据的输入 + 绑定的输出」写成 debug/p2b_wire.json，
//     tools_test/present_parity.mjs 读它，把这批**一模一样的输入**喂给 app.js 里的 JS 兜底副本，
//     逐字符串对比两边。这样「Go 是唯一口径」这件事就有可跑的证据，而不是靠人眼读代码。
//
// 桩数据抄 tools_test/frontend_check.mjs:477-570（STUB_PROMO / STUB_CURVE / TREND_ROWS / HOT_*），
// 加上 API.md §1 的字段名。改这里必须同时改那边（parity 脚本会红）。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dingpan/internal/present"
)

// timeOf 今天 hh:mm:ss 的毫秒时间戳（状态条上「周期 … @时刻」用的是**前端本地时刻**，
// 绑定拿到的也是毫秒，所以夹具按「今天」生成，两边各按自己的本地时区格式化——同一台机器，结果一致）。
func timeOf(t *testing.T, hh, mm, ss int) int64 {
	t.Helper()
	y, mo, d := time.Now().In(time.Local).Date()
	return time.Date(y, mo, d, hh, mm, ss, 0, time.Local).UnixMilli()
}

func wireApp() *App { return &App{} } // 绑定只读入参，不碰 a.src / 引擎

// ---------- 桩数据（与前端自检同源） ----------

func fixtureRow() []map[string]any {
	return []map[string]any{
		{
			"code": "002613", "name": "国星光电", "status": "touch", "open_times": 2,
			"first_seal": "09:31:00", "last_seal": "14:25:00", "tick_opens": 3, "_opens_src": "tick",
			"board_type": "2板", "lianban": 2, "n_day_n_board": "3天2板",
			"price": 12.345, "chg_pct": -1.5, "seal_amount": 0.0,
			"seal_pct_floatmv": 3.14159, "turnover_pct": 12345.0, "float_mv": 3.2e8,
			"concept_hot": "算力（12家）", "concept_blocks_full": "算力、CPO、数据中心",
			"style_blocks": "次新股、举牌", "style_blocks_full": "次新股、举牌、转债",
			"limit_up": 12.58, "prev_close": 11.44, "tick_first_seal": "09:31:00",
			"seal_minutes": 118, "first_seal_src": "poll", "concept_blocks": "算力、CPO",
		},
		{
			"code": "002614", "name": "奥佳华", "status": "touch", "open_times": 0,
			"first_seal": "-", "last_seal": "-", "tick_opens": 0, "lianban": "",
			"price": 8.0, "chg_pct": 10.0, "seal_amount": 1234567.0, "float_mv": 9999.0,
			"concept_hot": "", "concept_blocks_full": "", "style_blocks": "-",
		},
		{
			"code": "600000", "name": "浦发银行", "status": "sealed", "open_times": 1,
			"first_seal": "09:25:00", "last_seal": "14:56:00", "tick_opens": 0,
			"price": 7.1, "chg_pct": 0.0, "seal_amount": 1e8, "float_mv": 2.1e10,
			"board_type": "首板", "lianban": 1,
		},
		{
			"code": "300001", "name": "跌回的", "status": "fall", "open_times": 4,
			"first_seal": "10:02:00", "price": 5.0, "chg_pct": nil, // 显式 null：界面上是 0 口径
			"tick_opens":     12345, // Sem=opens：非负走 defFmt → 千分位（负数才是「没数过」→ `-`）
			"open_times_src": "minute",
		},
	}
}

func fixturePhase() []map[string]any {
	return []map[string]any{
		{
			"concept": "算力", "index": "880553", "phase": "S2", "strength": 82.6,
			"days_in_phase": 2, "zt_n": 7, "lb_max": 2, "up_ratio": 33.3, "zt_density": 14.58,
			"divergent": true, "chg": 3.5, "chg5": -1.25, "dd5": -4.2, "vol_ratio": 1.1,
			"broken": 66.7, "qscore": 61.0, "leader_name": "欧菲光", "members": 48,
			"reason": "宽度收窄", "qtext": "涨停 7 家",
		},
		{
			"concept": "短剧游戏", "index": "880951", "phase": "S3", "strength": nil,
			"days_in_phase": 1, "zt_n": 3, "divergent": false, "chg": -6.0,
			"reason": "", "qtext": "", "members": 20, "up_ratio": 1e4,
		},
	}
}

func fixtureHot() []map[string]any {
	names := []string{"新能源车", "短剧游戏", "AI应用"}
	out := make([]map[string]any, 0, len(names))
	for i, n := range names {
		var codes any = "中马传动(5257万) 东方中科(4726万)"
		if i == 2 {
			codes = nil // 空值：hot 的 codes 列显示空串，不是 '-'
		}
		out = append(out, map[string]any{"name": n, "cnt": 25 - i, "codes": codes})
	}
	return out
}

func trendBars(n int, base, step float64) []map[string]any {
	bars := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		c := base + step*float64(i)
		bars = append(bars, map[string]any{
			"d": 20260901 + i, "o": c - 1, "h": c + 2, "l": c - 3, "c": c,
			"v": 1000 + i, "a": 1e6 + i, "up": 100 + i, "down": 900 - i, "net": 1,
		})
	}
	return bars
}

func fixtureTrend() []map[string]any {
	return []map[string]any{
		{
			"name": "新能源车", "cnt": 25, "label": "通达信 880951（7709 在线K线）", "src": "通达信7709",
			"via": "7709", "code": "880951", "how": "gn", "range": "[20260901, 20261020]",
			"live": 50, "note": "", "bars": trendBars(50, 1000, 1),
			"s": map[string]any{
				"n": 50, "last": 1049, "today": 1.111, "up_today": 108, "down_today": 974,
				"breadth20": 9.87, "chg5": 0.0, "chg20": -3.25, "chg60": nil, "chg": 12.5,
				"hi": 1051, "lo": 997, "from_hi": -8.05, "from_lo": 5.2, "ma5": 1044.0,
				"ma20": 1030.5, "above_ma20": true, "up_run": 3, "down_run": 0, "new_hi": false,
				"range": "2026-09-01~2026-10-20",
			},
		},
		{
			"name": "短剧游戏", "cnt": 24, "label": "通达信 880553（本机日线+7709在线补）", "src": "通达信+7709",
			"via": "vipdoc+fill", "code": "880553", "how": "gn", "range": "[20260901, 20261018]",
			"live": 2, "note": "最近 2 根由 7709 分笔在线补出（OHLC 已核对，量额未取）",
			"bars": trendBars(50, 800, -1),
			"s": map[string]any{
				"n": 50, "last": 751, "today": -0.5, "up_today": 40, "down_today": 30,
				"breadth20": 57.1, "chg5": 1.0, "chg20": -2.0, "chg": -6.0, "from_hi": -7.28,
				"above_ma20": false, "range": "2026-09-01~2026-10-18",
			},
		},
		{
			"name": "AI应用", "cnt": 23, "label": "东财 BK1000 人工智能", "src": "东财", "via": "em",
			"code": "BK1000", "how": "stem", "range": "[20260901, 20261020]", "live": 0, "note": "",
			"bars": trendBars(50, 500, 2),
			"s": map[string]any{
				"n": 50, "last": 598, "today": 0.2, "up_today": nil, "down_today": nil,
				"breadth20": nil, "chg5": 1.0, "chg20": 2.0, "chg": 20.0, "from_hi": -0.33,
				"above_ma20": nil, "range": "2026-09-01~2026-10-20",
			},
		},
	}
}

func fixtureEvents() []map[string]any {
	return []map[string]any{
		{"time": "09:31:00", "code": "002613", "name": "国星光电", "event": "封板", "price": 12.58, "seal_amount": 5.2e7, "note": "首封"},
		{"time": "09:31:00", "code": "002613", "name": "国星光电", "event": "封板", "price": 12.58, "seal_amount": 5.2e7, "note": "同一秒同事件的第二条（__k 必须带下标）"},
		{"time": "10:02:00", "code": "300001", "name": "跌回的", "event": "开板", "price": nil, "seal_amount": nil, "note": ""},
	}
}

func fixtureIdentity() map[string]any {
	return map[string]any{
		"算力": map[string]any{
			"leader2": []any{
				map[string]any{"code": "002613", "name": "国星光电", "score": 8.5, "dims": []any{"连续两日 rank-1", "封单居前"}},
				map[string]any{"code": "000001", "name": "无分数", "dims": []any{"新卡位"}},
			},
			"newlead": []any{},
		},
		"短剧游戏": map[string]any{
			"leader2": []any{},
			"newlead": []any{map[string]any{"code": "002131", "name": "欧菲光", "text": "带 text 的", "score": nil}},
		},
	}
}

func fixturePromo() map[string]any {
	return map[string]any{
		"prev_date": "20261112", "y_total": 37,
		"lines":  []any{"1进2 4/26=15.4%", "2进3 2/5=40.0%", "3进4 0/2=0.0%"},
		"groups": map[string]any{"1": map[string]any{"total": 26, "ok": 4, "fails": []any{[]any{"甲", 0}}}, "2": map[string]any{"total": 5, "ok": 2, "fails": []any{}}, "3": map[string]any{"total": 2, "ok": 0, "fails": []any{}}},
		"ok":     7, "total": 37, "rate": 100.0 * 7 / 37, "ladder_now": 7,
		"orphans": []any{[]any{"600000", "某股份", 3}}, "tier_of": map[string]any{"002593": 2}, "src": "7709日线",
	}
}

func fixtureCurve() []map[string]any {
	var mins []int
	for m := 9*60 + 30; m <= 11*60+30; m++ {
		mins = append(mins, m)
	}
	for m := 13 * 60; m <= 15*60; m++ {
		mins = append(mins, m)
	}
	pts := make([]map[string]any, 0, len(mins))
	for i, m := range mins {
		zt := float64(20)
		switch {
		case i < 3:
			zt = 0
		case i == 120:
			zt = 26
		}
		ok := float64(7)
		switch {
		case i < 60:
			ok = 9
		case i == 60:
			ok = 12
		case i < 120:
			ok = 10
		}
		pts = append(pts, map[string]any{
			"t": fmt.Sprintf("%02d:%02d", m/60, m%60), "zt": zt, "ok": ok,
			"tiers": map[string]any{"1": ok - 2, "2": minOf(ok, 2), "3": 0},
		})
	}
	return pts
}

func minOf(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func fixtureStatus() map[string]any {
	return map[string]any{"site": "116.128.203.70:7709", "date": 20261113, "round": 12,
		"scan_ms": 980, "tracked": 38, "phase": "盘中", "err": "EM 超时"}
}

func fixtureMovers() []map[string]any {
	return []map[string]any{
		{"code": "000001", "name": "占位甲", "price": 10.0, "chg_pct": 6.5, "prev_close": 9.4, "limit_up": 10.34, "obs_time": "15:00:03"},
		{"code": "600002", "name": "占位乙", "price": nil, "chg_pct": 5.1, "prev_close": nil, "limit_up": nil, "obs_time": ""},
	}
}

// ---------- 绑定用例 ----------

func TestViewCellsRowTextAndClass(t *testing.T) {
	out := wireApp().ViewCells(viewTableRow, fixtureRow())
	if len(out) != len(fixtureRow()) {
		t.Fatalf("必须与入参 1:1，得 %d 行", len(out))
	}
	// 列顺序 = ViewColumns('row') 的顺序
	cols := wireApp().ViewColumns(viewTableRow)
	cells, _ := out[0]["cells"].([]map[string]any)
	if len(cells) != len(cols) {
		t.Fatalf("单元格数 %d 与列数 %d 不符", len(cells), len(cols))
	}
	byKey := map[string]map[string]any{}
	for i, c := range cols {
		byKey[c["key"].(string)] = cells[i]
	}
	// 状态列：文案（炸板）+ 徽章（mark）
	if got := byKey["status"]; got["text"] != "炸板" || got["mark"] != "touch" {
		t.Errorf("status 单元格 = %v", got)
	}
	// 现价：文本 + 「列类+值类」合并后的 class（着色看涨幅，不是现价）
	if got := byKey["price"]; got["text"] != "12.35" || got["class"] != "num down" {
		t.Errorf("price 单元格 = %v", got)
	}
	if got := byKey["chg_pct"]; got["text"] != "-1.50%" || got["class"] != "num down" {
		t.Errorf("chg_pct 单元格 = %v", got)
	}
	if got := byKey["seal_amount"]; got["text"] != "0" {
		t.Errorf("封单 0 应显示 0，得 %v", got["text"])
	}
	if got := byKey["float_mv"]; got["text"] != "3.20亿" {
		t.Errorf("float_mv = %v", got["text"])
	}
	if got := byKey["turnover_pct"]; got["text"] != "12345.00" {
		t.Errorf("换手%% 走 f2（**不**千分位），得 %v", got["text"])
	}
	if got := byKey["seal_pct_floatmv"]; got["text"] != "3.14" {
		t.Errorf("f2 列 = %v", got["text"])
	}
	if got := byKey["concept_hot"]; got["title"] != "算力、CPO、数据中心" || got["class"] != "wrap" {
		t.Errorf("最热概念列 = %v", got)
	}
	if got := byKey["style_blocks"]; got["text"] != "次新股、举牌" || got["title"] != "次新股、举牌、转债" {
		t.Errorf("风格列 = %v", got)
	}
	if got := byKey["lianban"]; got["text"] != "2" {
		t.Errorf("连板 = %v", got["text"])
	}
	if out[0]["row_class"] != "rk-touch" {
		t.Errorf("整行 class = %v", out[0]["row_class"])
	}
	if si, _ := out[0]["side_info"].(string); !strings.HasPrefix(si, "涨停价 ") {
		t.Errorf("side_info 应是个股详情句，得 %q", si)
	}
	// 第 2 行：从未封住的 touch → 触板；lianban 是空串 → defFmt 给 '-'
	cells2, _ := out[1]["cells"].([]map[string]any)
	b2 := map[string]map[string]any{}
	for i, c := range cols {
		b2[c["key"].(string)] = cells2[i]
	}
	if b2["status"]["text"] != "触板" || b2["lianban"]["text"] != "-" {
		t.Errorf("002614 那行 = status %v / lianban %v", b2["status"], b2["lianban"])
	}
	if b2["concept_hot"]["text"] != "-" || b2["concept_hot"]["title"] != "" {
		t.Errorf("空概念列应是 '-' 且无 title：%v", b2["concept_hot"])
	}
	// 第 3 行：sealed + 1e8 封单 + 2.1e10 市值
	cells3, _ := out[2]["cells"].([]map[string]any)
	b3 := map[string]map[string]any{}
	for i, c := range cols {
		b3[c["key"].(string)] = cells3[i]
	}
	if b3["status"]["text"] != "封板" || b3["seal_amount"]["text"] != "1.00亿" || b3["float_mv"]["text"] != "210.00亿" {
		t.Errorf("600000 那行 = %v / %v / %v", b3["status"], b3["seal_amount"], b3["float_mv"])
	}
	if out[2]["row_class"] != "rk-sealed" {
		t.Errorf("row_class = %v", out[2]["row_class"])
	}
	// 第 4 行：chg_pct 显式 null → 0 口径（与 JS 的 Number(null)=0 一致），现价不着色
	cells4, _ := out[3]["cells"].([]map[string]any)
	b4 := map[string]map[string]any{}
	for i, c := range cols {
		b4[c["key"].(string)] = cells4[i]
	}
	if b4["chg_pct"]["text"] != "-" || b4["chg_pct"]["class"] != "num" {
		t.Errorf("chg_pct=null → %v", b4["chg_pct"])
	}
	if b4["price"]["text"] != "5.00" || b4["price"]["class"] != "num" {
		t.Errorf("price = %v", b4["price"])
	}
	if b4["tick_opens"]["text"] != "12,345" {
		t.Errorf("无 Sem 的数字列走 defFmt → 千分位，得 %v", b4["tick_opens"]["text"])
	}
	if out[3]["row_class"] != "rk-fall" {
		t.Errorf("row_class = %v", out[3]["row_class"])
	}
}

func TestViewCellsOtherTables(t *testing.T) {
	// 相位表：语义列（badge / 背离 / 强度 / pct 不带着色）
	ph := wireApp().ViewCells(viewTablePhase, fixturePhase())
	cols := wireApp().ViewColumns(viewTablePhase)
	c0 := ph[0]["cells"].([]map[string]any)
	byKey := map[string]map[string]any{}
	for i, c := range cols {
		byKey[c["key"].(string)] = c0[i]
	}
	if byKey["phase"]["mark"] != "S2" || byKey["phase"]["text"] != "S2" {
		t.Errorf("相位列应带 badge：%v", byKey["phase"])
	}
	if byKey["strength"]["text"] != "83" {
		t.Errorf("strength = %v", byKey["strength"]["text"])
	}
	if byKey["divergent"]["mark"] != "!" || byKey["divergent"]["empty"] == true {
		t.Errorf("divergent = %v", byKey["divergent"])
	}
	if byKey["chg"]["text"] != "+3.50%" || byKey["chg"]["class"] != "num" {
		t.Errorf("相位表 chg 只有 pct，没有 up/down 着色：%v", byKey["chg"])
	}
	if byKey["reason"]["title"] != "宽度收窄 ｜ 涨停 7 家" {
		t.Errorf("reason title = %v", byKey["reason"]["title"])
	}
	c1 := ph[1]["cells"].([]map[string]any)
	d1 := map[string]map[string]any{}
	for i, c := range cols {
		d1[c["key"].(string)] = c1[i]
	}
	if d1["divergent"]["empty"] != true || d1["divergent"]["text"] != "" {
		t.Errorf("divergent=false → 空格：%v", d1["divergent"])
	}
	if d1["strength"]["text"] != "-" {
		t.Errorf("strength=null → '-'：%v", d1["strength"])
	}
	if d1["up_ratio"]["text"] != "10000.00" {
		t.Errorf("f2 列 ≥1e4 仍是 f2（不是千分位）：%v", d1["up_ratio"])
	}
	if d1["qscore"]["text"] != "-" {
		t.Errorf("无 Sem 的列缺字段走 defFmt → '-'：%v", d1["qscore"])
	}
	if ph[0]["row_class"] != "" {
		t.Errorf("相位表没有整行状态底色（只有涨停表有），得 %v", ph[0]["row_class"])
	}
	if si, _ := ph[0]["side_info"].(string); !strings.HasPrefix(si, "相位 ") {
		t.Errorf("相位表 side_info 应是概念句，得 %q", si)
	}
	// 热度表：codes 空值给空串；cnt 缺失给 '-'
	ht := wireApp().ViewCells(viewTableHot, fixtureHot())
	hc := ht[2]["cells"].([]map[string]any)
	if hc[2]["text"] != "" || hc[2]["class"] != "" {
		t.Errorf("hot 的 codes 列 = %v", hc[2])
	}
	if hc[1]["class"] != "num" {
		t.Errorf("涨停家数列应右对齐：%v", hc[1])
	}
	// 事件表：__k 是主键（3 条 < 800，下标从 len-800 起，与 app.js 的算法一致），价格/封单走 f2/wan
	ev := wireApp().ViewCells(viewTableEvent, wireApp().EventRows(fixtureEvents()))
	if ev[0]["key"] != "09:31:00|002613|封板|-797" {
		t.Errorf("事件表主键 = %v", ev[0]["key"])
	}
	e0 := ev[0]["cells"].([]map[string]any)
	if e0[4]["text"] != "12.58" || e0[5]["text"] != "5200万" {
		t.Errorf("事件表价格/封单 = %v / %v", e0[4], e0[5])
	}
	if ev[1]["key"] != "09:31:00|002613|封板|-796" {
		t.Errorf("同一秒同一只票同一事件必须分行（否则表格会合并成一行）：%v", ev[1]["key"])
	}
	if e1 := ev[1]["cells"].([]map[string]any); e1[6]["title"] != "同一秒同事件的第二条（__k 必须带下标）" {
		t.Errorf("事件备注（wrap 列）的 title = %v", e1[6]["title"])
	}
	if e2 := ev[2]["cells"].([]map[string]any); e2[4]["text"] != "-" || e2[5]["text"] != "-" {
		t.Errorf("事件缺价格/封单 → '-'：%v / %v", e2[4]["text"], e2[5]["text"])
	}
	// 未知表名 → nil（前端按「绑定不可用」退回副本）
	if got := wireApp().ViewCells("nope", fixtureRow()); got != nil {
		t.Errorf("未知表名应给 nil，得 %v", got)
	}
	// nil 行也要保持 1:1
	if got := wireApp().ViewCells(viewTableHot, []map[string]any{nil}); len(got) != 1 {
		t.Errorf("nil 行必须占一个位子（前端按下标覆盖），得 %d", len(got))
	}
	// 走势表：吃 TrendView 映射出来的行。
	// 2026-12-02 起按**列 key** 取格子，不按绝对下标：中间插了一列「类型」，
	// 下标断言会把「整列右移一格」读成"值错了"，那种红没有信息量。
	tv := wireApp().TrendView(fixtureTrend())
	rows := tv["rows"].([]map[string]any)
	tr := wireApp().ViewCells(viewTableTrend, rows)
	colsT := wireApp().ViewColumns(viewTableTrend)
	cellOf := func(cells []map[string]any, key string) map[string]any {
		for i, c := range colsT {
			if c["key"] == key {
				return cells[i]
			}
		}
		t.Errorf("走势表没有 %q 这一列：%v", key, colsT)
		return nil
	}
	t0 := tr[0]["cells"].([]map[string]any)
	if len(t0) != len(colsT) {
		t.Fatalf("走势表单元格数 %d 与列数 %d 不符", len(t0), len(colsT))
	}
	for key, want := range map[string]string{
		"name": "新能源车", "kind": "概念", "chg": "+12.50", "ma": "上", "br": "108/974", "bw": "10%",
	} {
		if cell := cellOf(t0, key); cell == nil || cell["text"] != want {
			t.Errorf("走势表 %q 格 = %v，应为 %q", key, cell, want)
		}
	}
	// 夹具行没有 kind 字段 → TrendRows 兜底按 concept 打类型，不能打成 "-" 或空。
	if cell := cellOf(t0, "kind"); cell["title"] != "" && cell["title"] != "concept" {
		t.Errorf("类型格的 title 不该带别的口径：%v", cell)
	}
	t2 := tr[2]["cells"].([]map[string]any)
	for _, key := range []string{"ma", "br", "bw"} {
		if cell := cellOf(t2, key); cell == nil || cell["text"] != "-" {
			t.Errorf("缺失字段应给 '-'：%v", cell)
		}
	}
}

// TestTrendGridSortAndHeatWire 走势表两处口径落在**绑定侧**（2026-12-01 用户要求）：
//  1. api 这张唯一的走势表带着默认行序：今日% 降序，而且是**数值序**
//     （行上的 td 是 TrendRows 里 PySigned 过的带符号串，字典序会排错）；
//  2. 今日% 的 class 带 up/down。Wails 口的单元格文本/类名是吃 ViewCells 回来的值
//     （app.js:340 shellHTML），所以那边也跟着上色；那块深浅底色只有 MyGo 画。
func TestTrendGridSortAndHeatWire(t *testing.T) {
	rows := wireApp().TrendView(fixtureTrend())["rows"].([]map[string]any)
	if len(rows) < 3 {
		t.Fatalf("夹具行太少：%d", len(rows))
	}
	g := viewGrid(viewTableTrend)
	if g == nil {
		t.Fatal("viewGrid(trend) 给了 nil")
	}
	if g.SortKey != "td" || g.SortAsc {
		t.Errorf("注册表里的走势表默认序 = (%q,asc=%v)，要 (\"td\",asc=false)", g.SortKey, g.SortAsc)
	}
	g.SetAll(rows)
	var tds []string
	for _, r := range g.Rows() {
		tds = append(tds, present.Str(r["td"]))
	}
	t.Logf("默认行序（今日%%）：%v", tds)
	for i := 0; i+1 < len(tds); i++ {
		a, aok := present.Coerce(tds[i])
		b, bok := present.Coerce(tds[i+1])
		if !aok || !bok {
			continue // 缺数的行（"-"）不参与这条断言
		}
		if a < b {
			t.Errorf("第 %d/%d 行排反了：%s 在 %s 前面（要数值降序）", i, i+1, tds[i], tds[i+1])
		}
	}

	cells := wireApp().ViewCells(viewTableTrend, rows)[0]["cells"].([]map[string]any)
	var tdCls, tdTxt string
	for i, c := range wireApp().ViewColumns(viewTableTrend) {
		// 2026-12-02 多了一列「类型」，**不能再按"第 8 列"认今日%**（按 key 找）。
		if c["key"] == "td" {
			tdCls, tdTxt = str(cells[i]["class"]), str(cells[i]["text"])
		}
	}
	n, ok := present.Coerce(tdTxt)
	if !ok {
		t.Fatalf("今日%%列不是数字：%q class=%q", tdTxt, tdCls)
	}
	want := "up"
	if n < 0 {
		want = "down"
	}
	if !strings.Contains(tdCls, want) {
		t.Errorf("今日%%=%q 的 class=%q，要含 %q（两个口都靠它上色）", tdTxt, tdCls, want)
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func TestPromoText(t *testing.T) {
	got := wireApp().PromoText(fixturePromo(), fixtureCurve())
	wantSummary := "晋级率（昨日 20261112 涨停 37 只）：1进2 4/26=15%  2进3 2/5=40%  3进4 0/2=0%" +
		" ｜ 连板总晋级 7/37=18.9% ｜ 今日连板 7 只"
	if got["summary"] != wantSummary {
		t.Errorf("摘要 =\n%v\n应为\n%s", got["summary"], wantSummary)
	}
	if got["note"] != "口径差异：600000 某股份(3板) 不在昨日池" {
		t.Errorf("口径差异 = %v", got["note"])
	}
	cn, _ := got["curve_note"].(string)
	for _, want := range []string{"读数：连板晋级 峰值 10:30 12/37=32.4%", "末点 15:00 7/37=18.9%",
		"全天退潮（9→7）", "尾盘回落：10:30 的 12 只到收盘只剩 7 只", "涨停家数 峰值 26 只 @ 11:30，末点 20 只"} {
		if !contains(cn, want) {
			t.Errorf("曲线读数缺一段 %q：\n%s", want, cn)
		}
	}
	// 取不到昨日池 / 没有曲线点：两个空态分支
	empty := wireApp().PromoText(map[string]any{"prev_date": "", "total": 0}, nil)
	if empty["summary"] != "晋级率：取不到上一交易日涨停池" {
		t.Errorf("无池分支 = %v", empty["summary"])
	}
	if empty["curve_note"] != "晋级率曲线：需要上一交易日涨停池做分母（引擎每轮自动取）" {
		t.Errorf("无曲线分支 = %v", empty["curve_note"])
	}
	if empty["note"] != "" {
		t.Errorf("无 orphans 应置空，得 %v", empty["note"])
	}
}

func TestTrendView(t *testing.T) {
	list := fixtureTrend()
	got := wireApp().TrendView(list)
	note, _ := got["note"].(string)
	wantNote := "口径：通达信板块指数 880xxx（概念/风格）+ 881xxx（行业）共 2 个（7709 在线K线 1 个：含当天那根、每根带板块涨/跌家数）；" +
		"东财 BKxxxx（联网，只对概念档有效，是东财自己的概念口径）1 个。" +
		"同名板块两家的成分股并不完全一致，表里的来源列就是当前用的那家。" +
		"  另有 1 个板块走了降级/近似（7709 当日无数据或东财近似名）：短剧游戏。"
	if note != wantNote {
		t.Errorf("note =\n%s\n应为\n%s", note, wantNote)
	}
	rows := got["rows"].([]map[string]any)
	if len(rows) != len(list) {
		t.Fatalf("rows 数量 = %d，应为 %d", len(rows), len(list))
	}
	if rows[0]["chg"] != "+12.50" || rows[0]["bw"] != "10%" || rows[1]["ma"] != "下" {
		t.Errorf("行映射 = %v / %v / %v", rows[0]["chg"], rows[0]["bw"], rows[1]["ma"])
	}
	if rows[2]["br"] != "-" || rows[2]["bw"] != "-" || rows[2]["ma"] != "-" {
		t.Errorf("缺失字段应给 '-'：%v", rows[2])
	}
	if rows[0]["rng"] != "2026-09-01~2026-10-20" {
		t.Errorf("rng = %v", rows[0]["rng"])
	}
	// 热度榜指纹（喂 HOT.data.concept）
	hot := wireApp().TrendView(fixtureHot())
	if hot["hot_key"] != "新能源车:25,短剧游戏:24,AI应用:23" {
		t.Errorf("hot_key = %v", hot["hot_key"])
	}
	// 不可数的 cnt 打成 "null"（JS num() → String(null) 的口径）
	bad := wireApp().TrendView([]map[string]any{{"name": "甲", "cnt": nil}})
	if bad["hot_key"] != "甲:null" {
		t.Errorf("cnt 不可数时 hot_key = %v", bad["hot_key"])
	}
}

func TestEventRowsKey(t *testing.T) {
	evs := fixtureEvents()
	got := wireApp().EventRows(evs)
	if len(got) != 3 {
		t.Fatalf("尾部 800 条：得 %d 行", len(got))
	}
	want := []string{
		"09:31:00|002613|封板|-797",
		"09:31:00|002613|封板|-796", // 同一秒同一只票同一事件：靠下标区分，不能合并
		"10:02:00|300001|开板|-795",
	}
	for i, w := range want {
		if got[i]["__k"] != w {
			t.Errorf("__k[%d] = %v，应为 %s", i, got[i]["__k"], w)
		}
		if got[i]["time"] != evs[i]["time"] {
			t.Errorf("EventRows 必须原样带过其它字段（第 %d 行）", i)
		}
	}
	// 尾部 800：造 900 条，只留最后 800，下标从 100 起
	long := make([]map[string]any, 0, 900)
	for i := 0; i < 900; i++ {
		long = append(long, map[string]any{"time": fmt.Sprintf("t%03d", i), "code": "000001", "event": "封板"})
	}
	tail := wireApp().EventRows(long)
	if len(tail) != 800 {
		t.Fatalf("应截到 800 条，得 %d", len(tail))
	}
	if tail[0]["__k"] != "t100|000001|封板|100" || tail[799]["__k"] != "t899|000001|封板|899" {
		t.Errorf("下标口径 = %v / %v", tail[0]["__k"], tail[799]["__k"])
	}
}

func TestStatusBitsCarryBold(t *testing.T) {
	bits := wireApp().StatusBits(fixtureStatus(), 57, "20261113", float64(
		timeOf(t, 15, 4, 5)), true)
	if len(bits) != 10 {
		t.Fatalf("状态条应有 10 段，得 %d", len(bits))
	}
	texts := make([]string, 0, len(bits))
	for _, b := range bits {
		pre, _ := b["pre"].(string)
		bold, _ := b["bold"].(string)
		post, _ := b["post"].(string)
		txt, _ := b["text"].(string)
		if pre+bold+post != txt {
			t.Errorf("pre+bold+post 必须等于 text：%q ≠ %q", pre+bold+post, txt)
		}
		texts = append(texts, txt)
	}
	joined := joinStr(texts, " · ")
	want := "站点 116.128.203.70:7709 · 日期 20261113 · 轮 12 · 扫描 980ms · 行 57 · 跟踪 38 · 时段 盘中 · 周期 20261113 @15:04:05 · 错误 EM 超时 · 通道 Pull"
	if joined != want {
		t.Errorf("状态条：\n得  %s\n应为 %s", joined, want)
	}
	// 加粗位置照今天的 HTML：站点 <b>…</b>、扫描 <b>1240</b>ms（单位在外）、
	// 周期 <b>日期</b> @时刻（时刻在外）、错误/通道不加粗
	mustBold(t, bits[0], "站点 ", "116.128.203.70:7709", "")
	mustBold(t, bits[3], "扫描 ", "980", "ms")
	mustBold(t, bits[7], "周期 ", "20261113", " @15:04:05")
	if bits[8]["bold"] != nil || bits[8]["class"] != "err" {
		t.Errorf("错误段应不加粗且带 err 类：%v", bits[8])
	}
	if bits[9]["bold"] != nil || bits[9]["text"] != "通道 Pull" {
		t.Errorf("通道段应是裸文本：%v", bits[9])
	}
	// 没有周期快照 → 不带 @时刻；没错误 → 少一段
	mini := wireApp().StatusBits(map[string]any{"site": "a"}, 0, "", 0, false)
	if len(mini) != 4 || joinStr(mapTexts(mini), " · ") != "站点 a · 轮 0 · 行 0 · 通道 Events" {
		t.Errorf("最小状态条 = %v", mini)
	}
}

func TestSideInfoAndIdentAndPlaceholder(t *testing.T) {
	rows := fixtureRow()
	si := wireApp().SideInfo("stock", rows[0])
	wantSide := "涨停价 12.58 · 昨收 11.44 · 首封 09:31:00（poll） · 逐笔首封 09:31:00 · 开板 3（逐笔） · 封板 118 分钟" // 概念/风格两段 2026-12-01 按要求去掉
	if si != wantSide {
		t.Errorf("个股详情：\n得  %s\n应为 %s", si, wantSide)
	}
	ph := fixturePhase()[0]
	if got := wireApp().SideInfo("concept", ph); got != "相位 S2 · 强度 83 · 涨停 7/48 成分 · 最高 2 板 · 背离! · 理由: 宽度收窄" {
		t.Errorf("概念详情 = %q", got)
	}
	if got := wireApp().SideInfo("unknown", ph); got != "" {
		t.Errorf("未知 kind 应给空串，得 %q", got)
	}
	// 辨识度卡片：概念名按字节序（与 JS Object.keys().sort() 的 UTF-16 序在这里同序）、
	// 两组都在、缺 score 给 '-'、text 退到 dims.join('、')
	cards := wireApp().IdentCards(fixtureIdentity())
	if len(cards) != 2 || cards[0]["concept"] != "短剧游戏" || cards[1]["concept"] != "算力" {
		t.Fatalf("卡片顺序 = %v", cards)
	}
	if cards[0]["sub"] != present.IdentSub {
		t.Errorf("卡片副标题 = %v", cards[0]["sub"])
	}
	byName := map[string]map[string]any{}
	for _, c := range cards {
		byName[c["concept"].(string)] = c
	}
	cl := byName["算力"]
	g0 := cl["groups"].([]map[string]any)
	if len(g0) != 2 || g0[0]["key"] != "leader2" || g0[0]["label"] != "二阶段龙头" || g0[1]["key"] != "newlead" {
		t.Errorf("两组 = %v", g0)
	}
	it := g0[0]["items"].([]map[string]any)
	if len(it) != 2 || it[0]["score"] != "8.5" || it[1]["score"] != "-" {
		t.Errorf("候选 = %v", it)
	}
	if it[0]["text"] != "连续两日 rank-1、封单居前" {
		t.Errorf("text 应退到 dims 拼接：%v", it[0]["text"])
	}
	if g0[1]["items"] == nil || len(g0[1]["items"].([]map[string]any)) != 0 {
		t.Errorf("空组也要给（前端画「无候选」）：%v", g0[1])
	}
	nl := byName["短剧游戏"]["groups"].([]map[string]any)[1]["items"].([]map[string]any)
	if len(nl) != 1 || nl[0]["text"] != "带 text 的" || nl[0]["score"] != "-" {
		t.Errorf("有 text 就用 text；score=null → '-'：%v", nl)
	}
	// 占位行：字段名与默认值照抄 app.js（会进表格，也会进 CSV）
	p := wireApp().PlaceholderRows(fixtureMovers())
	if len(p) != 2 || p[0]["status"] != "touch" || p[0]["first_seal"] != "-" ||
		p[0]["lianban"] != "" || p[0]["first_seal_src"] != "涨幅榜占位" || p[0]["seal_amount"] != 0 {
		t.Errorf("占位行 = %v", p[0])
	}
	if _, ok := p[1]["price"]; !ok {
		t.Errorf("占位行要保留原字段（哪怕 null）：%v", p[1])
	}
}

func TestViewColumnsShape(t *testing.T) {
	for _, tc := range []struct {
		table string
		n     int
		key   string
	}{
		{viewTableRow, 17, "code"}, {viewTablePhase, 19, "concept"},
		// 走势表 2026-12-02 从 13 列变 14 列：「概念」改名「板块」，后面紧跟一列「类型」。
		{viewTableHot, 3, "name"}, {viewTableTrend, 14, "name"}, {viewTableEvent, 7, "time"},
	} {
		cols := wireApp().ViewColumns(tc.table)
		if len(cols) != tc.n {
			t.Errorf("%s 列数 = %d，应为 %d", tc.table, len(cols), tc.n)
			continue
		}
		if cols[0]["key"] != tc.key {
			t.Errorf("%s 第一列 = %v，应为 %s", tc.table, cols[0]["key"], tc.key)
		}
		if tc.table == viewTableTrend {
			if cols[0]["title"] != "板块" {
				t.Errorf("走势表首列标题 = %v，应为「板块」（这页不再只有概念）", cols[0]["title"])
			}
			if cols[1]["key"] != "kind" || cols[1]["title"] != "类型" {
				t.Errorf("走势表第二列 = %v/%v，应为 kind/类型", cols[1]["key"], cols[1]["title"])
			}
		}
		for _, c := range cols {
			for _, k := range []string{"key", "title", "w", "align", "cls", "num", "sem", "title_of", "dec", "sortable"} {
				if _, ok := c[k]; !ok {
					t.Errorf("%s 列 %v 缺字段 %s（前端薄壳靠固定字段名）", tc.table, c["key"], k)
				}
			}
		}
	}
	if got := wireApp().ViewColumns("nope"); got != nil {
		t.Errorf("未知表名应给 nil，得 %v", got)
	}
	// 排序：只有热度/走势表列头不可点（Python 没绑 command）
	if cols := wireApp().ViewColumns(viewTableRow); cols[0]["sortable"] != true {
		t.Errorf("涨停表应可排序：%v", cols[0])
	}
	if cols := wireApp().ViewColumns(viewTableTrend); cols[0]["sortable"] != false {
		t.Errorf("走势表列头不该可排序：%v", cols[0])
	}
}

// TestPresentWireFixture 生成 tools_test/present_parity.mjs 的输入/输出夹具。
//
// 输入也写出来是故意的：脚本两边喂的是**同一批 JSON**，不是「人肉复制的桩数据」，
// 否则对拍会变成「比两份不同的输入」。跑法（改完 Go 侧就重跑一次）：
//
//	go test ./internal/api -run TestPresentWireFixture -count=1
func TestPresentWireFixture(t *testing.T) {
	rowIn, phaseIn, hotIn, trendIn, evIn, moverIn := fixtureRow(), fixturePhase(), fixtureHot(), fixtureTrend(), fixtureEvents(), fixtureMovers()
	promo, curve, status, ident := fixturePromo(), fixtureCurve(), fixtureStatus(), fixtureIdentity()
	trendRows := wireApp().TrendView(trendIn)["rows"].([]map[string]any)
	out := map[string]any{
		"in": map[string]any{
			"row": rowIn, "phase": phaseIn, "hot": hotIn, "trend": trendIn,
			"event": evIn, "movers": moverIn, "promo": promo, "curve": curve,
			"status": status, "identity": ident, "rowCount": 57, "cycleDate": "20261113",
			"lastCycleAtMillis": float64(timeOf(t, 15, 4, 5)), "usePull": true,
			// trend 表喂给 ViewCells 的是映射后的 13 列行（前端也是这么做的）
			"trend_mapped": trendRows,
		},
		"out": map[string]any{
			"view_columns": map[string]any{
				"row": wireApp().ViewColumns(viewTableRow), "phase": wireApp().ViewColumns(viewTablePhase),
				"hot": wireApp().ViewColumns(viewTableHot), "trend": wireApp().ViewColumns(viewTableTrend),
				"event": wireApp().ViewColumns(viewTableEvent),
			},
			"view_cells": map[string]any{
				"row": wireApp().ViewCells(viewTableRow, rowIn),
				// 未知表名的绑定应答是 null：前端必须退回副本而不是白屏（parity 脚本会验这一条）
				"unknown": wireApp().ViewCells("no_such_table", rowIn),
				"phase":   wireApp().ViewCells(viewTablePhase, phaseIn),
				"hot":     wireApp().ViewCells(viewTableHot, hotIn),
				"trend":   wireApp().ViewCells(viewTableTrend, trendRows),
				"event":   wireApp().ViewCells(viewTableEvent, wireApp().EventRows(evIn)),
			},
			"promo_text":       wireApp().PromoText(promo, curve),
			"status_bits":      wireApp().StatusBits(status, 57, "20261113", float64(timeOf(t, 15, 4, 5)), true),
			"trend_view":       wireApp().TrendView(trendIn),
			"trend_hot_key":    wireApp().TrendView(hotIn),
			"side_info":        map[string]any{"stock": wireApp().SideInfo("stock", rowIn[0]), "concept": wireApp().SideInfo("concept", phaseIn[0])},
			"ident_cards":      wireApp().IdentCards(ident),
			"event_rows":       wireApp().EventRows(evIn),
			"placeholder_rows": wireApp().PlaceholderRows(moverIn),
		},
	}
	// 每个绑定都过一遍 JSON：前端吃的是 JSON，进程内的 map 结构不算证据
	for name, v := range out {
		bb, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s 序列化失败：%v", name, err)
		}
		var back any
		if err := json.Unmarshal(bb, &back); err != nil {
			t.Fatalf("%s 反序列化失败：%v", name, err)
		}
	}
	// go test 的工作目录是包目录，所以夹具落到仓库自己的 debug\ 下（与 baseline_fails.txt 同目录）
	path := filepath.Join("..", "..", "debug", "p2b_wire.json")
	bb, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Skipf("建目录失败：%v", err)
	}
	if err := os.WriteFile(path, bb, 0o644); err != nil {
		t.Fatalf("写 %s 失败：%v", path, err)
	}
	t.Logf("夹具已写：%s（in=%d 行 / out=%d 组）", path, len(rowIn), len(out["out"].(map[string]any)))
}

// ---------- 小工具（不引 external 包，保持这个测试文件独立） ----------

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func joinStr(a []string, sep string) string {
	s := ""
	for i, x := range a {
		if i > 0 {
			s += sep
		}
		s += x
	}
	return s
}

func mapTexts(bits []map[string]any) []string {
	out := make([]string, 0, len(bits))
	for _, b := range bits {
		s, _ := b["text"].(string)
		out = append(out, s)
	}
	return out
}

func mustBold(t *testing.T, b map[string]any, pre, bold, post string) {
	t.Helper()
	if b["pre"] != pre || b["bold"] != bold || b["post"] != post {
		t.Errorf("加粗切分 = %v，应为 %q / %q / %q", b, pre, bold, post)
	}
}
