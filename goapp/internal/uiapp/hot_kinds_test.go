package uiapp

// hot_kinds_test.go —— 2026-12-02 两处界面变化之后钉住四件事：
//   ① 页签名「概念100日走势」改名「板块走势」（这一页不再只有概念），旧标签不许以任何形式活回来；
//   ② 板块热度页三个子页按钮（概念/风格/行业），且只有一个是选中档；
//   ③ 板块走势的 60 秒闸门覆盖**三档**热度榜：只换行业档必须重取，
//      而在热度页切显示档位不得造成虚假重取（两种错一边多打站点、一边永远不刷）；
//   ④ 排障小字与导出文件名都说得出当前是哪一档（三档共用一张 hot 表，不说就是猜谜）。
//
// ①②用**辅助功能树**数（读屏器看到的与用户看到的应当是同一件事，比数像素稳），
// 选中档另用强调色像素带作证；③④是纯决策，最好测。

import (
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	"dingpan/internal/api"
	"dingpan/internal/present"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TestTabLabelsAreThePublishedOnes 页签标签是发布口径：一字不差，且旧标签消失。
// `--ui-tab` 按标签字符串匹配（state.go::setTabByName），所以改名等于改了命令行契约 ——
// 旧标签必须**匹配不上**并留下那句「不在页签表里」的日志，不能悄悄映射过去。
func TestTabLabelsAreThePublishedOnes(t *testing.T) {
	want := []string{
		"涨停列表", "晋级率曲线", "板块热度", "板块走势", "周期相位",
		"辨识度·信号", "情绪温度", "事件流", "日志",
	}
	got := tabs()
	if len(got) != len(want) {
		t.Fatalf("页签数量 %d，应为 %d：%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 个页签 = %q，应为 %q", i+1, got[i], want[i])
		}
	}
	m := newModel(nil, nil)
	if !m.setTabByName("板块走势") {
		t.Errorf("切不到「板块走势」（--ui-tab 的匹配口径就是标签字符串）：%v", m.tabsOn)
	}
	if m.setTabByName("概念100日走势") {
		t.Errorf("旧标签「概念100日走势」还能切过去：改名没改干净")
	}
}

// TestHotTabHasThreeSubButtons 热度页正好三个子页按钮，且只有当前档画成选中（PrimaryButton）。
// 「有数据但画的是另一档」这次最容易犯（后端以前会把未知 kind 当概念榜），所以
// 按钮数与「强调色只出现一处」都要钉。
func TestHotTabHasThreeSubButtons(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	if !u.m.setTabByName(tabHot) {
		t.Fatalf("切不到 %q", tabHot)
	}
	tt := ui.NewTester(func() {
		applyBrandTheme()
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { u.hotTab() })
	}, 1200, 320)
	tt.Frame()

	names := map[string]int{}
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleButton {
			names[a.Name]++
		}
	}
	for _, want := range []string{"概念板块", "风格板块", "行业板块"} {
		if names[want] != 1 {
			t.Errorf("子页按钮 %q 应当正好一个，得 %d（全部按钮=%v）", want, names[want], names)
		}
	}
	if len(names) != 3 {
		t.Errorf("热度页这一行应当只有三个子页按钮，实得 %v", names)
	}

	// 选中档只有一个：强调色（ColAcc #5aa9e6）的像素量在两档下应当相当且都非零。
	// 只有主按钮吃这个色，两处都亮就说明两个按钮同时被画成选中档。
	all := func(x, y int) bool { return true }
	accConcept := countNearIn(tt.Image(), ColAcc, 24, all)
	if accConcept == 0 {
		t.Errorf("概念档没画出选中按钮（强调色像素 0 个）")
	}
	if err := tt.Click("行业板块"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if u.m.hotKind != api.KindIndustry || !tt.HasText("行业互斥") {
		t.Fatal("点击行业后没有更新说明")
	}
	accIndustry := countNearIn(tt.Image(), ColAcc, 24, all)
	if accIndustry == 0 {
		t.Errorf("行业档没画出选中按钮（强调色像素 0 个）")
	}
	if diff := accConcept - accIndustry; diff > accConcept/4 || diff < -accIndustry/4 {
		t.Errorf("两档下选中按钮的强调色量差太多（概念 %d vs 行业 %d）：像是画了两个选中档或没画", accConcept, accIndustry)
	}
	if img := tt.Image(); img == nil || img.Bounds() == (image.Rectangle{}) {
		t.Errorf("行业档没画出帧")
	}
}

// TestHotKindNoteIsPainted 行业档的口径小字必须画上（行业互斥与概念可重叠不可横比）。
func TestHotKindNoteIsPainted(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	u.m.setTabByName(tabHot)
	u.m.hotKind = api.KindIndustry
	tt := ui.NewTester(func() {
		applyBrandTheme()
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { u.hotTab() })
	}, 1200, 320)
	tt.Frame()
	var joined strings.Builder
	for _, a := range tt.AccessAll() {
		joined.WriteString(a.Name)
		joined.WriteByte('|')
	}
	txt := joined.String()
	if !strings.Contains(txt, "行业互斥") {
		t.Errorf("行业档少了口径小字（辅助功能树里没有「行业互斥」）：%s", txt)
	}
	if !strings.Contains(txt, present.HotKindNote(api.KindIndustry)) {
		t.Errorf("口径小字与 present.HotKindNote 不一致：%s", txt)
	}
}

// TestHotPlanRefetchesOnKindSwitch 热度页只取当前档；切档立刻重取（不等 20 秒 TTL）。
func TestHotPlanRefetchesOnKindSwitch(t *testing.T) {
	m := newModel(nil, nil)
	if !m.setTabByName(tabHot) {
		t.Fatalf("切不到 %q", tabHot)
	}
	t0 := time.Now()
	p := m.buildPlan(t0)
	if len(p.hotKinds) != 1 || p.hotKinds[0] != api.KindConcept {
		t.Fatalf("首拍应只取概念档，得 %v", p.hotKinds)
	}
	// 假装这一拍已落地（照 shell.go：hotAt + hotKindFetched 一起记）。
	m.hotAt, m.hotKindFetched = t0, api.KindConcept
	if p2 := m.buildPlan(t0.Add(5 * time.Second)); p2.hotKinds != nil {
		t.Errorf("TTL 内又取了一遍（hotKinds=%v）：热度页的 20 秒闸门没起作用", p2.hotKinds)
	}
	m.hotKind = api.KindIndustry
	p3 := m.buildPlan(t0.Add(6 * time.Second))
	if len(p3.hotKinds) != 1 || p3.hotKinds[0] != api.KindIndustry {
		t.Errorf("切到行业档必须立刻重取，得 %v", p3.hotKinds)
	}
}

// hotRowsForTest 拼一份热度榜行（指纹只吃 name/cnt 两个键）。
func hotRowsForTest(prefix string, cnts ...int) []map[string]any {
	out := make([]map[string]any, 0, len(cnts))
	for i, c := range cnts {
		out = append(out, map[string]any{"name": fmt.Sprintf("%s%d", prefix, i), "cnt": c})
	}
	return out
}

// TestTrendGateSeesAllThreeKinds 板块走势页的 60 秒闸门：
//   - 首拍必取（空榜也要试一次）；
//   - **只换行业档** ⇒ 指纹必须变 ⇒ 重取（只喂 concept 的话这一档永远不刷，正是本次最容易漏的那处）；
//   - 在热度页把显示档位从概念切到行业（名单一个字没变）⇒ **不得**虚假重取
//     （一轮 75 个板块的 0x052d 不能白打）。
func TestTrendGateSeesAllThreeKinds(t *testing.T) {
	m := newModel(nil, nil)
	if !m.setTabByName(tabTrend) {
		t.Fatalf("切不到 %q", tabTrend)
	}
	t0 := time.Now()
	feed := func(c, s, i []map[string]any) {
		m.hotByKind[api.KindConcept] = c
		m.hotByKind[api.KindStyle] = s
		m.hotByKind[api.KindIndustry] = i
	}
	feed(hotRowsForTest("概", 5, 3), hotRowsForTest("风", 9), hotRowsForTest("行", 4))

	p := m.buildPlan(t0)
	if len(p.hotKinds) != len(hotKinds) {
		t.Errorf("走势页这一拍要取全部三档（指纹要用合并名单），得 %v", p.hotKinds)
	}
	if !p.trend {
		t.Fatal("首拍应安排一次板块日K（闸门从没比过就算变化）")
	}
	if got := m.buildPlan(t0.Add(30 * time.Second)); got.trend {
		t.Errorf("60 秒闸门没到点就重取了")
	}
	// 只动行业档的只数 ⇒ 必须重取。
	feed(hotRowsForTest("概", 5, 3), hotRowsForTest("风", 9), hotRowsForTest("行", 7))
	if got := m.buildPlan(t0.Add(61 * time.Second)); !got.trend {
		t.Errorf("只换行业档，走势页没重取：指纹还只覆盖概念档")
	}
	// 只换热度页显示档位（名单没动）⇒ 不得重取。
	m.hotKind = api.KindIndustry
	if got := m.buildPlan(t0.Add(122 * time.Second)); got.trend {
		t.Errorf("在热度页切了显示档位就触发走势页重取（虚假变化，一轮 75 个请求白打）")
	}
	// 少一档（快照里还没有行业榜）也要当成变化：宁可多取一轮。
	m.hotByKind[api.KindIndustry] = nil
	if got := m.buildPlan(t0.Add(183 * time.Second)); !got.trend {
		t.Errorf("行业档从有到无，指纹却没变")
	}
}

// TestHotDiagLineSaysTheKind 页脚那行排障小字要写得出当前是哪一档（三档共用表名 hot）。
func TestHotDiagLineSaysTheKind(t *testing.T) {
	for _, tc := range []struct {
		kind, want string
	}{
		{api.KindConcept, "表=hot/概念"}, {api.KindStyle, "表=hot/风格"}, {api.KindIndustry, "表=hot/行业"},
	} {
		u := &uiRuntime{m: newModel(nil, nil)}
		u.m.setTabByName(tabHot)
		u.m.hotKind = tc.kind
		line := u.diagLine()
		if !strings.Contains(line, tc.want) {
			t.Errorf("%s 档的排障小字少了档名：%s", tc.kind, line)
		}
	}
}

// TestCSVTableNameCarriesHotKind 热度页导出的文件名要带档名：三档导出的表列一模一样，
// 不带档名就是三个同名文件，现场分不出谁是谁。其它页不变。
func TestCSVTableNameCarriesHotKind(t *testing.T) {
	m := newModel(nil, nil)
	m.setTabByName(tabHot)
	for kind, want := range map[string]string{
		api.KindConcept:  "hot_concept",
		api.KindStyle:    "hot_style",
		api.KindIndustry: "hot_industry",
	} {
		m.hotKind = kind
		if got := m.csvTable(); got != want {
			t.Errorf("%s 档导出名 = %q，应为 %q", kind, got, want)
		}
	}
	m.setTabByName(tabTrend)
	if got := m.csvTable(); got != "trend" {
		t.Errorf("走势页导出名不该带档，得 %q", got)
	}
}

// TestDiagLineFlagsUnfinishedSweep 排障小字要分得清第三种「表里没几只」：当日候选扫描没取全
// （2026-12-02 现场：盘后启动第一拍五档 0 回包 ⇒ 表停在 8 行）。
// 那既不是"今天只有 8 只涨停"，也不是"界面没画出来"——下一轮会自己补上。
func TestDiagLineFlagsUnfinishedSweep(t *testing.T) {
	u := &uiRuntime{m: newModel(nil, nil)}
	line := func(status map[string]any) string {
		u.m.status = status
		return u.diagLine()
	}
	if got := line(map[string]any{"cand_ok": false}); !strings.Contains(got, "行情未扫全") {
		t.Errorf("cand_ok=false 时小字没标出行情残缺：%s", got)
	}
	for _, st := range []map[string]any{{"cand_ok": true}, {}, nil} {
		if got := line(st); strings.Contains(got, "行情未扫全") {
			t.Errorf("status=%v 时不该标行情残缺：%s", st, got)
		}
	}
}

// TestJumpToTrendUsesKindPrefixedKey 热度页双击 → 走势页选中同一行，用的是 `类型|板块名`。
// 现场（三级口径那天的实测宇宙）：聚氨酯/跨境电商/燃料电池 三个名字同时是概念名与行业名；
// 按 name 选会在两档之间选错行。
func TestJumpToTrendUsesKindPrefixedKey(t *testing.T) {
	u := newRefreshRuntime()
	m := u.m
	m.setTabByName(tabHot)
	m.hotKind = api.KindIndustry
	m.hotGrid.SetAll([]present.Row{{"name": "聚氨酯", "kind": api.KindIndustry}})
	m.trendGrid.SetAll([]present.Row{
		{"key": api.TrendRowKey(api.KindConcept, "聚氨酯"), "kind": api.KindConcept, "name": "聚氨酯", "code": "880587"},
		{"key": api.TrendRowKey(api.KindIndustry, "聚氨酯"), "kind": api.KindIndustry, "name": "聚氨酯", "code": "881035"},
	})
	tt := ui.NewTester(u.view, 1520, 920)
	tt.Frame()
	r, ok := tt.Find("聚氨酯")
	if !ok {
		t.Fatal("热度表没有显示行业名称")
	}
	tt.ClickCount(r.Center(), 2)
	tt.Frame()
	if m.tabsOn[m.tab] != tabTrend {
		t.Fatalf("双击后没切到 %q（现在在 %q）", tabTrend, m.tabsOn[m.tab])
	}
	sel := m.trendGrid.Selected()
	if sel == nil {
		t.Fatal("双击后走势页没选中任何行")
	}
	if present.Str(sel["kind"]) != api.KindIndustry || present.Str(sel["code"]) != "881035" {
		t.Errorf("选中了别的档的那一行：%+v（当前档=%s）", sel, m.hotKind)
	}
}
