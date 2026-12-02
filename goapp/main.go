// Command ztgui 是「涨停盯盘」的 Go 版（由 Python 版 zt_gui.py / zt_monitor.py 整体迁移）。
//
// 界面有两套，靠编译标签切：
//
//	默认            MyGo 原生 UI（ui_mygo.go，D3D11 自绘，无 WebView2）
//	-tags wailsui  旧的 Wails/HTML+JS 界面（ui_wails.go），保留作回滚口
//
// 引擎/数据层/绑定（internal/engine、internal/api、internal/present）**完全不分支**，两边共用。
//
// 推送式刷新：后端每轮扫描只把**签名变化的行**推给前端（rows:delta），前端按 code 增量 diff；
// 状态、事件流即时推；日K/分时/周期不广播，前端按需拉（各自有 TTL），走引擎自己的缓存。
//
// 用法：
//
//	ztgui                    图形界面（自动选最快 7709 站点；行情与板块宇宙**一律在线取**，不读本机通达信）
//	ztgui --once             无界面跑一轮，打印涨停列表（冒烟/回归用）
//	ztgui --smoke            无界面只验协议链路（五档/日K/分时）
//	ztgui --date 20261113 --once --fresh   复盘某天
package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"dingpan/internal/api"
	"dingpan/internal/engine"
	"dingpan/internal/present"
	"dingpan/internal/push"
	"dingpan/internal/trend"
)

// version 是发布版本号，由打包口在编译期注入：
//
//	go build -ldflags "-X main.version=0.1"      （scripts\package.ps1 / build.ps1 都这么打）
//
// 故意留成 var 而不是 const：源码直接 `go build` 时它是 "dev"，日志与 `--version` 会照实说，
// 不会把没打标签的构建伪装成正式版。
var version = "dev"

func main() {
	var (
		host       = flag.String("host", "", "指定 7709 站点（默认自动选最快可用站）")
		port       = flag.Int("port", 7709, "7709 端口")
		mode       = flag.String("mode", "full", "取数模式：full=全市场五档 / zt=只盯已跟踪候选 / off=不取数")
		batch      = flag.Int("batch", 80, "五档(0x053e)单批只数：引擎与冒烟取数器都吃；协议实测一批只回 80 只，>80 会被钳到 80（多的是静默丢数据），≤0 回落到 80")
		interval   = flag.Int("interval", 2000, "每轮间隔（毫秒）")
		barsRefr   = flag.Int("bars-refresh", 0, "日K 兜底重取：状态没变也每 N 轮重取一次（0=默认 10 轮；负数=关掉这条兜底）")
		start      = flag.Bool("start", true, "启动后立刻开始扫描")
		dev        = flag.String("dev", "", "开发模式：从磁盘目录读前端（不打包）——**只有 -tags wailsui 回滚口吃这个开关**，MyGo 界面忽略")
		uiTab      = flag.String("ui-tab", "", "界面起来时先显示哪个页签（按标签找：涨停列表/晋级率曲线/板块热度/板块走势/周期相位/辨识度·信号/情绪温度/事件流/日志；2026-12-02 起「概念100日走势」改名「板块走势」）")
		uiSelect   = flag.String("select", "", "界面起来后**选中涨停表里这一代码**（右侧分时/日K 就画它）；找不到就空着并记日志，不擅自选别的行。查「某只读不到数据」用这个，别靠第一行")
		dir        = flag.String("dir", "", "缓存/输出目录（默认程序所在目录，与 Python 版共用同一批缓存文件）")
		date       = flag.String("date", "", "盯盘日期 YYYYMMDD（默认当天）")
		fresh      = flag.Bool("fresh", false, "不载入上次状态，从零开始")
		stub       = flag.Bool("stub", false, "用 P0 冒烟取数器（不接引擎），只验证协议+推送链路")
		precise    = flag.Bool("precise", true, "用 7709 逐笔重建首封/开板（默认开）")
		docyc      = flag.Int("cycle", 0, "无界面跑周期：>0 = 回看交易日数，算完打印相位分布就退出")
		once       = flag.Bool("once", false, "无界面跑一轮就退出（回归/冒烟）")
		smoke      = flag.Bool("smoke", false, "无界面只验协议链路（连站点→扫五档→取日K/分时）")
		minchg     = flag.Float64("min-chg", 5.0, "候选闸门：涨幅≥这个%%才进状态机（对应 --min-chg）")
		candSec    = flag.Float64("cand-sec", 20.0, "全市场候选扫描的最小间隔（秒）")
		trackAll   = flag.Bool("track-all", false, "每轮继续盯 State 里全部历史行（关掉是默认：从没碰板的历史 fall 行不再占每轮五档配额）")
		noEMSt     = flag.Bool("no-em-static", false, "完全不碰东财（换手/流通市值/东财行业→封成比这几列只吃 static_cache）")
		emMinChg   = flag.Float64("em-min-chg", 2.0, "东财快照的涨幅下限%%（覆盖炸板票；只在补显示列时用，不参与判定）")
		noBackfill = flag.Bool("no-backfill", false, "关掉首触/首封的 1 分钟K线回补（Python 恒开，这里只作对拍对照组；关掉会让「炸板未回封」的行整行消失）")
		poolSrc    = flag.String("pool-src", "tdx", "连板/昨日池口径：tdx=7709 日线自算（默认，与 Python 方案 B 一致）/ em=东财涨停池兜底（只影响晋级率分母，涨/跌停价仍只用 7709）")
		poolThr    = flag.Int("pool-threads", 4, "全市场涨停池扫描用几条**独立** 7709 会话（默认 4，与 Python 的 workers>1 同形；1=只用车间那条主会话，5,500+ 只日线要扫很久）")
		verbose    = flag.Bool("v", false, "把引擎日志打到控制台（排查用）")
		csv        = flag.String("csv", "", "--once 时把结果写成 CSV（逗号分隔、41 列、带 BOM）")
		dumpRows   = flag.String("dump-rows", "", "--once 时把 status+全部行写成 JSON 到这里")
		dumpCyc    = flag.String("dump-cycle", "", "--cycle 时把周期完整快照（rows/obs/identity/temp/avg）写成 JSON 到这里")
		dumpPan    = flag.String("dump-panels", "", "--once 时把三个页签的后端数据（晋级率摘要/分钟级曲线/板块热度三档/板块日K）写成 JSON，供 tools\\go_panels_parity.py 逐字段对拍")
		dumpView   = flag.String("dump-view", "", "--once 时用 internal/present 把「界面该显示成什么样」（单元格文本、状态文案、状态条、读数句子）写成 JSON：换 UI 前后各跑一次，diff 它就够，不用开浏览器")
		fixtureRow = flag.String("fixture-rows", "", "离线夹具取数：把 --dump-rows 导出的 JSON 直接喂给界面（不连 7709、不读板块、不跑引擎）。测「UI 本身多贵」必须有这个口，否则数字里混着全市场扫描；换 UI 前后各跑一次就是干净的对比")
		fixtureInt = flag.Int("fixture-interval", 2000, "--fixture-rows 的每轮间隔（毫秒）")
		fixtureJit = flag.Int("fixture-jitter", 20, "--fixture-rows 每轮轻微扰动几行（0=完全静态，看不出增量刷新的成本）")
		probeMin   = flag.String("probe-minute", "", "无界面只取分时并打印统计（查「分时显示异常」用）：market:code[:date]，逗号分隔多只，例 1:600825:20261127,0:002614；"+
			"b:板块名[:date] 取**板块指数**分时（概念/风格 880xxx、行业 881xxx；可写 b:industry:稀土 指定哪一档，不写按 concept）；"+
			"k:market:code[:date] 取日K；t:N 打印板块走势前 N 行（默认 100 日回看，N≤0 按 8 行）；"+
			"写 rows=联网核实**当前涨停表每一行**的分时+日K（rows:old 再照「市场一律当深市」那版口径核一遍，看差多少）")
		showVer = flag.Bool("version", false, "打印版本号与界面口径就退出（分发包里先跑这个，确认可执行位与标签都对）")
	)
	flag.Parse()
	if *showVer {
		fmt.Printf("ztgui（Go 版）版本：%s\n", version)
		fmt.Printf("界面通道：%s\n", uiName())
		fmt.Printf("数据口径：7709 免费行情站（五档/日K/分时/逐笔/名称表/板块文件）；判定一律只走 7709\n")
		return
	}
	startScan := *start

	base := *dir
	if base == "" {
		base = findBase()
	}
	// 日志同时写 stderr 和 <工作目录>\ztgui.log：双击 bat 启动时黑窗口一闪而过，
	// 没有日志文件就永远查不出为什么退。
	setupLogFile(base)
	log.Printf("启动 ztgui：版本 %s，dir=%s mode=%s min-chg=%.1f cand-sec=%.0f（板块宇宙一律在线取，不读本机通达信）",
		version, base, *mode, *minchg, *candSec)
	hub := push.NewHub(8192)
	emit := hub.EmitFunc()
	if *verbose {
		base := emit
		emit = func(name string, payload any) {
			base(name, payload)
			if name == "log:line" {
				if m, ok := payload.(map[string]any); ok {
					fmt.Printf("[log] %v %v %v\n", m["ts"], m["level"], m["text"])
				}
			}
		}
	}
	cfg := api.Config{
		Host: *host, Port: *port, Mode: *mode, MinChg: *minchg, Debug: *verbose,
		CandSec:    *candSec,
		TrackAll:   *trackAll,
		BatchSize:  *batch,
		Interval:   *interval,
		Emit:       emit,
		NoEMStatic: *noEMSt,
		EMMinChg:   *emMinChg,
		PoolSrc:    *poolSrc,
		NoBackfill: *noBackfill,
	}

	opts := api.EngineOptions()
	opts.Date = *date
	opts.Fresh = *fresh
	opts.Precise = *precise
	opts.PoolSrc = *poolSrc
	// 全市场涨停池的并行度：以前 Options.PoolThreads（默认 4）存下来却没人用，实际只有一条
	// 主会话在串行扫，还和盯盘抢同一把锁 ⇒ 昨日池永远取不到（见 engine/pool_scan.go）。
	opts.PoolThreads = *poolThr
	opts.BarsRefresh = *barsRefr // --bars-refresh：以前这配置在 Go 里根本没接上（复盘 §7-D2）
	// --batch：以前只喂 P0 冒烟取数器（cfg.BatchSize），引擎硬编码 80 → 改了等于没改（复盘 §7-D1）。
	// 现在引擎按它切五档批次；0/负数/超 80 由 engine.QuoteBatch() 钳位并打日志。
	opts.Batch = *batch
	opts.CacheDir = base
	opts.OutDir = filepath.Join(base, "output")

	var src api.Source
	if *fixtureRow != "" {
		// 离线夹具：UI 成本对比的唯一干净入口（数据形状与真引擎一致，走同一套事件与绑定）。
		fs, err := api.NewFixtureSource(cfg, *fixtureRow, *fixtureInt, *fixtureJit)
		if err != nil {
			log.Fatalf("--fixture-rows：%v", err)
		}
		src = fs
		log.Printf("取数通道：离线夹具 %s（%d 行，每 %d ms 一拍，扰动 %d 行/轮；不连 7709、不读板块、不跑引擎）",
			*fixtureRow, len(fs.Rows()), *fixtureInt, *fixtureJit)
	} else if *stub || *smoke {
		src = api.NewStubSource(cfg)
	} else {
		es, err := api.NewEngineSource(cfg, opts, base, filepath.Join(base, "output"))
		if err != nil {
			log.Printf("引擎装载失败，退回 P0 冒烟取数器：%v", err)
			src = api.NewStubSource(cfg)
		} else {
			src = es
		}
	}
	app := api.NewApp(hub, src)
	if es, ok := src.(*api.EngineSource); ok {
		es.App = app
	}

	if *smoke {
		ss, ok := src.(*api.StubSource)
		if !ok {
			log.Fatal("--smoke 只在 --stub 取数器下可用")
		}
		if err := ss.Smoke(os.Stdout); err != nil {
			log.Fatalf("冒烟失败：%v", err)
		}
		return
	}
	if *docyc > 0 {
		es, ok := src.(*api.EngineSource)
		if !ok {
			log.Fatal("--cycle 需要引擎（别加 --stub）")
		}
		snap := es.CycleSnapshot(*docyc, 0)
		if *verbose {
			cal := es.CalendarFor(70)
			if len(cal) > 6 {
				cal = cal[len(cal)-6:]
			}
			fmt.Println("交易日历尾部:", strings.Join(cal, " "))
		}
		b, _ := json.MarshalIndent(es.CycleSummary(*docyc), "", "  ")
		fmt.Println(string(b))
		if *dumpCyc != "" {
			clean := map[string]any{}
			for k, v := range snap {
				if v != nil {
					clean[k] = v
				}
			}
			bb, err := json.MarshalIndent(clean, "", " ")
			if err != nil {
				log.Printf("周期快照序列化失败：%v", err)
			} else if err := os.WriteFile(*dumpCyc, bb, 0o644); err != nil {
				log.Printf("写 --dump-cycle 失败：%v", err)
			} else {
				fmt.Println("已写周期快照:", *dumpCyc)
			}
		}
		return
	}
	if *probeMin != "" {
		es, ok := src.(*api.EngineSource)
		if !ok {
			log.Fatal("--probe-minute 需要引擎（别加 --stub）")
		}
		runProbeMinute(es, *probeMin)
		return
	}
	if *once {
		runOnce(app, src, *csv, *dumpRows, *dumpPan, *dumpView)
		return
	}

	// 界面由编译标签决定（默认 MyGo；-tags wailsui 走旧的 Wails/WebView2）。
	// 这里只负责把「该显示什么」的数据源交给界面，界面自己绝不碰引擎内部结构。
	log.Printf("界面通道：%s", uiName())
	err := runUI(app, src, base, UIOptions{
		Dev:        *dev,
		StartScan:  startScan,
		IntervalMS: *interval,
		StartTab:   *uiTab,
		SelectKey:  *uiSelect,
	})
	if err != nil {
		log.Printf("%s 运行失败：%v", uiName(), err)
		popUpError(base, err) // 没有控制台时（双击 bat）至少有个对话框能看到原因
		os.Exit(1)
	}
}

// bestEffort 依次写每个 writer，**任何一家失败都不影响后面的**。
// io.MultiWriter 不行：它一遇到错误就 return。GUI 版（-H windowsgui）用 start/双击启动时
// 没有控制台句柄，os.Stderr 写会失败 → 用 MultiWriter 的话日志文件一个字节都收不到，
// 结果就是「一闪就没、什么遗言都没有」。
type bestEffort struct{ ws []io.Writer }

func (b bestEffort) Write(p []byte) (int, error) {
	for _, w := range b.ws {
		if w == nil {
			continue
		}
		_, _ = w.Write(p)
	}
	return len(p), nil
}

// setupLogFile 日志同时写 stderr 和 <工作目录>\ztgui.log。
// 双击 bat 启动时控制台窗口一闪而过，没有日志文件就查不出退出原因。
func setupLogFile(dir string) {
	defer func() { _ = recover() }()
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "ztgui.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	log.SetFlags(log.LstdFlags)
	log.SetOutput(bestEffort{ws: []io.Writer{f, os.Stderr}})
}

// popUpError 没有控制台时（-H windowsgui）看不到 stderr，所以再写一个醒目的错误文件，
// 启动 bat 会在 errorlevel≠0 时把它的内容显示出来。
func popUpError(dir string, err error) {
	defer func() { _ = recover() }()
	if err == nil {
		return
	}
	msg := time.Now().Format("2006-01-02 15:04:05") + " 启动失败：" + err.Error() +
		"\n（完整日志见同目录 ztgui.log）\n"
	if dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "ztgui.error.txt"), []byte(msg), 0o644)
	} else {
		_ = os.WriteFile("ztgui.error.txt", []byte(msg), 0o644)
	}
	log.Printf("%s", strings.TrimSpace(msg))
	fmt.Fprint(os.Stderr, msg)
}

// findBase 找「工作目录」：从 exe 目录和当前目录逐级向上，找带**自己缓存**的那一层
// （`tdx_blocks_cache.json` / `block_trend_cache.json` / `bars_cache_*.json`；与 Python 版共用同一批缓存）。
//
// 以前这里还认 `tdx\T0002\hq_cache` 这个目录标记。2026-12-01 本机通达信一律不读之后把它去掉了：
// 工作目录不该由「旁边有没有一个通达信数据包」决定。首次在一个全新目录跑，请显式给 `--dir`，
// 否则就落在 exe 所在目录（日志、缓存、output\ 都在那儿）。
func findBase() string {
	var starts []string
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	starts = append(starts, `C:\Users\Administrator\Desktop\DINGPAN`)
	has := func(d string) bool {
		if d == "" {
			return false
		}
		for _, f := range []string{"tdx_blocks_cache.json", "block_trend_cache.json"} {
			// 只认「像样的」缓存：goapp\ 下有时残留单测写出的几百字节空壳，
			// 认了它就会把 goapp\ 当工作目录（日志、webview2 全跑错地方）。
			if st, err := os.Stat(filepath.Join(d, f)); err == nil && st.Size() > 2000 {
				return true
			}
		}
		if mm, _ := filepath.Glob(filepath.Join(d, "bars_cache_*.json")); len(mm) > 0 {
			return true
		}
		return false
	}
	for _, s := range starts {
		d := s
		for i := 0; i < 6; i++ {
			if has(d) {
				return d
			}
			parent := filepath.Dir(d)
			if parent == d {
				break
			}
			d = parent
		}
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// runOnce 无界面跑一轮：装载 → 扫描 → 打印关键列，可选写 CSV / JSON dump / 三页签 panels dump。
// asFloatAny 从 map[string]any 里取数值（ChartMinute 的 v 是 int64、p 是 float64，
// 之前只断言 float64 会把量打成 0 —— 差点把探针自己的问题当成数据异常）。
func asFloatAny(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	}
	return 0, false
}

// runProbeMinute 无界面核实取数并打印统计 —— 查「某只票分时/日K 显示异常」「晋级率整页空白」用。
// 关心四件事：点数、价格/量的范围、时间戳是否重复、有没有跑到交易时段之外（09:30-15:00）。
// 这三类脏点会让前端横轴拉伸、线跑到边界外，肉眼看就是「图不对」。
//
// 目标写法（flag 名里的 minute 是历史遗留，现在它核的不只是分时）：
//   - `market:code[:date]`     个股分时（走 ChartMinute → engine）
//   - `b:板块名[:date]`        板块指数分时（走 BlockMinute → trend，880xxx）
//     「某概念板块的分时/昨收取不到」就是查这条（储能 880730 现场）。
//   - `k:market:code[:根数]`   个股/指数日K（走 ChartDay —— 界面右侧那张日K 的同一入口）
//   - `t[:N]`                  板块走势前 N 行：板块名→指数代码→日K 根数
//     「走势页日K 和选中的概念不联通」就查这条（2026-12-01：行上指数代码的键是 `code`）。
//   - `rows` / `rows:old`      全表逐行核实分时+日K（见 probeAllRows）
//   - `promo`                  晋级率整条链逐环核实（昨日池取不到，见 api/promo_probe.go）
func runProbeMinute(es *api.EngineSource, spec string) {
	// 批量口径先走（`rows` = 照界面口径全表核实；`rows:old` = 照出事那版口径再核一遍）。
	var wantFixed, wantOld, wantPromo, wantTrend bool
	var trendN = 8
	for _, p := range strings.Split(spec, ",") {
		switch q := strings.TrimSpace(p); {
		case q == "rows":
			wantFixed = true
		case q == "rows:old":
			wantOld = true
		case q == "promo":
			wantPromo = true
		case q == "t" || strings.HasPrefix(q, "t:"):
			// `t:20` 要把冒号后那段切下来：以前是 TrimPrefix(q,"t") → ":20" → Atoi 失败 →
			// 静默回落到 8 行，写 `t:20` 的人看到 8 行还以为榜单只有 8 个板块。
			nStr := strings.TrimSpace(q)
			if i := strings.IndexByte(nStr, ':'); i >= 0 {
				nStr = nStr[i+1:]
			} else {
				nStr = ""
			}
			trendN, _ = strconv.Atoi(nStr)
			if trendN <= 0 {
				trendN = 8
			}
			wantTrend = true
		}
	}
	if wantPromo {
		probePromo(es)
	}
	if wantTrend {
		probeTrendKline(es, trendN)
	}
	if wantFixed || wantOld {
		if wantFixed {
			probeAllRows(es, true)
		}
		if wantOld {
			probeAllRows(es, false)
		}
		return
	}
	for _, one := range strings.Split(spec, ",") {
		one = strings.TrimSpace(one)
		if one == "" {
			continue
		}
		if strings.HasPrefix(one, "b:") {
			probeBlockMinute(es, strings.TrimSpace(one[2:]))
			continue
		}
		if strings.HasPrefix(one, "k:") {
			probeKline(es, strings.TrimSpace(one[2:]))
			continue
		}
		if one == "promo" || one == "rows" || one == "rows:old" || one == "t" || strings.HasPrefix(one, "t:") {
			continue // 上面已按批量口径处理过
		}
		parts := strings.Split(one, ":")
		if len(parts) < 2 {
			fmt.Printf("跳过 %q：格式应为 market:code[:date]\n", one)
			continue
		}
		mkt, _ := strconv.Atoi(parts[0])
		code := strings.TrimSpace(parts[1])
		date := 0
		if len(parts) >= 3 {
			date, _ = strconv.Atoi(strings.TrimSpace(parts[2]))
		}
		res := es.ChartMinute(mkt, code, date)
		pts, _ := res["points"].([]map[string]any)
		fmt.Printf("%d:%s 画的天=%v 源=%v 点数=%d err=%v\n",
			mkt, code, res["date"], res["src"], len(pts), res["err"])
		if len(pts) == 0 {
			continue
		}
		var pmin, pmax, vmin, vmax float64
		var dup, outRange, nonPos int
		seen := map[string]int{}
		for i, p := range pts {
			pf, _ := asFloatAny(p["p"])
			vf, _ := asFloatAny(p["v"])
			tf, _ := p["t"].(string)
			if i == 0 || pf < pmin {
				pmin = pf
			}
			if i == 0 || pf > pmax {
				pmax = pf
			}
			if i == 0 || vf < vmin {
				vmin = vf
			}
			if i == 0 || vf > vmax {
				vmax = vf
			}
			if pf <= 0 {
				nonPos++
			}
			seen[tf]++
			if seen[tf] > 1 {
				dup++
			}
			if tf != "" && (tf < "09:30" || tf > "15:00") {
				outRange++
			}
		}
		fmt.Printf("   价格 %.2f..%.2f ｜ 量 %.0f..%.0f ｜ 重复时间=%d ｜ 时段外时间=%d ｜ 价格<=0=%d\n",
			pmin, pmax, vmin, vmax, dup, outRange, nonPos)
		fmt.Printf("   首 3=%s\n   尾 3=%s\n", ptsBrief(pts, 0, 3), ptsBrief(pts, len(pts)-3, len(pts)))
	}
}

// probeAllRows 联网核实**当前涨停表里每一行**的分时与日K 读不读得到，并把失败清单打全。
//
// 为什么必须整表核、不能抽查：2026-12-01 那次「603306 读不到」是**市场号取错**造成的
// （行上 `market` 是字符串 "SH"，`intOf` 一律给 0 → 沪市整片按深市去问）。
// 当天 108 行里 46 行是沪市：抽查一两只（多半是深市）永远看不出来，只有按行遍历才暴露。
//
// 口径与界面**完全一致**：市场走 `present.RowMarket`（界面用的就是它）。
// `fixed=false` 那遍照出事那版（市场一律当深市 0）再核一次，两遍之差就是那次回归的影响面。
func probeAllRows(es *api.EngineSource, fixed bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	if err := es.Start(ctx); err != nil {
		log.Fatalf("全表核实：启动取数失败：%v", err)
	}
	defer es.Stop()
	roundOf := func() uint64 {
		switch r := es.Status()["round"].(type) {
		case uint64:
			return r
		case int:
			return uint64(r)
		case float64:
			return uint64(r)
		}
		return 0
	}
	for i := 0; i < 600 && roundOf() == 0; i++ { // 第一轮实测 ~25s；站点慢时给到 5 分钟
		time.Sleep(500 * time.Millisecond)
	}
	es.SetMode("off") // 核实期间别再推新行，免得数到一半表变了
	st := es.Status()
	rows := es.Rows()
	tag := "界面口径 present.RowMarket"
	if !fixed {
		tag = "出事那版口径（市场一律当深市 0）"
	}
	fmt.Printf("全表核实：%d 行 · 市场口径=%s · 站点=%v 日期=%v 轮次=%v\n",
		len(rows), tag, st["site"], st["date"], st["round"])

	var minOK, dayOK, n int
	byMkt := map[int][2]int{} // 市场 → {行数, 分时有数行数}
	var minBad, dayBad []string
	for _, r := range rows {
		code := present.Str(r["code"])
		if code == "" {
			continue
		}
		n++
		mkt := present.RowMarket(r)
		if !fixed {
			mkt = 0
		}
		mr := es.ChartMinute(mkt, code, 0)
		pts, _ := mr["points"].([]map[string]any)
		dr := es.ChartDay(mkt, code, 45)
		bars, _ := dr["bars"].([]map[string]any)
		cell := byMkt[mkt]
		cell[0]++
		if len(pts) > 0 {
			minOK++
			cell[1]++
		} else {
			minBad = append(minBad, fmt.Sprintf("%d:%s %s（画的天=%v err=%v）", mkt, code, present.Str(r["name"]), mr["date"], mr["err"]))
		}
		if len(bars) > 0 {
			dayOK++
		} else {
			dayBad = append(dayBad, fmt.Sprintf("%d:%s %s（err=%v）", mkt, code, present.Str(r["name"]), dr["err"]))
		}
		byMkt[mkt] = cell
		mark := "OK"
		if len(pts) == 0 || len(bars) == 0 {
			mark = "**缺**"
		}
		fmt.Printf("%s m=%d %-8s %-10s 分时 %3d 点（天=%v 源=%v） 日K %2d 根\n",
			mark, mkt, code, present.Str(r["name"]), len(pts), mr["date"], mr["src"], len(bars))
	}
	mktName := map[int]string{0: "深", 1: "沪", 2: "北"}
	fmt.Printf("合计 %d 行：分时有数据 %d、空 %d ｜ 日K 有数据 %d、空 %d\n", n, minOK, n-minOK, dayOK, n-dayOK)
	for _, m := range []int{0, 1, 2} {
		if c, ok := byMkt[m]; ok {
			fmt.Printf("  %s市(m=%d)：%d 行，分时有数据 %d\n", mktName[m], m, c[0], c[1])
		}
	}
	if len(minBad) > 0 {
		fmt.Printf("分时读不到的行（%d）：\n", len(minBad))
		for _, s := range minBad {
			fmt.Println("  " + s)
		}
	}
	if len(dayBad) > 0 {
		fmt.Printf("日K 读不到的行（%d）：\n", len(dayBad))
		for _, s := range dayBad {
			fmt.Println("  " + s)
		}
	}
}

// probeBlockMinute 板块指数分时（概念/风格 880xxx、行业 881xxx，走 trend.BlockMinute）：
// 把 code/点数/prev/来源打出来。
// spec = [kind:]板块名[:date]，kind ∈ concept|style|industry，不写按 concept（与改名前一致）。
// 「某板块的分时或昨收取不到」用这条（2026-11-28 现场：储能 880730；
// 2026-12-02 加了行业档，例 `b:industry:稀土` 核 881083）。
func probeBlockMinute(es *api.EngineSource, spec string) {
	parts := strings.Split(spec, ":")
	kind := ""
	if len(parts) >= 2 {
		switch strings.TrimSpace(parts[0]) {
		case api.KindConcept, api.KindStyle, api.KindIndustry:
			kind = strings.TrimSpace(parts[0])
			parts = parts[1:]
		}
	}
	name := strings.TrimSpace(parts[0])
	date := 0
	if len(parts) >= 2 {
		date, _ = strconv.Atoi(strings.TrimSpace(parts[1]))
	}
	if kind == "" {
		kind = api.KindConcept // 与界面/后端的默认一致：不写就是概念档
	}
	res := es.BlockMinute(name, date, kind)
	if res == nil {
		fmt.Printf("板块分时 %s（kind=%s）：取不到（BlockMinute 返回空：这一档没有对应指数码 / 站点不给分时 / 非交易日）date=%d\n", name, kind, date)
		return
	}
	pts, _ := res["points"].([]trend.MinutePoint)
	// `prev` 是 **\*float64**（`trend.go`，可为 nil）：直接 `%v` 打出来是 `0xc000...`，
	// 读证据的人会以为昨收取丢了（界面那侧有 `numVal` 兜这一层，见 chart_paint.go:169）。
	prev := "-"
	if p, ok := res["prev"].(*float64); ok && p != nil {
		prev = strconv.FormatFloat(*p, 'f', 2, 64)
	}
	fmt.Printf("板块分时 %s（kind=%s）：code=%v date=%v 点数=%d prev=%s prev_src=%q live=%v\n",
		name, kind, res["code"], res["date"], len(pts), prev, res["prev_src"], res["live"])
	fmt.Printf("   label=%v\n", res["label"])
	if len(pts) > 0 {
		fmt.Printf("   首=%v 末=%v\n", pts[0], pts[len(pts)-1])
		if s, err := json.Marshal(res["stats"]); err == nil {
			fmt.Printf("   stats=%s\n", string(s))
		}
	}
}

// probeKline 核日K：`market:code[:根数]`，走 `ChartDay`（界面右侧那张日K 的同一入口）。
// 88xxxx（板块指数）与个股都从这一条进，区别只在 ChartDay 里面那两处解包。
func probeKline(es *api.EngineSource, spec string) {
	parts := strings.Split(strings.TrimSpace(spec), ":")
	if len(parts) < 2 {
		fmt.Printf("跳过 %q：格式应为 market:code[:根数]\n", spec)
		return
	}
	mkt, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
	code := strings.TrimSpace(parts[1])
	bars := 0
	if len(parts) >= 3 {
		bars, _ = strconv.Atoi(strings.TrimSpace(parts[2]))
	}
	res := es.ChartDay(mkt, code, bars)
	bs, _ := res["bars"].([]map[string]any)
	fmt.Printf("日K %d:%s 请求根数=%d 拿到=%d err=%v\n", mkt, code, bars, len(bs), res["err"])
	if len(bs) == 0 {
		return
	}
	fmt.Printf("   首=%v 末=%v\n", bs[0], bs[len(bs)-1])
}

// probePromo 把「晋级率」这条链逐环打印（昨日涨停池取不到时唯一的现场证据）。
// 为什么要逐环：分母来自「全市场 5,500+ 只 × 0x052d 日线」现扫（engine/bars.go:505，串行、
// 墙钟到点标 partial 然后整份丢掉），日历、上一交易日、代码表、扫描任何一环空掉，
// 界面都只是同一句「取不到上一交易日涨停池」——现场分不出断在哪。
func probePromo(es *api.EngineSource) {
	res := es.PromoProbe()
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		fmt.Printf("晋级率核实：序列化失败 %v（原样 %#v）\n", err, res)
		return
	}
	fmt.Printf("---- 晋级率这条链（同步扫全市场，可能要几分钟）----\n%s\n", string(b))
}

// probeTrendKline 核「板块走势」页右侧那张日K 与选中的板块通不通：
// 概念的指数代码在**行上的哪个键**、拿它去 ChartDay 能不能取到根数。
//
// 2026-12-01 的现场：界面读的是 `row["index"]`，而走势行的指数代码在契约里叫 `code`
// （present.TrendColumns 那 13 列：Key "code" / Title 指数；行上根本没有 `index` 这个键）
// ⇒ 每一行都算出空代码 ⇒ 日K 一次都没请求 ⇒ 界面写「没有日K」。所以这里两版都打出来。
func probeTrendKline(es *api.EngineSource, n int) {
	if es.App == nil {
		fmt.Println("板块日K 核实：App 没接上（--probe-minute 这条需要引擎+App）")
		return
	}
	list := es.App.BlockTrend(100, "auto", true)
	if n > len(list) {
		n = len(list)
	}
	fmt.Printf("---- 板块走势 %d 行，核前 %d 行的日K ----\n", len(list), n)
	missKey, zeroBars := 0, 0
	for i, r := range list {
		if i >= n {
			break
		}
		name, src := present.Str(r["name"]), present.Str(r["src"])
		if present.Str(r["index"]) == "" {
			missKey++ // 出过事那版读的就是这个键（行上根本没有它）
		}
		if name == "" {
			continue
		}
		code := present.Str(r["code"])
		if code == "" {
			fmt.Printf("  %-14s 来源=%-6s 指数代码=（行上没有 code）→ 这行本来就没有日K\n", name, src)
			continue
		}
		mkt := present.MarketOf(code)
		res := es.ChartDay(mkt, code, 100)
		bs, _ := res["bars"].([]map[string]any)
		if len(bs) == 0 {
			zeroBars++
		}
		first, last := "-", "-"
		if len(bs) > 0 {
			first, last = present.Str(bs[0]["d"]), present.Str(bs[len(bs)-1]["d"])
		}
		fmt.Printf("  %-14s 来源=%-6s 指数=%s(m=%d) 日K=%d 根 %s..%s err=%v\n",
			name, src, code, mkt, len(bs), first, last, res["err"])
	}
	fmt.Printf("  小结：旧键 index 全空 %d/%d 行（那就是界面不联通的原因）；取到 0 根 %d 行\n",
		missKey, n, zeroBars)
}

// ptsBrief 把 [from,to) 这段点压成一行短文本（打印用）。
func ptsBrief(pts []map[string]any, from, to int) string {
	if from < 0 {
		from = 0
	}
	if to > len(pts) {
		to = len(pts)
	}
	var b strings.Builder
	for i := from; i < to; i++ {
		p := pts[i]
		tf, _ := p["t"].(string)
		pf, _ := asFloatAny(p["p"])
		vf, _ := asFloatAny(p["v"])
		if i > from {
			b.WriteString("  ")
		}
		fmt.Fprintf(&b, "%s/%.2f/%.0f", tf, pf, vf)
	}
	return b.String()
}

func runOnce(app *api.App, src api.Source, csvPath, dump, panels, view string) {
	_ = app
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	if err := src.Start(ctx); err != nil {
		log.Fatalf("启动失败：%v", err)
	}
	defer src.Stop()
	for i := 0; i < 240; i++ {
		st := src.Status()
		if r, ok := st["round"].(uint64); ok && r >= 1 {
			break
		}
		if r, ok := st["round"].(int); ok && r >= 1 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	// 当日候选扫描没取全（2026-12-02 盘后实测：第一拍撞上半死的会话，5,585 只一只都没回，
	// 表里只剩 8 行）⇒ 别急着 dump：轮末已经换过会话，再等一轮把全市场五档重来一遍。
	// 不等就会把「站点抽风」误读成「今天只有 8 只涨停」。
	if st := src.Status(); st["cand_ok"] == false {
		fmt.Printf("--once：当日候选扫描没取全（rows=%v）⇒ 再等一轮重试（最多 3 分钟）\n", st["rows"])
		for i := 0; i < 360; i++ {
			time.Sleep(500 * time.Millisecond)
			if st2 := src.Status(); st2["cand_ok"] != false {
				fmt.Printf("--once：这一轮取到了（rows=%v）\n", st2["rows"])
				break
			}
		}
	}
	src.SetMode("off")
	rows := src.Rows()
	st := src.Status()
	keys := make([]string, 0, len(st))
	for k := range st {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Printf("status: ")
	for _, k := range keys {
		fmt.Printf("%s=%v ", k, st[k])
	}
	fmt.Println()
	fmt.Printf("站点=%v 模式=%v 行数=%d 扫描=%vms 日期=%v\n",
		st["site"], st["mode"], len(rows), st["scan_ms"], st["date"])
	hdr := []string{"code", "name", "status", "first_seal", "last_seal", "open_times", "board_type",
		"lianban", "price", "chg_pct", "seal_amount", "style_blocks", "concept_blocks", "first_seal_src"}
	fmt.Println(joinRow(hdr))
	for _, r := range rows {
		cols := make([]string, 0, len(hdr))
		for _, k := range hdr {
			cols = append(cols, cell(r[k]))
		}
		fmt.Println(joinRow(cols))
	}
	if csvPath != "" {
		// 真 CSV（逗号 + 引号转义 + BOM），列序 = engine.FIELDS（与 Python FIELDS 一字不差）
		cols := engine.FIELDS
		buf := &bytes.Buffer{}
		buf.Write([]byte{0xEF, 0xBB, 0xBF}) // utf-8-sig，和 Python csv 写出口一致，Excel 直接可读
		w := csv.NewWriter(buf)
		_ = w.Write(cols)
		for _, r := range rows {
			line := make([]string, 0, len(cols))
			for _, k := range cols {
				line = append(line, csvCell(r[k]))
			}
			_ = w.Write(line)
		}
		w.Flush()
		if err := os.WriteFile(csvPath, buf.Bytes(), 0o644); err != nil {
			log.Printf("写 CSV 失败：%v", err)
		} else {
			fmt.Printf("已写 CSV：%s（%d 行 × %d 列）\n", csvPath, len(rows), len(cols))
		}
	}
	if dump != "" {
		b, err := json.MarshalIndent(map[string]any{"status": st, "rows": rows}, "", " ")
		if err != nil {
			log.Printf("序列化失败：%v", err)
			return
		}
		if err := os.WriteFile(dump, b, 0o644); err != nil {
			log.Printf("写 dump 失败：%v", err)
		} else {
			fmt.Println("已写 rows dump:", dump)
		}
	}
	if panels != "" {
		// 三个页签的后端数据落盘：口径必须与 Python 一致，这里只调绑定方法（见 internal/api/panels_dump.go）。
		if err := api.DumpPanels(app, panels, 100, "auto", true); err != nil {
			log.Printf("写 --dump-panels 失败：%v", err)
			fmt.Println("PANELS DUMP FAILED:", err)
		} else {
			fmt.Println("已写 panels dump:", panels)
		}
	}
	if view != "" {
		// 显示口径落盘（internal/present）：周期 20 日 / 板块日K 100 日，与界面上的默认勾选一致。
		// 换 UI 前后各跑一次，diff 这两个 JSON 就知道「界面显示成什么样」变没变。
		if err := api.DumpView(app, view, 20, 100, "auto", true); err != nil {
			log.Printf("写 --dump-view 失败：%v", err)
			fmt.Println("VIEW DUMP FAILED:", err)
		} else {
			fmt.Println("已写 view dump:", view)
		}
	}
}

func joinRow(cols []string) string {
	out := ""
	for i, c := range cols {
		if i > 0 {
			out += "\t"
		}
		out += c
	}
	return out
}

func cell(v any) string {
	switch x := v.(type) {
	case nil:
		return "-"
	case float64:
		return trimFloat(x)
	case string:
		if x == "" {
			return "-"
		}
		return x
	}
	return fmt.Sprint(v)
}

func csvCell(v any) string {
	if v == nil {
		return "" // 与 Python csv 出口一致：空值就是空串，别写成 '-'
	}
	return fmt.Sprint(v)
}

func trimFloat(x float64) string {
	return fmt.Sprintf("%.2f", x)
}
