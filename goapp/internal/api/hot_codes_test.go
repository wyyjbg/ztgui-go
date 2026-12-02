package api

// 板块热度的「代表个股」必须与热度同一个来源（2026-12-01 现场：信息安全 热度 6、个股空白）。
//
// 老写法把行上**已截断的显示列** concept_blocks/style_blocks 反解回来当成员表（Python
// zt_gui.py:1990-1993 就是这么干的），显示列只留前 5 个板块名，其余进 `…(+27)` ——
// 于是「只在被截掉那部分里出现」的板块有热度、没有个股；概念/风格两列还共用一个字典，
// 名单能混进**根本没被计入热度**的票。这里钉住改完的四条性质。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"dingpan/internal/blocks"
	"dingpan/internal/em"
	"dingpan/internal/engine"
	"dingpan/internal/present"
	"dingpan/internal/tdx"
	"dingpan/internal/trend"
)

// fakeBlocks 代码 -> 板块归属（ConceptAll / StyleAll 多对多，Industry **一对一**）。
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
		bl[code] = engine.Blocks{ConceptAll: all, StyleAll: []string{"昨日涨停"}, Industry: "半导体"}
		// 显示列就是引擎截断出来的样子：前 5 个 + …(+N)，里面没有 hidden
		cell := strings.Join(append([]string{}, pad[:5]...), "、") + "…(+" + strconv.Itoa(len(all)-5) + ")"
		rows = append(rows, hotRow{Code: code, Name: "票" + string(rune('A'+i)),
			Status: "sealed", Seal: seal, ConceptBlocks: cell, StyleBlocks: "昨日涨停"})
	}
	// 一只炸板的也属该概念（封单很大）：不能混进代表个股，因为它没被计入热度
	bl["z0001"] = engine.Blocks{ConceptAll: append(append([]string{}, pad...), hidden), StyleAll: nil, Industry: "半导体"}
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

// TestHotStyleKindSeparate 三档各查各的列：概念看 ConceptAll、风格看 StyleAll、
// 行业看 Industry（单值）。hidden 只在概念里的不能进风格榜，反之也一样。
func TestHotStyleKindSeparate(t *testing.T) {
	bl := fakeBlocks{
		"c1": engine.Blocks{ConceptAll: []string{"信息安全"}, StyleAll: []string{"昨日涨停"}, Industry: "软件服务"},
		"c2": engine.Blocks{ConceptAll: []string{"信息安全"}, StyleAll: []string{"昨日涨停"}, Industry: "软件服务"},
	}
	rows := []hotRow{
		{Code: "c1", Name: "甲", Status: "sealed", Seal: 2e8, ConceptBlocks: "信息安全", StyleBlocks: "昨日涨停"},
		{Code: "c2", Name: "乙", Status: "sealed", Seal: 1e8, ConceptBlocks: "信息安全", StyleBlocks: "昨日涨停"},
	}
	for _, kind := range hotKinds {
		got := buildHotBlocks(rows, bl, kind)
		for _, r := range got {
			nm := r["name"].(string)
			if kind != KindConcept && nm == "信息安全" {
				t.Errorf("%s 榜里出现了只有概念归属的板块 %q", kind, nm)
			}
			if kind != KindStyle && nm == "昨日涨停" {
				t.Errorf("%s 榜里出现了只有风格归属的板块 %q", kind, nm)
			}
			if kind == KindIndustry && nm != "软件服务" {
				t.Errorf("%s 榜里出现了 %q，行业榜只该按 Industry 分组", kind, nm)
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

// flatHot 一份热度榜压成一行字符串（比两个口径是否同一份结果，别按 map 顺序比）。
func flatHot(rows []map[string]any) string {
	parts := make([]string, 0, len(rows))
	for _, r := range rows {
		parts = append(parts, fmt.Sprintf("%v|%v|%v", r["name"], r["cnt"], r["codes"]))
	}
	return strings.Join(parts, ";")
}

// hotEngineFromRows 把一批 hotRow 写成 `state_<date>.json` 再 LoadState 回一台引擎。
// 为什么要绕这一圈：`RowsForOutput` 只认插入序 `stateOrder`（未导出），api 侧直接往
// `m.State` 塞行它看不见 ⇒ 快照会算出三张空表，「每一档都发布了」这件事就白测。
func hotEngineFromRows(t *testing.T, bl engine.BlocksProvider, rows []hotRow) *engine.Engine {
	t.Helper()
	dir := t.TempDir()
	o := EngineOptions()
	o.Date = "20261201"
	o.OutDir = dir
	o.Fresh = false
	m := engine.New(o)
	stocks := map[string]any{}
	for _, r := range rows {
		stocks[r.Code] = map[string]any{
			"code": r.Code, "name": r.Name, "status": r.Status, "seal_amount": r.Seal,
			"first_touch": "09:40:00", "first_seal": "10:00:00", "last_seal": "14:55:00",
		}
	}
	body, err := json.Marshal(map[string]any{"date": "20261201", "stocks": stocks})
	if err != nil {
		t.Fatalf("造状态夹具：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state_20261201.json"), body, 0o644); err != nil {
		t.Fatalf("写状态夹具：%v", err)
	}
	if err := m.LoadState(); err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if len(m.RowsForOutput()) != len(rows) {
		t.Fatalf("状态夹具只回来 %d 行（要 %d）——RowsForOutput 的过滤条件变了，用例得跟着改",
			len(m.RowsForOutput()), len(rows))
	}
	m.Bl = bl
	return m
}

// withEmptyHotSnapshot 把全局热度快照摘掉（测「就地算」那条路时用），跑完还原。
func withEmptyHotSnapshot(t *testing.T) {
	t.Helper()
	hotSnapMu.Lock()
	saved := hotSnapV
	hotSnapV = nil
	hotSnapMu.Unlock()
	t.Cleanup(func() {
		hotSnapMu.Lock()
		hotSnapV = saved
		hotSnapMu.Unlock()
	})
}

// hotFixture 三档都有归属的一批行（含炸板/触板行、以及行业缺失的三种写法）。
// 概念故意重叠（每行两个概念）⇒ 概念榜 Σcnt 会**超过**封板只数，行业榜必须刚好等于。
func hotFixture() (fakeBlocks, []hotRow) {
	bl := fakeBlocks{}
	var rows []hotRow
	sealed := 0
	add := func(code, name, status, ind string, conceptN int, seal float64) {
		cs := []string{"大盘股"}
		for i := 0; i < conceptN; i++ {
			cs = append(cs, fmt.Sprintf("概念%d", i))
		}
		bl[code] = engine.Blocks{ConceptAll: cs, StyleAll: []string{"昨日涨停"}, Industry: ind}
		rows = append(rows, hotRow{Code: code, Name: name, Status: status, Seal: seal,
			ConceptBlocks: strings.Join(cs, "、"), StyleBlocks: "昨日涨停"})
		if status == "sealed" {
			sealed++
		}
	}
	add("a00001", "半导体甲", "sealed", "半导体", 1, 3e8)
	add("a00002", "半导体乙", "sealed", "半导体", 1, 2e8)
	add("a00003", "半导体丙", "sealed", "半导体", 2, 1e8)
	add("a00004", "聚氨酯甲", "sealed", "聚氨酯", 1, 5e8)
	add("a00005", "聚氨酯乙", "sealed", "聚氨酯", 1, 4e8)
	add("a00006", "光电甲", "sealed", "光电", 1, 6e8)
	// 行业缺失的三种写法：'-'、空串、纯空格 —— 都得归 %s 桶，否则 Σcnt 少于封板只数且没人解释差在哪
	add("a00007", "没行业甲", "sealed", "-", 1, 7e8)
	add("a00008", "没行业乙", "sealed", "", 1, 8e8)
	add("a00009", "没行业丙", "sealed", "   ", 1, 9e8)
	// 不数进来的两行：炸板与触板（它们有行业归属，但热度只数 sealed）
	add("a00010", "炸板半导体", "fall", "半导体", 1, 99e8)
	add("a00011", "触板半导体", "touch", "半导体", 1, 0)
	return bl, rows
}

// TestHotBlocksIndustryKind 第三档「行业板块」的口径钉子（2026-12-02）。
//
// 现场问题：这一档以前不存在，界面上多一个按钮时会静默拿到**概念榜**（老代码
// `style := kind == "style"`，其余一律当概念）——有数据、画得出来、像素用例全绿，
// 其实一档都不是行业口径。所以这里钉死四件事：
//
//	① 分组只看 `Blocks.Industry`（**单值**，一只票只有一条行业），不是 ConceptAll/StyleAll；
//	② 只数 `status=="sealed"` 的行；
//	③ 每档前 25、排 (-cnt, name)；
//	④ 行业互斥 ⇒ Σcnt == 当日封板只数（含「未标行业」桶），这一点与概念/风格**必须**不同。
func TestHotBlocksIndustryKind(t *testing.T) {
	t.Run("按 Industry 单值分组", func(t *testing.T) {
		bl, rows := hotFixture()
		sealed := 0
		for _, r := range rows {
			if r.Status == "sealed" {
				sealed++
			}
		}
		got := buildHotBlocks(rows, bl, KindIndustry)

		want := []struct {
			name string
			cnt  int
		}{
			{"半导体", 3}, {hyUnlabeled, 3}, {"聚氨酯", 2}, {"光电", 1},
		}
		if len(got) != len(want) {
			t.Fatalf("行业榜 %d 行，要 %d 行：%v", len(got), len(want), names(got))
		}
		sum := 0
		for i, w := range want {
			if got[i]["name"] != w.name || got[i]["cnt"].(int) != w.cnt {
				t.Errorf("第 %d 行 = %v/%v，要 %q/%d（排序 (-cnt, name)；未标行业的桶名必须是 %q）",
					i, got[i]["name"], got[i]["cnt"], w.name, w.cnt, hyUnlabeled)
			}
			sum += got[i]["cnt"].(int)
		}
		// ④ 行业互斥：各组相加就是封板只数。多算/漏算/重叠都会在这里露出来。
		if sum != sealed {
			t.Errorf("Σcnt=%d，要等于当日封板只数 %d（行业一对一 ⇒ 互斥；概念/风格才会超）", sum, sealed)
		}
		// 只数 sealed：炸板/触板那两行的行业不许混进来（半导体 3 而不是 5）
		for _, r := range got {
			if r["name"] == "半导体" && r["cnt"].(int) != 3 {
				t.Errorf("半导体 cnt=%v，要 3（炸板/触板那两行不该计入热度）：%v", r["cnt"], names(got))
			}
			if strings.Contains(r["codes"].(string), "炸板半导体") ||
				strings.Contains(r["codes"].(string), "触板半导体") {
				t.Errorf("%q 的代表个股里混进了未封板的行：%v", r["name"], r["codes"])
			}
			// cnt>0 ⇒ codes 非空，且列出的只数 = min(6, cnt)
			c := r["cnt"].(int)
			if c > 0 && r["codes"].(string) == "" {
				t.Errorf("%q：热度 %d 却没有代表个股（就是 2026-12-01「信息安全」那个现场）", r["name"], c)
			}
			if n := len(strings.Fields(r["codes"].(string))); c > 0 && n != min(c, 6) {
				t.Errorf("%q：代表个股 %d 个，要 min(6,%d)：%q", r["name"], n, c, r["codes"])
			}
		}

		// 断 ≠ 概念榜：两榜的板块名集合不许重合（行业名与概念名可能**同名**，
		// 但「谁算几个」完全不同；概念重叠 ⇒ Σcnt 必然大于封板只数）。
		concept := buildHotBlocks(rows, bl, KindConcept)
		csum := 0
		for _, r := range concept {
			csum += r["cnt"].(int)
		}
		if csum <= sealed {
			t.Errorf("概念榜 Σcnt=%d ≤ 封板只数 %d：概念是多对多，相加必须**超过**只数（拿到的其实是行业榜？）",
				csum, sealed)
		}
		if flatHot(concept) == flatHot(got) {
			t.Errorf("行业榜与概念榜一模一样 ⇒ kind 没起作用：%v", names(got))
		}
		for _, r := range got {
			for _, c := range concept {
				if r["name"] == c["name"] {
					t.Errorf("行业榜与概念榜出现了同名同组 %q（分组来源串了）", r["name"])
				}
			}
		}
	})

	t.Run("每档前 25 且按 (-cnt,name) 排", func(t *testing.T) {
		bl := fakeBlocks{}
		var rows []hotRow
		n := 0
		add := func(ind string, cnt int) {
			for i := 0; i < cnt; i++ {
				code := fmt.Sprintf("6%05d", n)
				n++
				bl[code] = engine.Blocks{Industry: ind}
				rows = append(rows, hotRow{Code: code, Name: fmt.Sprintf("票%05d", n),
					Status: "sealed", Seal: float64(n) * 1e6})
			}
		}
		for i := 1; i <= 30; i++ {
			add(fmt.Sprintf("行业%02d", i), 1) // 30 组各 1 只（并列，按 name 升序定先后）
		}
		add("行业90", 3)
		add("行业91", 2)
		got := buildHotBlocks(rows, bl, KindIndustry)
		if len(got) != hotTopN {
			t.Fatalf("行业榜 %d 行，要每档只留前 %d 行（共 32 组）：%v", len(got), hotTopN, names(got))
		}
		want := []string{"行业90", "行业91"}
		for i := 1; i <= hotTopN-2; i++ { // 并列的按 name 升序补到 25 行，后面 5 组被切掉
			want = append(want, fmt.Sprintf("行业%02d", i))
		}
		for i := range want {
			if got[i]["name"] != want[i] {
				t.Fatalf("第 %d 行 = %v，要 %v（(-cnt, name) + 前 25）：%v",
					i, got[i]["name"], want[i], names(got))
			}
		}
		if len(strings.Fields(got[0]["codes"].(string))) != 3 {
			t.Errorf("行业90 代表个股 %q，要 3 只", got[0]["codes"])
		}
	})
}

// TestHotBlocksUnknownKindIsEmpty 未知 kind 必须给**空表**，不许静默回退成概念榜。
//
// 现场问题（2026-12-02 加第三档时改的）：`buildHotBlocks` 以前是 `style := kind=="style"`，
// 任何别的 kind 都按概念榜算。界面多点一个按钮／kind 传错（拼写、大小写、空串）
// 就拿到一张「看起来正常」的概念表：有数据、画得出来、像素用例全绿，其实一档都不是那个口径。
// 这一条把两条路都钉住：就地算（bl）与每轮快照（hotSnapRows）。
func TestHotBlocksUnknownKindIsEmpty(t *testing.T) {
	bl, rows := hotFixture()
	// 先确认三档本身都有数据：否则「空」是因为没数据，而不是因为不认这一档
	for _, kind := range hotKinds {
		if len(buildHotBlocks(rows, bl, kind)) == 0 {
			t.Fatalf("%s 榜本身是空的，这条用例就没意义了", kind)
		}
	}
	bad := []string{"nope", "", " ", "Concept", "CONCEPT", "hy", "industri", "concepts", "行业", "板块"}
	for _, kind := range bad {
		if got := buildHotBlocks(rows, bl, kind); len(got) != 0 {
			t.Errorf("buildHotBlocks(%q) 给了 %d 行（要 0 行）：%v", kind, len(got), names(got))
		}
	}

	withEmptyHotSnapshot(t)
	m := hotEngineFromRows(t, bl, rows)
	s := fakeSource(m, nil) // 循环没跑、没有快照 ⇒ 绑定走「就地算」那条路
	for _, kind := range hotKinds {
		if len(s.HotBlocks(kind)) == 0 {
			t.Fatalf("绑定读 %s 榜是空的", kind)
		}
	}
	for _, kind := range []string{"nope", ""} {
		got := s.HotBlocks(kind)
		if got == nil {
			t.Errorf("HotBlocks(%q) 给了 nil，前端要的是空数组", kind)
			continue
		}
		if len(got) != 0 {
			t.Errorf("HotBlocks(%q) 给了 %d 行（要 0）：%v", kind, len(got), names(got))
		}
	}

	// 快照那条路：快照里只有三档 ⇒ 未知 kind 读到 nil，绑定据此给空表（不是概念榜）
	s.runPanesSnapshots(m)
	if v := hotSnapRows("nope"); v != nil {
		t.Errorf("hotSnapRows(nope) = %d 行，要 nil（快照按 kind 存，不认识的档不许有值）", len(v))
	}
	if got := s.HotBlocks("nope"); len(got) != 0 {
		t.Errorf("快照在手时 HotBlocks(nope) 给了 %d 行（要 0）：%v", len(got), names(got))
	}
	// App 绑定出去给前端的也必须是空数组（不是 nil，也不是概念榜那一套）
	app := NewApp(nil, s)
	if v := app.HotBlocks("nope"); v == nil || len(v) != 0 {
		t.Errorf("App.HotBlocks(nope) = %#v，要空数组", v)
	}
}

// TestHotSnapshotPublishesEveryKind 一轮快照必须**三档都在**，且与就地算的那份一致。
//
// 现场问题：快照以前只有 hot_c/hot_s 两份（Python publish() 同构），加第三档时最容易漏发
// ——漏发的话绑定读到 nil ⇒ 在扫描循环里退回「就地算」，那又是并发读 Engine 的同款形状
// （NameMap 那次 fatal error）；界面则是这一档整页空白。名单同理：合并后必须是三档各前 25、
// 每项带 Kind（去哪个表找指数码靠它），否则行业行会拿概念的指数码去画。
func TestHotSnapshotPublishesEveryKind(t *testing.T) {
	withEmptyHotSnapshot(t)
	bl, rows := hotFixture()
	m := hotEngineFromRows(t, bl, rows)
	s := fakeSource(m, nil)
	s.runPanesSnapshots(m)

	hotSnapMu.Lock()
	sn := hotSnapV
	hotSnapMu.Unlock()
	if sn == nil {
		t.Fatal("快照没发布")
	}
	if len(sn.tables) != len(hotKinds) {
		t.Errorf("快照里有 %d 档（要 %d 档）：%v", len(sn.tables), len(hotKinds), keysOfMap(sn.tables))
	}
	for _, kind := range hotKinds {
		if _, ok := sn.tables[kind]; !ok {
			t.Errorf("快照里缺 %s 这一档（绑定会退回就地算 Engine）：%v", kind, keysOfMap(sn.tables))
		}
	}

	// 绑定读到的必须与就地算的那份逐字一致（快照不是另一套口径）
	inplaceRows := hotRowsTyped(m.RowsForOutput())
	for _, kind := range hotKinds {
		want := flatHot(buildHotBlocks(inplaceRows, m.Bl, kind))
		if got := flatHot(s.HotBlocks(kind)); got != want {
			t.Errorf("%s 榜：快照=%s\n  就地=%s", kind, got, want)
		}
	}

	// 名单：三档各前 25 拼起来，段序 concept→style→industry，每项带 Kind/Cnt
	names := hotSnapNames()
	var want []trendName
	for _, kind := range hotKinds {
		want = append(want, trendNamesFromHot(sn.tables[kind], kind)...)
	}
	if len(names) > len(hotKinds)*hotTopN {
		t.Errorf("名单 %d 项，超过三档上限 %d", len(names), len(hotKinds)*hotTopN)
	}
	if len(names) != len(want) {
		t.Fatalf("名单 %d 项，要 %d 项（三档各前 %d）", len(names), len(want), hotTopN)
	}
	for i, w := range want {
		if names[i].Name != w.Name || names[i].Kind != w.Kind || names[i].Cnt != w.Cnt {
			t.Errorf("名单[%d] = %+v，要 %+v", i, names[i], w)
		}
	}
	// 每一档在名单里都有一段（少一档 = 走势页永远画不出那一档）
	seen := map[string]int{}
	for _, n := range names {
		seen[n.Kind]++
	}
	for _, kind := range hotKinds {
		if seen[kind] == 0 {
			t.Errorf("名单里没有 %s 档的板块：%v", kind, seen)
		}
	}
	if n := hotSnapRows("nope"); n != nil {
		t.Errorf("hotSnapRows(nope)=%d 行，要 nil", len(n))
	}
	t.Logf("快照三档齐（名单 %d 项：%v）", len(names), seen)
}

// hotSnapKindSet 已发布快照里到底带了哪几档（排序后的键集合）。
// 为什么不看 `hotSnapRows(kind)`：空表经 `append([]map[string]any(nil), tbl...)` 回来**也是 nil**
// ⇒ 读侧分不清「这一档发过、只是当日没行」与「这一档压根没发」。要钉「三档都发了」只能看 tables 本身。
func hotSnapKindSet() []string {
	hotSnapMu.Lock()
	defer hotSnapMu.Unlock()
	if hotSnapV == nil {
		return nil
	}
	out := make([]string, 0, len(hotSnapV.tables))
	for k := range hotSnapV.tables {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// hasKind 键集合里有没有这一档。
func hasKind(kinds []string, kind string) bool {
	for _, k := range kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// keysOfMap 排序后的键（报错时看得清楚）。
func keysOfMap(m map[string][]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestBlockTrendEmFallbackOnlyForConcept 东财兜底**只对概念档有效**（2026-12-02）。
//
// 现场问题：东财只有「概念板块」这一套表；风格板块（FG）东财没有对应分类，行业更是另一套名
// （hybk 短名 / f100 带 Ⅱ）。`EmMatch` 里还有 stem/fuzzy 两级近似匹配 —— 一旦让风格/行业走这条路，
// 界面上就会出现「行业·聚氨酯 画成了东财某个含『聚氨酯』的板块」这种**看着正常其实张冠李戴**的图。
// 现在宁可这一行缺失（note 里点名），也不许被近似匹配顶包。
func TestBlockTrendEmFallbackOnlyForConcept(t *testing.T) {
	resetTrendMemo()
	t.Cleanup(resetTrendMemo)
	d := &blocks.Data{
		Blocks: map[string]map[string]blocks.BlockMeta{
			"GN": {"短视频": {Index: "880901"}},
			"FG": {"题材风格": {Index: "880902"}},
		},
		HyIndex: map[string]string{"聚氨酯": "881901"},
	}
	kbars := []em.KBar{
		{D: 20261111, O: 100, C: 101, H: 102, L: 99, V: 10, A: 1000},
		{D: 20261112, O: 101, C: 103, H: 104, L: 100, V: 11, A: 1100},
		{D: 20261113, O: 103, C: 102, H: 105, L: 101, V: 12, A: 1200},
	}
	// 东财概念表里三个名字**都在**（exact 命中）：如果按 kind 放行，风格/行业也能取到东西。
	fe := &fakeEM{
		concepts: []em.Concept{{Code: "BK001", Name: "短视频"},
			{Code: "BK002", Name: "题材风格"}, {Code: "BK003", Name: "聚氨酯"}},
		bars: map[string][]em.KBar{"BK001": kbars, "BK002": kbars, "BK003": kbars},
	}
	// 7709 一个码都不给 ⇒ 只剩东财那条退路
	cli := &fixtureBarsClient{byCode: map[string][]tdx.Bar{}}
	sp := trendSpec{
		Names: []trendName{
			{Name: "短视频", Cnt: 3, Kind: KindConcept},
			{Name: "题材风格", Cnt: 2, Kind: KindStyle},
			{Name: "聚氨酯", Cnt: 1, Kind: KindIndustry},
		},
		Days: 3, Src: "auto", Online: true, Target: 20261113,
		Data: d, Cli: cli, EM: fe, Cache: &trendCache{c: trend.NewCache()},
	}
	got := buildBlockTrend(sp)
	if len(got) != 1 {
		t.Fatalf("取到 %d 行，要 1 行（只有概念档能走东财）：%v", len(got), trendRowHeads(got))
	}
	r := got[0]
	if r["kind"] != KindConcept || r["via"] != "em" {
		t.Errorf("留下的是 kind=%v via=%v，要 concept/em", r["kind"], r["via"])
	}
	for _, r := range got {
		if k, _ := r["kind"].(string); k == KindStyle || k == KindIndustry {
			t.Errorf("%s 档被东财近似匹配顶包了：%+v", k, r)
		}
	}

	// 逐档再钉一遍 runBlockKline：风格/行业 7709 取不到就是 false（这一行宁可缺失）
	sp2 := sp
	for _, tc := range []struct {
		kind string
		name string
		want bool
	}{{KindConcept, "短视频", true}, {KindStyle, "题材风格", false}, {KindIndustry, "聚氨酯", false}} {
		_, ok := runBlockKline(tc.kind, tc.name, 3, "auto", sp2, cli, intPtr(20261113))
		if ok != tc.want {
			t.Errorf("runBlockKline(%q,%q) 取到=%v，要 %v", tc.kind, tc.name, ok, tc.want)
		}
	}
	// src='em'（只走东财）也一样：风格/行业那一档没有东财这条路 ⇒ 一行都不给
	spEm := sp
	spEm.Src = "em"
	if got := buildBlockTrend(spEm); len(got) != 1 || got[0]["kind"] != KindConcept {
		t.Errorf("src=em 取到 %v，要只剩概念那一行", trendRowHeads(got))
	}
}

// trendRowHeads 打印走势行头（排查用）。
func trendRowHeads(rows []map[string]any) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%v/%v/%v", r["kind"], r["name"], r["via"]))
	}
	return out
}

func intPtr(v int) *int { return &v }

// TestTrendRowKeyKeepsSameNameApart 同名跨档必须各占一行（2026-12-02 合并三档后的现场）。
//
// 「聚氨酯」既是通达信概念板块名、也是行业板块名（实测还有 跨境电商 / 燃料电池）。
// 走势页把三档并到一张表后，`present.Grid` 用 map[key] 存行：主键还是 name 的话
// 后写入的那行会**顶掉**前一行（order 里留着两把同名键，选中/增量刷新还会串）。
// 所以每行带 `key = kind|name`，Grid 主键换成它。这里从取数（两行指数码不同）一路钉到界面入口。
func TestTrendRowKeyKeepsSameNameApart(t *testing.T) {
	resetTrendMemo()
	t.Cleanup(resetTrendMemo)
	if TrendRowKey(KindConcept, "聚氨酯") == TrendRowKey(KindIndustry, "聚氨酯") {
		t.Fatal("TrendRowKey 没把 kind 分进去")
	}
	d := &blocks.Data{
		Blocks: map[string]map[string]blocks.BlockMeta{
			"GN": {"聚氨酯": {Index: "880777"}},
		},
		HyIndex: map[string]string{"聚氨酯": "881070"},
	}
	mk := func(c float64) []tdx.Bar {
		return []tdx.Bar{
			{D: "20261112", O: 100, H: 101, L: 99, C: 100, Up: 10, Down: 20},
			{D: "20261113", O: 100, H: 105, L: 99, C: c, Up: 30, Down: 40},
		}
	}
	cli := &fixtureBarsClient{byCode: map[string][]tdx.Bar{
		"880777": mk(110), // 概念指数那条
		"881070": mk(120), // 行业指数那条：同一个板块名，不同的一根线
	}}
	sp := trendSpec{
		Names: []trendName{
			{Name: "聚氨酯", Cnt: 4, Kind: KindConcept},
			{Name: "聚氨酯", Cnt: 2, Kind: KindIndustry},
		},
		Days: 2, Src: "auto", Online: true, Target: 20261113,
		Data: d, Cli: cli, Cache: &trendCache{c: trend.NewCache()},
	}
	got := buildBlockTrend(sp)
	if len(got) != 2 {
		t.Fatalf("取到 %d 行，要 2 行（同名跨档不许互相顶掉）：%v", len(got), trendRowHeads(got))
	}
	if got[0]["code"] == got[1]["code"] {
		t.Errorf("两行的指数码都是 %v ⇒ memo/查表没带 kind，行业行拿到的是概念那条线", got[0]["code"])
	}
	if got[0]["key"] == got[1]["key"] {
		t.Errorf("两行 key 相同（%v）", got[0]["key"])
	}
	for i, r := range got {
		kind, _ := r["kind"].(string)
		if want := TrendRowKey(kind, "聚氨酯"); r["key"] != want {
			t.Errorf("第 %d 行 key=%v，要 %q", i, r["key"], want)
		}
	}

	// 界面入口：present.TrendRows → ViewGrid("trend")（主键=key）两行都在、且各自可寻址
	tr := make([]present.Row, 0, len(got))
	for _, r := range got {
		tr = append(tr, present.Row(r))
	}
	tr = present.TrendRows(tr)
	g := ViewGrid("trend")
	if g == nil {
		t.Fatal("ViewGrid(trend) 给 nil")
	}
	if g.Key != "key" {
		t.Errorf("走势表主键 = %q，要 \"key\"（name 在合并三档后不唯一）", g.Key)
	}
	if n := g.SetAll(tr); n != 2 {
		t.Errorf("Grid 收下 %d 行，要 2 行：%v", n, gridKeys(g))
	}
	if g.Count() != 2 || g.Visible() != 2 {
		t.Errorf("Grid 行数 data=%d visible=%d，要 2/2（少一行就是同名互相顶掉了）：%v",
			g.Count(), g.Visible(), gridKeys(g))
	}
	if !g.Has(TrendRowKey(KindConcept, "聚氨酯")) || !g.Has(TrendRowKey(KindIndustry, "聚氨酯")) {
		t.Errorf("Grid 里少了一档的同名行：%v", gridKeys(g))
	}
	for _, r := range g.Rows() {
		if r["name"] != "聚氨酯" {
			t.Errorf("行 name=%v，要 聚氨酯", r["name"])
		}
		if r["key"] == "" || r["kind"] == nil || r["kind"] == "" {
			t.Errorf("行缺 kind/key（前端跳转/选中靠这两列）：%v", r["key"])
		}
	}
	// 反证：主键换成 name 就会顶掉一行——钉的是「为什么必须是 key」。
	// 现场形状：data 里只剩 1 行（后写入的顶掉先写入的），order 里却留着 2 把同名键
	// ⇒ 界面上少一行、选中与增量刷新还会串到另一档的那条线上。
	ng := present.NewGrid(present.TrendColumns(), "name")
	if n := ng.SetAll(tr); n != 2 {
		t.Errorf("用 name 当主键时 Grid 收下 %d 行，要 2（order 里两把同名键正是现场那个形状）", n)
	}
	if ng.Count() != 1 {
		t.Errorf("用 name 当主键时 data 里 %d 行，要 1 行（同名顶掉只剩一条）", ng.Count())
	}
}

// gridKeys Grid 里的行键（排查用）。
func gridKeys(g *present.Grid) []string {
	out := make([]string, 0, g.Count())
	for _, r := range g.Rows() {
		out = append(out, fmt.Sprintf("%v", r["key"]))
	}
	return out
}
