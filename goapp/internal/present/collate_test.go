package present

import (
	"sort"
	"strings"
	"testing"
)

// 拼音排序（2026-11-30 定调：界面按拼音，因为界面上一直是浏览器在排）。
// 非 Windows 上口径退回字节序，这些断言会 Skip —— 别把那边的结果当口径。
func TestPinyinCollation(t *testing.T) {
	if CollateKind() != "zh-pinyin-nls" {
		t.Skipf("当前排序口径 = %s（拼音序要 Windows NLS）", CollateKind())
	}

	// 拼音：大(dà) < 高(gāo) < 机(jī) < 数(shù)
	// 字节序会排成：大(U+5927) < 机(U+673A) < 数(U+6570) < 高(U+9AD8) —— 一眼就不对
	asc := []string{"数", "机", "高", "大"}
	sort.SliceStable(asc, func(i, j int) bool { return cmpStr(asc[i], asc[j]) < 0 })
	if got := strings.Join(asc, ""); got != "大高机数" {
		t.Errorf("拼音升序 = %s, 应为 大高机数", got)
	}

	// 城市名（概念/板块名里最常见的字）：北 běi < 成 chéng < 广 guǎng < 上 shàng
	city := []string{"上海", "广州", "成都", "北京"}
	sort.SliceStable(city, func(i, j int) bool { return cmpStr(city[i], city[j]) < 0 })
	if got := strings.Join(city, " "); got != "北京 成都 广州 上海" {
		t.Errorf("城市拼音升序 = %s", got)
	}

	// 首字相同则比下一字：东方 < 东海 < 东京（dōng fāng / dōng hǎi / dōng jīng）
	east := []string{"东京", "东海", "东方"}
	sort.SliceStable(east, func(i, j int) bool { return cmpStr(east[i], east[j]) < 0 })
	if got := strings.Join(east, " "); got != "东方 东海 东京" {
		t.Errorf("同首字续排 = %s", got)
	}

	// ASCII 在中文字符之前（两种口径都这样，钉住免得以后误判）
	if cmpStr("AI应用", "算力") >= 0 {
		t.Error("拉丁开头应排在汉字之前")
	}

	// 数字串仍是**字典序**（`代码`列按 code 排就是字典序，与 JS localeCompare 一致）：
	// "10" 在 "9" 前。要按数值排，那一列得是数字类型（见 cmpVals 的数字分支）。
	if cmpStr("10", "9") >= 0 {
		t.Error(`代码列字典序："10" 应在 "9" 之前`)
	}
	if cmpVals("002613", "600110") >= 0 {
		t.Error("深市代码应排在上海代码之前")
	}
}

// 换口径必须能看见（这条不 Skip：字节序/拼音序都得报告得出来）。
func TestCollateKindIsReported(t *testing.T) {
	k := CollateKind()
	if k != "zh-pinyin-nls" && k != "bytes" {
		t.Errorf("CollateKind() = %q，只应有 zh-pinyin-nls / bytes", k)
	}
	t.Logf("排序口径 = %s", k)
	// **只有两边都是数字才按数值比**；混合类型退回文本比较（table.js 就是这么写的，
	// 别在这里顺手"改进"，否则同一列遇到脏值时两边行为不同）
	if cmpVals(9.0, 10.0) >= 0 {
		t.Error("数字列必须按数值比")
	}
	if cmpVals(2.0, "10") <= 0 {
		t.Error("数字 vs 文本 → 按文本比（\"10\" < \"2\"），与 JS 一致")
	}
}

// 排序得是稳定的：同值行保持上一轮的顺序（table.js 依赖这点，用户才不会看到行乱跳）。
func TestResortIsStableForTies(t *testing.T) {
	g := NewGrid(RowColumns(), "code")
	g.SetAll([]Row{
		{"code": "A", "name": "同名单元", "board_type": "首板"},
		{"code": "B", "name": "同名单元", "board_type": "首板"},
		{"code": "C", "name": "同名单元", "board_type": "首板"},
	})
	for i := 0; i < 5; i++ {
		g.Sort("board_type") // 反复点同一列：值全同 → 顺序不该洗牌
		got := keys(g.Rows())
		if strings.Join(got, "") != "ABC" && strings.Join(got, "") != "CBA" {
			t.Fatalf("第 %d 次点列头后顺序乱套了：%v", i+1, got)
		}
	}
}
