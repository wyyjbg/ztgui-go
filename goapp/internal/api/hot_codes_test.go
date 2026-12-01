package api

// 板块热度的「代表个股」必须与热度同一个来源（2026-12-01 现场：信息安全 热度 6、个股空白）。
//
// 老写法把行上**已截断的显示列** concept_blocks/style_blocks 反解回来当成员表（Python
// zt_gui.py:1990-1993 就是这么干的），显示列只留前 5 个板块名，其余进 `…(+27)` ——
// 于是「只在被截掉那部分里出现」的板块有热度、没有个股；概念/风格两列还共用一个字典，
// 名单能混进**根本没被计入热度**的票。这里钉住改完的四条性质。

import (
	"strconv"
	"strings"
	"testing"

	"dingpan/internal/engine"
)

// fakeBlocks 代码 -> 板块归属（只用到 ConceptAll / StyleAll）。
type fakeBlocks map[string]engine.Blocks

func (f fakeBlocks) BlocksOf(code string) engine.Blocks { return f[code] }

// 现场复刻：六只票都属「信息安全」，可显示列里根本没有这三个字（被 …(+27) 截掉了）。
func TestHotCodesAndCntShareOneSource(t *testing.T) {
	hidden := "信息安全"
	pad := []string{"A1", "A2", "A3", "A4", "A5", "A6", "A7", "A8", "A9"} // 排在前面，把 hidden 挤出显示列

	bl := fakeBlocks{}
	rows := []hotRow{}
	seals := []float64{9e8, 8e8, 7e8, 6e8, 5e8, 4e8}
	for i, seal := range seals {
		code := string(rune('a'+i)) + "0001"
		all := append([]string{}, pad...)
		all = append(all, hidden)
		bl[code] = engine.Blocks{ConceptAll: all, StyleAll: []string{"昨日涨停"}}
		// 显示列就是引擎截断出来的样子：前 5 个 + …(+N)，里面没有 hidden
		cell := strings.Join(append([]string{}, pad[:5]...), "、") + "…(+" + strconv.Itoa(len(all)-5) + ")"
		rows = append(rows, hotRow{Code: code, Name: "票" + string(rune('A'+i)),
			Status: "sealed", Seal: seal, ConceptBlocks: cell, StyleBlocks: "昨日涨停"})
	}
	// 一只炸板的也属该概念（封单很大）：不能混进代表个股，因为它没被计入热度
	bl["z0001"] = engine.Blocks{ConceptAll: append(append([]string{}, pad...), hidden), StyleAll: nil}
	rows = append(rows, hotRow{Code: "z0001", Name: "炸板票", Status: "fall", Seal: 99e8,
		ConceptBlocks: strings.Join(pad[:5], "、") + "…(+5)", StyleBlocks: ""})
	// 一只只在**风格**里属 hidden 的：概念榜不能把它当成员（旧写法概念/风格共用一个字典，会串）
	bl["s0001"] = engine.Blocks{ConceptAll: []string{"别的"}, StyleAll: []string{hidden}}
	rows = append(rows, hotRow{Code: "s0001", Name: "风格票", Status: "sealed", Seal: 1e8,
		ConceptBlocks: "别的", StyleBlocks: hidden})

	got := buildHotBlocks(rows, bl, "concept")

	by := map[string]map[string]any{}
	for _, r := range got {
		by[r["name"].(string)] = r
	}
	row, ok := by[hidden]
	if !ok {
		t.Fatalf("热度榜里没有 %q：%+v", hidden, names(got))
	}
	if row["cnt"].(int) != len(seals) {
		t.Errorf("热度 = %v，要 %d（只数封板行）", row["cnt"], len(seals))
	}
	codes := row["codes"].(string)
	if codes == "" {
		t.Fatalf("热度 %d 却没有任何代表个股——就是现场那个 bug", row["cnt"])
	}
	list := strings.Fields(codes)
	if len(list) != 6 {
		t.Errorf("代表个股列了 %d 个（cnt=%d，要 min(6,cnt)=6）：%q", len(list), row["cnt"], codes)
	}
	if !strings.HasPrefix(codes, "票A(9.00亿)") {
		t.Errorf("没按封单降序：%q", codes)
	}
	if strings.Contains(codes, "炸板票") {
		t.Errorf("炸板行混进了代表个股（它没被计入热度）：%q", codes)
	}
	if strings.Contains(codes, "风格票") {
		t.Errorf("只有风格归属的行混进了概念榜成员：%q", codes)
	}
	// 通则：这一页里 cnt>0 的行，codes 一定不空，且列出的只数 = min(6, cnt)
	for _, r := range got {
		cnt, n := r["name"].(string), r["cnt"].(int)
		if n <= 0 {
			continue
		}
		got2 := strings.Fields(r["codes"].(string))
		if want := min(n, 6); len(got2) != want {
			t.Errorf("%s：热度 %d、代表个股 %d 个，要 %d 个：%q", cnt, n, len(got2), want, r["codes"])
		}
	}
}

// TestHotStyleKindSeparate 风格榜走 StyleAll：hidden 只在概念里的不能进风格榜。
func TestHotStyleKindSeparate(t *testing.T) {
	bl := fakeBlocks{
		"c1": engine.Blocks{ConceptAll: []string{"信息安全"}, StyleAll: []string{"昨日涨停"}},
		"c2": engine.Blocks{ConceptAll: []string{"信息安全"}, StyleAll: []string{"昨日涨停"}},
	}
	rows := []hotRow{
		{Code: "c1", Name: "甲", Status: "sealed", Seal: 2e8, ConceptBlocks: "信息安全", StyleBlocks: "昨日涨停"},
		{Code: "c2", Name: "乙", Status: "sealed", Seal: 1e8, ConceptBlocks: "信息安全", StyleBlocks: "昨日涨停"},
	}
	for _, kind := range []string{"concept", "style"} {
		for _, r := range buildHotBlocks(rows, bl, kind) {
			if r["name"] == "信息安全" && kind == "style" {
				t.Error("风格榜里出现了只有概念归属的板块")
			}
			if r["cnt"].(int) > 0 && r["codes"].(string) == "" {
				t.Errorf("%s 榜 %q：热度 %v 却没有代表个股", kind, r["name"], r["cnt"])
			}
		}
	}
}

func names(rows []map[string]any) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r["name"].(string)+"="+strconv.Itoa(r["cnt"].(int)))
	}
	return out
}
