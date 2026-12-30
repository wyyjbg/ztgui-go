package api

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dingpan/internal/blocks"
	"dingpan/internal/em"
	"dingpan/internal/engine"
	"dingpan/internal/tdx"
	"dingpan/internal/trend"
)

// EngineSource 把 internal/engine（Python Monitor 的移植）接到 api 层：
// 一轮 = 全市场五档 → 逐只判定 → 行增量推给前端。
//
// 推送式刷新（对齐 zt_gui 的「方案 A」）：
//   - 每轮只推**签名变了的行**（rows:delta），不整表重推；
//   - status 每轮一次；事件流（首次封板/回封/炸板）即时推 alert:seal；
//   - 日K/分时不广播，前端按需拉，走 engine 自己的缓存（五档能零请求更新最后一根）。
type EngineSource struct {
	cfg  Config
	opts engine.Options
	App  *App // 回指：日志要进前端的日志页

	lifecycle      sync.Mutex
	cancel         context.CancelFunc
	workers        sync.WaitGroup
	market         *marketSnapshot // 由扫描线程生成，mu 只保护指针交换
	chartMu        sync.Mutex
	chart          *engine.Engine
	chartOwner     *engine.Engine
	mu             sync.Mutex
	eng            *engine.Engine
	cli            *tdx.Client
	data           atomic.Pointer[blocks.Data] // 板块宇宙；跨日会换（见 maybeUniverse），读一律走 universe()
	running        bool
	mode           string
	status         map[string]any
	sig            map[string]string
	eventSeen      int
	round          uint64
	cands          []engine.CodeMkt // 候选闸门后的盯盘清单（全市场扫描的产物）
	candTS         time.Time        // 上一次**扫成**的时刻（只有覆盖够才算，见 candSweepOK；0 = 当天还没有一份完整行情）
	candTry        time.Time        // 上一次**尝试**扫的时刻（扫败也要记，免得每轮猛扫全市场）
	candFails      int              // 连续几拍没扫成（只用于日志与排障）
	paneMu         sync.Mutex       // 独立读连接的创建、重试与释放
	paneSpare      *engine.TDXSource
	paneOwner      *engine.Engine
	paneRetryAt    time.Time
	closed         bool
	cycleComputeMu sync.Mutex
	// 周期自动刷新：热度/阶段/温度/晋级四个页签全靠 cycle:snapshot。
	// 以前只有前端点「重算周期」才算一次 → 打开界面这几页一直是空的。
	lastCycleAt time.Time
	cycleBusy   bool
	// 最近一份算好的快照（相位/辨识度/温度三页共用）。界面是按页签取快照的，
	// 三个页签来回切就是同一份数据取三遍；60 秒内直接复用（见 cycleSnapshotMemoTTL）。
	lastCycleOut      map[string]any
	lastCycleOutAt    time.Time
	lastCycleDays     int
	lastCycleStrength float64
	lastCycleIdent    bool // 这份里辨识度算过没有（开屏那趟没有行情行，不能拿去复用）
	// 880003 平均股价：以前**每趟快照都打一次站点**（收盘后内容完全相同）。
	// 这份进程内 memo 按「日期+count」键，收盘后/复盘日期永久、盘中 300 秒（cycle_wire.go::AvgBars）。
	avgMemo    []map[string]any
	avgMemoAt  time.Time
	avgMemoKey string
	// 东财快照钩子（只喂显示列，见 em_wire.go）
	emMu    sync.Mutex
	emBusy  bool
	emTS    time.Time     // 上次真正抓东财的时刻（成功失败都记，用于节流）
	emGap   time.Duration // 下次重试的间隔：成功回到 90s，失败按 emBackoff 退避
	emFails int
	// 东财**涨停池**的行业短名（hybk）——em_industry 的正源，clist 的 f100 只兜底。
	// 见 em_wire.go::refreshEMIndustries 与 engine/em_static.go::SetEMIndustries。
	emPool      *em.PoolFetcher
	emPoolTS    time.Time
	emPoolGap   time.Duration
	emPoolFails int
	emPoolBusy  bool
	// blocksDial：取板块文件用的连接工厂（默认 tdx.ConnectBest）。测试里置成返回 nil，
	// 就能确定性地演「在线不可用 → 用过期解析缓存顶着」这条降级路径，而不是拿真网络赌。
	blocksDial func() *tdx.Client
	// blocksFetch：整份在线板块包的取数工厂（默认 fetchBlockFilesOnline = 另开连接 + blocks.FetchOnlineFiles）。
	// 注入点是给用例的：换成假的字节流，就能离线钉住「缓存新鲜就不联网 / 过期就重取 /
	// 取不到就用过期缓存 / 什么都没有就报错」这四档。
	blocksFetch func() (blocks.Files, int)
	// blocksLoad：解析在线板块包的工厂（默认 blocks.LoadBlocksFromFiles）。也是给用例数的计数器：
	// 轻连这条路的验收就是「板块/名称/日历一次都没重载」，光看日志不算证据。
	blocksLoad func(files blocks.Files) (*blocks.Data, error)
	// 取数通道的分级恢复（复盘 §7-E2；状态机与门槛都写在 reconnect.go 顶部）：
	//   dial     重建会话的工厂（默认 dialTDX：--host 只连那一个，否则 ConnectBest 选最快站）
	//   bootFull 整 boot 的出口（默认 boot：重连+重选站+重读板块/日历/缓存/断点状态）
	// 两个注入点是给用例的：不换成假工厂就没法离线钉住「抖一下只走轻连」「连不上 N 次才升级」。
	dial func() (*tdx.Client, error)
	// healNow 「换一条会话」这一步的测试注入点（见 healSession）。真拨站会把 eng.Src 换掉，
	// 离线用例里那个假源就没了，所以那条路要能被记账代替。
	healNow    func() error
	bootFull   func() error
	lightTries int       // 轻连尝试次数（诊断/用例）
	lightFails int       // **连续**轻连失败次数，到 lightFailsToFullBoot 就升级整 boot
	roundFails int       // **连续**轮次失败次数（任何一轮成功就归零）
	fullBoots  int       // 整 boot 次数（含首次装载）
	blockLoads int       // 板块四文件被重读的次数（整 boot 才该加；轻连必须 0）
	netSuspect bool      // 本轮五档**部分**回包出错（meta.Dead 且 Got>0）：站点半死，换会话但不算失败
	lastHealAt time.Time // 上次「半死→换会话」的时刻（按 suspectHealGap 节流）
	// lastFlushKind 周期落盘日志的去重：只有「真写了」或「类别变了」才打一行
	//（engine.CacheFlushReport.Reason 里带「距上次几秒」这种数字，每轮都变，拿它去重等于每轮都打）。
	lastFlushKind string
	// 晋级率两个绑定（Promotion/PromoCurve，契约见 API.md §4.1 + promo_wire.go）。
	// 桥按引擎实例缓存：引擎换了（重建）就要换桥，别让旧引擎的状态继续被读。
	promo    *PromoBridge
	promoEng *engine.Engine
	// promoPub：上一次**发布给界面**的晋级率快照指纹（只在它变了时打一行日志）。
	// 见 promo_wire.go::promoPanesSnapshot —— 「晋级率整页空」以前没有任何现场证据。
	promoPub string
	// promoServed：上一次**绑定实际读到**的晋级率指纹（与 promoPub 成对，见 promoServedLog）。
	promoServed string
	// cycleKline：周期快照的概念日K **跨快照**缓存（复盘 §7-B5）。以前每次快照都把 269 个概念
	// 各发一个 0x052d（≈271 请求/快照）且不复用；历史日/收盘后干脆永久复用，盘中 300 秒。
	cycleKMu   sync.Mutex
	cycleKline map[string]cycleKlineRec
	// cycleKLoaded：盘上那份（cycle_bars_cache.json）读回来过没有；
	// cycleKDirty：这轮有没有真取到新数据 —— 只有 true 才写盘，别每 5 分钟白写 1 MB。
	cycleKLoaded bool
	cycleKDirty  bool
	// 时段闸门的状态（见 paceNow/setPace）：paceNote 用来只在时段真的变了时打一行日志。
	paceNote    string
	candEvery   time.Duration
	paceSettled bool             // 上次打「时段：…」那行时是不是「当日已定盘」（文案跟着状态走，只在状态变了时重打）
	datePinned  bool             // 用户显式给了 --date（复盘历史日）：这种时候不按时段降速
	nowOverride func() time.Time // 测试注入
	// 「当日已定盘」（扫尾清单 §1.3-1）：最后一次**真实喂进状态机**的那批价（merge 之后那份）
	// 与它那一轮的取数统计。定盘之后（钟点过 15:05 / 目标日不是墙上今天 / 日历判死那天）
	// 每轮吃这份，候选全市场扫描不再按节奏重跑、watch 也不再去站点取五档 ——
	// 实测 2026-12-01 盘后 15:05–17:15 那 2,300 个站点请求换来的状态变化是 0。
	lastQuotes map[string]*engine.Quote
	lastMeta   engine.TdxQuoteMeta
	settleSeen string // 已经打过「已定盘」说明日志的日期（只打一次，别每轮刷）
	// universeDate：`s.data` 这份板块宇宙是为哪一天取的（扫尾清单 §1.3-9）。
	// 以前只有 `boot()` 会取：长跑进程跨日就永远用着旧宇宙，新开板块进不了热度/相位，
	// 269 这个数一整天不变。旧口天天重启掩盖了这一点。
	universeDate string
}

// nowT 统一取「现在」，测试可以换掉。
func (s *EngineSource) nowT() time.Time {
	if s.nowOverride != nil {
		return s.nowOverride()
	}
	return time.Now()
}

// setPace 记下本轮的候选刷新间隔；时段变了就打一行日志（别每轮刷）。
// `settled` = 本轮是不是「当日已定盘」（见 roundSettled）：定盘之后候选刷新根本不按节奏跑，
// 再打「候选刷新每 10m0s」就是假话，所以这行的文案跟着状态走（状态没变就不重打）。
func (s *EngineSource) setPace(p roundPace, settled bool) {
	s.mu.Lock()
	s.candEvery = p.candEvery
	changed := s.paceNote != p.note || s.paceSettled != settled
	s.paceNote = p.note
	s.paceSettled = settled
	s.mu.Unlock()
	if !changed || p.note == "" {
		return
	}
	if settled {
		s.logf("时段：%s：当日已定盘：不再按节奏重跑全市场候选扫描，watch 也不重取五档（吃最后一次取到的那份）；"+
			"轮询仍每 %v 走一遍状态机与界面刷新（进入交易时段会自动恢复）", p.note, p.idle)
		return
	}
	s.logf("时段：%s：轮询放慢到 %v、候选刷新每 %v（进入交易时段会自动恢复）", p.note, p.idle, p.candEvery)
}

// candEveryNow 当前该用的候选刷新间隔（0 = 用配置值）。
func (s *EngineSource) candEveryNow() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.candEvery
}

// candSweepMinPct / candRetryGap —— 「这一拍全市场五档算不算扫成」与「没扫成时多久再试」。
//
// 现场（2026-12-02 15:48 与 15:53，新旧两个版本各跑一遍，行为一致）：盘后冷启动的第一拍
// 撞上一条**已经死掉的会话**（`wsasend: An established connection…`），5,585 只**一只都没回**
// （`候选扫描不完整（已取 0 只）` → `候选刷新：8 只（全市场 0 只…）`）。旧代码不管这一拍取到多少
// 都把 `candTS` 写上当下 ⇒ `roundSettled` 立刻为真 ⇒ 盘后再不重扫 ⇒ 涨停表整晚只有 8 行。
// 盘后启动本来一整天就只有这一拍机会，所以这条错法一旦撞上就是"当日数据基本没有"。
//
//   - 下限取 90%：代码表里常年取不到价的（退市/未挂牌/新上市）只有个位数，站点眨眼的
//     那种"少数批次失败"仍算扫成（那本来就是 §1.3-1 要省白读的正常态）；0/5585 必须判不成。
//   - 没扫成时重试间隔压到 60 秒：时段闸门把盘后的候选刷新拉到 10 分钟，那是给
//     "今天已经扫成过一次"省的；今天还空着的时候等 10 分钟，就等于让用户看到
//     "启动半小时只有几只涨停"。盘后轮次本身就是 1 分钟一轮，60 秒是能接受的最快重试。
const (
	candSweepMinPct = 90
	candRetryGap    = 60 * time.Second
)

// candSweepOK 这一拍的全市场五档是否足以当"当日已扫过"（分母 = 送进扫描的代码表只数）。
func candSweepOK(meta engine.TdxQuoteMeta, want int) bool {
	if want <= 0 {
		return false // 代码表都空：那不是"扫成"，那是还没装载好
	}
	return meta.Got*100 >= want*candSweepMinPct
}

// daySwept / daySweptAt 今天是否已经有一次扫成的候选全市场扫描。
// `candTS` 现在**只在扫成时**写，所以这里等价于"当天取到过一份完整行情"。
func (s *EngineSource) daySwept() bool { return s.daySweptAt(s.nowT()) }

func (s *EngineSource) daySweptAt(now time.Time) bool {
	return !s.candTS.IsZero() && s.candTS.Format("20060102") == now.Format("20060102")
}

// healSession 换一条 7709 会话（只能在扫描 goroutine 里调，理由见 reconnectLight 的注释）。
// `healNow` 是测试注入点：离线用例里"换新会话"只能记个账，不能真去拨站
// （真拨会把 eng.Src 换成一条真会话，那个假源就没了）。
func (s *EngineSource) healSession() error {
	if s.healNow != nil {
		return s.healNow()
	}
	return s.reconnectLight()
}

// dayImmutableAt 「这一天」的数据是否已经定盘 —— 不是新立的规矩，是把现成那一条
// （`engine/monitor.go` 的 poolImmutable、`engine/monitor.go` 的 minuteTTLSec 同一族）
// 做成「钟点当参数传进来」的形状，用例才钉得住 15:04 与 15:06 这两侧。
// 用 15:05 而不是 15:00：收盘集合竞价那一下要几分钟才落到最终价（与 poolImmutable 同一个理由）。
//
// **实现只有一份**：`cycle_wire.go::cycleDayImmutableAt`。这条线已经被至少五处要用
// （候选节奏、板块日K、880003、88 指数日K、东财定时、池扫描），各自抄一份迟早分叉
// —— 2026-12-01 审计点名的就是这种"同一条钟点线各写各的"。
func dayImmutableAt(date string, now time.Time) bool {
	return cycleDayImmutableAt(now, date)
}

// roundSettled 本轮是不是「当日已定盘」：这一天的行情按上面的口径已经不可能再变，
// **而且当日已经至少扫过一次**（表要先有内容 —— 重启/跨日的第一轮照旧全扫一遍）。
// 三条边界与既有闸门一致：
//   - 用户显式 `--date` 复盘历史日：主动要数据，**不降级**（与 paceNow 同一个判据）；
//   - 日历判死的整天（周末/节假日，`Engine.NonTradeDay` 就是 bars.go 的 knownNonTradeDay）：
//     问过一次的结论就是「这天没有行情」，不必每 10 分钟再白问一遍；
//   - 15:00–15:05 的竞价尾段还在窗口内，照旧全速。
func (s *EngineSource) roundSettled(date string, now time.Time) bool {
	if s.datePinned && s.opts.Date != "" && s.opts.Date != now.Format("20060102") {
		return false
	}
	if !s.daySweptAt(now) {
		return false // 当日还没**扫成**过：先把这一天的行情取到手（扫败不算，见 candSweepOK）
	}
	if len(s.lastQuotes) == 0 {
		return false // 上一轮一份价都没拿到：别把空表当定盘结果喂
	}
	if dayImmutableAt(date, now) {
		return true
	}
	return s.engNonTradeDay(date)
}

// settledNow 给扫描循环（时段日志/状态条）用的一份「本轮是否已定盘」。
func (s *EngineSource) settledNow() bool {
	return s.roundSettled(s.effectiveDate(), s.nowT())
}

// engNonTradeDay 目标日是否被交易日历判死（日历没取到时一律 false：不拿「不知道」当「确定不是」）。
func (s *EngineSource) engNonTradeDay(date string) bool {
	eng := s.engine()
	if eng == nil {
		return false
	}
	return eng.NonTradeDay(date)
}

// announceSettled 进入「已定盘」状态时打**一行**说明（每个目标日只打一次）。
// 现场靠这句话判断「为什么盘后不再刷候选了」，所以必须说清吃的是哪一份、界面照常刷。
func (s *EngineSource) announceSettled(date string) {
	if s.settleSeen == date {
		return
	}
	s.settleSeen = date
	s.logf("当日已定盘（目标日 %s：钟点过 15:05 / 不是墙上今天 / 日历判死）：候选全市场扫描不再按节奏重跑、"+
		"watch 也不再打站点五档，吃最后一次取到的那份（15:0x 定盘）；状态机与界面刷新照常走（表还在，数据不再变）", date)
}

// EngineOptions 默认与 Python 命令行一致。
func EngineOptions() engine.Options {
	o := engine.DefaultOptions()
	o.Precise = true // Go 版默认开逐笔重建（这是这个工具的核心价值）
	return o
}

// NewEngineSource 构造并装载：站点 → 板块宇宙（在线）→ 代码表/名称 → 缓存 → 断点状态。
// 注意参数里**没有通达信目录**那种东西了（2026-12-01：本机通达信一律不读）。
func NewEngineSource(cfg Config, opts engine.Options, cacheDir, outDir string) (*EngineSource, error) {
	if opts.CacheDir == "" {
		opts.CacheDir = cacheDir
	}
	if opts.OutDir == "" {
		opts.OutDir = outDir
	}
	s := &EngineSource{
		cfg:    cfg,
		opts:   opts,
		mode:   cfg.Mode,
		status: map[string]any{"running": false, "mode": cfg.Mode},
		sig:    map[string]string{},
		// 用户显式给了 --date 才叫「复盘历史日」；不给日期时 boot() 会自动对齐到最近交易日，
		// 那种情况**仍然是休市/盘中判断**，不能被当成复盘（否则周六夜里照样全速打站点）。
		datePinned: opts.Date != "",
	}
	if s.mode == "" {
		s.mode = "full"
	}
	if err := s.boot(); err != nil {
		return nil, err
	}
	return s, nil
}

// blockCachePath 本程序自己的板块**解析结果**缓存（不是通达信文件：它是由在线字节解析出来的）。
func (s *EngineSource) blockCachePath() string {
	return filepath.Join(s.opts.CacheDir, blocks.CacheFile)
}

// blockFreshWindow 这份在线板块宇宙隔多久重取一次。以前看的是本机 hq_cache 文件的 mtime
// （超过 12 小时就重下，通达信客户端也是这个节奏）；本机不读了，就看**自己那份缓存**的年龄。
const blockFreshWindow = 12 * time.Hour

// loadBlockData 板块宇宙的唯一入口：**一律在线**（2026-12-01）。
//
// 以前这里先是找本机通达信目录（--tdx-dir / 环境变量 / 扫盘 / 注册表 / 程序旁 tdx\），
// 再把在线下载落盘到 hq_cache，然后从磁盘读回来解析。现在这些全删了：
// **不碰任何本机通达信安装目录，也不把板块文件写到盘上再读回来**。
// 顺序：
//  1. 自己那份解析缓存还新鲜（<12 小时）→ 直接用（省掉 1.3 MB 下载与几 MB 解析）；
//  2. 否则 `blocks.FetchOnlineFiles` 现取现解析（只在内存里），解析结果写回缓存；
//  3. 在线取不到 → 拿**过期**缓存顶着，日志写清它是几点取的（界面照样起得来，但不能看着像最新）；
//  4. 连缓存都没有 → 直接报错（错误文案里不再提 --tdx-dir / tdx\，那条路已经不存在）。
//
// 下载连接**另开一条**是沿用 2026-11-28 的结论：板块文件走 0x02c5+0x06b9 分块（zhb.zip 1.3 MB），
// 拿引擎那条五档会话去下容易被站点掐断，掐了之后行情会话也跟着废。
func (s *EngineSource) loadBlockData() (*blocks.Data, error) {
	cachePath := s.blockCachePath()
	if st, err := os.Stat(cachePath); err == nil {
		if age := time.Since(st.ModTime()); age < blockFreshWindow {
			d, fetchedAt, err := blocks.LoadStaleCache(cachePath)
			if err == nil && len(d.Mkt) > 0 {
				if fetchedAt == "" {
					fetchedAt = "时间未记录"
				}
				s.logf("板块宇宙：用上次在线取的那份（%s 取的，距 %s；每 %s 联网重取一次）",
					fetchedAt, humanAge(age), humanAge(blockFreshWindow))
				s.blockLoads++
				return d, nil
			}
			s.logf("板块宇宙：那份缓存不能用（%v），改走在线", err)
		}
	}
	files, got := s.fetchBlocks()
	if got > 0 {
		d, err := s.loadBlocksStep(files)
		if err != nil {
			return nil, err
		}
		s.logf("板块宇宙：在线取到 %d 个文件并解析完（解析结果缓存到 %s）", got, cachePath)
		return d, nil
	}
	if d, fetchedAt, err := blocks.LoadStaleCache(cachePath); err == nil && len(d.Mkt) > 0 {
		age := "未知"
		if st, serr := os.Stat(cachePath); serr == nil {
			age = humanAge(time.Since(st.ModTime()))
		}
		s.logf("板块宇宙：在线取不到，用**过期**的本地解析缓存（%s 取的，距 %s）—— 概念宇宙可能不是最新", fetchedAt, age)
		return d, nil
	}
	return nil, fmt.Errorf("板块文件取不到：7709 在线下载失败，而且 %s 里也没有可用的解析缓存。"+
		"检查网络/站点（--host/--port）；本程序不再读本机通达信目录（那条路 2026-12-01 已删）", cachePath)
}

// fetchBlocks 取整份在线板块包（默认走 fetchBlockFilesOnline；用例里换成假字节流）。
func (s *EngineSource) fetchBlocks() (blocks.Files, int) {
	if f := s.blocksFetch; f != nil {
		return f()
	}
	return s.fetchBlockFilesOnline()
}

// fetchBlockFilesOnline 在线那一档：**另开一条连接**下载（原因见 loadBlockData 上方注释：
// 板块文件走 0x02c5+0x06b9 分块，拿五档会话去下会被站点掐断，连行情一起废），
// 取到的字节只在内存里，不落盘。
func (s *EngineSource) fetchBlockFilesOnline() (blocks.Files, int) {
	dial := s.blocksDial
	if dial == nil {
		dial = func() *tdx.Client { return tdx.ConnectBest(nil, 5*time.Second, true, 8) }
	}
	dcli := dial()
	if dcli == nil {
		s.logf("板块宇宙：没有可用的 7709 站点（拿不到板块四文件）")
		return nil, 0
	}
	defer dcli.Close()
	s.logf("板块宇宙：在线取（下载连接 %s:%d）…", dcli.Host, dcli.Port)
	return blocks.FetchOnlineFiles(dcli, func(m string) { s.logf("%s", m) })
}

// humanAge 把时长写成日志里好读的样子。
func humanAge(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.1f 小时", d.Hours())
	default:
		return fmt.Sprintf("%d 天", int(d.Hours()/24))
	}
}

// boot **整 boot**：连接 + 装载数据（板块四文件 → 代码表/名称 → 交易日历 → 四份缓存 → 断点状态）。
//
// 这是**重**的那条路（复盘 §7-E2 就是抱怨它被反复整跑）：一次要拨 8~12 条站、可能重下板块文件、
// 5.4 万条名称(0x0450 ≈1.5 MB)、读回 1.6+2 MB 缓存、读回 3.7 MB 断点状态、再取一次交易日历。
// 会话级故障走 `reconnectLight()`（只换连接），只有它连着失败到位才升级到这里。
// 可以重复调用（换站/升级恢复）。
func (s *EngineSource) boot() error {
	s.mu.Lock()
	cli := s.cli
	s.mu.Unlock()
	if cli == nil {
		c, err := s.dialNow()
		if err != nil {
			return err
		}
		cli = c
		defer func() {
			s.mu.Lock()
			installed := s.cli == c
			s.mu.Unlock()
			if !installed {
				_ = c.Close()
			}
		}()
	}

	// 板块宇宙（概念/风格成分、行业、板块全名）：**一律在线**（口径见 loadBlockData）。
	// 2026-12-01 起不再读本机通达信目录、不再扫盘、也不把板块文件落盘再读回来；
	// 在线取不到就用自己那份解析缓存，并把「它是几点取的」写进日志。
	// 这一段是整 boot 里最重的（下载 1.3 MB + 解析几 MB），所以计数器保留：
	// 复盘 §7-E2 的验收是「站点抖一下只走轻连，不重载板块与日历」，没计数器就只能靠日志赌。
	data, err := s.loadBlockData()
	if err != nil {
		return err
	}
	if len(data.Mkt) == 0 {
		return fmt.Errorf("板块文件解析出 0 只品种：在线拿到的板块包可能不完整（看上面「板块文件：」那几行日志）")
	}
	table := map[string]int{}
	for code, mkt := range data.Mkt {
		if engine.IsAShare(code) {
			table[code] = mkt
		}
	}
	// 名称表：**7709 证券列表(0x0450) 才是权威股票名**。tdxhy.cfg 的 name 对部分代码其实是
	// 「行业名」（实测 600715→影视院线、600410→云服务；那是**二级**名，三级口径下是 发行院线/其他云服务），
	// 所以只能兜缺、不能当首选，
	// 否则涨停列表要么有代码没名字（0x0450 在后台补、比首轮晚），要么名字张冠李戴。
	// 兜底人数实测（2026-12-02 盘后）：代码表 5,594 只里 **366 只**只能靠它 —— 这批本来就是"没名字"的，
	// 换行业层级会连带把它们的兜底名换一层（有 0x0450 名字的 5,228 只不受影响）。
	names := engine.NewNameMap()
	nameGot := s.loadSecurityNamesCached(cli, names)
	hyFallback := 0
	for code, mkt := range table {
		if names.Get(mkt, code) != "" || names.GetCode(code) != "" {
			continue
		}
		if e, ok := data.Hy[code]; ok && e.Name != "" {
			names.Set(mkt, code, e.Name)
			names.SetCode(code, e.Name)
			hyFallback++
		}
	}
	eng := engine.New(s.opts)
	eng.Src = engine.NewTDXSource(cli)
	// 全市场涨停池 = 5,500+ 个 0x052d（晋级率的分母）。用**独立**会话并行扫，理由和现场
	// 都写在 engine/pool_scan.go 的文件头：一条会话串行 + 和盯盘抢同一把锁 ⇒ 240 秒墙钟
	// 永远到不了终点 ⇒ 昨日池永远取不到 ⇒ 曲线整页空白。
	// 这里给每片各拨一条连接，但**复用已选中的快站**：以前每遍每片都跑一次 `ConnectBest`
	// （≥12 台并发握手 + 每台一个 0x053e 校验包）⇒ 默认 4 片每遍最多 48 次握手 + 48 个白校验
	// （扫尾清单 §1.3-7；实现与用例见 `api/pool_dial.go`）。扫完仍由扫描那侧关掉（TDXSource.Close）。
	if s.opts.PoolThreads > 1 {
		eng.PoolDial = s.newPoolDialer().poolDial
		s.logf("涨停池并行：%d 条独立会话（--pool-threads=%d，与 Python 的 workers>1 同形；一条会话扫完 5,593 只实测要几分钟）",
			s.opts.PoolThreads, s.opts.PoolThreads)
	}
	// D1 的接线证据：批大小从 --batch 来（0=默认 80，超界/负数由引擎钳位并打日志）。
	// 写在 boot 日志里，现场看一眼就知道今天到底按几只一批在切（以前这里恒 80，与配置无关）。
	s.logf("五档单批：%d 只/批（--batch=%d；协议实测 0x053e 一批只回 80 只，超出去的是静默丢数据，钳位由引擎做）",
		eng.QuoteBatch(), s.opts.Batch)
	eng.Bl = &blocksAdapter{d: data}
	eng.CodeTable = table
	eng.Names = names
	// 取数旁路日志（跳过白跑这类**不影响判定**的决策）接到 ztgui.log。
	eng.Note = func(text string) { s.logf("%s", text) }
	// 晋级率状态机自己的解释也必须上日志：「取 20261130 涨停池失败（第 N 次）：…」、
	// 「昨日涨停池连续 3 次取不到：15 分钟内暂停晋级率计算」。`SetPromoLog` 在 Go 口
	// 从来没被调过（2026-12-01 发现），所以界面只剩一句「取不到上一交易日涨停池」，
	// 现场完全分不出是日历没取到、代码表空、还是全市场日线扫描墙钟到点被判 partial。
	eng.SetPromoLog(func(text string) { s.logf("晋级率：%s", text) })
	// 「当日」对齐：没显式传 --date 时，如果今天不是交易日（周末/节假日），把盯盘日期切到
	// 最近一个交易日。否则 0x0fb4 分时、逐笔回补、连板池、状态/静态缓存全落在一个没有行情的
	// 日期上，界面就会出现「分时空白」「首封=软件打开那一刻(15:00:00)」这类假数据。
	// 显式传了 --date 就不动（跨语言对拍靠这个保住可复现的日期）。
	// 必须在 LoadAllCaches/LoadState 之前，否则缓存按错日期读一遍。
	if s.opts.Date == "" {
		if cal := eng.TradeCalendar(false, 0); len(cal) > 0 {
			today, _ := strconv.Atoi(time.Now().Format("20060102"))
			last := cal[len(cal)-1]
			if last > 0 && last < today {
				nd := strconv.Itoa(last)
				s.mu.Lock()
				s.opts.Date = nd
				s.mu.Unlock()
				eng.Opts.Date = nd
				s.logf("今天 %d 不是交易日：已按最近交易日 %s 显示（分时/首封/连板/缓存都以它为准）", today, nd)
			}
		}
	}
	eng.LoadAllCaches()
	// 交易日历在 boot 就备好：A5「日历判死」要靠它把非交易日的 5,500 只日线扫描省掉
	// （以前显式 --date 的复盘路径不取日历，要等到循环里的时段判定才顺手取到）。
	// 一次 0x052d（上证指数日K）几十毫秒，比每 1800 秒白扫一遍全市场便宜得多。
	_ = eng.TradeCalendar(false, 0)
	if s.opts.Date != "" && eng.NonTradeDay(s.opts.Date) {
		s.logf("指定的日期 %s 不在交易日历里（周末/节假日）：分时与涨停池按「非交易日」处理，不会去白问站点", s.opts.Date)
	}
	// 换了会话/换了日期，日K 类的进程内缓存一律作废（复盘 §7-B5：跨快照缓存要跟着引擎走）
	trend.ResetNetBars()
	s.ResetCycleKline()
	trend.DropFallbackConn()
	ResetChartDayIndexCache() // 88 指数日K 那层跟着会话走（扫尾 §1.3-4）
	trend.ResetNetMinutes()   // 板块分时「已定盘当日」那层与 ResetNetBars 同节奏（扫尾 §1.3-5）
	// 整 boot 之后「最后一次取到的那批价」也跟着作废：新引擎/新会话的下一轮照旧真取一次，
	// 「当日已定盘」的说明日志也重新有机会打（换日期时现场要看得见口径切回来了）。
	s.lastQuotes, s.lastMeta, s.settleSeen = nil, engine.TdxQuoteMeta{}, ""
	if !s.opts.Fresh {
		if err := eng.LoadState(); err != nil {
			s.logf("载入上次状态失败：%v", err)
		}
	}
	// 东财快照钩子（只喂显示列）。放在状态装载之后：这样日志里的覆盖率数字是真实盯盘集。
	s.setupEM(eng)
	// 名称已在上面同步取好（0x0450，两市串行，实测 ~1.1s）：放后台 goroutine 会让首轮的名字
	// 是空的或行业名。
	s.mu.Lock()
	oldEngine := s.eng
	s.cli = cli
	s.data.Store(data)
	s.eng = eng
	s.eventSeen = 0
	s.sig = make(map[string]string)
	s.mu.Unlock()
	if oldEngine != nil {
		oldEngine.CancelPool()
		oldEngine.WaitPool()
	}
	s.publishMarket(eng, eng.RowsForOutput())
	s.logf("代码表 %d 只 A 股；名称表：0x0450 覆盖 %d 只、hy 兜底 %d 只；概念板块 %d 个（覆盖 %d 只股票）；风格板块 %d 个",
		len(table), nameGot, hyFallback, len(data.Blocks["GN"]), len(data.Map["GN"]), len(data.Blocks["FG"]))
	return nil
}

// loadBlocksStep 解析**在线取到的**板块包（内存里的字节），并把解析结果落到自己的缓存。
// 单独包一层只为可注入：用例要数「板块重载了几次」，轻连那条路必须是 0 次（复盘 §7-E2）。
func (s *EngineSource) loadBlocksStep(files blocks.Files) (*blocks.Data, error) {
	s.mu.Lock()
	s.blockLoads++
	s.mu.Unlock()
	if f := s.blocksLoad; f != nil {
		return f(files)
	}
	return blocks.LoadBlocksFromFiles(files, true, s.blockCachePath())
}

// universe 板块宇宙（概念/风格/成分）的读。
// 以前它是个普通字段：boot 在 `s.mu` 里赋值，而绑定侧（cycle_wire/trend_wire）无锁读 ⇒
// 只要出现**运行中重载**（换日，见 maybeUniverse），这就是真数据竞态。改成原子指针：
// 不靠"调用方有没有抱锁"这种迟早忘的约定。
func (s *EngineSource) universe() *blocks.Data { return s.data.Load() }

// maybeUniverse 目标日变了 ⇒ 板块宇宙重载一次（扫尾清单 §1.3-9）。
//
// 现场：`loadBlockData` 只有 `boot()` 调过，12 小时新鲜度也只在 boot 判一次 ⇒
// 一个跑过夜的进程第二天还在用旧宇宙：新开板块进不了热度/相位，"269 个概念"一整天不动。
// 旧口天天重启把这条掩盖了。
//
// 只在**日期真的变了**时做（不是"每 12 小时刷一次"）：同一天里换宇宙会改变行集，
// 正是 §10.14/§12.5 那批对拍假红的来源，也与"收盘后当日数据不可变"的既有纪律相冲。
// 换日重载顺带把三层按概念缓存的序列一并作废（行集变了，旧序列不能混用）。
// 12 小时新鲜度仍在 `loadBlockData` 里判：晚上 boot、次日早盘跨日时那份可能还在窗内，
// 板块名单一天内基本不变，那种情况直接用解析缓存（0 下载）也算换了目标日。
func (s *EngineSource) maybeUniverse() {
	date := s.effectiveDate()
	if date == "" {
		return
	}
	s.mu.Lock()
	prev := s.universeDate
	eng := s.eng
	s.mu.Unlock()
	if prev == "" { // 第一次（boot 里已经记好；没记上就补一次，别拿空值当"跨日"）
		s.mu.Lock()
		s.universeDate = date
		s.mu.Unlock()
		return
	}
	if prev == date {
		return
	}
	data, err := s.loadBlockData()
	if err != nil {
		s.logf("板块宇宙换日重载失败（%s → %s）：%v —— 继续沿用旧那份，判定与界面不受影响，下一轮再试", prev, date, err)
		return
	}
	ResetChartDayIndexCache()
	trend.ResetNetBars()
	trend.ResetNetMinutes()
	s.ResetCycleKline()
	s.mu.Lock()
	s.data.Store(data)
	s.universeDate = date
	eng = s.eng
	s.mu.Unlock()
	if eng != nil { // 只有盯盘循环会走到这里（Engine 非并发安全，见文件头规矩）
		eng.Bl = &blocksAdapter{d: data}
		// 名称表跟着目标日走（扫尾清单 §1.3-6）：按日缓存 ⇒ 换日这一趟才打站点，
		// 其余 boot 0 请求。覆盖写进现成的 NameMap（自带 RWMutex），不新建表：
		// 新建会把 boot 里 hy 兜底那批一起丢掉。
		s.mu.Lock()
		cli := s.cli
		s.mu.Unlock()
		if got := s.loadNamesCached(eng.Names, func() map[int]map[string]string {
			if src, ok := eng.Src.(*engine.TDXSource); ok {
				return fetchSecurityNames(src)
			}
			return fetchSecurityNames(cli)
		}, namesCachePolicy{}); got.Rows > 0 {
			s.logf("名称表换日重载：覆盖 %d 只（读盘=%v 落盘=%v）", got.Rows, got.FromDisk, got.Wrote)
		}
	}
	s.logf("板块宇宙换日重载：%s → %s（概念 %d 个 / 覆盖 %d 只、风格 %d 个）；概念日K、88 指数日K、板块分时那三层一并作废（行集变了，旧序列不能混用）",
		prev, date, len(data.Blocks["GN"]), len(data.Map["GN"]), len(data.Blocks["FG"]))
}

// （旧 `loadSecurityNames` 已删：等价物搬到 `api/names_cache.go::fetchSecurityNames`，
// 中间垫了按日缓存（扫尾清单 §1.3-6）。留两份迟早分叉——两市串行、panic 兜底、
// 「每边只回一页」那种半表防线都在新那份里。）

// nameSample 打几个样本用（站点/翻页出问题时的第一眼证据）。
func nameSample(names engine.NameMap, mkt int) string {
	codes := []string{"000001", "002148", "600519"}
	if mkt == 1 {
		codes = []string{"600715", "600410", "600519"}
	}
	var sb []string
	for _, c := range codes {
		nm := names.Get(mkt, c)
		if nm == "" {
			nm = "-"
		}
		sb = append(sb, c+"="+nm)
	}
	return strings.Join(sb, " ")
}

type blocksAdapter struct{ d *blocks.Data }

// BlocksOf 实现 engine.BlocksProvider。
func (b *blocksAdapter) BlocksOf(code string) engine.Blocks {
	m := blocks.Describe(code, b.d, 0)
	out := engine.Blocks{}
	if v, ok := m["style_all"].([]string); ok {
		out.StyleAll = v
	}
	if v, ok := m["concept_all"].([]string); ok {
		out.ConceptAll = v
	}
	if v, ok := m["industry"].(string); ok {
		out.Industry = v
	}
	if v, ok := m["market"].(string); ok {
		out.Market = v
	}
	return out
}

// Start 启动盯盘循环。
func (s *EngineSource) Start(ctx context.Context) error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.running = true
	needBoot := s.eng == nil
	s.mu.Unlock()
	if needBoot {
		if err := s.boot(); err != nil {
			s.mu.Lock()
			s.running = false
			s.mu.Unlock()
			s.setStatus(map[string]any{"err": err.Error(), "running": false})
			return err
		}
	}
	// **启动先发布一次快照**（2026-12-01，现场「曲线要等 2 分半才出来」）：以前快照只在
	// doRound 末尾跑，而第一轮盯盘实测 112 秒（全市场候选 70 批 + 跟踪只数五档 + 日K），
	// 于是晋级率摘要/分母/曲线骨架都要等这一大坨跑完。此刻还没有并发的扫描 goroutine
	// （Engine 非并发安全那条规矩照样守住），分母只要东财一个请求（实测 1~2 秒），
	// 当日行还是空的 ⇒ 界面立刻有「昨日 226 只 + 各档分母 + 242 点骨架」，
	// 第一轮再把当日只数补上。热度那份是纯内存计算，空行出来就是空表，无害。
	s.mu.Lock()
	eng := s.eng
	s.mu.Unlock()
	ctx, s.cancel = context.WithCancel(ctx)
	if eng != nil {
		eng.ResumePool()
		s.publishMarket(eng, eng.RowsForOutput())
		t0 := time.Now()
		s.logf("启动预发布页签快照（不等第一轮）…")
		s.runPanesSnapshots(eng)
		// 三页（周期相位/辨识度/情绪温度）也在这条路上拿第一份数据，但**只在板块日K 缓存热**时算：
		// 那种情况下它约 0.4~1 秒、几乎不打站点；冷缓存就别在开屏路上发 269 个包（实测 9.3 秒，
		// 还会把第一轮五档排在后面）——那一趟交给第一轮之后的 maybeCycle 照常跑。
		// 开屏这一趟不算辨识度（此刻没有行情行，也不许为了它预跑一轮全市场五档）。
		if s.cycleCacheWarm() {
			// 日K 已热时涨停池仍可能需要全市场扫描，不能挡住首轮行情。
			s.maybeCycle()
		} else {
			s.logf("周期三页的开屏快照先跳过（板块日K 缓存没热）：第一轮跑完之后照常算")
		}
		s.logf("启动预发布完成：%v（分母来源见上一条「晋级率快照」）", time.Since(t0).Round(10*time.Millisecond))
	}
	s.workers.Go(func() { s.loop(ctx) })
	return nil
}

// Stop 停止循环（连接与缓存留着）。
func (s *EngineSource) Stop() {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if eng := s.engine(); eng != nil {
		eng.CancelPool()
	}
	s.workers.Wait()
	s.mu.Lock()
	s.running = false
	if s.status != nil {
		s.status["running"] = false
	}
	eng := s.eng
	s.mu.Unlock()
	if eng != nil {
		eng.CancelPool()
		eng.WaitPool()
		eng.SaveAllCaches()
		if err := eng.SaveState(); err != nil {
			s.logf("保存行情状态失败：%v", err)
		}
	}
}

// 退出时关闭会话。StopScan 单独调用仍可继续启动。
func (s *EngineSource) closeSource() {
	s.paneMu.Lock()
	s.closed = true
	s.dropPaneSpare()
	s.paneMu.Unlock()
	if src, ok := s.src(); ok {
		if c, ok := src.(interface{ Close() error }); ok {
			_ = c.Close()
		}
	}
	trend.DropFallbackConn()
}

func (s *EngineSource) SetMode(mode string) {
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}

// Mode 当前模式。
func (s *EngineSource) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// roundPace 一轮之后睡多久、隔多久刷一次全市场候选（复盘 §7-A1）。
//
// 以前这两件事只看 `--interval`/`--cand-sec`，**没有一处看时段**：实测周六夜里每 2.9 秒
// 发 49 个 0x053e（≈17 请求/秒），内容全是周五收盘快照的重复拷贝。
// idle/candEvery 为 0 表示「照配置值」，即盘中不降速。
type roundPace struct {
	idle      time.Duration
	candEvery time.Duration
	note      string
}

func (s *EngineSource) paceNow() roundPace {
	now := s.nowT()
	if s.datePinned && s.opts.Date != "" && s.opts.Date != now.Format("20060102") {
		return roundPace{} // 用户显式复盘历史日期：主动要数据，不降速
	}
	if engine.MarketPhase(now) == "weekend" || !s.isTradingDayToday(now) {
		return roundPace{60 * time.Second, 10 * time.Minute, "休市"}
	}
	switch engine.MarketPhase(now) {
	case "pre":
		return roundPace{20 * time.Second, 2 * time.Minute, "盘前"}
	case "break":
		return roundPace{30 * time.Second, 2 * time.Minute, "午休"}
	case "after":
		return roundPace{60 * time.Second, 10 * time.Minute, "盘后"}
	}
	return roundPace{}
}

// isTradingDayToday 今天是不是交易日：用引擎那份永久缓存的交易日历（上证指数日K）。
// 日历还没取到时**不降速**（宁可多打几轮，也别因为缺信息而把盯盘冻住）。
func (s *EngineSource) isTradingDayToday(now time.Time) bool {
	s.mu.Lock()
	eng := s.eng
	s.mu.Unlock()
	if eng == nil {
		return true
	}
	cal := eng.TradeCalendar(false, 0)
	if len(cal) == 0 {
		return true
	}
	want, _ := strconv.Atoi(now.Format("20060102"))
	for _, d := range cal {
		if d == want {
			return true
		}
	}
	return false
}

// keepTracked 哪些「已跟踪」的行必须继续每轮盯（复盘 §7-A2）。
//
// `State` 只增不减：实测 11-27 那份 state 里 3,878 只有 3,439 是 `fall`，绝大多数只是当天
// 涨过 5% 后回落、从没碰板（`first_touch` 是 '-'）—— 它们既进不了输出表
// （`RowsForOutput` 的 keep 条件），又不该继续占每轮的五档配额（实测多占 42 个请求/轮）。
// 仍要盯的：还封着 / 还触着 / 开过板 / 当天摸过板（首触或首封有值）/ 有逐笔段。
func keepTracked(r *engine.Row) bool {
	if r == nil {
		return false
	}
	switch r.Status {
	case "sealed", "touch":
		return true
	}
	if r.FirstTouch != "" && r.FirstTouch != "-" {
		return true
	}
	if r.FirstSeal != "" && r.FirstSeal != "-" {
		return true
	}
	return r.OpenTimes > 0 || r.TickOpens > 0 || len(r.Segs) > 0
}

func (s *EngineSource) loop(ctx context.Context) {
	for ctx.Err() == nil {
		s.mu.Lock()
		running := s.running
		mode := s.mode
		interval := time.Duration(s.cfg.Interval) * time.Millisecond
		s.mu.Unlock()
		// 时段闸门（复盘 §7-A1）：休市/盘前/午休/盘后把轮询与候选刷新拉开，盘中照配置。
		pace := s.paceNow()
		if pace.idle > 0 {
			interval = pace.idle
		}
		settled := s.settledNow()
		s.setPace(pace, settled)
		if !running || mode == "off" {
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
			continue
		}
		t0 := time.Now()
		if err := s.scanRound(mode, t0); err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logf("本轮失败：%v", err)
			s.setStatus(map[string]any{"err": err.Error()})
			// 分级恢复（复盘 §7-E2）：先轻连，连着失败到位才升级整 boot。
			// 以前这里无条件 `s.cli=nil; s.boot()`：站点眨个眼就把板块/名称/日历/缓存/状态全套重来。
			if e := s.handleNetFailure(err.Error()); e != nil {
				s.logf("取数通道恢复失败：%v", e)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		s.maybeCycle()
		s.maybeEM()
		if ctx.Err() != nil {
			return
		}
		s.maybeUniverse() // 跨日：板块宇宙跟着目标日走（扫尾清单 §1.3-9）
		// 周期落盘（复盘 §7-E1）：必须在扫描 goroutine 里 —— Engine 非并发安全，
		// 而这里读的正是它每轮在写的 barsDirty/staticDirty/tickSum。
		s.maybeFlushCaches()
		// 会话半死（部分回包出错）→ 轮末换一条会话，别等它彻底断。
		s.healSuspectLink()
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// advanceRound 一轮结束：本源计数 +1，并把引擎的轮次对齐过去。
// 两件事必须成对发生 —— 分开写就等于给 §7-D2 留后门（当年就是只加 s.round、
// 没人加 Engine.RoundNo，于是「每 N 轮兜底重取日K」的保险丝从未跳过）。
func (s *EngineSource) advanceRound() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advanceRoundLocked()
}
func (s *EngineSource) advanceRoundLocked() {
	s.round++
	if s.eng != nil {
		s.eng.RoundNo = int(s.round)
	}
}

// bumpRound 把引擎的轮次对齐到本源的轮次（复盘 §7-D2）。
//
// `FillLianban` 的「每 N 轮兜底重取日K」保险丝看的是 `Engine.RoundNo`，而生产循环里只有
// `s.round++` —— 全仓没有任何地方自增 `RoundNo`（以前只有测试手写过），于是那条保险丝
// 从来没跳过：日K 只在「状态变了」时重取。对齐之后 status 里的 `round_no`/`rounds`
// 也才有意义（原来恒 0）。
//
// 引擎重建（换站/失败重连）时 RoundNo 归零，而 barsState 也随新引擎清空，所以不会
// 出现「拿旧轮次减新基准」的假 force。
func (s *EngineSource) bumpRound() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eng != nil {
		s.eng.RoundNo = int(s.round)
	}
}

// maybeFlushCaches 周期落盘（复盘 §7-E1）。以前 bars/tick/static/state 只在 `Stop()` 写，
// 进程被杀（或窗口被强关）当天几 MB 的观察就全丢 —— 重启后首轮又要全量重取。
//
// 「脏不脏、到没到点」的判断全在引擎里（engine.FlushCachesIfDue），这里只做两件事：
//   - 在**扫描 goroutine** 里调（Engine 非并发安全，落盘读的正是它每轮在写的那些脏标记 map）；
//   - 把结论按类别（写/没脏/没到点）打进日志，现场能数出多久落一次盘。
func (s *EngineSource) maybeFlushCaches() {
	eng := s.engSnapshot()
	if eng == nil {
		return
	}
	rep := eng.FlushCachesIfDue()
	s.mu.Lock()
	prev := s.lastFlushKind
	s.lastFlushKind = rep.Kind
	s.mu.Unlock()
	if rep.Wrote || prev != rep.Kind {
		s.logf("缓存周期落盘：%s", rep.Reason)
	}
}

// cycleEvery 周期自动重算间隔；首轮之后就会算一次（约 2 轮内），不必等用户点按钮。
const cycleEvery = 5 * time.Minute

// cycleCacheWarm 板块日K 那份落盘缓存够不够新：够新就允许「开屏就算周期」，
// 三页（相位/辨识度/温度）不用等两轮行情（≈35 秒）才有内容。
// 判据是**覆盖率**而不是精确日期：缓存末根落在目标日前 12 个自然日内就算热，
// 因为当日那根本来就要追（`cycleTailPlan` 的 count=1 小包，269 个约 1 秒）。
func (s *EngineSource) cycleCacheWarm() bool {
	s.loadCycleKlineOnce()
	s.mu.Lock()
	data, eng := s.universe(), s.eng
	s.mu.Unlock()
	if data == nil || eng == nil {
		return false
	}
	names := data.Order["GN"]
	if len(names) == 0 {
		return false
	}
	cutoff := eng.Opts.Date
	if t, err := time.Parse("20060102", eng.Opts.Date); err == nil {
		cutoff = t.AddDate(0, 0, -12).Format("20060102")
	}
	s.cycleKMu.Lock()
	hi := 0
	for _, n := range names {
		prefix := n + "|"
		for k, rec := range s.cycleKline {
			if strings.HasPrefix(k, prefix) && len(rec.bars) > 0 &&
				rec.bars[len(rec.bars)-1].D.String() >= cutoff {
				hi++
				break
			}
		}
	}
	s.cycleKMu.Unlock()
	return float64(hi)/float64(len(names)) >= 0.9
}

// maybeCycle 后台算一次板块情绪周期并把快照推给前端。
// 默认至少等两轮（候选池稳定）；**板块日K 缓存热**时第一轮之前就先把相位/温度推出去
// （辨识度的候选池要等行情行到手，那一块这一轮留空，下一轮补上）。
// 之后每 cycleEvery 一次；同一时刻只允许一个在算。
func (s *EngineSource) maybeCycle() {
	warm := s.cycleCacheWarm()
	s.mu.Lock()
	if s.cycleBusy || (!warm && s.round < 2) ||
		(!s.lastCycleAt.IsZero() && time.Since(s.lastCycleAt) < cycleEvery) {
		s.mu.Unlock()
		return
	}
	early := s.round < 1 // 开屏那一趟：别为了辨识度去预跑一轮全市场五档
	s.cycleBusy = true
	s.mu.Unlock()
	s.workers.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				s.logf("周期计算 panic：%v", r)
			}
			s.mu.Lock()
			s.cycleBusy = false
			s.lastCycleAt = time.Now()
			s.mu.Unlock()
		}()
		s.cycleSnapshot(20, 0, early)
	})
}

// doRound 一轮：取数 → 判定 → 连板 → 精确定位 → 推增量。
func (s *EngineSource) doRound(mode string) error {
	return s.scanRound(mode, time.Time{})
}

// 离线预热使用零时间，只有轮询任务推进正式轮次。
func (s *EngineSource) scanRound(mode string, started time.Time) error {
	s.mu.Lock()
	eng, cli := s.eng, s.cli
	s.mu.Unlock()
	if eng == nil || cli == nil {
		return fmt.Errorf("未就绪")
	}
	pairs := eng.AllCodes()
	if mode == "zt" {
		// 只盯已经在跟踪的（含今天摸过板的）：五档请求量降到几十只
		keep := map[string]bool{}
		for code := range eng.State {
			keep[code] = true
		}
		kept := make([]engine.CodeMkt, 0, len(keep))
		for _, p := range pairs {
			if keep[p.Code] {
				kept = append(kept, p)
			}
		}
		if len(kept) > 0 {
			pairs = kept
		}
	}
	qtime := time.Now().Format("15:04:05")
	// 候选闸门（对应 Python refresh_candidates → tdx_market_scan(min_chg=…)）：
	// 只有涨幅到位 / 触及涨停 / 已跟踪的才进状态机。把 5,500 只全喂进 update_from_quote
	// 会把 state 撑成 5,000+ 行，rows_for_output 也就会被脏行淹没。
	minChg := s.cfg.MinChg
	if minChg == 0 {
		minChg = 5.0
	}
	// 全市场扫描不是每轮都做（实测一批 5,500 只 ≈ 10 秒）：
	// 平时只盯「候选 ∪ 已跟踪」（几十~几百只，~20ms），到期才刷候选。
	every := time.Duration(s.cfg.CandSec * float64(time.Second))
	if every <= 0 {
		every = 20 * time.Second
	}
	if ce := s.candEveryNow(); ce > 0 {
		every = ce // 时段闸门（休市/盘前/午休/盘后拉开）
	}
	// 当天**一次都没扫成过** ⇒ 不按盘后那 10 分钟的节奏等（见 candRetryGap 的理由）。
	if s.candTS.IsZero() && every > candRetryGap {
		every = candRetryGap
	}
	// ①「当日已定盘」（扫尾清单 §1.3-1，最大一笔白读）：钟点过 15:05、目标日不是墙上今天、
	// 或日历判死那一天 —— 而这一天当日**已经扫过一次** ⇒ 行情不可能再变：盘后五档是空盘口，
	// 被 `engine/monitor.go:455` 的 `HasBook(q)==false` 冻掉，状态机走不动（实测 2026-12-01
	// 盘后 15:05–17:15 约 2,300 个站点请求，换来的状态变化是 0）。
	// 这一轮起：候选全市场扫描不再按节奏重跑、watch 段不再打站点五档，吃 `lastQuotes` 那份；
	// **状态机、连板、末封、增量推送与页签快照照常走**（表还是要显示，只是数据不再变）。
	// `--date` 复盘与 15:00–15:05 的竞价尾段都不降级（判据见 roundSettled / dayImmutableAt）。
	settledRound := s.roundSettled(s.effectiveDate(), s.nowT())
	if settledRound {
		s.announceSettled(s.effectiveDate())
	}
	// 到期判定吃「上一次尝试」而不是「上一次扫成」：扫败那一拍也得压住节奏（别每轮猛扫 5,585 只），
	// 但当天没扫成时这个间隔已经被上面压到 candRetryGap。
	lastTry := s.candTS
	if s.candTry.After(lastTry) {
		lastTry = s.candTry
	}
	refresh := mode == "full" && !settledRound && (lastTry.IsZero() || time.Since(lastTry) > every)
	watch := make(map[string]*engine.Quote, 512)
	// ②「同一拍两遍五档」（扫尾清单 §1.3-2）：候选扫描那一拍已经把**全市场**的价取到手（同一轮、
	// 同一 qtime），这份 merge 之后的结果留到下面 watch 段复用 —— 只对**没覆盖到**的代码补取
	// （典型是 watch[code]=nil 那批不在代码表里的历史跟踪票），不再把同一批代码整段重取一遍。
	priceSrc := map[string]*engine.Quote{}
	rawGot := map[string]bool{} // 候选扫描那一拍**站点真回过**的代码（merge 里的 static 兜底行不算，见下面 missing）
	candMeta := engine.TdxQuoteMeta{}
	stateBefore := len(eng.State)
	if refresh {
		qs2raw, meta2 := eng.TdxQuotes(eng.AllCodes(), qtime)
		if meta2.Err != "" {
			s.logf("候选扫描不完整：%s（已取 %d 只）", meta2.Err, meta2.Got)
		}
		// **一只都没回**基本不是"今天没行情"，而是这条会话已经死了：现场（2026-12-02 盘后，
		// 四次启动全一样）boot 之后主会话要闲置 4 分钟等启动预发布里的全市场池扫描，回来第一拍
		// 就是 `wsasend: An established connection was aborted` ⇒ Got=0。
		// 与其"这一轮放弃、下一轮再说"（盘后一轮 60 秒，而且新会话照样可能被掐），
		// 不如立刻换一条重来一遍 —— 轻连本身 <1.5 秒（实测握手 1.18s）。
		if meta2.Got == 0 {
			if err := s.healSession(); err != nil {
				s.logf("候选扫描 0 回包 ⇒ 换会话重试失败：%v（下一轮 ≤%s 再试；这一拍算不算扫成见下一行）", err, candRetryGap)
			} else {
				s.logf("候选扫描 0 回包 ⇒ 已换一条会话，重试一遍全市场（%d 只）", len(eng.AllCodes()))
				qs2raw, meta2 = eng.TdxQuotes(eng.AllCodes(), qtime)
				if meta2.Err != "" {
					s.logf("候选扫描重试仍不完整：%s（已取 %d 只）", meta2.Err, meta2.Got)
				}
			}
		}
		if meta2.Dead && meta2.Got > 0 {
			s.markNetSuspect() // 同上：会话半死，轮末轻连换一条
		}
		qs2, _ := eng.MergeRT(qs2raw, nil)
		// 这一拍取到的就是全市场：watch 段直接吃这一份（见下面 missing 那段），
		// meta 也带上它，别让「本轮只取了一趟」的统计变成空 meta。
		priceSrc = qs2
		rawGot = make(map[string]bool, len(qs2raw))
		for code := range qs2raw {
			rawGot[code] = true
		}
		candMeta = meta2
		nChg, nLim, nSeal := 0, 0, 0
		for code, q := range qs2 {
			chg := 0.0
			if q.PrevClose > 0 {
				chg = (q.Price/q.PrevClose - 1.0) * 100.0
			}
			at := engine.IsAtLimit(q)
			se := engine.IsSealed(q)
			if chg >= minChg {
				nChg++
			}
			if at {
				nLim++
			}
			if se {
				nSeal++
			}
			// 加入条件与 Python 一致：**只有** `chg >= min_chg` 进候选
			// （zt_monitor.py:264；扫描算出的「涨停/曾触板」只进 ztmap，用于东财池挂掉时兜底补池
			// （:1540），不参与盯盘清单）。
			// Go 原来还额外放进来 `at || se` 的票 → 低价 ST（如 11-27 的 002306 涨 4.69% 却封在
			// 5% 涨停价上）会被多盯，rows_for_output 多出行，连带三页签 CURVE/HOT 不同
			// （2026-11-28 同源对拍实测：Go 478 行 vs Python 476 行，HOT 曾 100% 但 CURVE 差 155 格）。
			if chg >= minChg {
				watch[code] = q
			}
		}
		if s.cfg.Debug {
			s.logf("候选明细：涨幅达标 %d / 触板 %d / 封板 %d（min_chg=%.1f）", nChg, nLim, nSeal, minChg)
		}
		// 已跟踪的一定要继续盯（炸板票也必须每轮取一次行情，否则走不到回补分支）；
		// 但**只盯还有意义的**（复盘 §7-A2）：实测 11-27 的 State 里 3,439 只是「涨过 5% 后回落、
		// 从没碰板」的 fall 行，它们既进不了输出表，又不该继续占每轮五档配额（多占 ~42 个请求/轮）。
		// 要恢复旧行为（全部继续盯）用 `--track-all`。
		pruned := 0
		for code, row := range eng.State {
			if _, ok := watch[code]; ok {
				continue
			}
			if s.cfg.TrackAll || keepTracked(row) {
				watch[code] = nil
			} else {
				pruned++
			}
		}
		if pruned > 0 && s.cfg.Debug {
			s.logf("清单瘦身：%d 只历史 fall 行不再每轮盯（要全盯用 --track-all）", pruned)
		}
		s.cands = make([]engine.CodeMkt, 0, len(watch))
		for code := range watch {
			mkt := engine.MarketOf(code)
			if v, ok := eng.CodeTable[code]; ok {
				mkt = v
			}
			s.cands = append(s.cands, engine.CodeMkt{Code: code, Mkt: mkt})
		}
		// 这一拍**算不算扫成**：见 candSweepOK。以前这里是无条件 `candTS = now`，
		// 于是 2026-12-02 盘后那种「会话是死的、5,585 只一只都没回」的拍子也被记成"当日已扫过"
		// ⇒ `roundSettled` 从此为真、盘后再不重扫 ⇒ 涨停表整晚停在 8 行（新旧版本实测一样，
		// 不是本次板块三类化引起的，但这条必须修：收盘后启动正好只有这一拍机会）。
		s.candTry = time.Now()
		want := len(eng.AllCodes())
		if candSweepOK(candMeta, want) {
			s.candTS = time.Now()
			s.candFails = 0
		} else {
			s.candFails++
			s.logf("候选扫描这一拍没取全（站点回 %d/%d 只，err=%q）：**不把今天算成已扫过**，下一轮 ≤%s 重试"+
				"（轮末会轻连换一条会话）；在那之前涨停表只有 %d 行——缺的是当日还没取到行情的股票，不是判定漏了"+
				"（连续第 %d 次）",
				candMeta.Got, want, candMeta.Err, candRetryGap, len(eng.State), s.candFails)
		}
		s.logf("候选刷新：%d 只（全市场 %d 只，min_chg=%.1f%%，进刷新前已跟踪 %d）",
			len(s.cands), len(qs2), minChg, stateBefore)
	}
	scanPairs := s.cands
	if mode == "zt" && len(pairs) > 0 {
		scanPairs = pairs
	}
	if len(scanPairs) == 0 {
		scanPairs = pairs
	}
	var meta engine.TdxQuoteMeta
	qs := map[string]*engine.Quote{} // 本轮喂给状态机的那份价（形状与改动前的 merge_rt 输出一致）
	nReused := 0                     // 其中直接吃候选扫描那一拍的只数（没再打站点）
	gateNote := ""
	if settledRound {
		// ① 已定盘：watch 段**一个站点请求都不发**。`lastQuotes` 就是上一轮真实喂进状态机的那批价
		// （键 = 上一轮的盯盘清单），所以既不会把全市场喂进状态机（候选闸门照样守住），
		// 也不会少盯任何一只；Qtime 保持的是**它被观察到的那一刻**（收盘后 obs_time 一律夹到 15:00:00）。
		qs = s.lastQuotes
		meta = s.lastMeta
		nReused = len(qs)
		gateNote = "，吃当日已定盘那份（本轮 0 次站点五档）"
	} else {
		// ② 只补**没覆盖到**的代码：候选扫描那一拍（同一轮、同一 qtime）已经把全市场取过一遍了，
		// 这里不再把其中候选∪已跟踪重取（每 20 秒省 3–6 批；判定用的仍是"同一轮的同一份价"）。
		// 覆盖面按**站点真回过包**算：merge_rt 顺带盖进来的 static 兜底行不算取到，
		// 否则不在代码表里的历史跟踪票（watch[code]=nil 那批）会被当成"已有价"而永远不再重取。
		missing := make([]engine.CodeMkt, 0, len(scanPairs))
		for _, p := range scanPairs {
			if rawGot[p.Code] {
				continue
			}
			missing = append(missing, p)
		}
		nReused = len(scanPairs) - len(missing)
		if len(missing) > 0 {
			qs0, m0 := eng.TdxQuotes(missing, qtime)
			meta = m0
			if meta.Err != "" && meta.Got == 0 {
				return fmt.Errorf("7709 连接失效（%s）", meta.Err)
			}
			if meta.Dead && meta.Got > 0 {
				// **部分**批次回包出错：数据还在出，但这条会话已经被站点掐了一半。
				// 引擎侧同时把 TDXDead 置了（复盘 §7-D3）⇒ 这一轮不会再逐只打 0x0fb5；
				// api 侧只标「会话可疑」，轮末换一条会话（healSuspectLink），不计失败、不升级整 boot。
				s.logf("五档不完整：%s（已取 %d/%d 只、%d 批）→ 标会话可疑，轮末换会话（按 20 秒节流）",
					meta.Err, meta.Got, meta.Req, meta.Batches)
				s.markNetSuspect()
			}
			// merge_rt：把 7709 原始五档补上限停价/跌停价（Python 也是这一步做 _derive_limits）。
			// 少了这一步，UpdateFromQuote 看到的 limit_up=0 ⇒ 判定永远不是涨停，
			// 整表会被刷成 fall、封单清零（跨语言对拍第一轮就是这么抓到的）。
			// 调用形状没动：raw + nil，取到几批就 merge 几次，不引入第三种口径。
			merged, _ := eng.MergeRT(qs0, nil)
			for code, q := range merged {
				priceSrc[code] = q
			}
		} else {
			// 一只都没漏：本轮真实取数只有候选那一趟，统计就报那一趟的（不能报一份空 meta）。
			meta = candMeta
		}
		// 喂状态机的清单与改动前同一份：盯盘清单（候选 ∪ 已跟踪）里拿到价的那些，
		// 再加上 merge_rt 本来就会带的 static 兜底行（`eng.Static` 里那些，Python 同源）。
		for _, p := range scanPairs {
			if q, ok := priceSrc[p.Code]; ok {
				qs[p.Code] = q
			}
		}
		for code, q := range priceSrc {
			if _, ok := eng.Static[code]; ok {
				qs[code] = q
			}
		}
		// 这一轮的价源留一份：已定盘之后的每一轮都吃它（15:0x 定盘那份）。
		s.lastQuotes = qs
		s.lastMeta = meta
		if nReused > 0 {
			gateNote = fmt.Sprintf("，复用候选扫描那拍 %d 只", nReused)
		}
	}
	for code, q := range qs {
		watch[code] = q
	}
	// watch 里的 nil 只是「这一轮也要去取行情」的占位（见上面 已跟踪 那段）。
	// 本轮没取到的绝不能喂进状态机：RoundQuote(nil) 会 nil 解引用 panic，整个进程没了
	// —— 现场就是「界面数据全没 / 莫名其妙退出」。（Python 是按取到的行情遍历，取不到就不更新。）
	for code, q := range watch {
		if q == nil {
			delete(watch, code)
		}
	}
	s.logf("候选闸门：%d/%d 只进状态机（min_chg=%.1f%%，已跟踪 %d%s）",
		len(watch), len(qs), minChg, len(eng.State), gateNote)
	if s.cfg.Debug && len(qs) > 0 {
		for code, q := range qs {
			s.logf("样本 %s prev=%.2f price=%.2f limit=%.2f bid1=%.2f/%d ask1=%.2f/%d",
				code, q.PrevClose, q.Price, q.LimitUp, q.Bid[0].P, int64(q.Bid[0].V), q.Ask[0].P, int64(q.Ask[0].V))
			break
		}
	}
	// backfill = 「用 1 分钟 K 线回补首触/首封」。Python 那一侧这个开关**恒为 True**：
	// zt_monitor.py:3326 `update_from_quote(q, mkt, backfill=live)`，而 one_round 的三个调用点
	// （3432 / 4006 / 4141）全都传 live=True，4141 的注释就是「单次快照也做首封回补，时间更贴近真实」；
	// 界面线程同样（zt_gui.py:274 / 2507）。
	// Go 之前传的是 IsTradingTime(now) —— 休市/周末跑一轮就不回补，于是「炸板未回封」那些行
	// 的 first_touch 一直是 '-'，rows_for_output 的 keep 条件（status∈sealed/touch 或 first_touch 非空）
	// 就把它们整行丢掉（2026-11-28 实测：夹具 476 行 vs Go 441 行，连带三页签 HOT 段 11/150 格不同）。
	// 现在默认与 Python 一致；--no-backfill 只留作对拍对照组。
	backfill := !s.cfg.NoBackfill
	qmap := map[string]*engine.Quote{}
	for code, q := range watch {
		qmap[code] = q
		mkt := engine.MarketOf(code)
		if v, ok := eng.CodeTable[code]; ok {
			mkt = v
		}
		eng.RoundQuote(q, mkt, backfill, eng.EmIndustryOf(code))
	}
	rows := eng.RowsForOutput()
	rows = eng.FillLianban(rows, qmap)
	if s.opts.Precise {
		rows = eng.ApplyPrecise(rows)
	}
	// 末封按**当日分时/逐笔段**推算（2026-11-28 用户要求的口径，**有意偏离 Python**，
	// 规则与理由见 internal/engine/lastseal.go 顶部注释）：
	//   仍封住 → 最后一次封板动作的时刻；当天没开过板 → 首封即末封；开过板没回封 → '-'。
	// 必须在扫描 goroutine 里做（里面会打 7709 取分时），绑定线程不能碰。
	if n := eng.DeriveLastSeals(rows); n > 0 && s.cfg.Debug {
		s.logf("末封重算：%d 行按逐笔段/当日分时改写（口径：炸板未回封留空）", n)
	}
	rows = eng.RowsForOutput() // 逐笔回填首封后重排（时间列已在 apply_precise 里归一）

	s.runPanesSnapshots(eng)
	var patch map[string]any
	if !started.IsZero() {
		s.noteRoundOK()
		patch = map[string]any{
			"running": true, "mode": mode, "scan_ms": time.Since(started).Milliseconds(),
			"rows": len(rows), "site": s.site(), "obs_time": time.Now().Format("15:04:05"),
			"date": s.effectiveDate(), "settled": s.settledNow(), "cand_ok": s.daySwept(),
		}
	}
	snap := s.installMarket(eng, rows, patch)
	// 订阅者收到告警时，已能读取产生该告警的行情。

	if len(eng.Events) > s.eventSeen {
		for _, ev := range eng.Events[s.eventSeen:] {
			if s.cfg.Emit != nil {
				s.cfg.Emit("alert:seal", eventFields(ev))
			}
		}
		s.eventSeen = len(eng.Events)
	}
	s.pushDelta(snap.typed)
	if s.cfg.Emit != nil && !settledRound {
		// 定盘轮**不发** `pool:meta`：这一轮一个站点请求都没发，把上一轮的批数/耗时再推一遍
		// 等于让界面显示一份假的"刚刚扫过"（2026-12-01 扫尾 §1.3-1 的收尾问答）。
		s.cfg.Emit("pool:meta", meta)
	}
	return nil
}

// pushDelta 按行签名推增量（对齐 zt_gui.render 的 iid_map/row_sig）。
func (s *EngineSource) pushDelta(rows []*engine.Row) {
	if s.cfg.Emit == nil {
		return
	}
	var changed []*engine.Row
	order := make([]string, 0, len(rows))
	seen := map[string]bool{}
	for _, r := range rows {
		order = append(order, r.Code)
		sig := rowSig(r)
		seen[r.Code] = true
		if s.sig[r.Code] != sig {
			changed = append(changed, cloneRow(r))
			s.sig[r.Code] = sig
		}
	}
	for code := range s.sig {
		if !seen[code] {
			delete(s.sig, code)
		}
	}
	payload := map[string]any{"ts": time.Now().Format("15:04:05"), "order": order}
	if len(changed) > 0 {
		payload["upsert"] = changed
	}
	if len(s.sig) == len(rows) {
		// 本轮没有变化：只推 order（前端可能要重排）
		if len(order) == 0 {
			return
		}
	}
	s.cfg.Emit("rows:delta", payload)
}

func rowSig(r *engine.Row) string {
	return strings.Join([]string{
		r.Status, r.FirstSeal, r.LastSeal, r.LastOpen,
		fmt.Sprintf("%.2f", r.Price), fmt.Sprintf("%.0f", r.SealAmount),
		fmt.Sprintf("%v", r.Lianban), fmt.Sprintf("%d", r.OpenTimes),
		r.BoardTypeV, fmt.Sprintf("%.2f", r.ChgPct), r.FirstSealSrc, r.OpenTimesSrc,
		r.StyleBlocks, r.ConceptBlocks, fmt.Sprintf("%d", r.TickOpens),
		fmt.Sprintf("%d", r.SealMinutes), r.SealSegments,
	}, "|")
}

func (s *EngineSource) setStatus(patch map[string]any) {
	s.mu.Lock()
	if s.status == nil {
		s.status = map[string]any{}
	}
	for k, v := range patch {
		s.status[k] = v
	}
	st := map[string]any{}
	for k, v := range s.status {
		st[k] = v
	}
	s.mu.Unlock()
	if s.cfg.Emit != nil {
		s.cfg.Emit("status", st)
	}
}

func (s *EngineSource) site() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cli == nil {
		return "-"
	}
	return s.cli.Host + ":" + itoa(s.cli.Port)
}

func (s *EngineSource) logf(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	// 前端日志页 + Go 日志文件都要有：只看 ztgui.log 也能复盘启动过程（曾经 logf
	// 只推前端，CLI/崩溃场景下启动日志一个字都落不了盘）。
	log.Printf("%s", msg)
	if s.cfg.Emit == nil {
		return
	}
	s.cfg.Emit("log:line", map[string]any{
		"ts": time.Now().Format("15:04:05"), "level": "info", "text": msg,
	})
}

// ChartMinute 某天分时（走 engine 缓存，TTL 由引擎按盘中/盘后决定）。
func (s *EngineSource) ChartMinute(market int, code string, date int) map[string]any {
	s.chartMu.Lock()
	defer s.chartMu.Unlock()
	eng := s.chartEngine()
	res := map[string]any{"key": fmt.Sprintf("%d:%s", market, code), "mode": "minute", "points": []any{}}
	if eng == nil {
		res["err"] = "未启动"
		return res
	}
	pts, src, used, failed := eng.ChartMinutes(code, market, date)
	out := make([]map[string]any, 0, len(pts))
	for _, p := range pts {
		out = append(out, map[string]any{"t": p.Time, "p": p.Price, "v": p.Vol})
	}
	res["points"] = out
	res["src"] = src
	res["date"] = used // 画的是哪一天（周末/节假日会自动回到上一个交易日，界面要标出来）
	if len(out) == 0 {
		if failed {
			res["err"] = fmt.Sprintf("%s 行情连接异常，稍后自动重试", code)
		} else {
			res["err"] = fmt.Sprintf("%s 在 %d 未返回分时点", code, used)
		}
	}
	return res
}

// ChartDay 日K（force=false 吃缓存）。
func (s *EngineSource) ChartDay(market int, code string, count int) map[string]any {
	s.chartMu.Lock()
	defer s.chartMu.Unlock()
	eng := s.chartEngine()
	res := map[string]any{"key": fmt.Sprintf("%d:%s", market, code), "mode": "day", "bars": []any{}}
	if eng == nil {
		res["err"] = "未启动"
		return res
	}
	if count <= 0 {
		count = s.opts.PoolCount
	}
	// 板块/指数代码（88 开头）多两列涨跌家数，走原始协议取（engine.Bar 没这两列）。
	// 走 TDXSource 的同一把锁（复盘 §7-C2）：`IsIndexBarCode` 对 88 开头一律按指数解包，
	// 与这里原先手动传 index=true 完全一致。
	// 2026-12-01 扫尾 §1.3-4：这层以前**一次都不省**（解包原样搬进 `chartDayIndexBars`，
	// 字段逐个没动）；收盘后永久、盘中 300 秒、`count` 进键；取不到照旧落到下面 `eng.BarsFor`。
	if strings.HasPrefix(code, "88") {
		if out, ok := s.chartDayIndexBars(market, code, count); ok {
			res["bars"] = out
			return res
		}
	}
	s.mu.Lock()
	var bars []engine.Bar
	if s.market != nil && s.market.owner == s.chartOwner {
		bars = s.market.bars[code]
	}
	s.mu.Unlock()
	if len(bars) == 0 {
		age := 30.0
		bars = eng.BarsFor(code, market, engine.BarsOpts{Count: count, Force: true, MaxAge: &age})
	}
	if len(bars) > count && count > 0 {
		bars = bars[len(bars)-count:]
	}
	out := make([]map[string]any, 0, len(bars))
	for _, b := range bars {
		out = append(out, map[string]any{"d": b.D, "o": b.O, "h": b.H, "l": b.L, "c": b.C,
			"v": b.V, "a": b.A})
	}
	res["bars"] = out
	return res
}
