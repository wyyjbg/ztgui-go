package uiapp

// adapt_test.go —— 钉住「绑定返回值是**具体结构体切片**」这一类坑。
//
// 这类坑的坏名声来自它的表现：不报错、不日志，页面就是空的。
// 现场两次：① 晋级率曲线永远没点（PromoCurve 的 points 是 []engine.PromoPoint）；
// ② 周期相位 / 情绪温度 / 辨识度三页一起空（CycleData 的 rows/temp 是 []*cycle.Row，
// identity 是 map[string]map[string][]*cycle.Identity）。两边都是 `v.([]map[string]any)` 断言失败。

import (
	"reflect"
	"testing"

	"dingpan/internal/present"
)

// 形状照抄真类型（cycle/data.go:113-116、engine 的 promo point），但不 import 那两个包：
// 适配器认的是**形状**，不该依赖被适配的包。
type adaptPromoPoint struct {
	Date      string  `json:"date"`
	N1        int     `json:"n1"`
	N2        int     `json:"n2"`
	Promotion float64 `json:"promotion"`
}

type adaptCycleRow struct {
	Concept    string  `json:"concept"`
	Score      float64 `json:"score"`
	Phase      string  `json:"phase"`
	unexported int
}

type adaptIdentity struct {
	Code  string         `json:"code"`
	Name  string         `json:"name"`
	Score float64        `json:"score"`
	Dims  map[string]any `json:"dims"`
	Text  string         `json:"text"`
}

func TestAnyMapsHandlesTypedSlices(t *testing.T) {
	typed := []adaptPromoPoint{
		{Date: "20261112", N1: 40, N2: 18, Promotion: 45.0},
		{Date: "20261113", N1: 55, N2: 30, Promotion: 54.5},
	}
	got := anyMaps(typed)
	if len(got) != 2 {
		t.Fatalf("[]engine.PromoPoint 那种形状没认出来：得到 %d 行（原代码在这里断言直接失败 → 曲线没点）", len(got))
	}
	if got[1]["date"] != "20261113" {
		t.Errorf("date 键不对： %#v", got[1]["date"])
	}
	if v, ok := got[0]["promotion"].(float64); !ok || v != 45.0 {
		t.Errorf("promotion 取不到或类型不对： %#v", got[0]["promotion"])
	}

	// 指针切片（[]*cycle.Row 就是这个）也要认
	ptrs := []*adaptCycleRow{{Concept: "光模块", Score: 12.5, Phase: "S3"}}
	if g := anyMaps(ptrs); len(g) != 1 || g[0]["concept"] != "光模块" {
		t.Errorf("[]*Row 没认出来： %#v", g)
	}

	// 快路径：[]map[string]any 原样（不复制），因为每拍几百行都在这条路上
	maps := []map[string]any{{"code": "000001"}}
	if out := anyMaps(maps); !reflect.DeepEqual(out, maps) || &out[0] == nil {
		t.Errorf("[]map[string]any 快路径不对： %#v", out)
	}

	// 非导出字段不该进结果（进了就是 nil 值污染界面）
	if g := anyMaps([]*adaptCycleRow{{Concept: "x"}}); len(g) == 1 {
		if _, bad := g[0]["unexported"]; bad {
			t.Errorf("非导出字段混进来了： %#v", g[0])
		}
	}

	// nil / 不是列表：给 nil，不要空切片冒充「有数据但都空」
	if anyMaps(nil) != nil || anyMaps(7) != nil {
		t.Errorf("nil/非列表该给 nil")
	}
}

func TestIdentityMapsMatchesPresentShape(t *testing.T) {
	// cycle 那边的真形状：概念 → 组键（leader2/newlead，present.IdentGroups 写死）→ 候选列表
	idt := map[string]map[string][]*adaptIdentity{
		"光模块": {
			"leader2": {{Code: "300308", Name: "中际旭创", Score: 88, Text: "二阶段龙头"}},
			"newlead": {{Code: "002902", Name: "铭普光磁", Score: 61, Text: "新卡位"}},
		},
	}
	got := identityMaps(idt)
	if got == nil {
		t.Fatal("identity 没认出来：辨识度页会整页空")
	}
	grp, ok := got["光模块"].(map[string]any)
	if !ok {
		t.Fatalf("外层没降成 map[string]any：%T", got["光模块"])
	}
	// **叶子必须是 `[]any`**：这一条以前被这个测试钉成了 `[]map[string]any`，
	// 于是适配器与测试互相印证了一个 present 消费不了的形状 ——
	// `IdentCards` 那句 `e["leader2"].([]any)` 断言失败，界面变成
	// 「卡片 8 张、每组无候选」（现场：辨识度页仍然无数据）。
	list, ok := grp["leader2"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("叶子不是 []any：%T %#v", grp["leader2"], grp["leader2"])
	}
	item, _ := list[0].(map[string]any)
	if item["name"] != "中际旭创" {
		t.Errorf("候选名字取不到： %#v", list[0])
	}

	// 真正的验收是**喂给消费者**：拿 present.IdentCards 读这份适配器输出，卡片必须带候选。
	// （只断言适配器自己的输出形状，就是这次事故能活下来的原因。）
	cards := present.IdentCards(toPresentRow(got))
	if len(cards) != 1 || len(cards[0].Groups) != 2 {
		t.Fatalf("IdentCards 读不出卡片/组：%+v", cards)
	}
	for _, g := range cards[0].Groups {
		if len(g.Items) != 1 {
			t.Errorf("%s 那组候选 %d 条，要 1 条（叶子形状又不对了）：%+v", g.Key, len(g.Items), g)
		}
	}

	// 认不出来的形状给 nil，不返回半个结构
	if identityMaps(7) != nil || identityMaps(nil) != nil {
		t.Errorf("非 map 形状该给 nil")
	}
}

// toPresentRow 只为了类型好看：present.Row 就是 map[string]any。
func toPresentRow(m map[string]any) present.Row { return present.Row(m) }

// 类型化 nil 必须变成**真 nil**：`any((*float64)(nil)) != nil`，
// 而 present 里 `v == nil`、`isUndef(v)` 那一堆判断就靠这个（否则缺失值会打成 "<nil>"）。
func TestAdaptValueNormalizesContainersAndTypedNil(t *testing.T) {
	type row struct {
		Up   *float64 `json:"up"`
		Vs   []string `json:"vs"`
		M    map[string]any
		Keep any `json:"keep"`
	}
	x := 1.5
	m := anyMap(&row{Up: nil, Vs: []string{"高度", "量"}, M: map[string]any{"k": 1}, Keep: (*adaptIdentity)(nil)})
	if m["up"] != nil {
		t.Errorf("nil 指针没变成真 nil：%#v", m["up"])
	}
	list, ok := m["vs"].([]any)
	if !ok || len(list) != 2 || list[0] != "高度" {
		t.Errorf("[]string 没归一成 []any：%T %#v", m["vs"], m["vs"])
	}
	if _, bad := m["keep"]; !bad || m["keep"] != nil {
		t.Errorf("列表/字段里的类型化 nil 没清掉：%#v", m["keep"])
	}
	if mm, ok := m["M"].(map[string]any); !ok || mm["k"] != 1 {
		t.Errorf("map 值没归一：%T %#v", m["M"], m["M"])
	}
	// nil 切片给 nil（JSON 是 null），别留个空切片冒充「有但都空」
	var nilSlice []string
	if v := adaptValue(nilSlice); v != nil {
		t.Errorf("nil 切片该给 nil，给了 %#v", v)
	}
	_ = x
}
