package cycle

// 额外单测：不依赖夹具的关键分支（时段边界、强度四分支、rank-1 并列、辨识度权重、
// 质量分缺项归一化、时间衰减）。夹具覆盖不到的「Go 侧容易写错」的语义都在这里钉死。

import (
	"encoding/json"
	"math"
	"testing"
)

// ---- session_progress：6 个时段边界 + 前后一分钟 ----
func TestSessionProgressBoundaries(t *testing.T) {
	cases := []struct {
		hm   string
		want float64
	}{
		{"0900", 0.05}, // 开盘前 → 下限 0.05
		{"0929", 0.05},
		{"0930", 0.05}, // 0 分钟也按 0.05 兜底
		{"0931", 0.05}, // 1/240=0.0042 仍被 max(0.05,…) 抬到 0.05
		{"1129", 119.0 / 240.0},
		{"1130", 0.5}, // 上午收盘 = 120 分钟
		{"1131", 0.5}, // 午休：仍然 120
		{"1230", 0.5}, // 午休中点
		{"1259", 0.5},
		{"1300", 0.5}, // 下午开盘：120 + 0
		{"1301", 121.0 / 240.0},
		{"1500", 1.0}, // 收盘
		{"1501", 1.0}, // 收盘后 → 上限 1.0
		{"1600", 1.0},
	}
	for _, c := range cases {
		got := SessionProgressHM(c.hm)
		if math.Abs(got-c.want) > 1e-12 {
			t.Errorf("SessionProgressHM(%s) = %v，期望 %v", c.hm, got, c.want)
		}
	}
	if got := SessionProgressHM("09:31"); math.Abs(got-0.05) > 1e-12 {
		t.Errorf("带冒号的 'HH:MM' 没按 09:31 处理：%v", got)
	}
	if got := SessionProgressHM("13:31"); math.Abs(got-151.0/240.0) > 1e-12 {
		t.Errorf("带冒号的 'HH:MM' 没按 13:31 处理：%v", got)
	}
}

// ---- strength_of：均线四分支 + 宽度 None + zt_avg 假值 ----
func TestStrengthOfBranches(t *testing.T) {
	mk := func(close, ma5, ma10, ma20, vr float64) *Idx {
		x := NewIdx()
		x.Set("close", close)
		x.Set("ma5", ma5)
		x.Set("ma10", ma10)
		x.Set("ma20", ma20)
		x.Set("vol_ratio", vr)
		return x
	}
	// 同上：close>=ma5 → ma_score=1.0
	a := StrengthOf(mk(100, 90, 80, 70, 1.5), 5, 4, 60.0, 4.0, nil)
	// 回到 ma10：0.6
	b := StrengthOf(mk(100, 110, 80, 70, 1.5), 5, 4, 60.0, 4.0, nil)
	// 只剩 ma20：0.2
	c := StrengthOf(mk(100, 110, 110, 80, 1.5), 5, 4, 60.0, 4.0, nil)
	// 三条均线全在上方：0
	d := StrengthOf(mk(100, 110, 110, 110, 1.5), 5, 4, 60.0, 4.0, nil)
	if !(a > b && b > c && c > d) {
		t.Errorf("均线分支应单调递减：ma5=%v ma10=%v ma20=%v none=%v", a, b, c, d)
	}
	// 权重核对：涨停 5/4 封顶 0.30 + 连板 4/4 0.20 + 宽度 60% → 0.15
	//          + 量能 1.5/1.5 封顶 0.125 + 均线 ma5 之上 0.125 = 0.90
	if math.Abs(a-90.0) > 1e-9 {
		t.Errorf("满分构成应为 90.0，实得 %v", a)
	}
	if math.Abs(d-77.5) > 1e-9 { // 只差掉均线那 0.125（0.90 → 0.775）
		t.Errorf("三条均线全在上方应为 77.5，实得 %v", d)
	}
	if math.Abs(b-85.0) > 1e-9 || math.Abs(c-80.0) > 1e-9 {
		t.Errorf("ma10/ma20 分支应 85.0/80.0，实得 %v/%v", b, c)
	}
	// up=None → breadth 按 50%
	e := StrengthOf(mk(100, 90, 80, 70, 1.5), 0, 0, nil, 3.0, nil)
	if math.Abs(e-37.5) > 1e-9 { // 0.25*0.5 + 0.125*1.0 + 0.125*1.0
		t.Errorf("up=None 应给 37.5，实得 %v", e)
	}
	// zt_avg=0.0 是假值 → 按 3.0（不是除零）
	f := StrengthOf(mk(100, 90, 80, 70, 1.5), 2, 6, 100.0, 0.0, nil)
	g := StrengthOf(mk(100, 90, 80, 70, 1.5), 2, 6, 100.0, 3.0, nil)
	if f != g {
		t.Errorf("zt_avg=0 应等价 3.0：%v vs %v", f, g)
	}
	// 具体数值（与夹具 st_* 同源，钉死权重）
	if h := StrengthOf(mk(100, 0, 0, 0, 1.0), 1, 1, 2.0, 1.0, nil); h != 23.8 {
		t.Errorf("均线全 0（假值）时应 23.8，实得 %v", h)
	}
	// pyRound = Python round：十进制就近、平局取偶（math.Round 会差一格）
	if pyRound(0.25, 1) != 0.2 || pyRound(0.75, 1) != 0.8 ||
		pyRound(2.5, 0) != 2 || pyRound(1.5, 0) != 2 || pyRound(2.675, 2) != 2.67 {
		t.Errorf("pyRound 必须是半偶舍入：%v %v %v %v %v",
			pyRound(0.25, 1), pyRound(0.75, 1), pyRound(2.5, 0), pyRound(1.5, 0),
			pyRound(2.675, 2))
	}
}

// ---- _rank1：数值并列 / 字符串 '09:31' / 含 None 与 ” ----
func TestRank1(t *testing.T) {
	row := func(m map[string]any) *Row { return &Row{F: m} }
	num := []*Row{
		row(map[string]any{"code": "A", "v": 1.0}),
		row(map[string]any{"code": "B", "v": 2.0}),
		row(map[string]any{"code": "C", "v": 2.0}),
		row(map[string]any{"code": "D", "v": nil}),
		row(map[string]any{"code": "E"}),
	}
	if got := rank1(num, "v", true); len(got) != 2 || !got["B"] || !got["C"] {
		t.Errorf("数值并列（reverse）：%v", got)
	}
	if got := rank1(num, "v", false); len(got) != 1 || !got["A"] {
		t.Errorf("数值最小：%v", got)
	}
	// 1e-9 以内的并列
	near := []*Row{
		row(map[string]any{"code": "A", "v": 1.0}),
		row(map[string]any{"code": "B", "v": 1.0 + 5e-10}),
	}
	if got := rank1(near, "v", true); len(got) != 2 {
		t.Errorf("abs 差 <1e-9 应并列：%v", got)
	}
	// 字符串：越小越早；'' 与 None 被剔除
	byTime := []*Row{
		row(map[string]any{"code": "A", "v": ""}),
		row(map[string]any{"code": "B", "v": nil}),
		row(map[string]any{"code": "C", "v": "09:31"}),
		row(map[string]any{"code": "D", "v": "09:30"}),
		row(map[string]any{"code": "E", "v": "10:00"}),
	}
	if got := rank1(byTime, "v", false); len(got) != 1 || !got["D"] {
		t.Errorf("字符串最早（''/None 应被剔除）：%v", got)
	}
	if got := rank1(byTime, "v", true); len(got) != 1 || !got["E"] {
		t.Errorf("字符串最晚：%v", got)
	}
	// 首值决定比较方式（Python: isinstance(vals[0][0], str)）
	mixed := []*Row{
		row(map[string]any{"code": "A", "v": "9"}),
		row(map[string]any{"code": "B", "v": "10"}),
	}
	if got := rank1(mixed, "v", true); len(got) != 1 || !got["A"] {
		t.Errorf("字符串按位比较：'9' > '10'，冠军应是 A：%v", got)
	}
	if got := rank1([]*Row{}, "v", true); len(got) != 0 {
		t.Errorf("空候选集应返回空集：%v", got)
	}
	// 0 不会被 `not in (None, '')` 剔除
	zero := []*Row{
		row(map[string]any{"code": "A", "v": 0}),
		row(map[string]any{"code": "B", "v": -1}),
	}
	if got := rank1(zero, "v", true); len(got) != 1 || !got["A"] {
		t.Errorf("0 必须参与排名：%v", got)
	}
}

// ---- identity_scores：两套权重 + exclude ----
func TestIdentityScoresModes(t *testing.T) {
	cands := []*Row{
		{F: map[string]any{"code": "L", "name": "龙头", "lb": 3, "first_seal": "09:31",
			"seal_ratio": 0.4, "big_net_ratio": 0.2, "low_beat": 0.5, "mem_cnt": 9,
			"main_conf": 0.5}},
		{F: map[string]any{"code": "N", "name": "新龙", "lb": 1, "first_seal": "10:20",
			"seal_ratio": 0.9, "big_net_ratio": 5.0, "low_beat": 4.0, "attr_unique": true,
			"mem_cnt": 1, "main_conf": 0.8}},
	}
	l2 := IdentityScores(cands, "leader2", "")
	nl := IdentityScores(cands, "newlead", "")
	if len(l2) != 2 || len(nl) != 2 {
		t.Fatalf("两套都应返回 2 个候选")
	}
	// leader2：身位/时间/记忆 ×1.5 → 老龙头第一
	if l2[0].Code != "L" {
		t.Errorf("leader2 应让老龙头排第一，得 %v", l2[0].Code)
	}
	if l2[0].Score != 75.0 { // (2.0+1.8+1.2)*10*1.5
		t.Errorf("leader2 龙头分数应 75.0，得 %v", l2[0].Score)
	}
	if len(l2[0].Dims) != 3 || l2[0].Dims[0] != "身位" || l2[0].Dims[1] != "时间" ||
		l2[0].Dims[2] != "记忆" {
		t.Errorf("leader2 龙头的 dims = %v", l2[0].Dims)
	}
	// newlead：资金/抗跌/属性 ×1.5（+ 纯正 0.7 不加成）→ 新龙第一
	if nl[0].Code != "N" {
		t.Errorf("newlead 应让新龙排第一，得 %v", nl[0].Code)
	}
	if nl[0].Score != 71.5 { // (1.8+1.5+1.0)*10*1.5 + 0.7*10
		t.Errorf("newlead 新龙分数应 71.5，得 %v", nl[0].Score)
	}
	if math.Abs(nl[1].Score-50.0) > 1e-9 { // 同一组在 newlead 下老龙头不加任何 boost
		t.Errorf("newlead 老龙头应 50.0，得 %v", nl[1].Score)
	}
	// exclude：把龙头剔掉后只剩新龙
	one := IdentityScores(cands, "leader2", "L")
	if len(one) != 1 || one[0].Code != "N" {
		t.Errorf("exclude=L 应只剩 N：%v", one)
	}
	// exclude 掉全部 → 回退到原始候选集（Python: `or list(cands)`）
	all := IdentityScores(cands, "leader2", "L")
	_ = all
	only := IdentityScores([]*Row{cands[0]}, "leader2", "L")
	if len(only) != 1 || only[0].Code != "L" {
		t.Errorf("全部被 exclude 时必须回退原池：%v", only)
	}
	// 分数并列 → 保持原顺序（Python sort 稳定）
	tie := []*Row{
		{F: map[string]any{"code": "X", "lb": 1}},
		{F: map[string]any{"code": "Y", "lb": 1}},
	}
	got := IdentityScores(tie, "leader2", "")
	if got[0].Code != "X" || got[1].Code != "Y" {
		t.Errorf("并列必须保持原顺序：%v %v", got[0].Code, got[1].Code)
	}
	if got := IdentityScores(nil, "leader2", ""); len(got) != 0 {
		t.Errorf("空候选集应返回空列表（不是 nil）：%v", got)
	}
}

// ---- quality_score：缺项归一化 ----
func TestQualityScoreNormalization(t *testing.T) {
	one := QualityScore(&Row{F: map[string]any{
		"idx": map[string]any{"vol_ratio": 0.8},
	}}, nil)
	if len(one.Used) != 1 || one.Used[0] != "缩量" {
		t.Fatalf("应只剩缩量一个因子：%v", one.Used)
	}
	if one.Score != 100.0 { // 0.8 → 1.0，归一化后就是满分
		t.Errorf("单因子归一化后应 100.0，得 %v", one.Score)
	}
	if one.Parts["缩量"] != 1.0 {
		t.Errorf("缩量因子应为 1.0，得 %v", one.Parts["缩量"])
	}
	// 全缺 → 无因子
	none := QualityScore(&Row{F: map[string]any{}}, nil)
	if none.Score != 0.0 || none.Text != "无因子" || len(none.Used) != 0 {
		t.Errorf("无因子时应 text=无因子、score=0：%+v", none)
	}
	// 权重归一化：缩量(0.25)+低位抗跌(0.15) → tot=0.40
	mix := QualityScore(&Row{F: map[string]any{
		"idx":      map[string]any{"vol_ratio": 1.3}, // 缩量 = 1-(0.5)/0.5 = 0
		"low_beat": 1.0,                              // 低位抗跌 = 0.5
	}}, nil)
	if len(mix.Used) != 2 || mix.Used[0] != "缩量" || mix.Used[1] != "低位抗跌" {
		t.Errorf("used 必须按权重表顺序：%v", mix.Used)
	}
	if mix.Score != 18.8 { // (0*0.25 + 0.5*0.15)/0.40*100 = 18.75 → round 18.8
		t.Errorf("归一化分数应 18.8，得 %v", mix.Score)
	}
	if mix.Text != "缩量0% 低位抗跌50%" {
		t.Errorf("text = %q", mix.Text)
	}
	// leader_resealed=False（存在但为假）与 None（缺项）区别
	f := QualityScore(&Row{F: map[string]any{"leader_resealed": false}}, nil)
	if len(f.Used) != 1 || f.Parts["龙头回封"] != 0.0 {
		t.Errorf("leader_resealed=False 也算有因子（值 0）：%+v", f)
	}
	n := QualityScore(&Row{F: map[string]any{"leader_resealed": nil}}, nil)
	if len(n.Used) != 0 {
		t.Errorf("leader_resealed=null 必须当缺项：%+v", n)
	}
}

// ---- time_decay ----
func TestTimeDecay(t *testing.T) {
	for _, d := range []any{nil, 0.0, -1.0} {
		if got := TimeDecay(d, nil); got != 1.0 {
			t.Errorf("days=%v 应 1.0，得 %v", d, got)
		}
	}
	if got := TimeDecay(8.0, nil); math.Abs(got-0.5) > 1e-12 {
		t.Errorf("半衰期 8 天应 0.5，得 %v", got)
	}
	if got := TimeDecay(16.0, nil); math.Abs(got-0.25) > 1e-12 {
		t.Errorf("16 天应 0.25，得 %v", got)
	}
	if got := TimeDecay(6.0, map[string]any{"decay_half_days": 4.0}); math.Abs(got-0.35355339059327373) > 1e-12 {
		t.Errorf("cfg 覆盖：%v", got)
	}
}

// ---- 附带：Python 真值语义的小钉子（None/0/” 都不能变 0）----
func TestPySemantics(t *testing.T) {
	if pyTruthy(json.Number("0")) {
		t.Errorf("'0' 数字是假值")
	}
	if !pyTruthy(json.Number("0.5")) {
		t.Errorf("0.5 应是真值")
	}
	if pyOr(nil, 1.0) != 1.0 || pyOr(json.Number("0"), 1.0) != 1.0 {
		t.Errorf("`x or 1.0` 语义不对")
	}
	if v := pyOpt(nil); v != nil {
		t.Errorf("None 必须是 nil，得 %v", v)
	}
	if got := fmtFloatSigned(-0.04, 1); got != "-0.0" {
		t.Errorf("'%%+.1f' %% -0.04 应为 '-0.0'，得 %q", got)
	}
	if got := fmtFloatSigned(0.0, 1); got != "+0.0" {
		t.Errorf("'%%+.1f' %% 0.0 应为 '+0.0'，得 %q", got)
	}
	if got := fmtFloat(0.5, 0); got != "0" { // 半偶
		t.Errorf("'%%.0f' %% 0.5 应为 '0'，得 %q", got)
	}
	if got := fmtFloat(1.5, 0); got != "2" {
		t.Errorf("'%%.0f' %% 1.5 应为 '2'，得 %q", got)
	}
}
