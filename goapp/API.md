# Go + Wails 迁移：前后端契约（API.md）

> 这份文件是**唯一事实来源**。Python 侧（`zt_monitor.py` / `sector_cycle.py` / `zt_gui.py`）已有的字段名一律保持不变，
> 这样 Python 版和 Go 版可以拿同一份 JSON 对拍，前端也不用维护两套口径。
> 改字段名必须先改这里，并通知 lead。

## 0. 绑定与调用路径

**默认界面（MyGo 原生，2026-11-30 起）没有 IPC 这一层**：`internal/uiapp` 直接调 `internal/api.App` 的方法，
事件走订阅 `push.Hub`（`Hub.Subscribe(8192)`）。所以：

- 绑定返回值**保持 Go 类型**，没有 JSON 往返。`PromoCurve()["points"]` 是 `[]engine.PromoPoint`、
  `CycleSnapshot()` 的 `rows`/`temp` 是 `[]*cycle.Row`、`identity` 是 `map[string]map[string][]*cycle.Identity`。
  界面侧一律走 `internal/uiapp/adapt.go` 的 `anyMaps` / `identityMaps` 兜形状，
  **不许直接断言 `[]map[string]any`**（旧 Wails 口靠 JSON 把这层差异吃掉了，换 UI 就露出来：
  现象是页面空白且不报错）。字段名契约不变（§1 那 41 列一个没动）。
- 页签名、`ViewGrid` 的列注册表都从 `internal/api`（`ViewGrid`/`ViewSideKind`）拿，界面不自己抄一份。

**回滚口（`-tags wailsui`，旧 Wails/WebView2）**仍然是浏览器进程那一套：

- Wails v2.12（构建工具链 go1.27.4，`go.mod` 下限 `go 1.27.3`；CGO 关闭）。绑定的结构体：`internal/api.App`，包名 `api`。
- JS 调用：`window.go.api.App.<Method>(args...)` → Promise。
- 后端推送：`wailsRuntime.EventsEmit(ctx, event, payload)` → JS `window.runtime.EventsOn(event, cb)`。
- **兜底通道（回滚口必须实现）**：`App.Pull(cursor)` 长轮询，返回 `{cursor, events:[{seq,name,payload}]}`。
  如果 `window.runtime` 不可用（自定义 AssetServer 时可能发生），前端自动切到 Pull，功能完全一致。
  MyGo 界面不用 `Pull`（状态条「通道」那段因此显示 Events）。

## 1. 行（涨停列表）—— 与 Python `Monitor._blank()` 逐字段同名

```jsonc
{
  "date": 20261113, "code": "000001", "name": "平安银行", "mkt": 0, "market": "SZ",
  "status": "sealed",          // sealed=封住(卖一无量) / touch=现价仍在涨停价上但卖一有量 / fall=现价跌破涨停价
  "limit_up": 11.0, "price": 11.0, "chg_pct": 10.0, "prev_close": 10.0,
  "first_touch": "09:25:00", "first_seal": "09:31:00", "last_seal": "14:56:00",
  "last_open": "-", "open_times": 1, "open_times_src": "tick",
  "board_type": "首板",         // 首板 / 2板 / 3板 …（Python 口径）
  "seal_vol_hand": 123456.0, "seal_amount": 1234567.0, "max_seal_amount": 0.0,
  "seal_pct_floatmv": 0.0, "turnover_pct": 0.0, "float_mv": 0.0, "amount": 0.0,
  "lianban": 1, "n_day_n_board": "1天1板", "lianban_src": "7709日K",
  "style_blocks": "…", "style_blocks_full": "…", "style_count": 3,
  "concept_blocks": "…", "concept_blocks_full": "…", "concept_hot": "…",
  "tdx_industry": "…", "em_industry": "…",
  "first_seal_src": "poll",    // poll / tick / backfill / pool
  "obs_time": "15:00:03", "reason": "",
  "tick_first_touch": "-", "tick_first_seal": "-", "tick_opens": 0,
  "seal_minutes": 0, "seal_segments": "-",
  "hot_rank": 0,               // rank_hot_blocks 写Hot板块排名
  "raw": { /* 同整行，GUI 取 raw 用 */ }
}
```
排序：`status`(sealed→touch→fall→其它) → `seal_amount` 降序（与 `rows_for_output()` 一致）。

**涨跌停档位（2026-12-01 排错：一些 ST/*ST 既无首封又无末封）**
主板 10% / 主板 ST 5% / 创业·科创 20% / 北交所 30%（`LimitRatio`）。**名字里的 “ST” 只是先验**，
当日成交是事实：判据 `BandRefutedByPrint` + `BandRefuteCount` —— 窗口里**至少两条**成交「越出窄档、
又仍在板块宽档之内」⇒ 这一档必错，改按板块宽档（`limit_src="price-over-name"`，事件流打一条
「档位改判」，每只一次；日K 未到齐时先按名字走，下一轮自愈）。只有一条越界 ⇒ **不改档**，
交给 `LUFlags` 标 suspect（疑除权）——这条与 Python 一致，没动（`TestLUFlagsGuards` 钉着）。
换档瞬间 `rebandRow` 会清掉**按旧档量出来的** 首封/末封/开板/封板段（它们量的不是同一件事），
并当场按新档补一次首封（盘后五档是空的，状态机整支不跑，不清空窗）；末封随后由 `DeriveLastSeals` 重推。
**这是对 Python 的有意偏离**：现场 28 只主板 ST 行全部改档（130 根窗口里 9~76 条证据），
其中 7 只由「触板」变回真封板（首封/末封/开板 有了）、17 只的假首封与假开板被清空、
6 只的连板数变了（603398 `1天1板`→`2天2板`、000892 `0`→`1`，「/疑除权」标签消失）——
连板与晋级率的分子跟着变。
**今天这一根的判定一律优先用当日五档的 现价/日高**（`patchTodayBar`，2026-12-01 同日第二处修）：
`fill_lianban` 只在「首次/状态变了/每 N 轮」才重取日K，中间那些轮吃的是内存里那根**旧** K 线，
于是出现过两个方向的假信——600340 缓存收盘 1.17 而现价早已 1.18（=涨停价）⇒ 状态=封板却写着
「7709日线(今日未封)」；反过来 000889 这类**盘中封过、收盘跌回**的，旧缓存停在涨停价上 ⇒ 白得一块板。
现在非 force 那条路也把五档的 OHLC 刷进今天那根（省的是请求，不是新价；日高只增不减），
`_barsinfo` 里跟着变。现场效果：5 只「封板却今日未封」归零，29 只炸板行不再算板
（连板≥2 由 34 → 33 只）。**副作用（有意）**：档位证据不能把今天数两遍 ——
`bandFor` 只数 `D < 当日` 的往日根（今天那根常常就是本轮五档刷出来的，与当日这笔是同一条证据），
判据在 `BandRefuteCountBefore`。

**四个显示列的供数来源**（`turnover_pct` / `float_mv` / `em_industry` → 由此算出的 `seal_pct_floatmv`）：
主用 7709 + 当天 static/state 缓存；缺值时才由 `internal/em`（东财 clist 快照，`--no-em-static` 可关）兜底，
**涨/跌停价与涨停判定一律只用 7709 昨收推算**。`em_industry` 的口径与 Python 一致：
Python 取**东财涨停池 `hybk`（短名）**，clist 的 `f100` 是全称（实测 47 只重叠代码里 13 只不同），
所以 Go 只在行内还没有值时才用 `f100` 填，绝不覆盖已有短名（`TestRoundQuoteKeepsPythonIndustry`）。
2026-11-28 起 Go 也**直接拉当日东财池**灌进 `Engine.emHybk`（`em_wire.go::refreshEMIndustries`，300 秒一轮、
独立退避、失败只影响这一列），取用优先级 = **池短名 ＞ clist 全称 ＞ 空**：
clist 只覆盖涨幅榜前 800 只，实测 476 行里 124 行没值（Go 是 '-'、Python 有短名）。池拉**两路**——
涨停池 `getTopicZTPool` + 炸板池 `getTopicZBPool`（Python `merge_pool` 本来就是 `('ZT',zt),('ZB',zb)` 两路都喂
`hybk`，`zt_monitor.py:1555-1577`；同一 code 时炸板池覆盖涨停池，ZB 失败不拖累 ZT、也不记整体退避）：
该列差异 124 → 21（只接涨停池）→ **8**（两路都接上；剩下 8 只两个池都不含，Python 同样拿不到，属同源限制）。
用例：`TestEMIndustryPoolShortNameWins`、`TestRefreshEMIndustriesFeedsPoolShortNames`、
`TestRefreshEMIndustriesMergesZBPool`、`TestRefreshEMIndustriesZBFailureKeepsZT`、`TestZBPoolURLByteForByte`。

**候选闸门与首封回补的口径**（2026-11-28 与 Python 校准，改动任何一条都会让三页签对拍掉点）：

- 候选清单**只**按 `涨幅 ≥ --min-chg` 加入（`zt_monitor.py:264`）；7709 扫描算出的「涨停/曾触板」只进 `ztmap`，用于东财池挂掉时兜底补池（`:1540`），**不参与盯盘清单**。已跟踪的行每轮继续取行情（否则炸板票走不到回补分支）。
- 首触/首封的 1 分钟 K 线回补**恒开**：Python 的 `one_round` 三处调用点全都 `live=True`（`zt_monitor.py:3326/3432/4006/4141`，界面线程 `zt_gui.py:274/2507`）。Go 侧 `--no-backfill` 只作对拍对照组。回补取的日期是 **`Opts.Date`**（与 Python `int(date or self.date)` 一致），不是墙上时钟 —— 周末复盘历史日期时这一点尤其关键（`TestBackfillAsksOptsDate`、`TestFallRowNeedsBackfillToSurvive`）。

**「末封」`last_seal` 的口径（2026-11-28 改，2026-12-01 用户重定义，Go **有意偏离** Python）**：

用户 2026-12-01 的原话：**「如果股票封涨停后就没有开板，则首封就是末封；如果开板过，则最后一次封板的时间就是末封。」**

- 当天一次都没开过板（`open_times==0 && tick_opens==0`）→ **首封就是末封**；
- 开过板 → **最后一次封板动作的时刻**：逐笔段 `_segs` 最后一段的起点优先，其次当日分时 `0x0fb4`
  里最后一个连续「≥涨停价」区间的起点；**回没回封都照样给**（开板后一直没回封，那一次封板就是最后一次）；
- 只有**从来没封住过**（`first_seal` 是 `-` 且当前不封着，即只是触板 `touch`）→ `-`。
  2026-11-28 那条「开过板没回封 → 留空 `-`」已被上面这条取代（界面 `fall` 行的末封从 `-` 变成时间）。
- 状态机那侧每轮仍会把 `last_seal` 覆盖成观察时刻（`monitor.go:497`，Python 老口径）——**它不是权威**：
  `DeriveLastSeals` 的 memo 命中时也要把结论写回行上，否则界面上末封每轮跟着 poll 跳（2026-12-01 的现场）。
- Python 那边 `last_seal` 就是状态机每轮用观察时刻覆盖（粒度=轮询、会被 poll 改写），所以 `tools\go_parity.py` 把 `last_seal` 列入 `INTENTIONAL_COLS`：差异照旧计数与打明细，但不计入 OK/DIFF。
- 实现：`goapp\internal\engine\lastseal.go` 的 `DeriveLastSeals`（只在扫描 goroutine、`ApplyPrecise` 之后调用，因为里面会打 7709 取分时），用例见 `lastseal_test.go`（8 条）+ `lastseal_dedupe_test.go`。

**「开板」`tick_opens` 的取数链（2026-12-01，用户报「开板（逐笔）数字有误」；Go 侧新增兜底）**：

- 现场实测（探针 `goapp\debug\tickprobe`，站点 116.128.203.70:7709）：**盘中到收盘后 3 分钟，0x0fb5 对「当天」一律返回 0 笔**（err=nil、20~30ms 就回包），而同一时刻问**昨天**同口径给 1,823~4,149 笔；当日分时 `0x0fb4` 正常（237~240 个点）。
- 所以 `ApplyPrecise` 的逐笔支盘中**一行都填不上**，`tick_opens` 停在 `Blank` 的 0。0 在界面上的读法是「今天一次没开过板」——假话。反例就在同一行：002281 首封 09:34、末封 14:41（末封本来就是当日分时推出来的），说明开过板又回封过。
- 兜底（`goapp\internal\engine\minute_board.go`）：用**当日 1 分钟分时**重建涨停段序列，段与段之间记一次开板；炸板没回封补一次（与逐笔支 `monitor.go:1226-1231` 逐字对齐）。粒度只有 1 分钟 ⇒ 分钟内开了又回封看不见 ⇒ **这是下限**，来源写进行上的**内部列** `_opens_src='minute'`（41 列契约不动，CSV 里也不出现）；逐笔一到（历史日 / 收盘后站点给的那一天）就换成秒级那份，`_opens_src='tick'`。**不复用** 41 列里的 `open_times_src`：那一段归 poll 状态机（`monitor.go:519-534` 数到一次开板就写 `poll`），借过来会给分时数出来的数字挂个假标签（用例钉住「分时兜底不碰 `open_times_src`」）。
- 两样都没给 → 写 **`-1`**（`unknownOpens`），界面印 `-`；绝不留 0。**但**「全天没站上涨停价过」（分时有点、没段，现场 603078 江化微）是**数出来的 0**，不标 `-1`。
- 节流：分时结论按代码 memo，TTL 与末封那条对齐（120 秒；盘后永久），吃的是同一份 `MinutesFor` 缓存 ⇒ 实际新增请求 ≈ 0（`TestMinuteBoardIsThrottled`）。
- 界面列名去掉「(逐笔)」，改成 **「开板」**（`present/columns.go`，`Sem:"opens"` 负责 `-1`→`-`）；选中行详情句写全：`开板 4（当日分时，下限）` / `开板 3（逐笔）` / `开板 -`。字段名 `tick_opens` 不变，41 列契约不变。
- 用例：`minute_board_test.go`（7 条）+ `present_test.go::TestOpensCellMarksUnknown`/`opensSideText`。实盘（15:03 一轮，134 行）：来源 minute 133 行、无数据 1 行；开板 0/1/2/…/18 都有；**「末封≠首封 但 开板=0」的矛盾行从修复前的 134/134 变成 0 行**。
- 与 Python 的差异：Python 盘中同一列也是 0（同样的站点限制），所以对拍脚本要把 `tick_opens`（连带同一支顺带填的 `seal_minutes`/`seal_segments`）列入 `INTENTIONAL_COLS`，与 `last_seal` 同样处理；`open_times_src` 这次**没被改动**（来源在新内部列 `_opens_src` 里，不进 41 列，对拍看不到）。
- 已知未改（另一条口径账）：封板分钟按 `段尾-段首+1` 算，**跨午休的段会把 11:30→13:00 的 90 分钟也算进去**（002281 显示 270 分钟，按分时点数只有 179 分钟）。逐笔支早就是同一个公式（`tdx/limits.go:126-135`，Python 同源），这次没动，免得在一列的修复里顺手改另一列的跨语言口径。

**界面列（2026-11-28 精简，只动界面）**：涨停列表删掉「开板」（poll 口径的计数噪声）、「首封来源」、「观察时间」三列，只留逐笔口径那一列（**2026-12-01 起列名就叫「开板」**，因为盘中那份数字实际来自当日分时，见上面「开板」那一节；字段仍是 `tick_opens`）；`open_times / first_seal_src / obs_time` 字段仍在后端 JSON 与 41 列 CSV 里，对拍链路不断。行按状态整行着色：`tbody tr.rk-sealed / rk-touch / rk-fall`（底色 + 左列 inset 色条，`style.css`）。个股分时（右图）纵轴上下量程**不再强制对称**：零轴仍是昨收，上界 `max(最高, 涨停价)×1.06`、下界 `min(最低, 昨收)`，两边各留 ≥0.6% 昨收余量 —— 开盘就涨停的票不再把线挤在顶部（板块分时仍是对称量程，未改）。

**界面减法（2026-12-01 15:2x，用户要求「页面重点突出」）**：① 顶栏（首行）只剩 品牌区 + 过滤 + 导出 CSV，启动/停止/取数模式/刷新周期/重算/重取图表/整行着色 连同 MyGo 侧的实现一起删（默认：开机自动起、模式走 `--mode`、周期 20 日按闸门自取、选中行即 force 重取图表、整行不着色）；**api 绑定与 CLI 开关保留**，Wails 回滚口不变。② 个股详情句 `SideInfoStock` 去掉「概念 / 风格」两段（完整清单在表格两列 + tooltip 里），只为它俩存在的 `orStr2()` 一并删。③ 「概念100日走势」页右侧分时图上的两条说明（顶部「当日分时 · 日期 … 源 …」标题行、底部「纵轴以昨收为零轴 …」）按页签不画（`uiapp/charts.go::minuteCaptions`），但空态原因、坏点数、没时间戳的点数这些**数据自证**照旧画；涨停列表那页两条说明保留。用例见 `goapp\internal\uiapp\layout_slim_test.go`。

## 2. 推送事件（后端 → 前端）

| 事件名 | 频率 | payload |
|---|---|---|
| `rows:delta` | 每轮（五档扫描约 1~5 秒） | `{"seq":123,"ts":"14:56:03","upsert":[Row…],"remove":["000001"],"order":["code",…]}` |
| `rows:full` | 首次连接 / 前端请求 | `{"seq":123,"ts":"…","rows":[Row…]}` |
| `status` | 每轮 | `{"running":true,"mode":"full","scan_ms":980,"codes":5573,"rows":37,"site":"116.128.203.70:7709","date":20261113,"trading":true,"cycle_at":"14:55:01","err":"","settled":true,"cand_ok":true}`（`settled`=本轮吃的是不是定盘那份；**`cand_ok`（2026-12-02 只增键）=当日有没有过一次覆盖到位的全市场候选扫描**，false 就意味着表里的行数是残缺的、下一轮会重试） |
| `cycle:snapshot` | 每 5 分钟 / 手动 | 见 §3 |
| `chart:minute` / `chart:day` | 按需（请求-返回，不广播） | 见 §4 |
| `log:line` | 即时 | `{"ts":"14:56:03","level":"info","text":"…"}`（`level`: info/warn/err） |
| `alert:seal` | 即时 | Row（新封板/开板提醒，前端做声音与高亮） |

`seq` 单调递增；前端按 `code` 做增量 diff（对齐 `zt_gui.py render()` 的 `iid_map`/`row_sig` 逻辑：
只有签名变化的行才更新 DOM，**保持选中行与滚动位置**）。

`status` 的键**只增不改**（跨语言对拍按老键走）。2026-11-30 起多几个可选键，前端不读也不影响：
`round_no`（第几轮；`Engine.RoundNo` 与 `--bars-refresh` 那条兜底判据都看它，见 `api/round_wire_test.go`）、
`pool_dead`（被交易日历判为非交易日、因而跳过全市场池扫描的日期数组，纯诊断用；这些日期**不会**写进
`zt_pool_bars_cache.json`，那个文件与 Python 侧共用）、
`tdx_dead`（本轮五档有没有批次回包出错；**2026-11-30 起它才真的会翻成 true** —— 之前是死字段，
翻 true 的那一轮引擎跳过逐只 0x0fb5，见 `engine/tdx_dead_test.go`；前端目前没读它）、
`reconnect_light` / `reconnect_light_fails` / `reconnect_full`（恢复计数：抖一下走轻连、还是连着失败升级到整 boot，
现场排查就问这一句；状态机在 `api/reconnect.go`）。

**一条历史不一致，记在这别再忘**（本轮发现，未改）：`status` **事件**带 `round`（`engine_source.go:644`），
而绑定 `App.Status()` 给的是 **`rounds`**（同文件 :1028）。前端读的是事件里的 `round`（`M.status.round`），
`present.RoundOf` 也只认 `round`/`round_no` —— 所以谁要在别处拿 `Status()` 的轮次，得知道那个键叫 `rounds`。
改名是 breaking change，这里不动，只标出来。

界面显示口径（单元格文本、状态文案、状态条、读数句子、刷新节奏）自 2026-11-30 起有一份 **Go 侧实现**：
`goapp\internal\present`。它**不新增绑定、不改任何字段名**，只是把 app.js/table.js 里的显示逻辑搬成可单测的纯函数，
让「换前端」时这一层能整块带走。`--once --dump-view x.json` 把它的输出落盘，换前端前后各跑一次即可 diff。
前端目前仍跑自己的 JS，两边由 `internal\present\parity_frontend_test.go` 钉住（抄 `tools_test\frontend_check.mjs`
的桩数据与期望句子，输入输出必须一致）。

## 3. `cycle:snapshot` = Python `cycle_data()` 的返回

**取数与缓存（2026-12-01 改，为了「周期相位/辨识度·信号/情绪温度」三页）**。这三页共用这一份快照，
一轮要 269 个概念的 0x052d + 全市场日线涨停池；改之前冷跑一轮 **56.9 秒**（涨停池 47.6 + 板块日K 8.1）。
每轮快照收尾打一行取数账（`周期快照完成 …｜板块日K 调 N 次（打站点 M）…｜涨停池 …｜平均股价 …｜日历 …`），
现场慢在哪一段直接看这行，别猜。四条口径：

- **涨停池新鲜度**：历史日永久复用；**当日**过了 15:05（或目标日不是墙上今天）也算定盘、永久复用；
  盘中当日池超过 30 分钟且**有旧值**时，调用方**不硬等** —— 先拿旧池、重扫在后台跑，
  日志打一条「涨停池 …吃的是旧的一份」（每日期一次）；只有什么都没有的日期才同步扫。
- **板块指数日K 落盘**：`cycle_bars_cache.json`（Go 侧自己的文件，**不与 Python 共用**，约 3.8 MB）。
  重启读回；有旧序列时只追尾部（末根就是当日 → `count=1` 顶掉；跨几天 → 追 12 根再按日期拼），
  追失败留旧值。只在真取到新数据时写盘。
- **开屏预发布**：启动预发布那一趟顺手算一次周期快照，**仅当板块日K 缓存已热**（冷缓存不在开屏路上
  发 269 个请求，等第一轮之后的 `maybeCycle`）；这一趟不算辨识度（不为它预跑一轮全市场五档）。
- **60 秒 memo**：三个页签按页取同一份快照，来回切就在 60 秒窗内复用（0 请求）；只存算过辨识度的那份。

实测（2026-12-01 盘后重启）：`启动预发布完成：580ms`、`周期快照完成 … 用时 0.5 s｜板块日K 打站点 0｜涨停池 0.0 s`。

```jsonc
{
  "date": 20261113, "days": 20,
  "rows": [{"concept":"短剧游戏","index":"880553","members":48,"phase":"S2","reason":"…",
            "zt_n":7,"lb_max":2,"broken":66.7,"chg":-1.2,"chg5":3.4,"up_ratio":33.3,
            "vol_ratio":1.1,"dd5":-4.2,"qscore":61.0,"qtext":"缩量70% 不破位40%",
            "leader":"002131","leader_name":"欧菲光","leader_lb":2,
            "s1_start":20261106,"strength":52.0,"days_in_phase":2,"provisional":false,
            "zt_density":14.6,"divergent":true}, …],
  "obs": [ /* rows 里 phase∈{S2,S3} 的子集 */ ],
  "identity": {"短剧游戏": {"leader2":[{code,name,score,dims,text}…], "newlead":[…]}},
  "temp": [{"date":20261113,"zt_n":47,"lb_max":4,"broken":38.3,"temp":54.0,"label":"温和"}, …],
  "avg":  [{"d":20261113,"o":…,"h":…,"l":…,"c":…,"a":…,"v":…}, …]   // 880003 平均股价
}
```
相位取值：`S0 观察 / S1 一致主升 / S2 分歧 / S3 承接修复 / S4 二阶段 / S9 退潮`。
排序：`order{S3:0,S2:1,S4:2,S1:3,S0:4,S9:5}` → strength 降序 → zt_n 降序。

> **MyGo 口的同一份形状（2026-12-01，两次现场）**：上面这份是 JSON 文本；Wails/浏览器拿到的就是它，
> MyGo 是**进程内直传强类型**（`rows` 是 `[]*cycle.Row`、`identity` 是 `map[string]map[string][]*cycle.Identity`）。
> `uiapp/adapt.go` 负责把强类型降成"与 JSON 完全同一份"的形状，规矩有两条：
> ① **键名**来自 `MarshalJSON`/json tag，不靠反射自造（反射展开 `cycle.Row` 只会得到 `{"F","f"}`，
> 结果就是相位表 269 行、19 列全空）；② **容器形状**也要一致——叶子列表是 `[]any` 不是 `[]map[string]any`，
> 类型化 nil 变真 nil，nil 切片变 `nil`（`present.IdentCards` 那句 `e["leader2"].([]any)` 断言失败时不报错，
> 辨识度就变成「卡片 8 张、每组无候选」）。适配器的测试必须**喂给真正的消费者**（`present.IdentCards`），
> 只断言适配器自己的输出会把错形状钉住。界面上这两件事各有一条日志：
> `周期快照落地界面：相位表 269 行（非空列 19/19）、…、辨识度卡片 8 张（组 16、候选 43）`。

## 4. 图表请求（前端按需拉，TTL：分时 5 秒 / 日K 30 秒）

- `ChartMinute(market int, code string, date int)` → `{"key":"1:600519","mode":"minute","points":[{"t":"09:31","p":1439.0,"v":12},…]}`
- `ChartDay(market int, code string, count int)` → `{"key":"…","mode":"day","bars":[{"d":20261113,"o":…,"h":…,"l":…,"c":…,"v":…,"a":…,"up":…,"down":…},…]}`

### 4.1 晋级率 / 板块热度（三档） / 板块走势（**字段与 Python 逐键一致，不许自创口径**；
行业档与走势页三类化是 Go 侧新增维度，登记在 `docs/GO_迁移结果.md`）

金标准夹具：`testdata/golden/promo_20261113.json`（由 `tools\gen_go_golden_promo.py` 直接从 Python 本体导出）。

- `Promotion()` → 复刻 `Monitor.promotion_stats()`（`zt_monitor.py:2632`）：

  ```json
  {"prev_date":"20261112","y_total":37,"lines":["1进2 4/26=15.4%","2进3 2/5=40.0%"],
   "groups":{"1":{"total":26,"ok":4,"fails":[["福建水泥",0],"…最多 8 条"]}},
   "ok":7,"total":37,"rate":18.918918,"ladder_now":7,
   "orphans":[["600000","某股份",3]], "tier_of":{"002593":2}, "src":"7709日线"}
  ```

  取不到昨日涨停池 → `{"prev_date":"","total":0}`（前端显示「晋级率：取不到上一交易日涨停池」）。
  熔断同 Python：连续 3 次取不到 → 900 秒内不再取（`zt_monitor.py:2618`）。
- `PromoCurve()` → 复刻 `promo_curve_points()`（`zt_monitor.py:2734`）：
  `{"points":[{"t":"09:30","zt":9,"ok":6,"tiers":{"1":3,"2":2,"3":1,"4":0,"5":0}}, …]}`
  栅格固定 242 点：09:30–11:30 + 13:00–15:00（`grid_minutes`，`zt_monitor.py:2697`）；
  分子=该分钟仍封在涨停价上的只数（`sealed_intervals`：逐笔段优先；**未封住的个股段尾截到 14:56**）。
- `HotBlocks(kind string)`，kind=`concept|style|industry` → 复刻 `zt_gui.py:1983` 那张表
  （**`industry` 是 2026-12-02 新增的 Go 侧维度，Python 没有对照**）：
  `[{"name":"新能源车","cnt":14,"codes":"中马传动(5257万) 东方中科(4726万) …"}]`
  各取 **前 25**（`-cnt, name` 排序）；`codes`=该板块当日**封板**股按 `seal_amount` 降序**前 6**，
  格式 `名称(封单额)`，金额用 Python `fmt_amt` 口径（≥1e8 `%.2f亿`、≥1e4 `%.0f万`、否则 `%.0f`）。

  三档的数据来源与可加性（界面上方那句口径小字就是它，`present.HotKindNote`）：

  | kind | 来源 | 一只票挂几块 | 板块指数码 | 各组 `cnt` 相加 |
  |---|---|---|---|---|
  | `concept` | `infoharbor_block.dat` 的 GN 段（269 块） | 多个（可重叠） | 880xxx（269 块全有码） | 会**远超**当日封板只数 |
  | `style` | 同上的 FG 段（161 块） | 多个（可重叠） | 880xxx（158 块有码；`深港通SZ`/`融资融券`/`沪港通SH` 没码 → 走势页取不到日K） | 同上 |
  | `industry` | `tdxhy.cfg` 的行业列取**二级**（实测 128 个行业名；2026-12-02 之前是三级/349 个。层级只有一个真源：`blocks.hyLevelRunes`） | **只有一个**（互斥） | 881xxx（`Data.HyIndex` 是全 467 个名字→码，v5 起带上；128 个二级名**每一个都有码**） | **= 当日封板只数**（行业名缺失的 79 只归 `（未标行业）` 桶） |

  行业这一维**只有一个真源**：`blocks.Hy[code].Name`（层级 = `blocks.hyLevelRunes`，当前 4=二级）。
  涨停列表的 `tdx_industry` 列与上面这一档吃的就是它，所以换层级时两边一起换 —— 2026-12-02 从三级改二级，
  缓存格式随之 v5→v6（那份 `tdx_blocks_cache.json` 与 Python 共用，不换版本就会两边互吃对方的层级）。
  与 Python 的 `tdx_industry`（仍是三级）从此是一处**有意偏离**，登记在 `docs/扫尾清单.md §3`。

  **未知 kind → 空表**（2026-12-02 起）。之前是「非 `style` 一律当 concept」，界面多一个按钮就会
  **静默拿到概念榜**：有数据、画得出来、像素用例全绿，其实一档都不是那个口径 —— 这条由
  `internal/api/hot_codes_test.go::TestHotBlocksUnknownKindIsEmpty` 钉住。
- `BlockTrend(days int, src string, online bool)`，src=`auto|tdx7709|em` → 复刻
  `reload_trend`（`zt_gui.py:1255`）+ `bt.block_kline`/`bt.trend_stats`（`block_trend.py:362/460`）。
  名单 = **三档热度榜各前 25 合并**（最多 75 行，顺序 concept→style→industry，行序仍由
  `present.TrendDefaultSort` 定：今日% 降序 = 「按涨幅排」）。
  2026-11-28 取数清理：**只在线取**（`via` 只会是 `7709` 或 `em`），`src='tdx'`（只走本机 vipdoc）已废弃、
  按 `auto` 归一；`online=false` 时不再有本机日线退路，直接给空。`prev`（板块分时昨收）同样只来自 7709 在线K线。
  2026-12-02：**东财兜底只对 `concept` 档生效**（东财没有风格板块这套分类，行业另有一套名：`hybk` 短名 /
  `f100` 带 Ⅱ），风格与行业在 7709 取不到就整行缺席并在页底口径句里点名，不做近似匹配顶包。

  ```json
  [{"key":"concept|新能源车","kind":"concept","name":"新能源车","cnt":14,
    "label":"通达信 880951（7709 在线K线）","src":"通达信7709",
    "via":"7709","code":"880951","how":"gn","range":"[20260618, 20261113]","live":100,"note":"",
    "bars":[{"d":20261113,"o":…,"h":…,"l":…,"c":…,"v":…,"a":…,"up":108,"down":974,"net":1}],
    "s":{"n":100,"last":…,"today":…,"up_today":108,"down_today":974,"breadth20":…,"chg5":…,
         "chg20":…,"chg60":…,"chg":…,"hi":…,"lo":…,"from_hi":…,"from_lo":…,"ma5":…,"ma20":…,
         "above_ma20":false,"up_run":0,"down_run":2,"new_hi":false,"range":"2026-06-18~2026-11-13"}}]
  ```

  新增两键：`kind`（口径码）与 **`key`**（= `kind|name`，界面行主键）。主键从 `name` 换成 `key` 是因为
  三档合并后名字**可能**撞：三级口径下实测「聚氨酯」「跨境电商」「燃料电池」同时是概念板块名和行业板块名
  （`present.Grid.SetAll` 用 `map[key]` 存行，撞了就是一行顶掉另一行）。2026-12-02 行业改成二级后，
  实测三份名单求交同名 **0 个**（269 概念 / 161 风格 / 128 行业）——但主键照旧带 kind：名字来自外部
  板块文件，撞不撞不由我们定，而顶包的后果是画出另一个板块的曲线。
  7709 成功行的 `how`：概念 `gn`（与 Python 夹具逐字节一致）、风格 `fg`、行业 `hy`。
  表头 **14 列**（2026-12-02 在「板块」后插一列「类型」；`zt_gui.py:774-783` 那 13 列是旧口）：
  板块 / 类型 / 涨停 / 来源 / 指数 / 区间 / 区间% / 20日% / 5日% / 今日% / 距高点% / MA20 / 涨\跌 / 宽度20d。
- `BlockMinute(name string, date int, kind string)` → 复刻 `bt.block_minute` + `bt.minute_stats`（`block_trend.py:542/572`），
  `kind` 决定去 GN / FG / `HyIndex` 哪张表找指数码（880xxx / 880xxx / 881xxx），**空按 `concept`**（与改名前行为一致）；
  必须带 kind：同名跨档的行只按名字取会顶包（三级口径下「聚氨酯」就是这种；二级口径下实测没有同名，
  但这条签名不放开——名字来自外部文件）。
  实测这三类码在 7709 上都是 market=1，日K 与 240 点分时都取得到（2026-12-02 `--probe-minute`：
  稀土 881083 昨收 743.34、有色 881070 1166.21、3D打印 880569 3220.81、MSCI中盘 880771 1315.10）。
  **键名照 Python 原样**：
  `{"name":…,"code":"880951","date":20261113,"prev":…,"prev_src":"7709日线","label":…,"live":0,
    "points":[["09:30",价,量],…],"stats":{"open":…,"open_chg":…,"close":…,"chg":…,"high":…,"high_t":…,
    "low":…,"low_t":…,"am_chg":…,"pm_chg":…,"tail_chg":…,"above_prev":…}}`
  （Python 用 `stats`，不是 `s`；Go 不给 `s` 别名。）`BlockTrend` 里的 `range` 是**两个 int 的数组**（`[20260618, 20261113]`，照 `block_kline`），`s.range` 才是字符串。
- **作废**（属于自创口径，Python 没有）：`ChartConcept`、`ChartHeat`、`ChartPromo`、`Promo(days)` 多日 r1/r2/r3 序列。

**跨语言对拍**：`python tools\go_panels_parity.py --date 20261113`（Go 侧 `ztgui.exe --once --dump-panels <file>` 现跑 vs 上面夹具逐字段比）。

**分时诊断口**：`ztgui.exe --probe-minute 1:600825:20261127,0:002614`（逗号分隔多只，`market:code[:date]`）。
它直接调 `ChartMinute` 并打印：点数、实际画的是哪一天、取数源、价格/量的范围、重复时间戳数、
落在 09:30-15:00 之外的点数、价格≤0 的点数，以及首末三个点。
「某只票分时看着不对」先用它分清是**取数**问题还是**绘制**问题（2026-11-28 查 600825 就是这么定性的：
数据 240 点完全正常，异常出在一字板的量程几何）。
2026-11-16 实测：`PROMO=OK(100.0%) CURVE=OK(100.0%) HOT=OK(100.0%) TREND=OK(100.0%)`（曲线 242 点 ×1936 个值全等；热度表 25+25 行 150 格逐字节相等含 `codes` 字符串；概念日K 25 行 900 格相等）。
唯一**有意**的跨语言差异：`groups[n].fails`（未晋级样本，Python 截到 8 条、按 `all_codes()` 的 mkt 字典插入序；Go 的池是 map、按代码升序）→ 同一档可能留下不同的 8 条。
Python GUI 不显示这一列（只有命令行 `--promo-detail` 打印），所以夹具另出顶层 `promo_fails_full`（该档**全量**落选名单），对拍判定为「条数 = min(8, 全集) 且每条都在全集里」。

## 5. `charts.js` 对外 API（前端图表同事实现，壳同事调用）

```js
window.ZTChart = {
  minute(canvas, data, opt),      // data: {points:[{t,p,v}]}；opt: {firstSeal,firstTouch,limit,name,prevClose}
  kline(canvas, bars, opt),       // bars:[{d,o,h,l,c,v,a,up,down}]；opt:{ma:[5,10,20],height}
  curve(canvas, data, opt),       // 晋级率曲线：照 zt_gui.py:1891 draw_curve（242 点、档位、右轴只数、峰值、图例）
  promo: curve 的别名,            // 旧名保留；形态就是 draw_curve（不再是多日 r1/r2/r3 三折线）
  blockKline(canvas, row, opt),   // 概念日K 蜡烛：照 zt_gui.py:320 paint_kline + 1571 draw_candles
  blockOverlay(canvas, rows, opt),// 概念叠加：照 zt_gui.py:1587 draw_trend_overlay（归一首日=0%，按末值降序）
  blockMinute(canvas, m, opt),    // 板块分时：照 zt_gui.py:1422 draw_minute
  blockMinuteOverlay(canvas, ms, opt), // 分时叠加：照 zt_gui.py:1513 draw_minute_overlay
  tempAvg(canvas, temp, avg, opt),// 温度柱/线 + 平均股价 K 线上下叠加
  phase(canvas, rows, opt),
  fit(canvas)                     // DPR 适配 + resize，所有绘制前都要调
}
```
**没有 `heat` / `trend100`**：板块热度是表格（`zt_gui.py:1983`，不是图），概念叠加走 `blockOverlay`（2026-11-16 按「严格照 Python」删掉自创形态）。
所有绘制：**只清空自己那块 canvas**；空数据要画出「无数据」占位；文字一律用
`12px/13px "Microsoft YaHei", "PingFang SC", sans-serif`（WebView2 自带中文字体，别引外部字体）。

## 6. 刷新节奏（对齐 Python 版「方案 A」的结论）

- 五档全市场扫描：约 1 秒（实测 5573 只 0.98 秒），涨停候选行再取逐笔/分时。
- 行推送：只有变化的行才进 `rows:delta`（**别整表重推**）。
- 分时 5 秒、日K 30 秒、周期 5 分钟；`seq` 去重。
- 前端渲染节流 1 秒（对齐 `RENDER_TICK_MS=1000`）。
- `status` 里带 `round`（引擎轮次，样例见 §2）。三个页签的数据按「**round 变了**（≥3 秒节流）或 20 秒兜底」拉一次
  `Promotion/PromoCurve/HotBlocks` —— 等价 Python 的「每轮 `publish` 里算 promo/curve/hot」（`zt_gui.py:289-317`）。
  板块走势**不是每轮**：进页 / 点「重新取数」 / 热度榜变化且距上次 ≥60 秒 才重取（`zt_gui.py:1023-1030, 1236-1242`）。
2026-12-02 起那个「热度榜指纹」覆盖**三档**（`concept`+`style`+`industry` 依次拼 `名:家数`）：只喂 concept 的话
行业/风格榜换了走势页永远不重取。MyGo 因此在走势页一拍里取三档热度（读后端每轮快照，无额外网络成本）；
Wails 口 `fetchHot` 每个窗口取三档（原来两档）。

## 7. 页签（与 `zt_gui.py` 一一对应）

1. 涨停列表（可排序、导出 CSV、右键复制到剪贴板）
2. 晋级率曲线（页内：显示小样本档位(昨日<3只) / 右轴：当日涨停家数 + 口径句 + 读数；数据 `Promotion()` + `PromoCurve()`；顶部统计条有摘要 `#promoLbl/#promoNote`）
3. 板块热度（**表格**：板块 / 涨停家数 / 代表个股(按封单)，三档共用同一份列定义；
   **概念板块·风格板块·行业板块**三个子页单选（默认概念，重启不记忆）；每档前 25；
   页内一行口径小字（行业互斥 / 概念风格可重叠，`present.HotKindNote`）；
   双击任意一档的行 → 板块走势并选中同一行；数据 `HotBlocks(kind)`；导出名带档：`zt_hot_<kind>.csv`）
4. 板块走势（原「概念100日走势」，2026-12-02 改名 + 三类化。**14 列**表占满左侧 + 右侧两图：
   **上图** `#cvMinute`=该板块当日分时（`blockMinute`/叠加 `blockMinuteOverlay`）、
   **下图** `#cvDay`=它的 100 日K（`blockKline`/叠加 `blockOverlay`），随左侧选中行联动；
   行 = 三档热度榜各前 25 合并，默认按 今日% 降序（= 按涨幅排），列头不可点；
   控件：回看 60/100/180/250、数据源 自动·只走7709在线·东财（**「本机离线」已随取数清理删除**；
   东财这档只对概念有效）、联网开关、叠加对比全部、重新取数；懒加载 + 60 秒闸门；
   数据 `BlockTrend`/`BlockMinute(name,date,kind)`）
5. 周期相位（表：相位/强度/天数/涨停数/宽度/密度/背离`!`/龙头/理由；自动选中第一行）
6. 辨识度·信号（obs + identity 两套权重：二阶段龙头 leader2 / 新卡位 newlead）
7. 情绪温度（`tempAvg`）
8. 事件流 / 日志（`alert:seal` + `log:line`，上限 5000 行）
右侧统一有「分时 / 日K」联动图（选中行驱动，TTL 见 §6）。

## 8. 界面口径绑定（2026-11-30 P2b，只增不改）

**定位：显示层，不是新的数据口径。** §1 的 41 列、§2 的事件 payload、§3 的周期快照、
§4.1 的三页签字段**一个字段名都没改**（跨语言对拍照旧走 `tools\go_parity.py` / `go_panels_parity.py`）。
这一节增加的绑定只回答「**同一份数据在界面上显示成什么**」：单元格文本、类名、悬浮全文、
整行底色、状态条句子、晋级率/曲线/走势的口径说明、详情区那一句、辨识度卡片、事件主键 `__k`、
占位行默认值。实现全部来自 `goapp\internal\present`（纯函数、无 I/O、27 条用例），
新增文件只有 `goapp\internal\api\present_wire.go`（+ `present_wire_test.go`）。

**为什么要有这层**：换前端（Wails HTML → MyGo/别的）时，「界面长什么样、数字怎么格式化」
只有一份可执行定义（Go），不必在新前端里重敲一遍中文文案，也不必靠两套前端测试各保一份。

**绑定调用规矩（前端已按此接线）**：

- 全部是**批量、低频**：一次渲染最多调几个，绝不逐格/逐句调。
  `ViewCells` 一张表一次（在数据到手处：`Rows`/`rows:full`/`rows:delta` 的 upsert 批、
  `cycle:snapshot`、`HotBlocks`、`BlockTrend`、`alert:seal`），`PromoText` 每轮一次，
  `StatusBits` 只在状态输入变了时一次，`TrendView` 取数完成后一次 + 60 秒闸门比指纹一次，
  `IdentCards` 一份快照一次，`ViewColumns` 启动对账一次（五张表共 5 次）。
- **绑定失败前端有兜底**：`window.go.api.App` 未注入、绑定不存在、调用抛错、或应答超过
  1.2 秒（`WIRE_TIMEOUT_MS`），前端一律退回 `frontend\assets\app.js` 里标了
  `// 兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致` 的那批 JS 函数，
  **界面不白屏**；Go 的应答回来后按同样的键覆盖并重画（两边一致时 DOM diff 不动）。
  绑定回来的行**按下标 1:1 覆盖**，形状不对（长度/列数不符）整份丢掉继续用副本。
- **仍然归前端的**：排序、过滤、CSV、行签名、显示顺序、竞态守卫、刷新节奏（§6）——
  它们一律用**原始字段**（`table.js` 的语义没动）。绑定不管显示顺序，
  `ViewCells` 也不排序不过滤。
- 一致性证据：`go test ./internal/api -run TestPresentWireFixture -count=1` 生成
  `goapp\debug\p2b_wire.json`（同一批桩数据的 in + 九个绑定的 out），
  `node tools_test\present_parity.mjs` 把这批 in 分别喂给 JS 副本与 Go 的 out 逐字符串对比，
  并跑真 app.js（DOM 垫片 + 带口径绑定的 Go 桩）验界面最终显示的就是 Go 的那一份，
  最后用一个哨兵值（绑定故意回 `@@GO@@`）证明值确实来自绑定而不是副本巧合相同。

### 8.1 签名与 payload

| 绑定 | 入参 | 返回 |
|---|---|---|
| `ViewColumns(table string)` | `row`/`phase`/`hot`/`trend`/`event` | `[{key,title,w,align,cls,num,dec,title_of,sem,sortable}…]`；未知表名给 `null` |
| `ViewCells(table string, rows []map[string]any)` | 前端手上那批行（**原样**，不排序不过滤） | 与入参 1:1：`[{key,row_class,side_info,cells:[{text,class,title,mark,empty}…]}]`，`cells` 顺序 = `ViewColumns` 顺序 |
| `PromoText(promo map[string]any, curve []map[string]any)` | `Promotion()` 的返回 + `PromoCurve().points` | `{summary,note,curve_note}` |
| `StatusBits(status map[string]any, rowCount int, cycleDate string, lastCycleAtMillis float64, usePull bool)` | `status` 事件原样；`rowCount` = **表格里的行数**；`lastCycleAtMillis` = 前端收到上次快照的时刻 | 10 段 `{text,class,pre,bold,post}`；`bold=null` 表示整段不加粗（错误段套 `<span class="err">`、通道段是裸文本）；`<b>` 由前端加 |
| `TrendView(list []map[string]any)` | `BlockTrend` 原样返回；**或**热度榜（此时只取 `hot_key`；传**三档合并**名单） | `{rows:[14 列行],note,hot_key}`；`rows` 的**默认行序 = 今日% 降序**（`present.TrendDefaultSort`，2026-12-01 用户要求；`api.viewGrid("trend")` 建的表上带着这个 SortKey，两个口同源。`ViewCells` 本身仍不排序，行序由前端/Grid 决定。行主键 `key`=`kind|name`，见 §4.1） |
| `SideInfo(kind string, row map[string]any)` | `kind=stock\|concept` | 一句详情文本（`""` = 该 kind 不驱动详情区） |
| `IdentCards(identity map[string]any)` | `cycle:snapshot.identity` | `[{concept,sub,groups:[{key,label,items:[{score,code,name,text}]}]}]`（概念名按字典序） |
| `EventRows(events []map[string]any)` | **整个** events 数组（`__k` 的下标是 `len(events)-800+i`，切片会算歪） | 尾部 800 条，每行多一个 `__k` |
| `PlaceholderRows(list []map[string]any)` | `TopMovers(n)` 的返回 | 涨停表占位行（字段名与默认值照 §1，会进表格与 CSV） |

约定与坑（都已在代码注释里钉住）：

1. `ViewCells` 里 `row_class` 只有 `row` 表有（`rk-sealed/rk-touch/rk-fall`，§1 的整行着色），
   其余表给 `""`；`side_info` 只有 `row`（个股句）与 `phase`（概念句）非空 ——
   热度/走势/事件三张表的选中不驱动详情区。
2. `class` 是「列自带类 + 值着色」合并后的 token（如 `"num down"`）；HTML 前端自己决定
   哪一层挂哪个类（`app.js` 的 `paintCell` 把 `up/down` 挂到内层 `<span>`，与今天一字不差）。
3. `mark` 是语义标记：徽章名（`sealed/touch/fall`、相位 `S2…`）或 `!`（背离列）；
   `empty=true` 表示这格不该画东西（背离列为假）。
4. 状态条的**文本**从 Go 拿（`text`），`<b>` 仍由前端加（`pre/bold/post` 三段标出加粗范围，
   今天就是 `站点 <b>…</b>`、`扫描 <b>1240</b>ms`、`周期 <b>20261130</b> @15:04:05`）。
5. 还有四处**没做成绑定**的计数模板（值本来就在前端手上）：`#rowsMeta`（`N 只`）、
   `#footLeft`（`窗口就绪`）、`#footRight`（`行 X / 相位 Y / 事件 Z / 日志 W`）、
   `#phaseMeta`（`周期 D（N 个交易日）· M 个概念`）。它们在 `present` 里有对应函数与用例
   （`RowsMeta/FootLeftReady/FootRight/PhaseMeta`，`--dump-view` 也会落），换 UI 时照那边抄一句即可。
6. 这层**不碰引擎**：绑定只读前端喂进来的数据，不取 `a.src` 快照、不驱动 `Engine`
   （`Engine` 不并发安全，加锁规矩见 `engine_source.go` 的 `s.mu`）。
7. 前端侧的 JS 副本是**过渡期兜底**，不是第二份口径：每处都带
   `兜底副本（P2b）：绑定接通稳定后删` 的标记，删除时机见 `present_parity.mjs` 顶部说明
   （连续若干交易日 `--dump-view` 与浏览器显示无差异 + 线上没出现 `[口径]` 日志即可删）。
8. `sem=heat`（走势表「今日%」，2026-12-01 用户要求）：这一列的 `class` 会多一个 `up`/`down`
   （文本仍是 `TrendRows` 里 PySigned 过的带符号串，不二次格式化），HTML 前端靠它把字染红/绿；
   MyGo 前端另外画一块深浅随幅度连续的底色。同一天该表默认按这一列**降序**
   （数值序：`cmpNumStr` 只对 `Col.NumSort=true` 的列开闸，`cmpVals` 的 JS 比较口径不变）。
   两处都会让 `present_parity.mjs` 在这一列报差异 —— 是这次要求的改动，不是回归。
   `NumSort` 不进 JSON，旧口不需要它。
