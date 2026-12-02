package api

// 启动预发布（2026-12-01 C 项）。
//
// 现场账：曲线第一次出来要等 2 分半 —— 因为页签快照只在 doRound 末尾跑，而第一轮盯盘
// 实测 112 秒（全市场候选 70 批五档 + 跟踪只数 + 日K）。现在循环起来**之前**先发布一次：
// 那一刻当日还没有任何行，但分母只要一个请求就到手 ⇒ 界面立刻有摘要/档位/242 点骨架。
//
// 这条测试钉的就是这个前提：空状态下那次发布必须 (1) 不 panic（热度那份是空表）、
// (2) 给出可用分母、(3) 曲线是 242 点且当日只数为 0，绑定读到的与发布的是同一份。

import (
	"encoding/json"
	"testing"

	"dingpan/internal/engine"
)

func TestBootPublishWorksWithEmptyState(t *testing.T) {
	eng := promoWireEngine()
	for c := range eng.State {
		delete(eng.State, c) // 今天还没有任何盯盘行（刚启动的形状）
	}
	s := &EngineSource{}
	s.eng = eng

	s.runPanesSnapshots(eng) // 就是 Start 里那一下

	p := s.Promotion()
	if p["prev_date"] != "20261112" {
		t.Fatalf("启动预发布就该有上一交易日分母，prev_date=%v（%s）", p["prev_date"], jsonOneLine(p))
	}
	if got := promoMustNum(t, p, "total"); got != 2 {
		t.Errorf("连板分母 total=%v，要 2（昨日池 1 板 1 只 + 2 板 1 只）", got)
	}
	if got := promoMustNum(t, p, "y_total"); got != 2 {
		t.Errorf("y_total=%v，要 2", got)
	}
	if got := promoMustNum(t, p, "ok"); got != 0 {
		t.Errorf("当日还没有行，分子 ok 应为 0，得 %v", got)
	}
	if got := promoMustNum(t, p, "ladder_now"); got != 0 {
		t.Errorf("今日连板应为 0，得 %v", got)
	}
	c, _ := s.PromoCurve()["points"].([]engine.PromoPoint)
	if len(c) != 242 {
		t.Fatalf("预发布的曲线就该是 242 点骨架（这样轴和量程先对），得 %d", len(c))
	}
	if c[0].T != "09:30" || c[241].T != "15:00" {
		t.Errorf("骨架栅格不对：首=%q 末=%q", c[0].T, c[241].T)
	}
	// 三档热度榜（2026-12-02 起快照一次算 concept/style/industry 三份）在空态下都得是**空表**：
	// 少了哪一档，界面就是「这一页永远空白」，而启动预发布那一下最容易漏（当日还没有行）。
	for _, kind := range hotKinds {
		hot := s.HotBlocks(kind)
		if len(hot) != 0 {
			t.Errorf("空状态下 %s 热度榜应为空表，得 %d 行", kind, len(hot))
		}
	}
	// 而且这一轮快照必须**三档都发了**（当日没行 ⇒ 三份都是空表，但键必须在）。
	// 注意不能拿 `hotSnapRows(kind) != nil` 来判：空表读回来也是 nil，分不清
	// 「发过、只是空的」与「压根没发」——后者在循环跑起来后会让绑定退回就地算 Engine（并发读）。
	if kinds := hotSnapKindSet(); len(kinds) != len(hotKinds) {
		t.Errorf("启动预发布的快照里只有 %v，要三档齐全 %v", kinds, hotKinds)
	} else {
		for _, kind := range hotKinds {
			if !hasKind(kinds, kind) {
				t.Errorf("启动预发布的快照里缺 %s 这一档：%v", kind, kinds)
			}
		}
	}
	if nn := hotSnapNames(); len(nn) != 0 {
		t.Errorf("空态下走势名单应为空，得 %d 项", len(nn))
	}
}

func jsonOneLine(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "<无法序列化>"
	}
	return string(b)
}
