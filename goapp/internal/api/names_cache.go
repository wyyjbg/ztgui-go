package api

// ---------------------------------------------------------------------------
// names_cache.go —— **名称表（7709 证券列表 0x0450）的按日落盘缓存**
// （docs/扫尾清单.md §1.3-6「名称表没有按日缓存：每次 boot 重取两市」；
// 文档点名未做的那条「未做：名称表按天缓存（−25 秒）」= docs/GO_迁移结果.md:848）。
//
// ## 现场代价：那两个自相矛盾的秒数分别是哪一段
//   - `GO_在线取数地图.md:107`（§4.2 那张「7709 命令 → Go 方法 → 调用点」表）写的是
//     **0x0450 取数本身**：沪深串行、每页 1,000 条、53,492 条 ≈1.55 MB ≈**1.1 秒**
//     （`engine_source.go:506-511` 的注释也是这个数：单市场 ~0.6s、两市串行 ~1.1s）。
//   - `GO_迁移结果.md:848`（§16，2026-12-01 14:2x 那次实盘启动账）写的是
//     「启动 37 秒（名称表两张 **25 秒**）」——那是**那一次启动里这一段实际花掉的墙钟**
//     （同一行里还有「六次启动重扫六遍」这类站点抖动的账），不是协议取数的下限。
//   ⇒ 两个数不是同一件事：1.1 秒是「站点正常、包都回来」的实测下限，25 秒是「那次现场
//   碰上慢站/翻页抖」的墙钟。落盘之后**两种都归零**（0 个站点请求；读 1.1 MB JSON ≈20 ms，
//   见下面「实测」与 `cycle_wire.go:260` 同款判断）。
//   - **本次（2026-12-01 22:0x）直连实测**（站点 116.128.203.70:7709）：握手 0.37 s，
//     market=0 24,809 条 / 1.02 s，market=1 28,744 条 / 1.10 s ⇒ 两市串行合计 **53,553 条 / 2.53 s**；
//     同一份数据落盘 1,186,026 字节（**1.13 MB**），读回 + 实算条数 **18.4 ms**。
//     （53,553 这个条数与 `GO_在线取数地图.md:917` 那次现场的数字**完全一致**。）
//
// ## 数据形状（先核实，再定文件格式）
//   - `internal/tdx/commands.go:681-706 SecurityNames(market, maxPages, maxRows) map[code]name`：
//     游标是 `start += len(rows)`，单页固定 1,000 条（`internal/tdx/frame.go:21 SecPage`），
//     boot 传的是 `maxPages=40`、`maxRows=40000` ⇒ 每市**上限 4 万条**（实测两市合计 ~5.3 万）；
//     某页 `SecurityList` 出错就 `break`，**保住已抓到的那部分** —— 这正是历史上
//     「每边只回一页 = 2,000 条」那类**半表**的来源（`GO_迁移结果.md` §6 根因 10）。
//   - **沪深同码不同标的**（`commands.go:681-682` 明写）⇒ 必须按市场分开存。
//   - 引擎那侧是 `engine.NameMap`（`internal/engine/bars.go:49-123`）：两张表 ——
//     `byMkt[(market,code)]` 与 `byCode[code]`，带读写锁（名称表并发读写是 fatal error）。
//   - 名称不是装饰：`Engine.bandFor`（`internal/engine/monitor.go:1047-1092`）按名字里
//     有没有 `ST` 收窄涨跌幅档 ⇒ 名字表空/陈旧 = 主板 ST 按 10% 档算涨停价 = 首封/末封/开板全错
//     （`st_band_test.go` 顶部那批现场就是这条）。所以**坏文件绝不能给出空表**。
//
// ## 为什么是「一个文件 + 里面写 date」，不是 `security_names_<YYYYMMDD>.json`
//   1. 名称表是**全量快照**，不是按日累积的账：新的一天整份覆盖，留旧文件没有任何读者；
//   2. 一份实测 **1.13 MB**（53,553 条，见上面「本次直连实测」）。按日一份就是每天 1.1 MB 垃圾，
//      而这个仓库**没有任何缓存 GC**；
//   3. 仓库里「文件名带日期」那一族（`bars_cache_<date>.json`/`static_cache_<date>.json`/
//      `tick_sum_<date>.json`）带日期是为了**与 Python 按日互读**（`engine/cache.go:17-19`）；
//      这份不与 Python 共用，没有那个约束。Go 自己的产物一律是「单文件 + 里面写日期」：
//      `zt_pool_scan_state.json`（`engine/cache.go:408-437`）、`cycle_bars_cache.json`
//      （`api/cycle_wire.go:251-258`）、`trend_bars_cache.json`（`trend/bars_disk_cache.go:50-89`）。
//
// ## **Go 专用，不与 Python 共用**（§10.4 / §10.2 的纪律）
//   1. Python 的名称来自 **HTTP 静态快照**，不是 7709：`GO_迁移结果.md:114`
//      「Python 名称来自 HTTP 静态快照，Go 不走 HTTP → `Quote.Name` 恒空」、
//      `internal/engine/bars.go:126-127`「Python 用 HTTP 静态快照带名称，Go 不走 HTTP，
//      名称全从这里来（7709 0x0450 + tdxhy.cfg）」⇒ **Go 没有那条 HTTP 路**，不能简单不取。
//   2. 全仓搜过名称表类落盘文件（`*names*.json`）：**0 命中**（扫尾清单 §1.3-6 也是这么写的：
//      「全仓 0 处落盘」）。Python 侧既然不用 0x0450，就不会读任何 0x0450 的产物。
//   3. Python 版本体不在分发包里（`PROVENANCE.md:45`「已知不在包里的东西：Python 版本体与
//      跨语言对拍脚本」）⇒「Python 会不会读我这个新键」拿不出正面证据，就按没证据处理：
//      新开 Go 专用文件。现成教训两条：§10.2 的 `tick_sum_<date>.json`（Go 重写后 Python
//      吃它就对不上，只能从对拍清单里剔掉）、§10.4 的 `pool_dead`（Go 的推断，因此**不落进**
//      共用的 `zt_pool_bars_cache.json`）。
//
// ## 失效规则（一句话版）
//   **当天的那份就够用；跨日必重建；当天的太老也重取一次。**
//   - `date` ≠ 今天（墙上今天，见下面「为什么按墙上今天」）→ 重取；
//   - `saved` 距 `nowT()` 超过 `namesCacheMaxAge`（默认 4 小时）→ 重取一次（改名/ST 加帽兜底）；
//   - 读不回 / 版本不认识 / 没有 `saved` / 条数低于门槛（疑似半表）→ 当没有，重取；
//   - 以上都不满足 → **0 个站点请求**，直接喂 `engine.NameMap`。
//   写侧对称：**空表不落盘**、**低于门槛的半表也不落盘**（但照用，不假装失败 —— 见函数注释）。
//   落盘一律 `.tmp → rename`（§10.5 纪律①）。
//
// **接法**（由 lead 在 `engine_source.go` 接，本文件不动那个文件）：
//
//	names := engine.NewNameMap()
//	nameGot := s.loadSecurityNamesCached(cli, names)   // ← 替掉 engine_source.go:402 的 loadSecurityNames(cli, names)
//
// 返回值含义与 `loadSecurityNames` 逐个相同（= 0x0450 覆盖几只），所以 boot 里那段
// 「hy 兜底」（`engine_source.go:404-413`）和末尾的汇总日志（`:489-490`）都不用动。
// 本文件只管 0x0450 那一段；**hy 兜底留在调用点**（它依赖刚解析出来的板块宇宙，
// 每次 boot 都便宜，把它塞进缓存反而会把「板块宇宙是几点的」这件事藏起来）。
// ---------------------------------------------------------------------------

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"dingpan/internal/engine"
	"dingpan/internal/tdx"
)

// NamesCacheFile 落盘文件名：**Go 专用**，不与 Python 共用（理由见文件头「Go 专用」三条）。
const NamesCacheFile = "security_names_cache.json"

// NamesCacheVer 形态版本：读侧认不出来就当没有（宁可不省这次请求，也不吃错形状）。
const NamesCacheVer = "v1"

const (
	// namesCacheMaxAge 「当天那份还能不能用」的年龄窗（改名兜底，默认 4 小时）。
	// 为什么是 4 小时，而不是 12 小时（板块那份 `blockFreshWindow`）也不是「只认日期」：
	//   - 只认日期最省，但一天里最早那次 boot 取的名字会用到收盘：交易所的改名/加帽
	//     通常在**当天开盘前后**落到证券列表里，早上 8 点取的那份到下午还是旧的；
	//   - 4 小时 ⇒ 一个长跑进程（09:00–15:00）最多为名称表多跑**一趟** 0x0450，
	//     而每次重取都会把 `saved` 往前推，所以「站点抖 → 反复整 boot」那种 boot 风暴
	//     （`reconnect.go:151-190`）里，名称表最多每 4 小时被打一次，不会变成新的请求风暴；
	//   - 再小（1 小时）对**改名当天**更快，但代价落在最坏的时段（站点抖的时候 boot 更密）。
	//   注意这条只是「便宜兜底」，真正的安全网在引擎里：名字给的档被当日成交推翻时，
	//   `Engine.bandFor` 会改判并打日志（`monitor.go:1063-1091`、`bars.go:287-293`），
	//   所以陈旧的名字最多让第一轮难看，当日就会自愈 —— lead 要更强/更弱都可以改这里。
	namesCacheMaxAge = 4 * time.Hour
	// namesMinRows 读侧与写侧同一条门槛：**低于这个数就当半表**（不读、也不写）。
	// 为什么是 30,000：实测两市全量 ~53,400 条（`GO_在线取数地图.md:107` 53,492 /
	// `GO_迁移结果.md:268` 53,362），而历史上出过的事故是**每边只回一页 = 2,000 条**；
	// 门槛取全量的六成，既不会误杀正常站点，又能把那种半表挡在门外（半表喂进判定 =
	// 大面积退化成行业名/无名字 = ST 档判错）。取不到的那天就是不缓存，下次照常重取。
	namesMinRows = 30000
	// namesPages / namesRowsCap 与 `engine_source.go:525` 现有调用逐个相同（40 页 × 1000 条）。
	namesPages   = 40
	namesRowsCap = 40000
)

// namesCacheFile `security_names_cache.json` 的整体形态（字段名照 `扫尾清单.md:77`
// 建议的 `{date,saved,names}`，再加 `ver`/`rows` 两个自证字段）。
// `names` 的键是**十进制市场号字符串**（JSON 对象键只能是字符串）：`"0"`=深、`"1"`=沪。
type namesCacheFile struct {
	Ver   string                       `json:"ver"`
	Date  string                       `json:"date"`  // YYYYMMDD：这份属于哪一天（取数那天的墙上今天）
	Saved string                       `json:"saved"` // RFC3339：写盘那一刻（改名兜底按它判年龄）
	Rows  int                          `json:"rows"`  // 两市合计条数（现场对账用；判据用实算的那个）
	Names map[string]map[string]string `json:"names"` // 市场号 → (代码 → 名称)
}

// namesCachePolicy 判据参数。零值=用上面三个默认（lead 只想接一行的时候就传零值）。
type namesCachePolicy struct {
	MaxAge  time.Duration // 0=默认 namesCacheMaxAge
	MinRows int           // 0=默认 namesMinRows
	Force   bool          // true=无视当日缓存，直接重取（lead 以后接 --refresh-names / --fresh 用的口子）
}

// NamesOutcome 一次「取名称表」的结论：boot 日志、用例断言、Status 都能用它。
// 语义与 `loadSecurityNames` 的返回值对齐：`Rows` = **写进名称表的条数**（0x0450 覆盖几只）。
type NamesOutcome struct {
	Date     string      // 这份缓存归属的日子（墙上今天）
	FromDisk bool        // true = 读的是盘上那份 ⇒ 本次 0 个站点请求
	Fetched  bool        // true = 本次真的取了（最多一次）
	Wrote    bool        // true = 本次取的结果已落盘
	Rows     int         // 写进 engine.NameMap 的条数（两市合计）
	Markets  map[int]int // 每个市场写进去几条（日志/用例对账）
	Age      time.Duration
	Reason   string // 为什么命中 / 为什么重取（已经打过日志，这里留个可断言的短标签）
	Err      error  // 落盘/序列化错误（非致命：本次结果照样可用）
}

// namesCachePath 落盘路径（与板块/周期那两份同一目录：`opts.CacheDir`）。
func (s *EngineSource) namesCachePath() string {
	if s.opts.CacheDir == "" {
		return NamesCacheFile
	}
	return filepath.Join(s.opts.CacheDir, NamesCacheFile)
}

// 落盘底座。生产就是 os 那三个；用例换掉它们才能钉住「先 .tmp、再 rename」这一步
// （§10.5 纪律①；同 `trend/bars_disk_cache.go:99-105` 的写法）。
var (
	namesWriteFile  = os.WriteFile
	namesRenameFile = os.Rename
	namesRemoveFile = os.Remove
)

// loadSecurityNamesCached `loadSecurityNames` 的**同签名同语义**替身（中间垫了按日缓存）。
// lead 接这一行就够：boot 里 `nameGot := loadSecurityNames(cli, names)`
// → `nameGot := s.loadSecurityNamesCached(cli, names)`。
// 站点会话不可用（cli==nil）时返回 0 并**不落盘**（与改前一致：那份表本来就是空的）。
func (s *EngineSource) loadSecurityNamesCached(cli *tdx.Client, names engine.NameMap) int {
	out := s.loadNamesCached(names, func() map[int]map[string]string {
		return fetchSecurityNames(cli)
	}, namesCachePolicy{})
	return out.Rows
}

// loadNamesCached 按日缓存的核心：
//
//	当日那份可用 ⇒ 0 个站点请求；没有 / 坏 / 跨日 / 超过 namesCacheMaxAge ⇒ 调 fetch 一次并落盘。
//
// `fetch` 只负责取数，返回 `market → (code → name)`，**不要**自己往 `names` 里写
// （写名称表由这里统一按市场升序做，理由见 applyNames 的注释）。
//
// 失败语义（调用点按这个决定要不要报警）：
//   - 盘上没有 / 读不回 / 坏 JSON / 版本不认识 / 跨日 / 太老 / 条数像半表 → **不算失败**，
//     退回 `fetch()` 取一次；
//   - `fetch` 给了空表 → 名称表保持空、**不落盘**、`Rows=0`（空表会把 ST/涨跌幅档判定带歪，
//     落盘只会把坏的一天钉到收盘）；调用点该照旧走 hy 兜底并把条数打日志；
//   - `fetch` 给了非空但低于门槛的表 → **照用**（不假装失败，行为与改前一致）但**不落盘**；
//   - 落盘失败 → 只带在 `Err` 里并打日志，本次结果照样用（缓存是省时间的，不是正确性的来源）；
//   - 只有「盘上没有 **且** fetch 也没给东西」才是真的没有名称表（`Rows==0`）。
//
// 没有进程内 memo：boot 一次读一次盘（1.13 MB / 53,553 条实测读回+实算 ≈20 ms），
// 所以换日之后**任何**再调用都会自动重取，不需要谁去清 `Engine.Names`。
// 只在 boot（单线程）里调，不与其他 goroutine 抢。
func (s *EngineSource) loadNamesCached(names engine.NameMap, fetch func() map[int]map[string]string, p namesCachePolicy) NamesOutcome {
	if p.MaxAge <= 0 {
		p.MaxAge = namesCacheMaxAge
	}
	if p.MinRows <= 0 {
		p.MinRows = namesMinRows
	}
	now := s.nowT()
	day := now.Format("20060102")
	out := NamesOutcome{Date: day, Markets: map[int]int{}}
	path := s.namesCachePath()

	// 1) 先看盘上那份（不可用就顺手把「为什么不可用」打进日志，然后往下走取数）。
	if !p.Force {
		if hit, ok := s.readNamesCache(path, day, now, p); ok {
			out.FromDisk, out.Age = true, hit.age
			out.Rows, out.Markets = applyNames(names, hit.table)
			out.Reason = "cache"
			s.logf("名称表：读回当日缓存（%s，%d 条，取于 %s，距 %s）⇒ 本次 0 个 0x0450 请求",
				NamesCacheFile, out.Rows, hit.saved, humanAge(hit.age))
			s.logNamesSample(names, out.Markets, "当日缓存")
			return out
		}
	}

	// 2) 没有可用的那份：取一次（fetch 一次 = 两市各 ≤40 页 0x0450，串行）。
	if fetch == nil {
		out.Reason = "no_fetch"
		s.logf("名称表：没有取数工厂（fetch=nil），本次名称表为空")
		return out
	}
	table := fetch()
	out.Fetched = true
	rows := countTable(table)
	if rows == 0 {
		out.Reason = "empty_fetch"
		s.logf("名称表：本次 0x0450 一条都没取到 ⇒ 不落盘（空表会把 ST/涨跌幅档判定带歪）；下面只看 hy 兜底能补几只")
		return out
	}
	out.Rows, out.Markets = applyNames(names, table)
	if rows < p.MinRows {
		out.Reason = "thin_fetch"
		s.logf("名称表：本次只取到 %d 条（门槛 %d）—— 照用但**不落盘**，下次启动会重取（别把半表钉成当天一天的结论）",
			rows, p.MinRows)
		return out
	}
	out.Reason = "fetched"
	s.logNamesSample(names, out.Markets, "0x0450")
	if err := s.saveNamesCache(path, day, now, table); err != nil {
		out.Err = err
		out.Reason = "fetched_unwritten"
		s.logf("名称表落盘失败（%s）：%v —— 本次结果照用，下次启动重取", NamesCacheFile, err)
		return out
	}
	out.Wrote = true
	s.logf("名称表：本次已落盘（%s，%d 条，date=%s）—— 当日再 boot 就 0 请求", NamesCacheFile, rows, day)
	return out
}

// namesCacheHit 盘上那份「可用」时带回来的东西。
type namesCacheHit struct {
	saved string
	age   time.Duration
	table map[int]map[string]string
}

// readNamesCache 读盘上那份并**逐条判可用**：任何一条不过就当没有（并打一行为什么）。
// 判据顺序是有讲究的：先形态（能不能解析/版本），再归属（date），再新鲜（saved/年龄），
// 最后规模（条数门槛）—— 前两条是「这文件不是我的」，后两条是「是我的但不能信」。
// 注意：**任何**不能用的情况都不会删文件，也不会写新东西；改由取数那一步负责。
func (s *EngineSource) readNamesCache(path, day string, now time.Time, p namesCachePolicy) (namesCacheHit, bool) {
	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		if !os.IsNotExist(rerr) {
			s.logf("名称表缓存读不到（%s）：%v —— 本次联网重取", NamesCacheFile, rerr)
		}
		return namesCacheHit{}, false
	}
	f, perr := parseNamesCache(raw)
	if perr != nil {
		s.logf("名称表缓存读不回（%s）：%v —— 本次联网重取", NamesCacheFile, perr)
		return namesCacheHit{}, false
	}
	if f.Ver != NamesCacheVer {
		s.logf("名称表缓存版本不认识（%s ver=%q，认 %q）—— 本次联网重取", NamesCacheFile, f.Ver, NamesCacheVer)
		return namesCacheHit{}, false
	}
	if f.Date != day {
		s.logf("名称表缓存是 %s 那天的（今天 %s）—— 换日重建，联网重取一次", f.Date, day)
		return namesCacheHit{}, false
	}
	saved, serr := time.Parse(time.RFC3339, f.Saved)
	if serr != nil {
		s.logf("名称表缓存里没有可用的 saved 时间戳（%q）—— 本次联网重取（宁可不省这次请求）", f.Saved)
		return namesCacheHit{}, false
	}
	if rows := countNamesFile(f); rows < p.MinRows {
		s.logf("名称表缓存只有 %d 条（门槛 %d）—— 像是历史上那种「每边只回一页」的半表，本次联网重取", rows, p.MinRows)
		return namesCacheHit{}, false
	}
	age := now.Sub(saved)
	if age > p.MaxAge {
		s.logf("名称表缓存是今天 %s 取的（距 %s > %s 的重取窗）—— 重取一次（改名/加帽当天不至于一直用旧名）",
			f.Saved, humanAge(age), humanAge(p.MaxAge))
		return namesCacheHit{}, false
	}
	return namesCacheHit{saved: f.Saved, age: age, table: tableOf(f)}, true
}

// logNamesSample 每个市场打一行样本（文案与改前的 `名称表(0x0450) market=…` 同形，
// 只是把来源标成「当日缓存」——`GO_迁移结果.md:441-451` 说现场就是 grep 这两行数字的，
// 命中缓存时那两行的**前缀会变**，别以为名称表没装）。
func (s *EngineSource) logNamesSample(names engine.NameMap, per map[int]int, src string) {
	mkts := make([]int, 0, len(per))
	for m := range per {
		mkts = append(mkts, m)
	}
	sort.Ints(mkts)
	for _, m := range mkts {
		s.logf("名称表(%s) market=%d：写入 %d 条（样本 %s）", src, m, per[m], nameSample(names, m))
	}
}

// fetchSecurityNames 纯取数：两市各一次 `0x0450`（**必须串行**）。
// 串行与 panic 兜底的道理照 `engine_source.go:506-511`：两个市场并发跑同一条 *tdx.Client
// 会把请求/应答交错，站点返回被污染，每边只拿到第一页（历史上就是那个 2,000 条事故）。
// 返回 `market → (code → name)`；拿不到任何一边就少一个键。
func fetchSecurityNames(cli interface {
	SecurityNames(int, int, int) map[string]string
}) map[int]map[string]string {
	out := map[int]map[string]string{}
	if cli == nil || cli == (*tdx.Client)(nil) {
		return out
	}
	for _, mkt := range []int{0, 1} {
		nm := map[string]string{}
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("0x0450 名称表 market=%d panic：%v", mkt, r)
				}
			}()
			nm = cli.SecurityNames(mkt, namesPages, namesRowsCap)
		}()
		if len(nm) == 0 {
			log.Printf("名称表(0x0450) market=%d：这一市一条都没拿到（连接可能被掐/翻页失败）", mkt)
			continue
		}
		out[mkt] = nm
	}
	return out
}

// applyNames 把一份 `market → (code → name)` 喂进 engine 的名称表。
// **市场必须按升序遍历**（0 然后 1）：沪深同码不同标的，`byCode` 那张只有 code 的表
// 谁后写谁顶掉前面的 —— 改前的 `loadSecurityNames` 就是 `[]int{0,1}` 顺序写，
// 盘上那份也必须按同序回放，否则「读缓存」和「现场取」会得到两张不一样的 `byCode`。
// 市场内的顺序无所谓：`SecurityNames` 每市回的是 map，代码在**一市之内**是唯一的。
// 返回合计与非空名字的实际条数（与改前一样，空名字一律跳过，不写空串）。
func applyNames(names engine.NameMap, table map[int]map[string]string) (int, map[int]int) {
	per := map[int]int{}
	total := 0
	for _, mkt := range sortedMarkets(table) {
		n := 0
		for code, name := range table[mkt] {
			if code == "" || name == "" {
				continue
			}
			names.Set(mkt, code, name)
			names.SetCode(code, name)
			n++
		}
		per[mkt] = n
		total += n
	}
	return total, per
}

func sortedMarkets(table map[int]map[string]string) []int {
	mkts := make([]int, 0, len(table))
	for m := range table {
		mkts = append(mkts, m)
	}
	sort.Ints(mkts)
	return mkts
}

// tableOf 盘上那份 → 内存里的 `market → (code → name)`（市场号解析不出来的键丢掉）。
func tableOf(f namesCacheFile) map[int]map[string]string {
	out := map[int]map[string]string{}
	for key, m := range f.Names {
		mkt, err := strconv.Atoi(key)
		if err != nil || len(m) == 0 {
			continue
		}
		out[mkt] = m
	}
	return out
}

// parseNamesCache 只判「读不读得回」，有效性（日期/年龄/条数）由调用方判。
func parseNamesCache(raw []byte) (namesCacheFile, error) {
	var f namesCacheFile
	if len(raw) == 0 {
		return f, fmt.Errorf("空文件")
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return f, err
	}
	if len(f.Names) == 0 {
		return f, fmt.Errorf("names 段是空的")
	}
	return f, nil
}

// countNamesFile 实算盘上那份的条数（不拿文件里自报的 `rows` 当判据：手改过的文件
// 自报多少都可能是假的）。
func countNamesFile(f namesCacheFile) int {
	n := 0
	for _, m := range f.Names {
		for code, name := range m {
			if code == "" || name == "" {
				continue
			}
			n++
		}
	}
	return n
}

// countTable 同样实算一份刚取回来的表。
func countTable(table map[int]map[string]string) int {
	n := 0
	for _, m := range table {
		for code, name := range m {
			if code == "" || name == "" {
				continue
			}
			n++
		}
	}
	return n
}

// saveNamesCache 落盘（`.tmp → rename`，§10.5 纪律①）。
// 为什么必须原子：这份文件是**当天判定档的唯一名称来源**，被杀在中间就留下一截废 JSON
// ⇒ 下次启动读不回 ⇒ 白打两市 0x0450（慢站就是 §16 那 25 秒）。
// 同目录 rename 是原子替换 ⇒ 读方只会看到「旧的完整」或「新的完整」。
// 只在**门槛之上**的结果才走到这里（调用方已经把空表/半表挡住了）。
func (s *EngineSource) saveNamesCache(path, day string, now time.Time, table map[int]map[string]string) error {
	f := namesCacheFile{
		Ver:   NamesCacheVer,
		Date:  day,
		Saved: now.Format(time.RFC3339),
		Rows:  countTable(table),
		Names: map[string]map[string]string{},
	}
	for _, mkt := range sortedMarkets(table) {
		key := strconv.Itoa(mkt)
		m := make(map[string]string, len(table[mkt]))
		for code, name := range table[mkt] {
			if code == "" || name == "" {
				continue
			}
			m[code] = name
		}
		f.Names[key] = m
	}
	// 中文不转义（同 `engine/cache.go:63-72 marshalNoEscape` 的 ensure_ascii=False 口径）。
	// 实测：这份文件里**没有** `<>&`，所以转义与否字节数完全一样（1,186,026 vs 1,186,026）
	// —— 不转义是为了「与 Python 那族文件同一口径、肉眼可读」，不是为了省体积；
	// 真正省的是**不开缩进**（`cycle_bars_cache.json` 那种 MarshalIndent 是 3.8 MB 里的空白税）。
	body, err := namesMarshal(f)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("建目录失败：%w", err)
		}
	}
	tmp := path + ".tmp"
	if err := namesWriteFile(tmp, body, 0o644); err != nil {
		_ = namesRemoveFile(tmp)
		return fmt.Errorf("写 %s 失败：%w", tmp, err)
	}
	// Windows 上 rename 通常能直接替换已存在的目标，但目标被别的进程（编辑器/杀软）占着时
	// MoveFileEx 会失败；先 Remove 一次是这仓库既有的做法（`engine/cache.go:53-59`、
	// `api/panels_dump.go:70-77`）。代价：Remove 成功而 rename 失败会连旧文件一起丢 ——
	// 这只发生在「已经取到一份全量新表」之后，丢了下次重取即可，不是正确性损失。
	_ = namesRemoveFile(path)
	if err := namesRenameFile(tmp, path); err != nil {
		_ = namesRemoveFile(tmp)
		return fmt.Errorf("改名 %s → %s 失败：%w", tmp, NamesCacheFile, err)
	}
	return nil
}

// namesMarshal 中文不转义的那份 JSON（同 `engine/cache.go:63-72 marshalNoEscape`，
// 但这份文件不与 Python 共用，转义只关系到体积与读写速度）。
func namesMarshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// namesCachePeek 只给用例/诊断用：读回那份文件的 (ver, date, saved, 实算条数)。
func namesCachePeek(path string) (string, string, string, int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", "", 0, err
	}
	f, perr := parseNamesCache(raw)
	if perr != nil {
		return f.Ver, f.Date, f.Saved, countNamesFile(f), perr
	}
	return f.Ver, f.Date, f.Saved, countNamesFile(f), nil
}
