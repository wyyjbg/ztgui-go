// Package blocks 是 tdx_blocks.py 的 Go 移植（板块/概念/行业映射与 describe）。
//
// **本机通达信已经彻底不读**（2026-12-01）：板块四文件一律从 7709 现取、只在内存里解析
// （`FetchOnlineFiles` + `LoadBlocksFromFiles`），既不落盘到通达信目录，也不回读
// `T0002\hq_cache\`、`vipdoc\*.day`，也不扫安装目录。唯一落盘的是**本程序自己的解析缓存**
// `tdx_blocks_cache.json`（在线取不到时用它顶着，日志会写清它是几点取的）。
//
// 移植纪律：
//   - 板块文件一律 GBK+replace 解码（复用 tdx.GBKDecode），逐行 splitlines 语义与 Python 对齐；
//   - 概念成分股、map[code]->names、hy 行业名、mkt 市场号 的字段名/取值与 Python 完全一致；
//   - 缓存的 sig 从「三个文件的 mtime」改成「三份字节的内容指纹」——本机文件都没了，
//     mtime 无从谈起；内容指纹才对应「在线取的这份板块宇宙变没变」。
package blocks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dingpan/internal/tdx"
)

const (
	BlockFile = "infoharbor_block.dat"
	CacheFile = "tdx_blocks_cache.json"
	// CacheVer v4：sig 换成内容指纹、缓存里不再记 tdx_dir。
	// v3 及更早的缓存是 Python/Go 从**本机通达信文件**算出来的，现在不再兼容（读也读不出那份宇宙）。
	// v5：多一张「行业名 -> 881xxx 指数码」表（`hy_index`，见 Data.HyIndex / parseIndustryIndexes）。
	//     v4 那份没有这张表，行业板块在走势页连指数码都取不到，只能整体作废重建；
	//     sig 前缀带版本号，所以升版后旧缓存一律走「在线重取」，不会半新半旧地混用。
	// v6：**行业维度从三级（细分）改成二级**（见 hyLevelRunes）。`hy` 段每只股票的 `name` 换了一层，
	//     于是涨停列表的 `tdx_industry` 列、板块热度与板块走势的「行业板块」档**一起**跟着变。
	//     这份缓存与 Python 共用，所以必须整体作废重取：绝不允许 Python（三级）与 Go（二级）
	//     在同一份文件里互相顶包——那会让两边各自读到对方那层名字，且没人会报错。
	//     为什么非得动版本号而不是靠 sig：sig 只哈希那三份板块文件的字节，而**换层级不改文件**——
	//     实测 v5/v6 的哈希尾巴完全相同（`48275aa4…f5a92b`），只有前缀变了。层级这件事上内容指纹是瞎的。
	CacheVer = "v6"
)

// MarketName infoharbor/tdx 统一市场号 -> 名字。
var MarketName = map[int]string{0: "SZ", 1: "SH", 2: "BJ"}

var codeRE = regexp.MustCompile(`^(\d)#(\d{6})$`)
var sixDigits = regexp.MustCompile(`^\d{6}$`)

// BlockMeta 一个板块（段头）的元数据，字段与 Python 的 dict 一致。
type BlockMeta struct {
	Count string `json:"count"`
	Index string `json:"index"`
	Begin string `json:"begin"`
	End   string `json:"end"`
	Short string `json:"short"`
}

// HyEntry 行业映射一条（tdxhy.cfg）。
type HyEntry struct {
	T string `json:"T"`
	// X 是 tdxhy 里的**原始行业码**（tdxhy 自己给的层级，实测到三级）。
	// 换行业层级（hyLevelRunes）不需要重取任何文件：`Name` 由 X 前缀现算，X 一直都在。
	X string `json:"X"`
	// Name 是按 `hyLevelRunes` 取到的那一层名字（2026-12-02 起 = **二级**，如 600000 → 全国性银行；
	// 三级口径下同一只是 股份制银行）。空串 = 这只在 tdxhy 里没有 X 码或各级都查不到名。
	Name string `json:"name"`
}

// Section 一个段头的解析结果（保留文件顺序，供对拍）。
type Section struct {
	Kind    string `json:"kind"`
	RawName string `json:"raw_name"`
	Name    string `json:"name"`
	Index   string `json:"index"`
	Count   string `json:"count"`
	Begin   string `json:"begin"`
	End     string `json:"end"`
}

// Data load_blocks 的返回。Blocks/Map/Hy/Mkt 是语义结果；
// Order/HyOrder/Sections/ConceptMembers 是为对拍保留的顺序信息，不进缓存。
type Data struct {
	Blocks map[string]map[string]BlockMeta
	Map    map[string]map[string][]string
	Hy     map[string]HyEntry
	// HyIndex 行业名 -> 通达信行业指数代码（881xxx），来自 tdxzs3.cfg 的 881 行。
	// 为什么单开一张表：`Hy` 是**每股一条**（一对一），拿不到"某个行业板块的指数码"，
	// 而板块走势页要按名字取行业指数的日K/分时（实测 881083 稀土、881070 有色在 7709
	// market=1 上日K 与 240 点分时都有）。概念/风格的码在 `Blocks[kind][name].Index`（880xxx），
	// 行业的码只在这张表里。同名行业取先出现的那个（现场 467 个 881 名字互不重复）。
	HyIndex map[string]string
	Mkt     map[string]int

	Order          map[string][]string // kind -> 板块名（文件顺序）
	HyOrder        []string            // tdxhy.cfg 代码插入序
	Sections       []Section           // 所有段头（文件顺序）
	ConceptMembers map[string][]string // GN 板块名 -> 成分股代码（段落内文件顺序）
	ReadAt         string
}

// newBlocks 造空的 blocks/map（FG/GN/ZS 三键）。
func newBlocks() map[string]map[string]BlockMeta {
	return map[string]map[string]BlockMeta{"FG": {}, "GN": {}, "ZS": {}}
}
func newMap() map[string]map[string][]string {
	return map[string]map[string][]string{"FG": {}, "GN": {}, "ZS": {}}
}

// Files 一份板块包：文件名 → **原始字节**（还没 GBK 解码）。
// 成员就四个：infoharbor_block.dat / tdxhy.cfg / tdxzs3.cfg / tdxzs.cfg。
// 刻意不是「目录路径」：板块数据的来源只有一个 —— 7709 在线（见 FetchOnlineFiles）。
type Files map[string][]byte

// fileLines 取一份里的某个文件 → GBK+replace 解码 → Python splitlines。
// 没有这个文件返回 ok=false（调用方按「少一个文件」降级，与旧版读不到文件时一致）。
func fileLines(files Files, fn string) ([]string, bool) {
	raw, ok := files[fn]
	if !ok || len(raw) == 0 {
		return nil, false
	}
	return splitLinesPy(tdx.GBKDecode(raw)), true
}

// splitLinesPy 复刻 Python str.splitlines()（含 \r\n、\n、\r 及若干 unicode 边界）。
func splitLinesPy(s string) []string {
	var out []string
	var cur strings.Builder
	rs := []rune(s)
	n := len(rs)
	for i := 0; i < n; i++ {
		r := rs[i]
		if r == '\r' {
			out = append(out, cur.String())
			cur.Reset()
			if i+1 < n && rs[i+1] == '\n' {
				i++
			}
			continue
		}
		if r == '\n' || r == '\v' || r == '\f' || r == 0x1c || r == 0x1d || r == 0x1e ||
			r == 0x85 || r == 0x2028 || r == 0x2029 {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// indexFullNames 板块指数代码 -> 全名（tdxzs3.cfg 再 tdxzs.cfg，先出现者优先）。
func indexFullNames(files Files) map[string]string {
	m := map[string]string{}
	for _, fn := range []string{"tdxzs3.cfg", "tdxzs.cfg"} {
		lines, ok := fileLines(files, fn)
		if !ok {
			continue
		}
		for _, line := range lines {
			parts := strings.Split(strings.TrimSpace(line), "|")
			if len(parts) >= 2 && sixDigits.MatchString(parts[1]) {
				code, full := parts[1], parts[0]
				if full != "" {
					if _, ok := m[code]; !ok {
						m[code] = full
					}
				}
			}
		}
	}
	return m
}

// hyLevelRunes / hyFallbackRunes —— 通达信行业取到哪一层。
// X 码去掉 `X` 之后的位数就是层级：2=一级（实测 30 个）/ 4=二级（128 个）/ 6=三级（309 个）。
//
// **2026-12-02 定：二级**（以前是三级）。换层的理由全在现场：
//   - 三级口径下行业名 349 个（本夹具 309），而热度榜/走势页每档只取前 25 —— 三级那种
//     "股份制银行 / 锂 / 发行院线"单品类排出来的 25 行，跟"行业"这个词的直觉对不上；
//     二级是"全国性银行 / 能源金属 / 影视院线"这种 128 个的档位。
//   - 二级**每一个名字都有 881xxx 指数码**（tdxzs3 的 467 行 = 30+128+309，按 X 码位数分），
//     所以走势页的行业行取日K/分时不需要任何退路。
//   - 没点名要二级时会退回一级（`hyFallbackRunes`），别让那一小撮股票变成空名。
//     实测本夹具：二级查不到的 79 只 = 三级也查不到的 79 只（那批压根没有 X 码），
//     所以 `（未标行业）` 桶的人数不会因为换层而变。
//
// 换层只改这一处：`Hy[].Name` 是全项目**唯一**的行业口径出口
// （涨停列表 `tdx_industry` ← `engine.Blocks.Industry` ← 这里；板块热度/走势的「行业板块」档同一条）。
// `HyEntry.X` 保留的是 tdxhy 里的**原始三级码**，要回三级随时能算回来。
const (
	hyLevelRunes    = 4
	hyFallbackRunes = 2
)

// parseIndustryIndexes tdxzs3.cfg 的 881xxx 行业行，拆出两张表：
//   - x2name：X 码（第 6 列）-> 行业名，给 `Hy[code].Name` 用（按 `hyLevelRunes`/`hyFallbackRunes` 前缀查）；
//   - name2index：行业名 -> 881xxx 指数代码，给板块走势页取行业指数日K/分时用。
//
// 现场（2026-12-02 冻结夹具）467 条 881 行：30 个一级（X+2）/128 个二级（X+4）/309 个三级（X+6），
// 名字互不重复。真有重名时**先出现的赢**（与 indexFullNames 同一条纪律），不覆盖。
func parseIndustryIndexes(files Files) (x2name, name2index map[string]string) {
	x2name, name2index = map[string]string{}, map[string]string{}
	lines, ok := fileLines(files, "tdxzs3.cfg")
	if !ok {
		return
	}
	for _, raw := range lines {
		parts := strings.Split(strings.TrimSpace(raw), "|")
		if len(parts) >= 6 && strings.HasPrefix(parts[1], "881") {
			x2name[parts[5]] = parts[0]
			if parts[0] != "" {
				if _, seen := name2index[parts[0]]; !seen {
					name2index[parts[0]] = parts[1]
				}
			}
		}
	}
	return
}

// LoadBlocksFromFiles 解析一份**内存里的**板块包。useCache 且缓存命中则直接返回（省掉几 MB 解析）。
// cachePath 为空则不读写磁盘缓存（供纯解析/对拍使用）。
func LoadBlocksFromFiles(files Files, useCache bool, cachePath string) (*Data, error) {
	sig := BuildSig(files)
	if useCache && cachePath != "" {
		if d, ok := tryCache(cachePath, sig); ok {
			// 不再 topUpMktFromHy：那份缓存就是**带补齐**写出来的（写缓存前已经补过一遍），
			// 而本机文件已不可读，缺了也补不出来 —— 所以真缺就写日志（见 tryCache 里的人数检查）。
			return d, nil
		}
	}

	d := &Data{
		Blocks:         newBlocks(),
		Map:            newMap(),
		Hy:             map[string]HyEntry{},
		HyIndex:        map[string]string{},
		Mkt:            map[string]int{},
		Order:          map[string][]string{"FG": {}, "GN": {}, "ZS": {}},
		ConceptMembers: map[string][]string{},
		ReadAt:         time.Now().Format("2006-01-02 15:04:05"),
	}
	fullNames := indexFullNames(files)

	if lines, ok := fileLines(files, BlockFile); ok {
		var curKind, curName string
		for _, raw := range lines {
			line := strings.TrimSpace(raw)
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "#") {
				body := strings.TrimRight(line[1:], ",")
				parts := strings.Split(body, ",")
				title := parts[0]
				var kind string
				if idx := strings.Index(title, "_"); idx >= 0 {
					kind = strings.ToUpper(title[:idx])
				} else {
					kind = strings.ToUpper(prefixRunes(title, 2))
				}
				if kind != "FG" && kind != "GN" && kind != "ZS" {
					curKind = ""
					continue
				}
				curKind = kind
				var rawName string
				if idx := strings.Index(title, "_"); idx >= 0 {
					rawName = title[idx+1:]
				} else {
					rawName = title
				}
				var meta []string
				if len(parts) > 1 {
					meta = parts[1:]
				}
				idx := ""
				if len(meta) > 1 {
					idx = meta[1]
				}
				curName = rawName
				if fn, ok := fullNames[idx]; ok && fn != "" {
					curName = fn
				} else if curName == "" {
					curName = rawName
				}
				cnt, begin, end := "", "", ""
				if len(meta) > 0 {
					cnt = meta[0]
				}
				if len(meta) > 2 {
					begin = meta[2]
				}
				if len(meta) > 3 {
					end = meta[3]
				}
				d.Blocks[curKind][curName] = BlockMeta{
					Count: cnt, Index: idx, Begin: begin, End: end, Short: rawName,
				}
				if !contains(d.Order[curKind], curName) {
					d.Order[curKind] = append(d.Order[curKind], curName)
				}
				d.Sections = append(d.Sections, Section{
					Kind: curKind, RawName: rawName, Name: curName,
					Index: idx, Count: cnt, Begin: begin, End: end,
				})
				continue
			}
			if curKind == "" || curName == "" {
				continue
			}
			for _, tok := range strings.Split(line, ",") {
				m := codeRE.FindStringSubmatch(strings.TrimSpace(tok))
				if m == nil {
					continue
				}
				mkt, _ := strconv.Atoi(m[1])
				code := m[2]
				d.Map[curKind][code] = append(d.Map[curKind][code], curName)
				if _, ok := d.Mkt[code]; !ok {
					d.Mkt[code] = mkt
				}
				if curKind == "GN" {
					d.ConceptMembers[curName] = append(d.ConceptMembers[curName], code)
				}
			}
		}
	}

	// 行业：tdxzs3.cfg 的 881xxx -> X 码 -> 名称（一份 X 码表用来给每股行业取名，
	// 一份行业名->881xxx 表用来在走势页取行业指数的日K/分时）。
	// 取名按 `hyLevelRunes` 那一层（当前=二级），查不到退回一级；见 hyLevelRunes 的整段理由。
	x2name, hyIndex := parseIndustryIndexes(files)
	d.HyIndex = hyIndex
	if lines, ok := fileLines(files, "tdxhy.cfg"); ok {
		for _, raw := range lines {
			parts := strings.Split(strings.TrimSpace(raw), "|")
			if len(parts) < 3 {
				continue
			}
			code := parts[1]
			xcode := ""
			if len(parts) > 5 {
				xcode = parts[5]
			}
			name := ""
			digits := ""
			if strings.HasPrefix(xcode, "X") {
				digits = xcode[1:]
			}
			if digits != "" {
				for _, ln := range []int{hyLevelRunes, hyFallbackRunes} {
					cand := "X" + prefixRunes(digits, ln)
					if v, ok := x2name[cand]; ok {
						name = v
						break
					}
				}
			}
			if _, seen := d.Hy[code]; !seen {
				d.HyOrder = append(d.HyOrder, code)
			}
			d.Hy[code] = HyEntry{T: parts[2], X: xcode, Name: name}
		}
	}

	// 宇宙完整性：见 topUpMktFromHy 的注释。
	topUpMktFromHy(d, files)

	if useCache && cachePath != "" {
		_ = writeCache(cachePath, sig, d)
	}
	return d, nil
}

// topUpMktFromHy 用 tdxhy.cfg 的市场列（第 1 列）补齐 d.Mkt：**只补缺、不覆盖已有市场号**，
// 所以老代码表里的每一键都逐字不变。
//
// 为什么必须补：`d.Mkt` 以前只从 `infoharbor_block.dat` 的板块成分 token 来，
// **不在任何板块成分里的上市股票就永远进不了代码表** → 不会被五档扫描、涨停也不会出现在列表里。
// 实测本包差 15 只（001235/002710/002720/300728/601206/603302/603361/605369/688688/874774/
// 920016/920422/920455/920608/920855），其中 6 只 7709 五档是有行情的
// （605369 + 北交所 920016/920422/920455/920608/920855）—— 2026-11-29 逐只实测过。
// 补齐发生在**写缓存之前**，所以缓存里已经带着这批代码；旧版那句「读缓存后再补一遍」
// 靠的是回读本机 tdxhy.cfg，本机不读了，这条也随之取消（缓存不兼容的 v3 一律重建）。
func topUpMktFromHy(d *Data, files Files) {
	lines, ok := fileLines(files, "tdxhy.cfg")
	if !ok {
		return
	}
	for _, raw := range lines {
		parts := strings.Split(strings.TrimSpace(raw), "|")
		if len(parts) < 3 {
			continue
		}
		code := strings.TrimSpace(parts[1])
		if code == "" {
			continue
		}
		mk, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			continue
		}
		if _, ok := d.Mkt[code]; !ok {
			d.Mkt[code] = mk
		}
	}
}

// BuildSig 这份板块包的**内容指纹**（三份：infoharbor_block.dat / tdxhy.cfg / tdxzs3.cfg）。
//
// Python 那版是 `v3 + ':mtime' × 3`（本机文件的修改时间）。本机文件不再读，mtime 无从谈起，
// 而且「时间没变但内容换了」本来也不该命中缓存 —— 改取字节哈希，
// 于是「在线重下了一份、内容一样」照样命中缓存（省掉几 MB 解析），内容一变缓存就作废。
func BuildSig(files Files) string {
	h := sha256.New()
	for _, fn := range []string{BlockFile, "tdxhy.cfg", "tdxzs3.cfg"} {
		b := files[fn]
		fmt.Fprintf(h, "%s:%d\x00", fn, len(b))
		h.Write(b)
	}
	return CacheVer + ":" + hex.EncodeToString(h.Sum(nil))
}

// ---- 缓存 ----

type cacheFile struct {
	Sig string `json:"sig"`
	// Src / FetchedAt：这份宇宙是哪来的、什么时候取的。取代了旧结构的 `tdx_dir`
	// （那个字段存在的全部意义就是「指向一份本机通达信目录」，现在没有那种东西了）。
	Src       string       `json:"src"`
	FetchedAt string       `json:"fetched_at"`
	Data      *dataPayload `json:"data"`
}

// dataPayload 是缓存里 data 的落盘形态，与 Python 的 dict 逐字段对齐。
// `hy_index` 是 Go 侧新增的键（Python 那份没有，读到就当不认识的键忽略）：它不是 Go 推断出来的
// 数据，而是同一份 tdxzs3.cfg 里现取的 881xxx 代码，所以与 Python 互读不会串口径。
type dataPayload struct {
	Blocks  map[string]map[string]BlockMeta `json:"blocks"`
	Map     map[string]map[string][]string  `json:"map"`
	Hy      map[string]HyEntry              `json:"hy"`
	HyIndex map[string]string               `json:"hy_index,omitempty"`
	Mkt     map[string]int                  `json:"mkt"`
	ReadAt  string                          `json:"read_at"`
}

func (d *Data) payload() *dataPayload {
	return &dataPayload{Blocks: d.Blocks, Map: d.Map, Hy: d.Hy, HyIndex: d.HyIndex, Mkt: d.Mkt, ReadAt: d.ReadAt}
}

func payloadToData(p *dataPayload) *Data {
	if p.Blocks == nil {
		p.Blocks = newBlocks()
	}
	if p.Map == nil {
		p.Map = newMap()
	}
	if p.Hy == nil {
		p.Hy = map[string]HyEntry{}
	}
	if p.HyIndex == nil {
		p.HyIndex = map[string]string{}
	}
	if p.Mkt == nil {
		p.Mkt = map[string]int{}
	}
	d := &Data{
		Blocks: p.Blocks, Map: p.Map, Hy: p.Hy, HyIndex: p.HyIndex, Mkt: p.Mkt, ReadAt: p.ReadAt,
		Order:          map[string][]string{"FG": {}, "GN": {}, "ZS": {}},
		ConceptMembers: map[string][]string{},
	}
	for k, mm := range p.Blocks {
		for name := range mm {
			d.Order[k] = append(d.Order[k], name)
		}
	}
	for code, names := range p.Map["GN"] {
		for _, nm := range names {
			d.ConceptMembers[nm] = append(d.ConceptMembers[nm], code)
		}
	}
	return d
}

func tryCache(path, sig string) (*Data, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var c cacheFile
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, false
	}
	if c.Sig == sig && c.Data != nil {
		return payloadToData(c.Data), true
	}
	return nil, false
}

func writeCache(path, sig string, d *Data) error {
	b, err := json.Marshal(&cacheFile{
		Sig: sig, Src: "7709 在线", FetchedAt: time.Now().Format("2006-01-02 15:04:05"), Data: d.payload(),
	})
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// LoadStaleCache 读**本程序自己**那份解析缓存（不看内容指纹）。
// 在线取不到板块文件时用它顶着，并把「上次是什么时候取的」回报出去，日志必须写清。
// 注意这不是「本机通达信数据」：它是由在线字节解析出来的结果缓存。
//
// 但 **当前 `CacheVer` 之前的缓存一律拒用**：v5 及更早那份 `hy.name` 是**三级**行业名
// （2026-12-02 改成二级，见 hyLevelRunes）；v4 及更早连 `hy_index`（行业名 -> 881xxx）都没有，行业板块在
// 走势页连指数码都取不到；再往前（v3 及更早）那些 `sig` 是三个本机文件的 mtime、`tdx_dir`
// 指向安装目录，也就是「宇宙来自本机文件」的凭证。留着它们，删掉本机读取就只是做样子。
func LoadStaleCache(path string) (*Data, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var c cacheFile
	if err := json.Unmarshal(raw, &c); err != nil || c.Data == nil {
		return nil, "", fmt.Errorf("板块缓存读不出：%s", path)
	}
	if !strings.HasPrefix(c.Sig, CacheVer+":") {
		return nil, "", fmt.Errorf("板块缓存是旧格式（sig=%q，没有 %s 前缀）：旧宇宙要么来自本机通达信文件（已不再读），要么缺行业指数码表 hy_index，要么行业名是旧层级（三级），一律重建", c.Sig, CacheVer)
	}
	return payloadToData(c.Data), c.FetchedAt, nil
}

// ---- describe ----

// Describe 给定 6 位代码，返回风格/概念/指数/行业/市场字符串（与 Python describe 对齐）。
func Describe(code string, d *Data, maxItems int) map[string]any {
	code = strings.TrimSpace(code)
	fg := d.Map["FG"][code]
	gn := d.Map["GN"][code]
	zs := d.Map["ZS"][code]
	market := "?"
	if m, ok := d.Mkt[code]; ok {
		if nm, ok2 := MarketName[m]; ok2 {
			market = nm
		}
	}
	industry := "-"
	if e, ok := d.Hy[code]; ok && e.Name != "" {
		industry = e.Name
	}
	gnHead := gn
	if len(gnHead) > maxItems {
		gnHead = gnHead[:maxItems]
	}
	zsHead := zs
	if len(zsHead) > maxItems {
		zsHead = zsHead[:maxItems]
	}
	joinOrDash := func(list []string) string {
		if len(list) == 0 {
			return "-"
		}
		return strings.Join(list, "、")
	}
	return map[string]any{
		"style":        joinOrDash(dedup(fg)),
		"style_all":    dedup(fg),
		"concept":      joinOrDash(dedup(gnHead)),
		"concept_all":  dedup(gn),
		"index_member": joinOrDash(dedup(zsHead)),
		"industry":     industry,
		"market":       market,
	}
}

// IndexFullNames 导出板块指数代码 -> 全名映射（供对拍/诊断）。
func IndexFullNames(files Files) map[string]string { return indexFullNames(files) }

// RawSplit 取一份里的某个文件，按行 strip 后 split('|')，前 n 行（供对拍）。
func RawSplit(files Files, fn string, n int) [][]string {
	lines, ok := fileLines(files, fn)
	if !ok {
		return nil
	}
	out := make([][]string, 0, n)
	for i, line := range lines {
		if i >= n {
			break
		}
		out = append(out, strings.Split(strings.TrimSpace(line), "|"))
	}
	return out
}

// ---- 板块文件的唯一来源：7709 在线（2026-12-01 起不再读本机通达信目录）----

// OnlineHQ / OnlineZipMembers 在线要下的文件（见 tdx_blocks.py）。
var (
	OnlineHQ         = []string{"infoharbor_block.dat", "tdxhy.cfg"}
	OnlineZip        = "zhb.zip"
	OnlineZipMembers = []string{"tdxzs3.cfg", "tdxzs.cfg"}
)

// BlockFileGetter 取一个**在线**板块文件的字节（`*tdx.Client.GetBlockFile` 就是它，
// commands.go:729）。抽成接口的唯一目的：让「在线取板块」这条策略能用假字节流离线测，
// 而不是拿真网络赌（老测试只能靠 blocksDial 返回 nil 演失败那一档）。
type BlockFileGetter interface {
	GetBlockFile(name string, maxChunks int) []byte
}

// FetchOnlineFiles 从 7709 取板块四文件，**只留在内存里**（复用 tdx.Client.GetBlockFile）。
//
// 这里是板块宇宙的唯一入口：既不写盘（不再有 `tdx\`、`tdx_online\` 那种文件副本），
// 也不回读任何本机通达信目录。返回文件集合与拿到的个数；
// 连接为 nil 或一个都没拿到 → 交调用方降级（用本程序自己的解析缓存，见 LoadStaleCache）。
//
// 下载**另开一条连接**是有原因的（2026-11-28 现场）：板块文件走 0x02c5+0x06b9 分块
// （zhb.zip 1.3 MB），拿引擎那条五档会话去下容易被站点掐断，掐了之后行情会话也跟着废。
func FetchOnlineFiles(cli BlockFileGetter, log func(string)) (Files, int) {
	if log == nil {
		log = func(string) {}
	}
	files := Files{}
	if cli == nil {
		log("板块文件：没有可用的 7709 站点")
		return files, 0
	}
	put := func(fn string, data []byte) {
		if len(data) == 0 {
			log(fmt.Sprintf("板块文件：%s 下载为空", fn))
			return
		}
		files[fn] = data
		log(fmt.Sprintf("板块文件：%s %d KB", fn, len(data)/1024))
	}
	for _, fn := range OnlineHQ {
		put(fn, cli.GetBlockFile(fn, 0))
	}
	zb := cli.GetBlockFile(OnlineZip, 0)
	if len(zb) > 2 && zb[0] == 'P' && zb[1] == 'K' {
		for _, fn := range OnlineZipMembers {
			if data, ok := zipExtract(zb, fn); ok {
				put(fn, data)
			} else {
				log(fmt.Sprintf("板块文件：%s 在 %s 里没有", fn, OnlineZip))
			}
		}
	} else {
		log(fmt.Sprintf("板块文件：%s 没拿到（%d 字节，不是 zip）", OnlineZip, len(zb)))
	}
	return files, len(files)
}

// ---- 小工具 ----

func prefixRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func dedup(list []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, x := range list {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

var _ = json.Marshal
