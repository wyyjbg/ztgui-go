package blocks

// 宇宙完整性（2026-11-29）：代码表必须覆盖 tdxhy.cfg 全表，而不只是板块成分里出现过的代码。
// 现场：冻结包里 15 只在 tdxhy、不在任何板块成分（其中 6 只 7709 五档有行情：605369 +
// 北交所 920016/920422/920455/920608/920855）→ 以前永远进不了 CodeTable，涨停也不会进列表。

import (
	"path/filepath"
	"testing"
)

// writeHQ 把这些文本变成一份**内存里的**板块包（Files）。
// 2026-12-01 起本机通达信一律不读：原来这里是往 `T0002\hq_cache\` 落文件再让 LoadBlocks 读回来，
// 现在解析入口只有 `LoadBlocksFromFiles(files Files, …)`，测试也就不再碰磁盘目录。
func writeHQ(files map[string]string) Files {
	out := Files{}
	for name, body := range files {
		out[name] = []byte(body)
	}
	return out
}

func TestMktTopUpFromHyAddsMissingCodes(t *testing.T) {
	files := writeHQ(map[string]string{
		// 板块成分里只有 600000（token 里的市场号写成 0=深，故意与 tdxhy 的 1=沪 不一致）
		BlockFile: "#GN_测试概念,1,880999,\n0#600000,\n",
		"tdxhy.cfg": "0|000001|T01||||\n" +
			"1|600000|T02||||\n" +
			"2|920099|T03||||\n" +
			"2|920016|T04||||\n" +
			"1|605369|T05||||\n" +
			"x|BAD001|T06||||\n",
		"tdxzs3.cfg": "测试概念|880999|4|2|0|测试概念\n",
		"tdxzs.cfg":  "测试概念|880999|4|2|0|测试概念\n",
	})

	d, err := LoadBlocksFromFiles(files, false, "")
	if err != nil {
		t.Fatalf("LoadBlocksFromFiles 失败：%v", err)
	}
	for code, want := range map[string]int{"000001": 0, "920099": 2, "920016": 2, "605369": 1} {
		if got, ok := d.Mkt[code]; !ok {
			t.Errorf("%s 没进代码表（tdxhy 里有，板块成分里没有）", code)
		} else if got != want {
			t.Errorf("%s 市场号=%d，希望 %d", code, got, want)
		}
	}
	// 只补缺、不覆盖：600000 必须仍是板块 token 里那个 0（老行为逐键不变）
	if got, ok := d.Mkt["600000"]; !ok || got != 0 {
		t.Errorf("600000 市场号=%v/%v，希望沿用板块成分里的 0（不能被 tdxhy 的 1 顶掉）", got, ok)
	}
	// 市场号解析不了的行不能塞脏数据
	if _, ok := d.Mkt["BAD001"]; ok {
		t.Errorf("BAD001 的市场号不是数字，不该进表")
	}
	// 补齐发生在**写缓存之前**（topUpMktFromHy 在 LoadBlocksFromFiles 末尾、writeCache 之前）
	if _, ok := d.Hy["605369"]; !ok {
		t.Errorf("605369 没进行业表：tdxhy 里明明有")
	}
}

// TestMktTopUpAppliesToCachedLoads 「读缓存之后再拿本机 tdxhy 补一遍」那句已随本机文件一起删掉
// （2026-12-01；`topUpMktFromHy` 只在解析路径上跑，且跑在 `writeCache` **之前**）。
// 所以这条现在钉的是同一件事的另一半：**首轮写出的那份缓存本身就带着补齐的代码**，
// 后面命中缓存时一只都不能少（少一只就又回到「605369 进不了代码表」那个现场）。
func TestMktTopUpAppliesToCachedLoads(t *testing.T) {
	files := writeHQ(map[string]string{
		BlockFile:   "#GN_测试概念,1,880999,\n0#600000,\n",
		"tdxhy.cfg": "0|000001|T01||||\n1|600000|T02||||\n",
	})
	cache := filepath.Join(t.TempDir(), "blk.json")

	d1, err := LoadBlocksFromFiles(files, true, cache)
	if err != nil {
		t.Fatalf("首轮解析失败：%v", err)
	}
	if mk, ok := d1.Mkt["000001"]; !ok || mk != 0 {
		t.Fatalf("首轮解析没补齐：000001=%v/%v", mk, ok)
	}
	// 缓存必须真的落盘，而且 sig 就是这批字节的内容指纹（同字节 = 同指纹 = 下次命中）
	sig := BuildSig(files)
	hit, ok := tryCache(cache, sig)
	if !ok {
		t.Fatalf("刚写出的缓存没命中（先确认 sig 稳定）：sig=%s", sig)
	}
	for code, want := range map[string]int{"000001": 0, "600000": 0} {
		if mk, ok2 := hit.Mkt[code]; !ok2 || mk != want {
			t.Errorf("缓存里的代码表不对：%s=%v/%v，希望 %d（补齐必须写进缓存）", code, mk, ok2, want)
		}
	}

	// 第二次同样字节 + useCache：应命中上面那份（内容没变就不必重解），补齐仍然一只不少
	d2, err := LoadBlocksFromFiles(files, true, cache)
	if err != nil {
		t.Fatalf("第二轮装载失败：%v", err)
	}
	for code, want := range map[string]int{"000001": 0, "600000": 0} {
		if mk, ok2 := d2.Mkt[code]; !ok2 || mk != want {
			t.Errorf("命中缓存后 %s=%v/%v，希望 %d", code, mk, ok2, want)
		}
	}
}
