package blocks

// blocks_test.go —— 板块解析 + 本程序自己的解析缓存。
//
// 2026-12-01：本机通达信一律不读。原来这份测试的入口是金标准 `testdata/golden/blocks.json`
// 里记的**通达信目录**与三个文件的 **mtime**（`bundleDir`/`HasBlocks`/`HqPath`/
// `LoadBlocks(dir,…)`/`DumpCache`/`LoadCacheFile`/`NormalizeTdxDir`）；那套 API 按要求全删了，
// 而且那份金标准仓库里从来没有（`testdata/golden` 不存在 → 这几条一直在 known-failing 基线里）。
// 现在改成直接吃仓库根的**冻结夹具** `tdx\T0002\hq_cache\` 四个文件：
//   - 测试用 os.ReadFile 把字节读进 `Files`（这是测试数据，不是生产路径；生产只有
//     `FetchOnlineFiles` 这一条来源，见 blocks.go 顶部注释）；
//   - 解析走唯一入口 `LoadBlocksFromFiles`；
//   - 缓存走 `writeCache` + `LoadStaleCache` + `BuildSig`（内容指纹，前缀 `CacheVer:`，当前 v6）。
//
// 下面写死的计数与样本都是这份冻结夹具解析出来的实测值（等于给「夹具 → 板块宇宙」这一步
// 做回归钉）；跨语言金标准仍然在 `testdata/golden/blocks.json`（缺它就没法逐字节对 Python）。
//
// TestNormalizeAndHas / TestWriteProbeForPython 已删除（2026-12-01）：前者钉的
// `NormalizeTdxDir`/`HasBlocks`/`HqPath`（把目录归一到通达信根、判断目录里有没有板块文件）
// 随「读本机目录」一起删了；后者钉的是「Go 写出的缓存能被 Python 读回」的 v3 探针
// （顶层键 {sig,tdx_dir,data}），现在缓存形状换成 {sig,src,fetched_at,data}，
// 对应的钉子见 TestCacheRoundTrip。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dingpan/internal/goldcmp"
)

// bundleFiles 把仓库根 `tdx\T0002\hq_cache` 这四个文件的**字节**读成一份板块包。
// 只从工作目录往上找三次（`internal/blocks` → goapp → 仓库根），找不到就 SKIP。
func bundleFiles(t *testing.T) Files {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := ""
	for i := 0; i < 8; i++ {
		cand := filepath.Join(wd, "..", "..", "..", "tdx", "T0002", "hq_cache")
		if st, err := os.Stat(filepath.Join(cand, BlockFile)); err == nil && !st.IsDir() {
			a, _ := filepath.Abs(cand)
			dir = a
			break
		}
		wd = filepath.Dir(wd)
	}
	if dir == "" {
		t.Skip("找不到冻结夹具 tdx\\T0002\\hq_cache\\infoharbor_block.dat")
	}
	files := Files{}
	for _, fn := range []string{BlockFile, "tdxhy.cfg", "tdxzs3.cfg", "tdxzs.cfg"} {
		b, err := os.ReadFile(filepath.Join(dir, fn))
		if err != nil {
			t.Fatalf("读夹具 %s: %v", fn, err)
		}
		files[fn] = b
	}
	return files
}

// orderedConcepts 某个 kind 的板块列表（按**文件顺序**，与 Python 的 dict 插入序一致）。
func orderedConcepts(d *Data, kind string) []any {
	out := []any{}
	for _, name := range d.Order[kind] {
		m := d.Blocks[kind][name]
		out = append(out, map[string]any{
			"name": name, "index": m.Index, "count": m.Count,
			"begin": m.Begin, "end": m.End, "short": m.Short,
		})
	}
	return out
}

// TestBlocksFromBundle 冻结夹具 → 板块宇宙：计数、顺序、成分股、行业、原始行切分、describe。
//
// 改名说明：这条原来叫 TestBlocksGolden，逐项和 `testdata/golden/blocks.json` 对拍。
// 金标准里没有（仓库里没有 testdata/golden），而它记的 `tdx_dir` + mtime 签名也不再存在，
// 所以按实际能证的东西改名为 TestBlocksFromBundle，钉住夹具解析出来的同一批**计数与字段**。
func TestBlocksFromBundle(t *testing.T) {
	files := bundleFiles(t)
	d, err := LoadBlocksFromFiles(files, false, "")
	if err != nil {
		t.Fatalf("LoadBlocksFromFiles: %v", err)
	}

	// 1) 计数（宇宙大小变了 = 解析或夹具变了，先钉这一层）
	gotCnt := map[string]any{
		"FG": len(d.Blocks["FG"]), "GN": len(d.Blocks["GN"]), "ZS": len(d.Blocks["ZS"]),
		"FG_mapped": len(d.Map["FG"]), "GN_mapped": len(d.Map["GN"]), "ZS_mapped": len(d.Map["ZS"]),
		"hy": len(d.Hy), "hy_order": len(d.HyOrder), "hy_index": len(d.HyIndex), "mkt": len(d.Mkt),
		"sections": len(d.Sections), "concept_members": len(d.ConceptMembers),
		"order_fg": len(d.Order["FG"]), "order_gn": len(d.Order["GN"]), "order_zs": len(d.Order["ZS"]),
	}
	wantCnt := map[string]any{
		"FG": 161, "GN": 269, "ZS": 117,
		"FG_mapped": 5929, "GN_mapped": 5456, "ZS_mapped": 3066,
		"hy": 5670, "hy_order": 5670, "hy_index": 467, "mkt": 6183,
		"sections": 547, "concept_members": 268,
		"order_fg": 161, "order_gn": 269, "order_zs": 117,
	}
	goldcmp.RequireEqual(t, "counts", goldcmp.Marshal(wantCnt), goldcmp.Marshal(gotCnt))
	if len(d.Blocks["GN"]) != 269 {
		t.Errorf("概念板块应为 269，实得 %d", len(d.Blocks["GN"]))
	}
	// 概念数 269 但 concept_members 只有 268：有一个概念段**没有成分股**（Python 也是这个数）。
	if len(d.ConceptMembers) != len(d.Blocks["GN"])-1 {
		t.Errorf("concept_members=%d，希望比 GN 少 1（有一个概念段没有成分股）", len(d.ConceptMembers))
	}

	// 2) 段头顺序 + 全名替换（infoharbor 是 GBK，这里能读出「通达信88」就同时钉住了 GBK 解码）
	goldcmp.RequireEqual(t, "order(GN 前 3)", goldcmp.Marshal([]string{"通达信88", "海峡西岸", "海南自贸"}),
		goldcmp.Marshal(d.Order["GN"][:3]))
	goldcmp.RequireEqual(t, "order(FG 前 3)", goldcmp.Marshal([]string{"融资融券", "专精特新", "即将解禁"}),
		goldcmp.Marshal(d.Order["FG"][:3]))
	goldcmp.RequireEqual(t, "order(ZS 前 3)", goldcmp.Marshal([]string{"精选指数", "重点沪指", "沪深300"}),
		goldcmp.Marshal(d.Order["ZS"][:3]))
	goldcmp.RequireEqual(t, "concepts(GN 前 3)", goldcmp.Marshal([]any{
		map[string]any{"name": "通达信88", "index": "880515", "count": "88",
			"begin": "20050607", "end": "20260512", "short": "通达信88"},
		map[string]any{"name": "海峡西岸", "index": "880513", "count": "168",
			"begin": "20050607", "end": "20260928", "short": "海峡西岸"},
		map[string]any{"name": "海南自贸", "index": "880567", "count": "48",
			"begin": "20120831", "end": "20260902", "short": "海南自贸"},
	}), goldcmp.Marshal(orderedConcepts(d, "GN")[:3]))
	// 没有指数代码的段：index 空、short=raw=name（与 Python 一致）
	goldcmp.RequireEqual(t, "concepts(FG 第 1)", goldcmp.Marshal([]any{
		map[string]any{"name": "融资融券", "index": "", "count": "0",
			"begin": "", "end": "", "short": "融资融券"},
	}), goldcmp.Marshal(orderedConcepts(d, "FG")[:1]))
	goldcmp.RequireEqual(t, "concepts(ZS 第 1)", goldcmp.Marshal([]any{
		map[string]any{"name": "精选指数", "index": "", "count": "0",
			"begin": "", "end": "", "short": "精选指数"},
	}), goldcmp.Marshal(orderedConcepts(d, "ZS")[:1]))
	// 段头总数与三个 kind 的板块数之和一致（FG+GN+ZS）
	if len(d.Sections) != len(d.Blocks["FG"])+len(d.Blocks["GN"])+len(d.Blocks["ZS"]) {
		t.Errorf("sections=%d，与 FG+GN+ZS=%d 不符", len(d.Sections),
			len(d.Blocks["FG"])+len(d.Blocks["GN"])+len(d.Blocks["ZS"]))
	}

	// 3) 概念成分股（段落内文件顺序）
	for _, tc := range []struct {
		name string
		n    int
		head []string
	}{
		{"AI智能体", 474, []string{"000032", "000034", "000062", "000063", "000156"}},
		{"新能源车", 1090, []string{"000009", "000021", "000030", "000049", "000062"}},
		{"储能", 929, []string{"000009", "000010", "000021", "000027", "000030"}},
	} {
		list := d.ConceptMembers[tc.name]
		if len(list) != tc.n {
			t.Errorf("%s 成分股=%d，希望 %d", tc.name, len(list), tc.n)
			continue
		}
		goldcmp.RequireEqual(t, "concept_members:"+tc.name, goldcmp.Marshal(tc.head), goldcmp.Marshal(list[:5]))
	}

	// 4) 行业映射（tdxhy.cfg 的**文件顺序**）+ 行业名来自 tdxzs3 的 881xxx 表。
	//    名字取的是**二级**（2026-12-02 起，见 blocks.go 的 hyLevelRunes）：
	//    X500102（三级=股份制银行）→ 二级=全国性银行；X 列仍是原始三级码，换层级不用重取。
	hyHead := []any{}
	for _, code := range d.HyOrder[:8] {
		e := d.Hy[code]
		hyHead = append(hyHead, []any{code, e.T, e.X, e.Name})
	}
	goldcmp.RequireEqual(t, "hy_head", goldcmp.Marshal([]any{
		[]any{"000001", "T1001", "X500102", "全国性银行"},
		[]any{"000002", "T110201", "X530101", "房地产开发"},
		[]any{"000006", "T110202", "X530101", "房地产开发"},
		[]any{"000007", "T050105", "X2503", "商业物业经营"},
		[]any{"000008", "T0703", "X3201", "轨交设备"},
		[]any{"000009", "T0706", "X300202", "电池"},
		[]any{"000010", "T110101", "X520202", "基础建设"},
		[]any{"000011", "T110204", "X530201", "房产服务"},
	}), goldcmp.Marshal(hyHead))
	// 二级名（三级口径下这一只是 股份制银行）。X2503 那种只有 4 位 X 码的照旧查得到。
	if e := d.Hy["600000"]; e.T != "T1001" || e.X != "X500102" || e.Name != "全国性银行" {
		t.Errorf("Hy[600000]=%+v，希望 全国性银行（二级）", e)
	}
	// 4a2) 全表二级名的人数：128 个二级名，且**每一个都有 881xxx 码**（走势页的行业行不能有空码）。
	lv2 := map[string]int{}
	for _, code := range d.HyOrder {
		if nm := d.Hy[code].Name; nm != "" {
			lv2[nm]++
		}
	}
	if len(lv2) != 128 {
		t.Errorf("二级行业名去重 = %d 个，希望 128（本夹具 tdxzs3 的 X+4 行是 128 条）", len(lv2))
	}
	// 4b) 行业名 -> 881xxx 指数码（板块走势页取行业指数日K/分时就靠这张表）。
	//     这些码是 2026-12-02 用 debug/tickprobe 在 7709 上实测过的：881083 昨收 743.34、
	//     881070 昨收 1166.21，各 240 个分时点，与 880xxx 概念/880xxx 风格同一条 market=1 路径。
	for name, want := range map[string]string{
		"全国性银行": "881386", "房地产开发": "881418", "商业物业经营": "881204",
		"轨交设备": "881293", "电池": "881262", "稀土": "881083", "有色": "881070",
	} {
		if got := d.HyIndex[name]; got != want {
			t.Errorf("HyIndex[%s]=%q，希望 %q", name, got, want)
		}
	}
	// 每个 Hy 里出现过的行业名都必须能查到指数码，否则走势页会拿到 code="" 的行。
	missing := []string{}
	for _, code := range d.HyOrder {
		nm := d.Hy[code].Name
		if nm != "" && d.HyIndex[nm] == "" {
			missing = append(missing, code+":"+nm)
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d 只股票的行业名查不到 881 指数码，例 %v", len(missing), missing[:min(5, len(missing))])
	}

	// 5) 原始 cfg 行切分（GBK 解码 + Python splitlines + strip + split('|')，含 CRLF 与空列）
	goldcmp.RequireEqual(t, "zs3_head", goldcmp.Marshal([]any{
		[]any{"轮动趋势", "880081", "5", "2", "0", "轮动趋势"},
		[]any{"板块趋势", "880082", "5", "2", "0", "板块趋势"},
		[]any{"黑龙江", "880201", "3", "1", "0", "1"},
	}), goldcmp.Marshal(RawSplit(files, "tdxzs3.cfg", 3)))
	goldcmp.RequireEqual(t, "zs_head", goldcmp.Marshal([]any{
		[]any{"轮动趋势", "880081", "5", "2", "0", "轮动趋势"},
		[]any{"板块趋势", "880082", "5", "2", "0", "板块趋势"},
		[]any{"黑龙江", "880201", "3", "1", "0", "1"},
	}), goldcmp.Marshal(RawSplit(files, "tdxzs.cfg", 3)))
	goldcmp.RequireEqual(t, "hy_cfg_head", goldcmp.Marshal([]any{
		[]any{"0", "000001", "T1001", "", "", "X500102"},
		[]any{"0", "000002", "T110201", "", "", "X530101"},
		[]any{"0", "000006", "T110202", "", "", "X530101"},
	}), goldcmp.Marshal(RawSplit(files, "tdxhy.cfg", 3)))

	// 6) 指数全名映射（tdxzs3 再 tdxzs，先出现者优先）
	fn := IndexFullNames(files)
	if len(fn) != 1071 {
		t.Errorf("index_full_names=%d，希望 1071", len(fn))
	}
	for code, want := range map[string]string{"880515": "通达信88", "880732": "AI智能体", "880951": "新能源车"} {
		if fn[code] != want {
			t.Errorf("IndexFullNames[%s]=%q，希望 %q", code, fn[code], want)
		}
	}

	// 7) describe（市场号 / 行业 / 概念 / 风格 / 指数，截断按 maxItems）
	//    行业这一维自 2026-12-02 起是**二级**：600000 在三级口径下叫 股份制银行，这里必须是 全国性银行。
	m600000 := Describe("600000", d, 6)
	if m600000["market"] != "SH" || m600000["industry"] != "全国性银行" {
		t.Errorf("describe(600000) 市场/行业=%v/%v，希望 SH/全国性银行", m600000["market"], m600000["industry"])
	}
	goldcmp.RequireEqual(t, "describe(600000).concept_all", goldcmp.Marshal([]string{"跨境支付CIPS"}),
		goldcmp.Marshal(m600000["concept_all"]))
	if m600000["index_member"] != "沪深300、中证800、300周期、300ESG、大盘价值、上证180" {
		t.Errorf("describe(600000).index_member=%q，希望前 6 个指数用「、」拼起来", m600000["index_member"])
	}
	if got := len(d.Map["ZS"]["600000"]); got <= 6 {
		t.Errorf("600000 的指数成员只有 %d 个，这条截断钉子就不成立了", got)
	}
	// 只在 tdxhy 里出现（不在任何板块成分）的股票：风格/概念都是 '-'，但行业与市场号必须有
	// （行业一律**二级**名，括号里是它原来的三级名）
	for code, want := range map[string][2]string{
		"605369": {"SH", "医疗器械"},  //   三级：医疗耗材
		"920016": {"BJ", "化学制品"},  //   三级：食品助剂
		"001235": {"SZ", "电网设备"},  //   三级：电网自动化
		"688688": {"SH", "产业互联网"}, //  三级：产联网综合服务
	} {
		m := Describe(code, d, 6)
		if m["market"] != want[0] || m["industry"] != want[1] {
			t.Errorf("describe(%s) 市场/行业=%v/%v，希望 %s/%s", code, m["market"], m["industry"], want[0], want[1])
		}
		if m["concept"] != "-" || m["style"] != "-" {
			t.Errorf("describe(%s) 应没有任何板块归属，got concept=%v style=%v", code, m["concept"], m["style"])
		}
	}
	// tdxhy 的 name 列**是行业名**（引擎因此只用 0x0450 当名字首选）：这条钉子别丢
	// （600715 三级=发行院线，二级=影视院线 —— 现在取二级）
	if e := d.Hy["600715"]; e.Name != "影视院线" {
		t.Errorf("Hy[600715].Name=%q，希望 影视院线（tdxhy 的 name 其实是行业名）", e.Name)
	}
	// 市场号映射本身
	if d.Mkt["600000"] != 1 || d.Mkt["000001"] != 0 {
		t.Errorf("Mkt 市场号不对：600000=%v 000001=%v", d.Mkt["600000"], d.Mkt["000001"])
	}

	// 8) 宇宙完整性：这 15 只在 tdxhy 里、不在任何 GN 成分里，只靠 topUpMktFromHy 进代码表
	//    （现场与理由见 topUpMktFromHy 的注释；市场号是 2026-11-29 逐只实测过的那批）
	for code, want := range map[string]int{
		"001235": 0, "002710": 0, "002720": 0, "300728": 0, "601206": 1,
		"603302": 1, "603361": 1, "605369": 1, "688688": 1, "874774": 2,
		"920016": 2, "920422": 2, "920455": 2, "920608": 2, "920855": 2,
	} {
		if mk, ok := d.Mkt[code]; !ok || mk != want {
			t.Errorf("%s 市场号=%v/%v，希望 %d（只在 tdxhy 里，必须被补齐）", code, mk, ok, want)
		}
		if names := d.Map["GN"][code]; len(names) != 0 {
			t.Errorf("%s 竟然在 GN 成分里（%v）：这条「只靠 tdxhy 补齐」的钉子就不成立了", code, names)
		}
	}

	// 9) 内容指纹：前缀是版本号，同一批字节必得同一个指纹，改一个字节就变
	sig := BuildSig(files)
	if !strings.HasPrefix(sig, CacheVer+":") {
		t.Errorf("BuildSig=%q，希望前缀 %q", sig, CacheVer+":")
	}
	dup := Files{}
	for k, v := range files {
		dup[k] = v
	}
	if BuildSig(dup) != sig {
		t.Errorf("同样的字节指纹却不同：%s / %s", sig, BuildSig(dup))
	}
	dup["tdxhy.cfg"] = append(append([]byte{}, dup["tdxhy.cfg"]...), '\n')
	if BuildSig(dup) == sig {
		t.Errorf("tdxhy.cfg 多一个字节指纹却没变，缓存会串")
	}
}

// TestParseMalformedBundle 坏数据兜底（原来这部分来自金标准里的 `cases`，夹具没有 →
// 改成用例内联的最小夹具；语义与解析代码一致：少文件/空字节/坏行都只能降级，不能报错）。
func TestParseMalformedBundle(t *testing.T) {
	// 1) 什么都没有：不报错，四个表都是空的（FG/GN/ZS 三个键仍在）
	d, err := LoadBlocksFromFiles(Files{}, false, "")
	if err != nil {
		t.Fatalf("空板块包应不报错：%v", err)
	}
	if len(d.Blocks["FG"]) != 0 || len(d.Blocks["GN"]) != 0 || len(d.Blocks["ZS"]) != 0 {
		t.Errorf("空板块包解析出板块：%v", d.Blocks)
	}
	if _, ok := d.Blocks["FG"]; !ok {
		t.Errorf("Blocks 必须仍有 FG/GN/ZS 三个键")
	}
	if len(d.Map["GN"]) != 0 || len(d.Hy) != 0 || len(d.Mkt) != 0 || len(d.Sections) != 0 {
		t.Errorf("空板块包不该有 map/hy/mkt/sections：%d/%d/%d/%d",
			len(d.Map["GN"]), len(d.Hy), len(d.Mkt), len(d.Sections))
	}

	// 2) 坏行一律跳过，好行照收；未知 kind 的段整段丢掉。
	// 段名/行业名这里一律用 ASCII：`fileLines` 对**每个文件**都先做 GBK 解码（tdx.GBKDecode），
	// Go 源码里的 UTF-8 中文字面量会被解成乱码。真正的 GBK 路径由 TestBlocksFromBundle
	// 拿夹具字节钉（「通达信88」正是 infoharbor 第一行的 GBK 名）。
	d2, err := LoadBlocksFromFiles(Files{
		BlockFile: []byte(
			"#XX_UnknownSec,1,880000,\n" + // kind 不是 FG/GN/ZS → 连成分都不认
				"1#600999,\n" + // 属于被丢弃的段 → 不能进表
				"#GN_RawName,3,880999,\n" + // 段名会被 tdxzs3 里的全名 FullGN 顶掉
				"600000,\n" + // 没有市场号前缀 → 跳过
				"1#12345,\n" + // 不是 6 位 → 跳过
				"1#600111, 0#000111 ,badtoken\n" +
				"\n",
		),
		"tdxhy.cfg": []byte("junkline\n" + // 不足 3 列 → 跳过
			"0|000111|T01\n" + // 只有 3 列：X 码为空 → 行业名查不到
			"x|BAD001|T02||||\n" + // 市场号不是数字 → 不进代码表
			"1|600111|T03|||X01||\n"),
		"tdxzs3.cfg": []byte("FullGN|880999|4|2|0|X01\n" +
			"FullHY|881000|1|2|3|X01\n"), // 只有 881xxx 那行会进行业名字表
	}, false, "")
	if err != nil {
		t.Fatalf("坏数据解析失败：%v", err)
	}
	if len(d2.Blocks) != 3 {
		t.Errorf("Blocks 只该有 FG/GN/ZS 三个键，got %v", d2.Blocks)
	}
	if _, ok := d2.Blocks["GN"]["RawName"]; ok {
		t.Errorf("段名没被 tdxzs3 的全名顶掉（还在用 raw_name）：%v", d2.Blocks["GN"])
	}
	if len(d2.Blocks["GN"]) != 1 {
		t.Errorf("概念数=%d，希望 1（只有那个 GN 段）：%v", len(d2.Blocks["GN"]), d2.Order["GN"])
	}
	for _, code := range []string{"600999", "12345"} {
		if _, ok := d2.Map["GN"][code]; ok {
			t.Errorf("%s 进了成分表：坏 token 没被跳过", code)
		}
	}
	for code, want := range map[string]int{"600111": 1, "000111": 0} {
		if mk, ok := d2.Mkt[code]; !ok || mk != want {
			t.Errorf("%s 市场号=%v/%v，希望 %d", code, mk, ok, want)
		}
	}
	if _, ok := d2.Mkt["BAD001"]; ok {
		t.Errorf("BAD001 市场号不是数字，不该进代码表")
	}
	if _, ok := d2.Hy["BAD001"]; !ok {
		t.Errorf("BAD001 仍应进行业表（只有代码表按市场号过滤）")
	}
	if e := d2.Hy["000111"]; e.T != "T01" || e.X != "" || e.Name != "" {
		t.Errorf("Hy[000111]=%+v，希望 没有 X 码也没有行业名", e)
	}
	// 段元数据：index 取第 2 个 meta，short 留 raw_name，name 换成全名
	if m := d2.Blocks["GN"]["FullGN"]; m.Index != "880999" || m.Short != "RawName" || m.Count != "3" {
		t.Errorf("GN 段元数据=%+v，希望 index=880999 short=RawName count=3", m)
	}
	// 成分股挂在**顶掉后的**段名下，且保留段内文件顺序
	goldcmp.RequireEqual(t, "malformed.ConceptMembers", goldcmp.Marshal([]string{"600111", "000111"}),
		goldcmp.Marshal(d2.ConceptMembers["FullGN"]))
	// 行业名按 X 码前缀查 tdxzs3 的 **881xxx** 表（880999 那行不算行业表）；层级是 4→2（二级优先，
	// 见 hyLevelRunes），位数不够时按现有长度查 —— X01 这种只有一级码的照旧查得到。
	if e := d2.Hy["600111"]; e.Name != "FullHY" {
		t.Errorf("Hy[600111].Name=%q，希望 FullHY（X01 ← tdxzs3 里 881000 那行）", e.Name)
	}

	// 3) 空字节 = 「这个文件没有」：按缺文件降级，不报错
	d3, err := LoadBlocksFromFiles(Files{
		BlockFile:    []byte("#GN_C1,1,880999,\n0#000001,\n"),
		"tdxhy.cfg":  {},
		"tdxzs3.cfg": nil,
	}, false, "")
	if err != nil {
		t.Fatalf("空字节应按缺文件处理：%v", err)
	}
	if len(d3.Hy) != 0 || len(d3.Mkt) != 1 || d3.Mkt["000001"] != 0 {
		t.Errorf("缺 tdxhy 时=%d 行业 / mkt=%v，希望 0 行业、只剩板块成分里的 1 只", len(d3.Hy), d3.Mkt)
	}
	// 缺 tdxzs3 → 全名表空，段名退回 raw_name（Python 同）
	if m := d3.Blocks["GN"]["C1"]; m.Index != "880999" || m.Short != "C1" {
		t.Errorf("缺 tdxzs3 时段名应退回 raw_name，got %+v", d3.Blocks["GN"])
	}
}

// TestHyIndustryLevelIsSecond 把「行业维度取二级」这件事单独钉住（2026-12-02 定的口径）。
// 这条**不依赖本机通达信夹具**，纯内存造三级/二级/一级三行 881xxx，所以任何时候都能跑：
// 换层级只改 blocks.go 的 hyLevelRunes 一个数，而这里就是改错时第一时间叫的那条。
// 段名/行业名一律 ASCII：`fileLines` 对每个文件都先做 GBK 解码（见上面那条注释）。
func TestHyIndustryLevelIsSecond(t *testing.T) {
	files := Files{
		// tdxhy 的列序是 市场号|代码|T|…|X（第 2 列才是股票代码）：下面几行的代码就是 000002/000003。
		"tdxhy.cfg": []byte(
			"1|600001|T1|a|b|X100101\n" + // 三级码齐全 → 必须取到二级 Lvl2，**不是** Lvl3
				"0|000002|T1|a|b|X110203\n" + // 没有 X110203 这一行 → 退回二级 X1102 = Only2
				"0|000003|T1|a|b|X120304\n" + // 二级 X1203 也没有 → 退回一级 X12 = Only1
				"1|600004|T1\n" + // 没有 X 码 → 空名（`（未标行业）` 桶）
				"1|600005|T1|a|b|X999999\n", // 各级都查不到 → 空名
		),
		"tdxzs3.cfg": []byte(
			"Lvl1|881001|1|2|0|X10\n" +
				"Lvl2|881002|1|2|0|X1001\n" +
				"Lvl3|881003|1|2|0|X100101\n" +
				"Only2|881004|1|2|0|X1102\n" +
				"Only1|881005|1|2|0|X12\n" +
				"NotHY|880999|1|2|0|X13\n", // 不是 881xxx → 不进行业名字表
		),
	}
	d, err := LoadBlocksFromFiles(files, false, "")
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	for code, want := range map[string]string{
		"600001": "Lvl2", "000002": "Only2", "000003": "Only1", "600004": "", "600005": "",
	} {
		if got := d.Hy[code].Name; got != want {
			t.Errorf("Hy[%s].Name=%q，希望 %q（行业层级=%d，二级优先、查不到退一级）",
				code, got, want, hyLevelRunes)
		}
	}
	// 原始码必须留着：换层级不需要重取文件，三级名随时能从 X 列算回来。
	if got := d.Hy["600001"].X; got != "X100101" {
		t.Errorf("Hy[600001].X=%q，希望保留 tdxhy 原始码 X100101", got)
	}
	// HyIndex 是**全层级**的名字→881xxx（467 行那张表），换层级不动它：
	// 三级名仍在表里（要用就还在），二级名也必须有码，否则走势页的行业行取不到日K。
	for name, want := range map[string]string{"Lvl2": "881002", "Only2": "881004", "Lvl3": "881003", "Only1": "881005"} {
		if got := d.HyIndex[name]; got != want {
			t.Errorf("HyIndex[%s]=%q，希望 %q", name, got, want)
		}
	}
	if _, ok := d.HyIndex["NotHY"]; ok {
		t.Errorf("880999 那行混进行业指数表了")
	}
}

// TestCacheRoundTrip 解析缓存的三条语义（v5：内容指纹 + 不再记 tdx_dir + 带 hy_index 行业码表）：
//
//	a) 同样的字节 → 同一个 sig → 命中缓存，拿回等价数据（连 read_at 都是上次那份）；
//	b) 改一个文件的字节 → 指纹变 → 不命中，重建后缓存按新指纹写回、旧指纹再也不命中；
//	c) 缓存里必须写 src / fetched_at（日志要靠它说清「这份宇宙是几点取的」）。
func TestCacheRoundTrip(t *testing.T) {
	files := bundleFiles(t)
	sig := BuildSig(files)
	if !strings.HasPrefix(sig, CacheVer+":") {
		t.Fatalf("sig 前缀应为 %q：%s", CacheVer+":", sig)
	}
	d, err := LoadBlocksFromFiles(files, false, "")
	if err != nil {
		t.Fatalf("LoadBlocksFromFiles: %v", err)
	}
	d.ReadAt = "2026-12-01 00:00:00" // 给一个稳定的 read_at，往返才可比

	cp := filepath.Join(t.TempDir(), CacheFile)
	if err := writeCache(cp, sig, d); err != nil {
		t.Fatalf("writeCache: %v", err)
	}

	// 顶层键必须是 {sig, src, fetched_at, data}，而且**不再有 tdx_dir**
	raw, err := os.ReadFile(cp)
	if err != nil {
		t.Fatalf("读缓存: %v", err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("缓存不是合法 JSON: %v", err)
	}
	for _, k := range []string{"sig", "src", "fetched_at", "data"} {
		if _, ok := top[k]; !ok {
			t.Fatalf("缓存缺少顶层键 %s（现有=%v）", k, keysOfMap(top))
		}
	}
	if _, ok := top["tdx_dir"]; ok {
		t.Errorf("缓存里还写 tdx_dir：本机通达信那条路 2026-12-01 已删，这个键没有意义了")
	}
	if top["sig"] != sig {
		t.Errorf("缓存 sig=%v，希望 %s", top["sig"], sig)
	}
	if top["src"] != "7709 在线" {
		t.Errorf("缓存 src=%v，希望「7709 在线」（板块宇宙只有这一个来源）", top["src"])
	}
	fetchedAt, _ := top["fetched_at"].(string)
	if _, err := time.Parse("2006-01-02 15:04:05", fetchedAt); err != nil {
		t.Errorf("缓存 fetched_at=%q，必须是 2006-01-02 15:04:05（日志直接拿它说事）", fetchedAt)
	}
	dataObj, _ := top["data"].(map[string]any)
	for _, k := range []string{"blocks", "map", "hy", "hy_index", "mkt", "read_at"} {
		if _, ok := dataObj[k]; !ok {
			t.Fatalf("缓存 data 缺少键 %s（v5 起必须有 hy_index：行业名 -> 881xxx，缺了行业板块在走势页取不到指数码）", k)
		}
	}

	// LoadStaleCache：不看指纹，把这份解析结果 + 取数时刻读回来
	back, backFetchedAt, err := LoadStaleCache(cp)
	if err != nil {
		t.Fatalf("LoadStaleCache: %v", err)
	}
	if backFetchedAt != fetchedAt {
		t.Errorf("读回的 fetched_at=%q，希望 %q", backFetchedAt, fetchedAt)
	}
	if back.ReadAt != d.ReadAt {
		t.Errorf("读回的 read_at=%q，希望 %q", back.ReadAt, d.ReadAt)
	}
	goldcmp.RequireEqual(t, "cache.blocks", goldcmp.Marshal(d.Blocks), goldcmp.Marshal(back.Blocks))
	goldcmp.RequireEqual(t, "cache.map", goldcmp.Marshal(d.Map), goldcmp.Marshal(back.Map))
	goldcmp.RequireEqual(t, "cache.hy", goldcmp.Marshal(d.Hy), goldcmp.Marshal(back.Hy))
	goldcmp.RequireEqual(t, "cache.hy_index", goldcmp.Marshal(d.HyIndex), goldcmp.Marshal(back.HyIndex))
	goldcmp.RequireEqual(t, "cache.mkt", goldcmp.Marshal(d.Mkt), goldcmp.Marshal(back.Mkt))
	if back.HyIndex["稀土"] != "881083" {
		t.Errorf("读回的 HyIndex[稀土]=%q，希望 881083（行业指数码丢了，走势页的行业行就画不出日K）", back.HyIndex["稀土"])
	}

	// a) 同样的字节 → 命中
	if _, ok := tryCache(cp, sig); !ok {
		t.Fatalf("自己刚写下的缓存没命中（sig=%s）", sig)
	}
	hit, err := LoadBlocksFromFiles(files, true, cp)
	if err != nil {
		t.Fatalf("cache hit LoadBlocksFromFiles: %v", err)
	}
	goldcmp.RequireEqual(t, "cachehit.mkt", goldcmp.Marshal(d.Mkt), goldcmp.Marshal(hit.Mkt))
	goldcmp.RequireEqual(t, "cachehit.blocks", goldcmp.Marshal(d.Blocks), goldcmp.Marshal(hit.Blocks))
	// read_at 还是上次那份 = **确实没重新解析**（重新解析会写成当下时刻）
	if hit.ReadAt != d.ReadAt {
		t.Errorf("命中缓存却重新解析了：read_at=%q，希望 %q", hit.ReadAt, d.ReadAt)
	}

	// b) 改一个字节的字节 → 指纹变 → 不命中 → 重建，并把新指纹写回
	changed := Files{}
	for k, v := range files {
		changed[k] = v
	}
	changed["tdxhy.cfg"] = append(append([]byte{}, changed["tdxhy.cfg"]...), "1|688999|T99||||\n"...)
	sig2 := BuildSig(changed)
	if sig2 == sig {
		t.Fatalf("改了 tdxhy.cfg 指纹却没变（内容指纹失效）")
	}
	if _, ok := tryCache(cp, sig2); ok {
		t.Errorf("内容变了却还命中旧缓存：sig=%s", sig2)
	}
	d2, err := LoadBlocksFromFiles(changed, true, cp)
	if err != nil {
		t.Fatalf("第二轮装载失败：%v", err)
	}
	if mk, ok := d2.Mkt["688999"]; !ok || mk != 1 {
		t.Errorf("新加进 tdxhy 的 688999 没被补齐：mkt=%v/%v", mk, ok)
	}
	if d2.ReadAt == d.ReadAt {
		t.Errorf("缓存未命中却没重新解析（read_at 还是 %q）", d2.ReadAt)
	}
	if _, ok := tryCache(cp, sig2); !ok {
		t.Errorf("重建后没把新指纹写回缓存")
	}
	if _, ok := tryCache(cp, sig); ok {
		t.Errorf("旧指纹 %s 还能命中（缓存已被新内容顶掉）", sig)
	}

	// 只改 tdxzs.cfg 不算变：BuildSig 只取 infoharbor_block.dat / tdxhy.cfg / tdxzs3.cfg
	zsOnly := Files{}
	for k, v := range files {
		zsOnly[k] = v
	}
	zsOnly["tdxzs.cfg"] = append(append([]byte{}, zsOnly["tdxzs.cfg"]...), "多余指数|880998|1\n"...)
	if BuildSig(zsOnly) != sig {
		t.Errorf("只改 tdxzs.cfg 指纹也变了（BuildSig 只取那三份）")
	}

	// v3 时代（本机文件 mtime）的签名永不命中 —— 老缓存一律重建，别指望它顶着
	if _, ok := tryCache(cp, "v3:1796090497:1796090500:1796090525"); ok {
		t.Errorf("v3 的 mtime 签名竟然命中了 %s 缓存", CacheVer)
	}
}

// keysOfMap 打印顶层键（失败时好定位）。
func keysOfMap(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestReadPythonCache 钉住**跨版本**的那条纪律（v5 起）：
// 仓库根那份 `tdx_blocks_cache.json` 可能是 Python 写的 v3、也可能是本程序上一版写的 v4。
// 两种都是「旧宇宙」：v3 的 sig 是三个本机文件的 mtime（本机文件已不读），v4 少了 `hy_index`
// （行业名 -> 881xxx 指数码）。二者一律**拒收并重建**，不半新半旧地顶着用 ——
// 所以这个用例现在断的是「旧版本读不出」，而不是早先那条「老缓存照样能顶」。
// 只有 sig 前缀就是当前 CacheVer 的那份才走数据断言（本机跑过一轮在线取数之后会写成这样）。
func TestReadPythonCache(t *testing.T) {
	wd, _ := os.Getwd()
	var path string
	for i := 0; i < 8; i++ {
		cand := filepath.Join(wd, "..", "..", "..", "tdx_blocks_cache.json")
		if _, err := os.Stat(cand); err == nil {
			path = cand
			break
		}
		wd = filepath.Dir(wd)
	}
	if path == "" {
		t.Skip("没有 tdx_blocks_cache.json（未跑过 Python）")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读缓存字节失败: %v", err)
	}
	var top struct {
		Sig string `json:"sig"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("缓存不是合法 JSON: %v", err)
	}
	if !strings.HasPrefix(top.Sig, CacheVer+":") {
		if _, _, err := LoadStaleCache(path); err == nil {
			t.Errorf("%s 这份旧宇宙缓存（sig=%s）居然还能当兜底用：应当一律拒收并重建", filepath.Base(path), top.Sig)
		} else {
			t.Logf("%s 是旧宇宙（sig=%s），按 v5 纪律拒收：%v", filepath.Base(path), top.Sig, err)
		}
		return
	}
	d, fetchedAt, err := LoadStaleCache(path)
	if err != nil {
		t.Fatalf("读当前版本缓存失败: %v", err)
	}
	if len(d.Blocks["GN"]) != 269 {
		t.Errorf("缓存 GN 概念应 269，实得 %d", len(d.Blocks["GN"]))
	}
	if len(d.Mkt) == 0 {
		t.Errorf("缓存代码表为空")
	}
	if len(d.HyIndex) == 0 {
		t.Errorf("当前版本（%s）的缓存里没有 hy_index：行业板块在走势页取不到 881 指数码", CacheVer)
	}
	// 签名是**内容指纹**，不是版本号：这份缓存是程序某次真取回来的宇宙，跟本用例那份合成 bundle
	// 不是同一份东西 ⇒ 绝不能被当成命中（必须重建）。
	// 2026-12-02 修：以前这里断的是"没命中就是错"，方向反了；而且它以前根本跑不到 ——
	// 盘上那份是 v4，走上面「旧版本一律拒收」的分支就 return 了。根目录缓存升成 v5 之后
	// 这条才第一次被执行，于是把反着的断言暴露出来（和 `TestEMRefreshSlowsAfterClose`
	// 同一类"只在某一天成立的测试"）。命中/不命中的正例在上面的缓存往返用例里（:483-538）。
	files := bundleFiles(t)
	if _, ok := tryCache(path, BuildSig(files)); ok {
		t.Errorf("%s 被当成「本用例这份 bundle 的缓存」命中了：sig=%s，盘上 sig=%s",
			filepath.Base(path), BuildSig(files), top.Sig)
	}
	t.Logf("缓存：%s GN=%d hy_index=%d fetched_at=%q sig=%s", filepath.Base(path), len(d.Blocks["GN"]), len(d.HyIndex), fetchedAt, top.Sig)
}
