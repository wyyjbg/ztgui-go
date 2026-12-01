package uiapp

// 搜索框必须看得到「被截断掉」的板块归属（2026-12-01，与热度榜代表个股同一个根）。
//
// 显示列 concept_blocks/style_blocks 只留前 5 个板块名，其余进 `…(+27)`；
// 旧口径的过滤只比 code/name/两个短列 ⇒ 在列表里搜「信息安全」搜不到明明属它的行。

import (
	"testing"
)

func TestFilterSeesTruncatedBlockMembership(t *testing.T) {
	m := newModel(nil, nil)
	rows := []map[string]any{
		{"code": "000158", "name": "常山北明",
			// 短列：信息安全被截掉了（现场真样子：…(+27)）
			"concept_blocks":      "智慧城市、数据中心、DeepSeek概念、东数西算、人工智能…(+27)",
			"concept_blocks_full": "智慧城市、数据中心、DeepSeek概念、东数西算、人工智能、信息安全",
			"style_blocks":        "最近情绪指数、昨日涨停、最近多板、昨日连板…(+5)",
			"style_blocks_full":   "最近情绪指数、昨日涨停、最近多板、昨日连板、高市盈率"},
		{"code": "600641", "name": "先导基电",
			"concept_blocks":      "芯片、光伏、创投概念",
			"concept_blocks_full": "芯片、光伏、创投概念"},
	}
	m.grid.SetAll(rows)

	// Grid 的过滤是在 SetAll/Upsert 时生效的（present/table.go:86-101），界面每拍都会
	// SetAll 一遍，所以搜索框下一拍就见效；测试里手写一拍。
	see := func(text string) []map[string]any {
		m.setFilter(text)
		m.grid.SetAll(rows)
		return m.grid.Rows()
	}

	vis := see("信息安全")
	if len(vis) != 1 || vis[0]["code"] != "000158" {
		t.Errorf("搜「信息安全」应当命中被截掉的那一行，得到 %d 行：%v", len(vis), filterRowKeys(vis))
	}
	if g := see("高市盈率"); len(g) != 1 { // 风格全量列同理
		t.Errorf("搜风格「高市盈率」应命中 1 行，得到 %d 行：%v", len(g), filterRowKeys(g))
	}
	if g := see("芯片"); len(g) != 1 { // 短列里就有的，照常命中
		t.Errorf("搜「芯片」应命中 1 行，得到 %d 行：%v", len(g), filterRowKeys(g))
	}
	if g := see(""); len(g) != 2 { // 清空 = 不过滤
		t.Errorf("清空过滤后应回到 2 行，得到 %d 行", len(g))
	}
}

func filterRowKeys(rows []map[string]any) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		if s, ok := r["code"].(string); ok {
			out = append(out, s)
		}
	}
	return out
}
