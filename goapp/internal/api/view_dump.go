package api

// view_dump.go —— 把 internal/present（P2 下沉出来的「界面口径层」）算出来的**显示结果**落盘。
//
// 与 panels_dump.go 的分工要说清楚：
//   - panels_dump.go 导的是**后端字段**（与 Python 逐字段对拍，字段名契约见 API.md）；
//   - 这份导的是**界面拿到字段之后显示成什么**：单元格文本、状态文案、状态条、读数句子、刷新键。
//
// 用途：换 UI（Wails → 别的）前后各跑一次 `--once --dump-view x.json`，diff 两份 JSON
// 就知道「显示口径」有没有被动过——不必打开浏览器，也不依赖前端测试跑不跑得起来。
//
// 这里同样**不实现任何口径**：只是把绑定方法的返回值喂给 present，让它把话说出来。

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"dingpan/internal/present"
)

type statusAPI interface{ Status() map[string]any }
type rowsAPI interface{ Rows() []map[string]any }
type cycleAPI interface {
	CycleSnapshot(days int, minStrength float64) map[string]any
}

// DumpView 写 JSON 到 path；缺哪个绑定就在 error 里点名（与 DumpPanels 同一套规矩）。
//
//	cycDays   周期快照的回看交易日数（界面上「刷新周期」默认 20）
//	trendDays/trendSrc/online 概念日K 的三个参数（界面上那组单选框）
func DumpView(target any, path string, cycDays, trendDays int, trendSrc string, online bool) error {
	out := map[string]any{}
	missing := []string{}

	var st map[string]any
	if s, ok := target.(statusAPI); ok {
		st = s.Status()
	} else {
		missing = append(missing, "App.Status")
	}
	var rows []map[string]any
	if s, ok := target.(rowsAPI); ok {
		rows = s.Rows()
	} else {
		missing = append(missing, "App.Rows")
	}
	if len(missing) > 0 {
		return fmt.Errorf("视图绑定缺失：%v", missing)
	}

	// —— 涨停列表：列定义 + 每行的单元格（前端只该画这些）——
	g := present.NewGrid(present.RowColumns(), "code")
	g.SetAll(rows)
	out["row_columns"] = g.Cols
	out["rows_meta"] = present.RowsMeta(g.Count())
	out["row_cells"] = gridCells(g, rows)
	// —— 周期相位表 + 辨识度卡片（状态条上那段「周期 …」要用它，所以先取）——
	cycleDate := ""
	if c, ok := target.(cycleAPI); ok {
		snap := c.CycleSnapshot(cycDays, 0)
		cycleDate = strOf(snap["date"])
		if ph := mapSlice(snap["rows"]); len(ph) > 0 {
			pg := present.NewGrid(present.PhaseColumns(), "concept")
			pg.SetAll(ph)
			out["phase_columns"] = pg.Cols
			out["phase_count"] = pg.Count()
			out["phase_meta"] = present.PhaseMeta(cycleDate, intOf(snap["days"]), pg.Count())
			out["phase_cells"] = gridCells(pg, ph)
		}
		if ident, ok := snap["identity"].(map[string]any); ok {
			out["identity"] = present.IdentCards(ident)
		}
	} else {
		missing = append(missing, "App.CycleSnapshot")
	}

	// 状态条上的「行」是**表格里的**行数，不是 Rows() 的长度：
	// 前端那个哨兵（模型有行、表格 0 行）就是靠这个差值发现渲染挂了的。
	// lastCycleAt 这里给零值：dump 是一次性进程，没有「上次快照的时刻」可参照，
	// 于是那一串不带 @时间 —— 界面上有，是因为浏览器记得。
	out["status_line"] = present.StatusLine(present.StatusBits(st, g.Count(), cycleDate, time.Time{}, false))
	out["foot_right"] = present.FootRight(g.Count(), intOf(out["phase_count"]), 0, 0)

	// —— 三页签的文案（与 panels_dump 同一批绑定，喂给 present 变成句子）——
	var promo map[string]any
	if p, ok := target.(promotionAPI); ok {
		promo = p.Promotion()
	} else {
		missing = append(missing, "App.Promotion")
	}
	var curve []map[string]any
	if p, ok := target.(promoCurveAPI); ok {
		curve = curvePoints(p.PromoCurve())
	} else {
		missing = append(missing, "App.PromoCurve")
	}
	if promo != nil {
		out["promo_summary"] = present.PromoSummaryText(promo)
		out["promo_note"] = present.PromoNoteText(promo)
	}
	out["curve_note"] = present.CurveNoteText(promo, curve)

	// 热度页三档：`hot_cells` 仍是概念档（这个键的口径不改，换 UI 前后可以直接 diff），
	// 另两档各加一键，方便离线看行业/风格档的单元格长什么样。
	var hotConcept, hotMerged []map[string]any
	if h, ok := target.(hotBlocksAPI); ok {
		hg := present.NewGrid(present.HotColumns(), "name")
		hotConcept = h.HotBlocks(KindConcept)
		hg.SetAll(hotConcept)
		out["hot_columns"] = hg.Cols
		out["hot_cells"] = gridCells(hg, hotConcept)
		hotMerged = append(hotMerged, hotConcept...)
		for _, kind := range []string{KindStyle, KindIndustry} {
			rows := h.HotBlocks(kind)
			hg2 := present.NewGrid(present.HotColumns(), "name")
			hg2.SetAll(rows)
			out["hot_"+kind+"_cells"] = gridCells(hg2, rows)
			hotMerged = append(hotMerged, rows...)
		}
	} else {
		missing = append(missing, "App.HotBlocks")
	}

	var trend []map[string]any
	if t, ok := target.(blockTrendAPI); ok {
		trend = t.BlockTrend(trendDays, trendSrc, online)
	} else {
		missing = append(missing, "App.BlockTrend")
	}
	if trend != nil {
		tr := present.TrendRows(trend)
		tg := present.NewGrid(present.TrendColumns(), "key")
		tg.SetAll(tr)
		out["trend_columns"] = tg.Cols
		out["trend_cells"] = gridCells(tg, tr)
		out["trend_note"] = present.TrendNoteText(trend)
		// 60 秒闸门比的就是这个指纹：2026-12-02 起喂**三档合并**名单，
		// 否则行业/风格榜变了走势页不会重取（而走势页的名单就是这三档）。
		out["trend_hot_key"] = present.TrendHotKey(hotMerged)
	}

	if len(missing) > 0 {
		return fmt.Errorf("视图绑定缺失：%v", missing)
	}

	bb, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		return fmt.Errorf("序列化失败：%w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, bb, 0o644); err != nil {
		return fmt.Errorf("写 %s 失败：%w", tmp, err)
	}
	_ = os.Remove(path)
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("改名 %s 失败：%w", path, err)
	}
	return nil
}

// gridCells 一张表的渲染意图（key + 整行样式 + 逐格）。
func gridCells(g *present.Grid, rows []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(g.Rows()))
	for _, r := range g.Rows() {
		out = append(out, map[string]any{
			"key":       g.KeyOf(r),
			"row_class": present.RowClass(r),
			"side_info": sideInfoFor(g, r),
			"cells":     g.Cells(r),
		})
	}
	return out
}

// sideInfoFor 选中这行时右侧详情区该显示什么（详情文案也是口径的一部分）。
func sideInfoFor(g *present.Grid, r map[string]any) string {
	switch g.Key {
	case "concept":
		return present.SideInfoConcept(r)
	default:
		return present.SideInfoStock(r)
	}
}

// curvePoints = app.js 的那句 `c.points ? c.points : (Array.isArray(c) ? c : [])`。
func curvePoints(c map[string]any) []map[string]any {
	if c == nil {
		return nil
	}
	return mapSlice(c["points"])
}

// intOf 周期快照里的 days 有时是 int、有时是 JSON 回来的 float64。
func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	}
	return 0
}

// mapSlice：绑定方法的返回值有的是 []map[string]any（进程内），
// 有的是 JSON 化再解回来的 []any —— 两种都接住。
func mapSlice(v any) []map[string]any {
	switch x := v.(type) {
	case []map[string]any:
		return x
	case []any:
		out := make([]map[string]any, 0, len(x))
		for _, it := range x {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}
