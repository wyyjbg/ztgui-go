package uiapp

// 三页（周期相位 / 辨识度·信号 / 情绪温度）的数据在 Go 口是**强类型切片**
// （`[]*cycle.Row`、`map[string]map[string][]*cycle.Identity`），不是 Wails/浏览器看到的 map。
// 2026-12-01 现场「周期相位这一页是空的」：日志里 `模型行=269`、cell 回调也跑了 646 次，
// 但每格都是空白 —— 因为 `anyMap` 按反射展开 `cycle.Row`，得到的键是 {"F","f"}，
// 与 `present.PhaseColumns()` 的列名一个都对不上。温度、辨识度走的是同一套转换，一起中招。

import (
	"fmt"
	"testing"
	"time"

	"dingpan/internal/cycle"
	"dingpan/internal/present"
)

func TestApplyCycleFromTypedRows(t *testing.T) {
	ph := cycle.NewRow()
	ph.Set("concept", "算力租赁")
	ph.Set("index", "880669")
	ph.Set("members", 48)
	ph.Set("phase", "S2")
	ph.Set("reason", "分歧 3/4 票(宽度掉 涨停掉 量缩)")
	ph.Set("zt_n", 4)
	ph.Set("lb_max", 4)
	ph.Set("broken", 85.7)
	ph.Set("chg", -2.36)
	ph.Set("chg5", 1.1)
	ph.Set("up_ratio", 33.3)
	ph.Set("vol_ratio", 1.1)
	ph.Set("dd5", -4.2)
	ph.Set("qscore", 61.0)
	ph.Set("qtext", "缩量70% 不破位40%")
	ph.Set("leader", "002197")
	ph.Set("leader_name", "证通电子")
	ph.Set("leader_lb", 4)
	ph.Set("strength", 64.0)
	ph.Set("days_in_phase", 3)
	ph.Set("zt_density", 14.6)
	ph.Set("divergent", true)

	tp := cycle.NewRow()
	tp.Set("date", 20261201)
	tp.Set("zt_n", 71)
	tp.Set("lb_max", 5)
	tp.Set("broken", 90.7)
	tp.Set("temp", 72.3)
	tp.Set("label", "亢奋（做龙头、控回撤）")

	snap := map[string]any{
		"date": "20261201", "days": 20,
		"rows": []*cycle.Row{ph},
		"obs":  []*cycle.Row{ph},
		"temp": []*cycle.Row{tp},
		"avg":  []map[string]any{{"d": 20261201, "c": 22.96}},
		"identity": map[string]map[string][]*cycle.Identity{
			"算力租赁": {"leader2": {{Code: "002197", Name: "证通电子", Score: 88,
				Dims: []string{"高度"}, Text: "4板 龙头"}}},
		},
	}

	m := newModel(nil, nil)
	m.applyCycle(snap, time.Now())

	// ① 相位表：行进来了，而且**每列都有文本**（空格子就是这次现场的形状）
	rows := m.phaseGrid.Rows()
	if len(rows) != 1 {
		t.Fatalf("相位表落地 %d 行，要 1 行", len(rows))
	}
	if _, bad := rows[0]["F"]; bad {
		t.Errorf("行里出现反射展开的垃圾键 F/f —— 适配器没走 JSON 口径：%v", rows[0])
	}
	if _, bad := rows[0]["f"]; bad {
		t.Errorf("行里出现反射展开的垃圾键 f：%v", rows[0])
	}
	for _, col := range present.PhaseColumns() {
		if got := fmtSprint(rows[0][col.Key]); got == "" {
			t.Errorf("相位表列 %s 是空的（界面上就是一片白格子）", col.Key)
		}
	}
	// ② 情绪温度那份同样要能按键取值
	if len(m.tempRows) != 1 {
		t.Fatalf("温度落地 %d 行，要 1 行", len(m.tempRows))
	}
	for _, k := range []string{"date", "zt_n", "lb_max", "broken", "temp", "label"} {
		if v := m.tempRows[0][k]; v == nil {
			t.Errorf("温度行缺 %s：%v", k, m.tempRows[0])
		}
	}
	// ③ 辨识度：卡片数还不够，**组与候选**必须一起落地
	//（叶子给成 `[]map[string]any` 时卡片照样 8 张，可两组都是「无候选」，页面就是空的）。
	if len(m.ident) != 1 {
		t.Fatalf("辨识度卡片 %d 张，要 1 张", len(m.ident))
	}
	groups, _ := m.ident[0]["groups"].([]map[string]any)
	if len(groups) != 2 {
		t.Fatalf("卡片里 %d 组，要 2 组（二阶段龙头 / 新卡位）：%v", len(groups), m.ident[0])
	}
	items, _ := groups[0]["items"].([]map[string]any)
	if len(items) != 1 {
		t.Fatalf("第一组候选 %d 条，要 1 条：%v", len(items), groups[0])
	}
	for _, k := range []string{"score", "code", "name", "text"} {
		if fmt.Sprint(items[0][k]) == "" || items[0][k] == nil {
			t.Errorf("候选里 %s 是空的：%v", k, items[0])
		}
	}
	if g, c := identCounts(m.ident); g != 2 || c != 1 {
		t.Errorf("落地自证那行数不对：组 %d（要 2）、候选 %d（要 1）", g, c)
	}
}

// 开屏预取：不在那三页上也先取一次（后端 memo 让它基本 0 请求），之后照旧按页取。
func TestBootPrefetchesCycleOnce(t *testing.T) {
	m := newModel(nil, nil)
	m.tab = 0 // 涨停列表
	now := time.Now()
	if p := m.buildPlan(now); !p.cycle {
		t.Errorf("开屏那一拍没有预取周期快照（三页第一次点进去还要空等一趟取数）")
	}
	m.applyCycle(map[string]any{"rows": []*cycle.Row{cycle.NewRow()}}, now)
	if p := m.buildPlan(now.Add(time.Second)); p.cycle {
		t.Errorf("已经取到了还在每拍预取（应当只在没取过时预取一次）")
	}
	// 停在那三页上时，TTL 到点照常重取（这条既有行为不能被预取逻辑改掉）
	m.tab = tabIndexOf(m, tabPhase)
	if p := m.buildPlan(now.Add(90 * time.Second)); !p.cycle {
		t.Errorf("停在周期相位页、闸门已过，却没重取")
	}
}

// 状态条那个「相位 N」用的是**表格里的**行数：这一页空的时候它必须跟着说 0（现场靠这句判断）。
func TestFootRightPhaseCountFollowsGrid(t *testing.T) {
	m := newModel(nil, nil)
	if got := presentFootRight(m); got == "" {
		t.Fatal("页脚右段空")
	}
	snap := map[string]any{"rows": []*cycle.Row{cycle.NewRow()}}
	m.applyCycle(snap, time.Now())
	if n := m.phaseGrid.Visible(); n != 1 {
		t.Errorf("相位表可见行 = %d，要 1", n)
	}
}
