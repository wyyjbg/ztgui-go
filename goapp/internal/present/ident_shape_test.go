package present

// IdentCards 的输入在两个口不一样形状：Wails/浏览器经 JSON 是 `map[string]any` + `[]any`，
// MyGo 口是进程内直传（叶子可能是 `[]map[string]any`、`dims` 是 `[]string`）。
// 只认 JSON 那种的话，断言一失败就静默变成「卡片有、候选 0 条」——界面上就是
// 「辨识度这一页没数据」，而卡片数还是对的（2026-12-01 现场就是这么骗过一轮的）。

import "testing"

func TestIdentCardsAcceptsTypedShapes(t *testing.T) {
	ident := map[string]any{
		"算力租赁": map[string]any{
			"leader2": []map[string]any{
				{"code": "002197", "name": "证通电子", "score": 88, "dims": []string{"高度", "量"}},
			},
			"newlead": []any{
				map[string]any{"code": "000158", "name": "常山北明", "score": 61, "text": "卡位"},
			},
		},
	}
	cards := IdentCards(ident)
	if len(cards) != 1 {
		t.Fatalf("卡片 %d 张，要 1 张", len(cards))
	}
	if len(cards[0].Groups) != 2 {
		t.Fatalf("组 %d 个，要 2 个（leader2/newlead）", len(cards[0].Groups))
	}
	a := cards[0].Groups[0].Items
	if len(a) != 1 {
		t.Fatalf("leader2 候选 %d 条，要 1 条（`[]map[string]any` 这种叶子也要认）", len(a))
	}
	if a[0].Code != "002197" || a[0].Name != "证通电子" || a[0].Score != "88" {
		t.Errorf("候选字段不对：%+v", a[0])
	}
	if a[0].Text != "高度、量" { // text 缺失时回落到 dims（照旧口）
		t.Errorf("dims 回落不对：%q（要 高度、量）", a[0].Text)
	}
	b := cards[0].Groups[1].Items
	if len(b) != 1 || b[0].Text != "卡位" {
		t.Errorf("newlead 那组不对：%+v", b)
	}
}
