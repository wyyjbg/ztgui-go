package engine

// minute_board_test.go —— 「开板」这一列在**盘中**到底怎么来的（2026-12-01 用户报数字有误）。
//
// 现场事实（探针 goapp/debug/tickprobe，14:56~14:57，站点 116.128.203.70:7709）：
//
//	逐笔 0x0fb5 · 当天：603306 / 002281 / 002668 / 600758 / 002943 全部 **0 笔**（err=nil，20~30ms 回包）
//	逐笔 0x0fb5 · 昨日：同样五只 1,823 / 3,842 / 3,190 / 2,374 / 4,149 笔
//	分时 0x0fb4 · 当天：237~238 个点，正常
//
// 也就是说 ApplyPrecise 的逐笔支盘中**一行都填不上**，`tick_opens` 就停在 Blank 的 0。
// 而界面上同一行的首封/末封是当日分时推出来的（002281：首封 09:34、末封 14:41）——
// 那已经说明它开过板又回封过，同一份分时里数得出 4 次「封住→掉下来」。
// 于是这里钉四件事：
//   ① 逐笔没给东西时，开板次数由当日分时补上（下面那份序列就是按 002281 的形状造的：4 次）；
//   ② 段文本必须是 'HH:MM-HH:MM'，`SealedIntervals` 认得（写成 HH:MM:SS 会被丢掉、退回首封→15:00 那条近似）；
//   ③ 分时和逐笔都没有 → 标 unknownOpens（界面印 `-`），**不许**留 0 装成"一次没开板"；
//   ④ 逐笔一到（收盘后），秒级那份取代分时的，来源写 'tick'；并且这条不能每轮打站点。

import (
	"testing"

	"dingpan/internal/tdx"
)

// boardSeries 按"封/开"分钟段造一条当日分时（limit=11.00）。
// 段式与现场 002281 一致：五段、四间，另有开板未回封的补一次在别处测。
func boardSeries(spec [][2]string, atLimit map[string]bool) []tdx.MinutePoint {
	var pts []tdx.MinutePoint
	for _, rng := range spec {
		a, b := hmMin(rng[0]), hmMin(rng[1])
		for v := a; v <= b; v++ {
			hh, mm := v/60, v%60
			label := itoa2(hh) + ":" + itoa2(mm)
			p := 10.90
			if atLimit[label] {
				p = 11.00
			}
			pts = append(pts, tdx.MinutePoint{Time: label, Price: p, Vol: 100})
		}
	}
	return pts
}

// sealedMinutes 把几段区间标成"站在涨停价上"。
func sealedMinutes(runs ...[2]string) map[string]bool {
	at := map[string]bool{}
	for _, rng := range runs {
		for v := hmMin(rng[0]); v <= hmMin(rng[1]); v++ {
			at[itoa2(v/60)+":"+itoa2(v%60)] = true
		}
	}
	return at
}

func minuteBoardRow() *Row {
	return &Row{
		Code: "002281", Name: "光迅科技", Market: "SZ", Mkt: 0, Status: "sealed",
		Price: 11.00, LimitUp: 11.00, PrevClose: 10.00, OpenPrice: 10.30,
		FirstTouch: "09:40:00", FirstSeal: "09:40:00", LastSeal: "14:56:00",
		TickFirstTouch: "-", TickFirstSeal: "-", TickOpens: 0,
		SealMinutes: 0, SealSegments: "-", OpenTimesSrc: "-",
	}
}

// ① + ②：逐笔 0 笔（夹具默认就是 0 笔）⇒ 开板 4、封板 110 分钟、五段；段文本还得能被 SealedIntervals 读回去。
func TestMinuteBoardFillsOpensWhenTicksEmpty(t *testing.T) {
	src := newFakeSrc()
	src.mins["002281"] = boardSeries(
		[][2]string{{"09:30", "11:30"}, {"13:00", "14:56"}},
		sealedMinutes(
			[2]string{"09:40", "09:51"}, // 第一段 12 分钟
			[2]string{"09:59", "11:30"}, // 第二段 92 分钟
			[2]string{"13:07", "13:42"}, // 第三段 36 分钟
			[2]string{"14:23", "14:37"}, // 第四段 15 分钟
			[2]string{"14:41", "14:56"}, // 第五段 16 分钟
		))
	m := newTestEngine(t, "20261113") // 夹具钟固定 2026-11-13 15:30（盘后）
	m.Src = src
	m.Opts.Precise = true // 默认关着（CLI 的 --precise 才打开），这一支必须开着才测得到

	r := minuteBoardRow()
	m.ApplyPrecise([]*Row{r})

	if r.TickOpens != 4 {
		t.Errorf("开板次数=%d，要 4（五段之间四次；现场同一份分时数出来就是 4）；段=%q", r.TickOpens, r.SealSegments)
	}
	if r.OpensSrc != "minute" {
		t.Errorf("来源应标成 minute（不假装是逐笔），得 %q", r.OpensSrc)
	}
	// 借 41 列里的 `open_times_src` 是错的：那一段归 poll 状态机（monitor.go:519-534 每次数到
	// 一次开板就写 'poll'），借过来会给分时数出来的数字挂个假标签。这条钉住"不碰它"。
	if r.OpenTimesSrc != "-" {
		t.Errorf("分时兜底不该改写 poll 那一段的 open_times_src（它是状态机的字段），得 %q", r.OpenTimesSrc)
	}
	if want := "09:40-09:51 09:59-11:30 13:07-13:42 14:23-14:37 14:41-14:56"; r.SealSegments != want {
		t.Errorf("段文本不对：\n得  %s\n应为 %s", r.SealSegments, want)
	}
	if want := 12 + 92 + 36 + 15 + 16; r.SealMinutes != want {
		t.Errorf("封板分钟=%d，要 %d（五段各自含头尾）", r.SealMinutes, want)
	}
	if r.TickFirstSeal != "-" {
		t.Errorf("逐笔首封那一列不该被分时填上：%q（它顾名思义只吃逐笔）", r.TickFirstSeal)
	}
	// ② 段文本必须喂得进曲线的区间口径：五段都在，不该退回首封→15:00 那条近似。
	ivs := m.SealedIntervals(r)
	if len(ivs) != 5 {
		t.Fatalf("SealedIntervals 读到 %d 段（要 5 段）：%+v ⇒ 段文本格式漂了", len(ivs), ivs)
	}
	if ivs[4].A != "14:41" || ivs[4].B != "14:56" {
		t.Errorf("最后一段应是 14:41-14:56，得 %v-%v", ivs[4].A, ivs[4].B)
	}
	// 现场那条自相矛盾：首封≠末封 就说不了"开过板"之外的事——末封与开板必须互相圆得上。
	if got := m.lastSealOf(r); got != "14:41:00" {
		t.Errorf("末封应=最后一次回封 14:41:00，得 %q", got)
	}
	if r.FirstSeal == r.LastSeal && r.TickOpens > 0 {
		t.Errorf("开过板却首末封相同：口径打架（首封=%s 末封=%s 开板=%d）", r.FirstSeal, r.LastSeal, r.TickOpens)
	}
}

// ③ 分时也没有（站点抽风/停牌）→ unknownOpens，界面印 `-`，不能留 0 装成"一次没开板"。
func TestMinuteBoardUnknownWhenNothingArrives(t *testing.T) {
	src := newFakeSrc()               // 没有 mins、没有 ticks = 两样都拿不到
	m := newTestEngine(t, "20261113") // 夹具钟固定 2026-11-13 15:30（盘后）
	m.Src = src
	m.Opts.Precise = true // 默认关着（CLI 的 --precise 才打开），这一支必须开着才测得到

	r := minuteBoardRow()
	m.ApplyPrecise([]*Row{r})

	if r.TickOpens != unknownOpens {
		t.Errorf("什么都没拿到时 tick_opens=%d，要 %d（unknownOpens）", r.TickOpens, unknownOpens)
	}
	if r.TickOpens == 0 {
		t.Error("留 0 就是谎：0 的读法是「数过了，一次没开板」")
	}
}

// 炸板没回封（fall）：只有一段，段尾在 14:56 之前 ⇒ 至少要算一次开板（与逐笔那支同一条规则）。
func TestMinuteBoardFallCountsOneOpen(t *testing.T) {
	src := newFakeSrc()
	src.mins["002281"] = boardSeries(
		[][2]string{{"09:30", "14:56"}},
		sealedMinutes([2]string{"10:00", "10:20"}))
	m := newTestEngine(t, "20261113") // 夹具钟固定 2026-11-13 15:30（盘后）
	m.Src = src
	m.Opts.Precise = true // 默认关着（CLI 的 --precise 才打开），这一支必须开着才测得到

	r := minuteBoardRow()
	r.Status = "fall"
	r.Price = 10.90
	r.LastSeal = "-"
	m.ApplyPrecise([]*Row{r})

	if r.TickOpens != 1 {
		t.Errorf("封过一段又开板没回封：开板应为 1，得 %d（段=%q）", r.TickOpens, r.SealSegments)
	}
}

// 一字板：全天站在涨停价上 ⇒ 开板 0（**真 0**，与 unknownOpens 的"没数过"是两回事）。
func TestMinuteBoardOneBoardIsRealZero(t *testing.T) {
	src := newFakeSrc()
	src.mins["002281"] = boardSeries(
		[][2]string{{"09:30", "14:56"}},
		sealedMinutes([2]string{"09:30", "14:56"}))
	m := newTestEngine(t, "20261113") // 夹具钟固定 2026-11-13 15:30（盘后）
	m.Src = src
	m.Opts.Precise = true // 默认关着（CLI 的 --precise 才打开），这一支必须开着才测得到

	r := minuteBoardRow()
	r.FirstSeal, r.FirstTouch = "09:25:00", "09:25:00"
	r.OpenPrice = 11.00
	m.ApplyPrecise([]*Row{r})

	if r.TickOpens != 0 {
		t.Errorf("一字板开板应为 0，得 %d", r.TickOpens)
	}
	if r.OpensSrc != "minute" {
		t.Errorf("这个 0 是**数出来的**，来源要写 minute（得 %q）", r.OpensSrc)
	}
	if r.TickOpens == unknownOpens {
		t.Error("别把「数过、没开板」标成没数过")
	}
}

// ④ 收盘后逐笔一到：秒级那份取代分时的，来源写 tick。
func TestTickResultWinsOverMinuteBoard(t *testing.T) {
	src := newFakeSrc()
	src.mins["002281"] = boardSeries(
		[][2]string{{"09:30", "14:56"}},
		sealedMinutes([2]string{"09:40", "09:51"}, [2]string{"14:41", "14:56"}))
	// 逐笔：三段（比分时多看见一次分钟内的开板）
	src.ticks["002281"] = []tdx.Tick{
		{Time: "09:40", Price: 11.00, Vol: 100}, {Time: "09:50", Price: 11.00, Vol: 100},
		{Time: "09:52", Price: 10.90, Vol: 100}, {Time: "09:53", Price: 10.90, Vol: 100},
		{Time: "09:54", Price: 10.90, Vol: 100}, {Time: "09:55", Price: 10.90, Vol: 100},
		{Time: "10:10", Price: 11.00, Vol: 100}, {Time: "10:20", Price: 11.00, Vol: 100},
		{Time: "10:30", Price: 10.90, Vol: 100}, {Time: "10:31", Price: 10.90, Vol: 100},
		{Time: "10:32", Price: 10.90, Vol: 100}, {Time: "10:33", Price: 10.90, Vol: 100},
		{Time: "14:41", Price: 11.00, Vol: 100}, {Time: "14:56", Price: 11.00, Vol: 100},
	}
	m := newTestEngine(t, "20261113") // 夹具钟固定 2026-11-13 15:30（盘后）
	m.Src = src
	m.Opts.Precise = true // 默认关着（CLI 的 --precise 才打开），这一支必须开着才测得到

	r := minuteBoardRow()
	m.ApplyPrecise([]*Row{r})

	if r.TickOpens != 2 {
		t.Errorf("逐笔一到就该按逐笔数（三段=两次开板），得 %d（段=%q）", r.TickOpens, r.SealSegments)
	}
	if r.OpensSrc != "tick" {
		t.Errorf("来源要写 tick，得 %q", r.OpensSrc)
	}
}

// 全天没站上涨停价（首封/末封都是 `-`）：开板 0 是**数出来的**，不是"没数过"。
// 现场就有这形状：2026-12-01 15:03 的 CSV 里 603078 江化微（fall、首封 `-`）就该是 0，不是 `-`。
func TestMinuteBoardNeverSealedIsMeasuredZero(t *testing.T) {
	src := newFakeSrc()
	src.mins["603078"] = boardSeries([][2]string{{"09:30", "14:56"}}, nil) // 没有一段在涨停价上
	m := newTestEngine(t, "20261113")
	m.Src = src
	m.Opts.Precise = true

	r := minuteBoardRow()
	r.Code, r.Name = "603078", "江化微"
	r.Status, r.FirstSeal, r.FirstTouch, r.LastSeal = "fall", "-", "-", "-"
	m.ApplyPrecise([]*Row{r})

	if r.TickOpens != 0 {
		t.Errorf("全天没封过：开板应为 0（数出来的），得 %d", r.TickOpens)
	}
	if r.TickOpens == unknownOpens {
		t.Error("别把「没封过」标成「没数过」")
	}
	if r.OpensSrc != "minute" {
		t.Errorf("来源要写 minute（这个 0 有依据），得 %q", r.OpensSrc)
	}
	if r.SealSegments != "-" {
		t.Errorf("没段就不该凭空造段文本：%q", r.SealSegments)
	}
}

// 节流：同一只票连着两轮 ApplyPrecise，分时结论在 TTL 内不重算 ⇒ 不多打 0x0fb4。
// （末封那条本来就在打同一个缓存，这条兜底不该再加一轮请求。）
func TestMinuteBoardIsThrottled(t *testing.T) {
	src := newFakeSrc()
	src.mins["002281"] = boardSeries(
		[][2]string{{"09:30", "14:56"}},
		sealedMinutes([2]string{"09:40", "09:51"}, [2]string{"14:41", "14:56"}))
	m := newTestEngine(t, "20261113") // 夹具钟固定 2026-11-13 15:30（盘后）
	m.Src = src
	m.Opts.Precise = true // 默认关着（CLI 的 --precise 才打开），这一支必须开着才测得到

	r := minuteBoardRow()
	m.ApplyPrecise([]*Row{r})
	first := src.calls["minute"]
	if first == 0 {
		t.Fatal("第一轮就该打一次 0x0fb4")
	}
	for i := 0; i < 3; i++ {
		m.ApplyPrecise([]*Row{r})
	}
	if got := src.calls["minute"]; got != first {
		t.Errorf("四轮的 ApplyPrecise 打了 %d 次分时（第一轮 %d 次）：memo 没接上", got, first)
	}
	if r.TickOpens != 1 {
		t.Errorf("节流之后数字还该在，得 %d", r.TickOpens)
	}
}
