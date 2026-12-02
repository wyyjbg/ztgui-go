package api

// cand_sweep_test.go —— 2026-12-02 现场：「更新之后涨停列表里股票数那么少」。
//
// 先说结论：**不是这次板块三类化引起的**，也不是"收盘后启动"本身。同一个时点把新旧两个 exe
// 各跑一遍（`--once`），两边一模一样：
//
//	候选扫描不完整：write tcp …:7709: wsasend: An established connectio（已取 0 只）
//	候选刷新：8 只（全市场 0 只，min_chg=5.0%，进刷新前已跟踪 320）
//	本轮失败：7709 连接失效 → 取数通道：轻连成功
//	候选闸门：8/8 只进状态机
//
// 真正咬人的是节奏层两件事叠在一起：
//   ① 盘后冷启动一整天**只有这一拍**全市场五档，而它撞上一条已经死掉的会话 ⇒ 一只都没回；
//   ② 旧代码不管这一拍取到多少都把 `candTS` 写上当下 ⇒ `roundSettled` 从此为真 ⇒
//      盘后再不重扫 ⇒ 涨停表整晚停在 8 行（status 还写着 settled=true，看着像"今天就这样"）。
//
// 修法：`candTS` 只在**扫成**时写（覆盖率下限见 candSweepMinPct），扫败只记 `candTry`；
// 当天还没扫成时重试间隔压到 `candRetryGap`（盘后那个 10 分钟是给"已经扫成过一次"省白读用的）。
// 钉四件事：
//   ① 覆盖率判定本身（全回/缺几只/刚好下限/下限以下/一只没回/代码表空）；
//   ② 扫败那一拍不把当天算成已扫过，并且日志把"表是残缺的、下一轮重试"说清楚；
//   ③ 没扫成时 90 秒后就会重试（不压的话要等 10 分钟）；扫成之后立刻回到"已定盘不再白扫"；
//   ④ 半截回包（会话被掐一半）也不算扫成 —— 否则半张表会被冻成"定盘结果"；
//   ⑤ 0 回包当轮换一条会话重来一遍（不等下一轮），换不来时不去第二遍全市场；
//   ⑥ 换会话也失败 ⇒ 仍然不把当天算成已扫过（下一轮继续试）。

import (
	"errors"
	"testing"
	"time"

	"dingpan/internal/engine"
)

// ① 覆盖率下限：正常态算扫成，断线与半截回包都不算。
func TestCandSweepOKThreshold(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  int
		want int
		err  string
		ok   bool
	}{
		{name: "全回", got: 5585, want: 5585, ok: true},
		{name: "常年取不到价的几只", got: 5580, want: 5585, err: "tdx: 部分批次无回包", ok: true},
		{name: "刚好在下限上", got: 5027, want: 5585, ok: true},
		{name: "比下限差一只", got: 5026, want: 5585, ok: false},
		{name: "会话死了，一只没回（2026-12-02 现场）", got: 0, want: 5585, err: "tdx: 会话已死", ok: false},
		{name: "代码表还是空的（没装载好）", got: 0, want: 0, ok: false},
	} {
		meta := engine.TdxQuoteMeta{Got: tc.got, Err: tc.err}
		if got := candSweepOK(meta, tc.want); got != tc.ok {
			t.Errorf("%s：candSweepOK(%d/%d, err=%q) = %v，要 %v", tc.name, tc.got, tc.want, tc.err, got, tc.ok)
		}
	}
}

// ② 扫败不把当天算成已扫过：candTS 不写、不判定盘、日志自证、candTry 要记（重试得有依据）。
func TestFailedCandSweepDoesNotSettleTheDay(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, src, logs := newSettledFixture(t, todayAt(15, 20), 4, []int{today - 2, today - 1, today})
	src.broken = true
	// 全离线：这里测的是"扫败这一拍不能把当天算成已扫过"，换会话那一步单独测（⑤⑥）。
	s.healNow = func() error { return errors.New("测试里不换真会话") }
	if err := s.doRound("full"); err == nil {
		t.Logf("注：这一轮居然没报错（会话是死的），不影响下面的断言")
	}
	if !s.candTS.IsZero() {
		t.Errorf("扫败还是把 candTS 写上了（%v）：于是 roundSettled 为真，盘后再不会有第二拍 ⇒ 表整晚残缺", s.candTS)
	}
	if s.settledNow() {
		t.Errorf("一份行情都没取到却判成「当日已定盘」：这正是 2026-12-02 那个 8 行的形状")
	}
	if s.daySwept() {
		t.Errorf("daySwept()=true，但这一拍 Got=0（status.cand_ok 会撒谎）")
	}
	if s.candTry.IsZero() {
		t.Errorf("candTry 没记下来：重试节奏无从依据，会变成每轮猛扫 5,585 只")
	}
	if n := countLog(*logs, "不把今天算成已扫过"); n != 1 {
		t.Errorf("扫败时那句自证应当正好一行（说清表残缺+会重试），实得 %d 行", n)
	}
}

// ③ 没扫成时按 candRetryGap 重试；扫成之后立刻回到「已定盘 ⇒ 不再白扫」（§1.3-1 那笔省下来的不能还回去）。
func TestCandRetryGapCappedUntilDaySwept(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, src, logs := newSettledFixture(t, todayAt(15, 20), 4, []int{today - 2, today - 1, today})
	// 生产里这是 applyPace 写进 s.candEvery 的盘后值（10 分钟）。
	s.mu.Lock()
	s.candEvery = 10 * time.Minute
	s.mu.Unlock()

	src.broken = true
	// 这一条测的是"下一轮重试的节奏"，所以当场换会话那一步故意让它失败（不然就走到 ⑤ 那条路了）。
	s.healNow = func() error { return errors.New("测试里不换真会话") }
	_ = s.doRound("full") // 第一拍：会话是死的
	if n := countLog(*logs, "候选刷新："); n != 1 {
		t.Fatalf("第一拍该扫一次（哪怕失败），「候选刷新：」日志 %d 行", n)
	}

	// 过了 90 秒：按 10 分钟不该重扫，按 candRetryGap（60 秒）就该重扫。
	s.candTry = time.Now().Add(-90 * time.Second)
	src.broken = false
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第二拍失败：%v", err)
	}
	if n := countLog(*logs, "候选刷新："); n != 2 {
		t.Errorf("90 秒后没重试候选扫描（「候选刷新：」只有 %d 行）：当天还空着却按盘后 10 分钟等，"+
			"用户看到的就是「启动之后一直没几只」", n)
	}
	if s.candTS.IsZero() {
		t.Error("第二拍打到了全市场却没写 candTS（那等于永远在重试）")
	}
	if !s.settledNow() {
		t.Error("扫成之后应进入已定盘：盘后不该再每 60 秒重扫一遍 5,585 只")
	}
	before := src.nBatch()
	if err := s.doRound("full"); err != nil {
		t.Fatalf("第三拍失败：%v", err)
	}
	if got := src.nBatch() - before; got != 0 {
		t.Errorf("扫成之后的第三拍又发了 %d 批站点五档（要 0）", got)
	}
}

// ④ 半截回包（会话被掐一半，只回了几只）不算扫成：否则半张表会被冻成"定盘结果"。
func TestPartialCandSweepIsNotCountedAsSwept(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, src, logs := newSettledFixture(t, todayAt(15, 20), 8, []int{today - 2, today - 1, today})
	src.dropN = 2 // 每批 8 只只回前 2 只 ⇒ 覆盖率 25%，远低于 90%
	if err := s.doRound("full"); err != nil {
		t.Logf("注：这一轮报了 %v（半截回包也可能被引擎判成失败），不影响断言", err)
	}
	if !s.candTS.IsZero() {
		t.Errorf("只回了 2/8 就把当天算成已扫过：candTS=%v", s.candTS)
	}
	if n := countLog(*logs, "不把今天算成已扫过"); n != 1 {
		t.Errorf("部分覆盖时缺那句自证，得 %d 行", n)
	}
}

// ⑤ **当场**换一条会话重来一遍，而不是"这轮放弃、下一轮再说"。
// 现场：盘后一轮 60 秒，而 0 回包的成因就是主会话被站点掐了（boot 之后它闲置了 4 分钟做
// 全市场池扫描）—— 换一条 <1.5 秒，等下一轮白丢一分钟，而且盘后启动往往只有几分钟可活。
func TestZeroQuoteSweepHealsAndRetriesInsideTheRound(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, src, logs := newSettledFixture(t, todayAt(15, 20), 4, []int{today - 2, today - 1, today})
	src.broken = true // 第一拍：这条会话是死的
	heals := 0
	s.healNow = func() error {
		heals++
		src.broken = false // 换过会话之后站点又开始回包
		return nil
	}
	if err := s.doRound("full"); err != nil {
		t.Logf("注：这一轮末尾仍报了 %v，不影响断言", err)
	}
	if heals != 1 {
		t.Errorf("0 回包时换会话 %d 次，要正好 1 次（多换=风暴，不换=白等下一轮）", heals)
	}
	if n := countLog(*logs, "已换一条会话，重试一遍全市场"); n != 1 {
		t.Errorf("缺那句「换会话重试」自证（现场要靠它分清是站点不给数据还是会话死了），得 %d 行", n)
	}
	if s.candTS.IsZero() {
		t.Error("换会话之后拿到了全市场却没算扫成：那会一直重试下去")
	}
	if !s.settledNow() {
		t.Error("扫成之后应进入已定盘（盘后不再每 60 秒重扫全市场）")
	}
}

// ⑥ 换会话也换不来 ⇒ 仍然不把当天算成已扫过（下一轮继续试），并且日志说清卡在哪。
func TestZeroQuoteSweepWhenHealAlsoFails(t *testing.T) {
	today := dayIntOf(todayAt(0, 0))
	s, src, logs := newSettledFixture(t, todayAt(15, 20), 4, []int{today - 2, today - 1, today})
	src.broken = true
	s.healNow = func() error { return errors.New("没有可用的 7709 站点") }
	if err := s.doRound("full"); err == nil {
		t.Log("注：会话全死却仍返回 nil（引擎那侧可能判成不完整而不是失败），不影响断言")
	}
	if !s.candTS.IsZero() {
		t.Error("换会话失败仍把当天算成已扫过：于是盘后再也不会重试")
	}
	if n := countLog(*logs, "换会话重试失败"); n != 1 {
		t.Errorf("缺那句「换会话重试失败」，得 %d 行", n)
	}
	if n := countLog(*logs, "候选扫描重试仍不完整"); n != 0 {
		t.Errorf("换会话都没成，却还去打第二遍全市场（%d 行）：那是在死站点上排队", n)
	}
}
