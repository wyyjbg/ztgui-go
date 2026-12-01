// Package api 是 Wails 绑定层：把引擎/周期/图表的数据按 API.md 的契约推给前端。
package api

import "context"

// Source 是数据源接口（P0 阶段是 StubSource，引擎移植完成后换成 engine 适配器）。
type Source interface {
	// Start 启动取数循环；Emit 由 api 提供，实现方通过它推事件。
	Start(ctx context.Context) error
	Stop()
	SetMode(mode string)
	Mode() string
	Rows() []map[string]any
	Status() map[string]any
	ChartMinute(market int, code string, date int) map[string]any
	ChartDay(market int, code string, count int) map[string]any
}

// EmitFunc 推一条事件（name + payload），由 push.Hub 落进环形队列。
type EmitFunc func(name string, payload any)

// Config 取数配置。
type Config struct {
	Host      string
	Port      int
	Mode      string  // full=全市场五档 / zt=只盯已涨停候选 / off=停
	BatchSize int     // 五档单批只数（实测 80 只 14ms，100 以上是协议上限）
	Interval  int     // 每轮间隔（毫秒）
	MinChg    float64 // 候选闸门：涨幅 ≥ 这个百分比才进状态机（对应 --min-chg，默认 5）
	CandSec   float64 // 全市场扫描的最小间隔（秒，默认 20）；其余轮只盯候选∪已跟踪
	Debug     bool    // 详细日志（排查取数口径）
	// TrackAll：true = 每轮继续盯 `State` 里的**全部**历史行（旧行为）。
	// 默认按 `keepTracked` 瘦身（复盘 §7-A2）：从没碰过板的历史 fall 行不再占每轮五档配额。
	TrackAll bool
	// 东财 clist 快照钩子：只喂 换手率/流通市值/东财行业（→封成比），不参与涨停判定。
	NoEMStatic bool    // true = 完全不碰外网（那三列只在有 static_cache 时才有值）
	EMMinChg   float64 // 快照的涨幅下限（默认 2.0，覆盖炸板票）
	PoolSrc    string  // 连板数/昨日池口径：'tdx'(7709 自算，默认) / 'em'(东财涨停池兜底)，对应 Python --pool-src
	// 首封/首触回补（1 分钟 K 线）：Python 的 one_round **恒 backfill=True**
	// （zt_monitor.py:3326 `backfill=live`，而 3432/4006/4141 三个调用点都传 live=True；
	// 界面线程 zt_gui.py:274/2507 也是 True）。所以这里默认也开，--no-backfill 只作对拍对照组。
	NoBackfill bool
	// 板块宇宙（概念/风格成分、行业、板块全名）没有配置项了：2026-12-01 起**一律在线取**，
	// 不再读本机通达信目录，`--tdx-dir` / `--blocks-online` / `--blocks-refresh` 三个开关随之删除。
	Emit EmitFunc
}
