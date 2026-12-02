package api

// panels_dump.go —— 把三个页签（晋级率 / 板块热度三档 / 板块走势）的后端 payload 落盘，
// 供 `tools\go_panels_parity.py` 与 Python 本体导出的金标准夹具
// （`testdata/golden/promo_<date>.json`，由 `tools\gen_go_golden_promo.py` 生成）逐字段对拍。
//
// 这里**不实现任何口径**：只用接口断言去调 `promo_wire.go` / `trend_wire.go` 里的绑定方法
// （字段名契约见 `API.md` §4.1）。哪个方法还没落地就在 `missing` 里点名，让对拍直接失败，
// 而不是在这里凑一份数据出来。

import (
	"encoding/json"
	"fmt"
	"os"
)

type promotionAPI interface {
	Promotion() map[string]any
}

type promoCurveAPI interface {
	PromoCurve() map[string]any
}

type hotBlocksAPI interface {
	HotBlocks(kind string) []map[string]any
}

type blockTrendAPI interface {
	BlockTrend(days int, src string, online bool) []map[string]any
}

// DumpPanels 调 target（一般是 *App）上的绑定，写 JSON 到 path。
// 返回的 error 里带上缺哪些绑定，方便 CI 一眼看出是没接线还是口径不符。
func DumpPanels(target any, path string, days int, trendSrc string, online bool) error {
	out := map[string]any{}
	missing := []string{}

	if p, ok := target.(promotionAPI); ok {
		out["promo"] = p.Promotion()
	} else {
		missing = append(missing, "App.Promotion")
	}
	if p, ok := target.(promoCurveAPI); ok {
		out["curve"] = p.PromoCurve()
	} else {
		missing = append(missing, "App.PromoCurve")
	}
	if p, ok := target.(hotBlocksAPI); ok {
		// 三档热度榜。`industry` 是 2026-12-02 新增的 Go 侧维度：Python 那份 golden 夹具里
		// 没有这一键，对拍时按「Go 新增、无对照」登记（见 docs/GO_迁移结果.md），
		// 而不是把它塞进 concept/style 两行里混着比。
		out["hot"] = map[string]any{
			"concept":  p.HotBlocks(KindConcept),
			"style":    p.HotBlocks(KindStyle),
			"industry": p.HotBlocks(KindIndustry),
		}
	} else {
		missing = append(missing, "App.HotBlocks")
	}
	if p, ok := target.(blockTrendAPI); ok {
		out["trend"] = p.BlockTrend(days, trendSrc, online)
	} else {
		missing = append(missing, "App.BlockTrend")
	}
	if len(missing) > 0 {
		return fmt.Errorf("三页签绑定缺失：%v", missing)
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
