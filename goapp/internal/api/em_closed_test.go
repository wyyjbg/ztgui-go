package api

// 东财两路（涨幅榜 clist 与涨停池行业短名）在**当日已定盘**后仍按 90 秒 / 300 秒打，
// 2026-12-01 现场的账：全天 83 次尝试里 77 次失败（日志页近一半噪音），换来的列一个都没变
// （换手率/流通市值/东财行业自 15:05 起不再变，池短名就是当日名单）。
// 现在：已定盘且这一路从没失败过 ⇒ 放慢到 10 分钟；失败过 ⇒ 退回原节奏/退避（网络恢复要能补回来）。

import (
	"testing"
	"time"

	"dingpan/internal/engine"
)

type countingEM struct {
	calls int
	rows  []engine.EMQuote
	err   error
}

func (c *countingEM) EMCList(minChg float64, maxRows int) ([]engine.EMQuote, error) {
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	return c.rows, nil
}

// ① 判据本身（两路共用一条，散成两个 if 迟早分叉）。
func TestEMGapForJudgesClosedDay(t *testing.T) {
	base := emEverySec * time.Second
	if got := emGapFor(true, 0, base, 0); got != emClosedEverySec*time.Second {
		t.Errorf("已定盘 + 没失败过：间隔 %v，应当放慢到 %d 秒", got, emClosedEverySec)
	}
	if got := emGapFor(false, 0, base, 0); got != base {
		t.Errorf("盘中：%v，应当照旧 %v", got, base)
	}
	if got := emGapFor(true, 3, base, emBackoff(3)); got != emBackoff(3) {
		t.Errorf("失败过就不许因为「定盘」而不再去补：%v（应当按退避 %v）", got, emBackoff(3))
	}
	if got := emGapFor(false, 2, base, emBackoff(2)); got != emBackoff(2) {
		t.Errorf("退避比节奏长时要按退避：%v", got)
	}
	if got := emGapFor(true, 0, emPoolEverySec*time.Second, 0); got != emClosedEverySec*time.Second {
		t.Errorf("涨停池那一路同理：%v", got)
	}
}

// ② 「当日已定盘」这条线（现在至少四处要用：板块日K / 880003 / 88 指数日K / 东财定时）。
func TestCycleDayImmutableLine(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	cases := []struct {
		h, m   int
		date   string
		want   bool
		reason string
	}{
		{10, 30, "20261201", false, "盘中"},
		{15, 4, "20261201", false, "收盘竞价尾段（15:00 整点会把这一下漏掉）"},
		{15, 5, "20261201", true, "过 15:05：当日定盘"},
		{17, 30, "20261201", true, "盘后"},
		{8, 0, "20261201", true, "开盘前：当日根本没有涨停"},
		{10, 30, "20261130", true, "复盘日期"},
		{10, 30, "", false, "空日期只按时钟判（`effectiveDate()` 不会给空串）"},
	}
	for _, c := range cases {
		if got := cycleDayImmutableAt(at(c.h, c.m), c.date); got != c.want {
			t.Errorf("%02d:%02d date=%q ⇒ %v，要 %v（%s）", c.h, c.m, c.date, got, c.want, c.reason)
		}
	}
}

// ③ 接线：定盘日一次取完之后，紧接着的定时刷新不该再去打（盘中同一时刻差就要打）。
func TestEMRefreshSlowsAfterClose(t *testing.T) {
	// 假钟点的**日期**必须跟着 `Opts.Date` 走。2026-12-02 修：以前写死 `2026-12-01`，
	// 而 `Opts.Date` 取的是真实今天 ⇒ `cycleDayImmutableAt` 一看「date ≠ 今天」直接判**定盘**，
	// 盘中那一下就不打东财（calls=0≠1）—— 这条用例只在 12-01 当天录的时候是绿的，换个日子必红。
	// 判据本身（①②那张表）钉的是 `cycleDayImmutableAt` 的分支，写死日期没问题；
	// 这条钉的是接线，日期就得跟着走。
	now := time.Now()
	dayAt := func(h, m int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, time.Local)
	}
	date := now.Format("20060102")
	s, _, _ := cycleSrcForTest(t, date)
	em := &countingEM{rows: []engine.EMQuote{{Code: "600001", Turnover: 3.2, Industry: "电力"}}}
	s.eng.EM = em
	s.eng.Opts.Date = date

	// 收盘后：上次成功是 2 分钟前 ⇒ 按老的 90 秒早该重取，现在不该。
	// （时间戳用的是真实 `time.Now()`，`nowOverride` 只管"现在几点"这条判据。）
	s.nowOverride = func() time.Time { return dayAt(16, 0) }
	s.emTS = time.Now().Add(-2 * time.Minute)
	s.emGap = emEverySec * time.Second
	s.maybeEM()
	if em.calls != 0 {
		t.Errorf("当日已定盘还去打了 %d 次东财涨幅榜（这些列 15:05 后不会变）", em.calls)
	}

	// 同一时刻差搬到盘中：必须照打（否则换手/市值这一列上午就是旧的）。
	s.nowOverride = func() time.Time { return dayAt(10, 30) }
	s.emTS = time.Now().Add(-2 * time.Minute)
	s.maybeEM()
	if em.calls != 1 {
		t.Errorf("盘中没取东财快照（calls=%d，应当 1）", em.calls)
	}

	// 失败过 ⇒ 已定盘也要继续试（网络恢复了这几列要补回来）。
	em.err, em.calls = nil, 0
	s.emFails = 2
	s.emGap = emBackoff(2)
	s.nowOverride = func() time.Time { return dayAt(16, 0) }
	s.emTS = time.Now().Add(-400 * time.Second) // 退避(2)=360s 已过
	s.maybeEM()
	if em.calls != 1 {
		t.Errorf("失败过就不该因为定盘而不再补：%d（应当 1）", em.calls)
	}
}
