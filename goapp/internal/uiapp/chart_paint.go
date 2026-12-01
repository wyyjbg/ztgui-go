package uiapp

// chart_paint.go —— 两张图的**纯计算 + 取数适配**层：值域→DIP 的映射、MA/VWAP、量能刻度、
// 刻度线选取、十字光标命中下标、空态句子、读数文案。这里一律不碰 ui.Painter，
// 所以能 headless 测（chart_paint_test.go 断言的是具体数字）。charts.go 只负责「按这里算好的坐标画」。
//
// ============ 为什么取数适配要写这么绕（三个**真实存在**的形状）============
//
//	1. 个股分时：EngineSource.ChartMinute / StubSource.ChartMinute 的 points 是
//	   []map[string]any{"t","p","v"}（engine_source.go:1091-1095、stub.go:458-461）；
//	2. 板块分时：BlockMinute → trend.Cache 的 points 是 **[]trend.MinutePoint**（结构体，
//	   trend.go:934-937；字段名 Time/Price/Vol，**没有 json tag**，trend.go:51-56）；
//	3. JSON 往返后的形态（Wails 口、夹具、缓存回放）：[]any，元素是 map 或**数组** [t,p,v]
//	   （trend.MinutePoint.MarshalJSON 就是数组形态，trend.go:58-60）。
//
// MyGo 口**没有 JSON 往返**，App.* 的返回直接进 Model，所以第 2 条必须在界面侧认出来，
// 否则板块那张图永远是空的。这里用反射 + 别名表认字段，**不** import internal/trend、
// internal/tdx、internal/engine（不给 uiapp 增加新的包依赖边）；「类型→字段下标」按 reflect.Type
// 缓存一次（sync.Map），每帧只剩取字段值这一层开销。
//
// 还有一条踩过的坑：BlockMinute 的 `prev` 是 **\*float64**（trend.go:915 起，可为 nil），
// state.go 的 floatOf 只认 float64/int/int64 —— 所以这里包了一层 numVal 兜指针和 json.Number。

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
)

// ---------- 字段名约定 ----------

// minuteKeys / barKeys：一行分时点、一根日K 的短键名（与 wire 上完全一致）。
// 数组形态按这里的**下标顺序**取（[t,p,v]），map 按名字取，结构体按 json tag 或别名表取。
var (
	minuteKeys = []string{"t", "p", "v"}
	barKeys    = []string{"d", "o", "h", "l", "c", "v", "a", "up", "down"}
)

// fieldAlias 短键名 → 结构体里可能叫什么的别名表。
// 为什么需要：trend.MinutePoint / tdx.MinutePoint 字段叫 Time/Price/Vol 且没有 tag，
// engine.Bar 叫 D/O/H/L/C/V/A，tdx 的 bar 叫 Vol/Amount —— 只按短名匹配会全取不到。
var fieldAlias = map[string][]string{
	"t":    {"Time", "T"},
	"p":    {"Price", "P"},
	"v":    {"Vol", "V", "Volume"},
	"d":    {"Date", "D"},
	"o":    {"Open", "O"},
	"h":    {"High", "H"},
	"l":    {"Low", "L"},
	"c":    {"Close", "C"},
	"a":    {"Amount", "A"},
	"up":   {"Up"},
	"down": {"Down"},
}

// structKeyCache reflect.Type → （小写键名 → 字段下标）。只算一次；
// 用 sync.Map 是因为测试进程和 UI 线程都可能进来（反射索引本身不可变，读多写少）。
var structKeyCache sync.Map

func structKeys(t reflect.Type) map[string]int {
	if v, ok := structKeyCache.Load(t); ok {
		return v.(map[string]int)
	}
	m := make(map[string]int, t.NumField()*2)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.PkgPath != "" {
			continue // 非导出字段反射读不到，登记了也是坑
		}
		put := func(k string) {
			if k == "" || k == "-" {
				return
			}
			if _, dup := m[k]; !dup {
				m[k] = i
			}
		}
		put(strings.ToLower(f.Name))
		put(strings.Split(f.Tag.Get("json"), ",")[0])
		for short, names := range fieldAlias {
			for _, n := range names {
				if strings.EqualFold(f.Name, n) {
					put(strings.ToLower(short))
				}
			}
		}
	}
	structKeyCache.Store(t, m)
	return m
}

// rowsOf 把 points/bars 统一成 []any。快路径不装箱（[]map[string]any 是本仓库最常见的那种）。
func rowsOf(v any) []any {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		return x
	case []map[string]any:
		out := make([]any, len(x))
		for i, m := range x {
			out[i] = m
		}
		return out
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	out := make([]any, rv.Len())
	for i := range out {
		out[i] = rv.Index(i).Interface()
	}
	return out
}

// rowFields 一行里按 keys 的顺序取值（返回与 keys 等长，取不到的位置是 nil）：
// map 按键、切片/数组按 keys 的下标、结构体按 json tag 或字段名（含别名表）。
func rowFields(row any, keys []string) []any {
	out := make([]any, len(keys))
	switch r := row.(type) {
	case nil:
		return out
	case map[string]any:
		for i, k := range keys {
			out[i] = r[k]
		}
		return out
	case []any: // 数组形态：[t,p,v] / [d,o,h,l,c,v,a,...]
		for i := range keys {
			if i < len(r) {
				out[i] = r[i]
			}
		}
		return out
	}
	rv := reflect.ValueOf(row)
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return out
	}
	m := structKeys(rv.Type())
	for i, k := range keys {
		idx, ok := m[strings.ToLower(k)]
		if !ok {
			continue
		}
		f := rv.Field(idx)
		if f.Kind() == reflect.Pointer { // *float64(板块昨收) / *int64(涨跌家数) 这类可空字段
			if !f.IsNil() {
				out[i] = f.Elem().Interface()
			}
			continue
		}
		out[i] = f.Interface()
	}
	return out
}

// numVal 取数：先走 state.go 现成的 floatOf（不重复定义），再兜它不认的 *float64 / json.Number。
// 板块分时的 prev 就是 *float64（可为 nil）—— 不兜这一层，昨收基准线会莫名消失。
func numVal(v any) (float64, bool) {
	if f, ok := floatOf(v); ok {
		return f, true
	}
	switch x := v.(type) {
	case nil:
		return 0, false
	case *float64:
		if x == nil {
			return 0, false
		}
		return *x, true
	case *int64:
		if x == nil {
			return 0, false
		}
		return float64(*x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

// ---------- 序列（解析一次，画的时候只碰切片） ----------

// minuteSeries 一条分时序列（平行切片；T 可能为空串，表示站点没给时间）。
type minuteSeries struct {
	T       []string
	P       []float64
	V       []float64
	Prev    float64 // 昨收；0 = 不知道（**不拿首点冒充**）
	PrevSrc string
	Dropped int // 价格取不到而被丢掉的点数（界面要把它说出来）
}

// barSeries 一条日K 序列。D 是 YYYYMMDD 整数（engine/bars.go:33-41 的口径）。
type barSeries struct {
	D       []int
	O, H, L []float64
	C       []float64
	V, A    []float64
	Dropped int
}

// parseMinuteSeries 解析 points。**价格取不到的点整点丢掉**：折线拿 0 当价就是「一根插到 0 的针」，
// 比少画一个点恶劣得多；丢了几个记在 Dropped 里，界面上说出来。
func parseMinuteSeries(res map[string]any) minuteSeries {
	var s minuteSeries
	if res == nil {
		return s
	}
	// 昨收先取：points 是空的时（站点只给 err/prev）空态句子也要能说「昨收是知道的」。
	s.Prev, _ = numVal(res["prev"])
	s.PrevSrc, _ = res["prev_src"].(string)
	rows := rowsOf(res["points"])
	if len(rows) == 0 {
		return s
	}
	s.T = make([]string, 0, len(rows))
	s.P = make([]float64, 0, len(rows))
	s.V = make([]float64, 0, len(rows))
	for _, row := range rows {
		fs := rowFields(row, minuteKeys)
		p, ok := numVal(fs[1])
		if !ok || math.IsNaN(p) || math.IsInf(p, 0) {
			s.Dropped++
			continue
		}
		t, _ := fs[0].(string)
		v, _ := numVal(fs[2])
		s.T = append(s.T, t)
		s.P = append(s.P, p)
		s.V = append(s.V, v)
	}
	return s
}

// parseBarSeries 解析 bars。丢掉「OHLC 里任一不是数」或「高低于低」的脏根（蜡烛会画反）。
func parseBarSeries(res map[string]any) barSeries {
	var s barSeries
	if res == nil {
		return s
	}
	rows := rowsOf(res["bars"])
	if len(rows) == 0 {
		return s
	}
	s.D = make([]int, 0, len(rows))
	s.O = make([]float64, 0, len(rows))
	s.H = make([]float64, 0, len(rows))
	s.L = make([]float64, 0, len(rows))
	s.C = make([]float64, 0, len(rows))
	s.V = make([]float64, 0, len(rows))
	s.A = make([]float64, 0, len(rows))
	for _, row := range rows {
		fs := rowFields(row, barKeys)
		o, okO := numVal(fs[1])
		h, okH := numVal(fs[2])
		l, okL := numVal(fs[3])
		c, okC := numVal(fs[4])
		if !okO || !okH || !okL || !okC || math.IsNaN(h) || math.IsNaN(l) || h < l {
			s.Dropped++
			continue
		}
		v, _ := numVal(fs[5])
		a, _ := numVal(fs[6])
		s.D = append(s.D, intOf(fs[0]))
		s.O = append(s.O, o)
		s.H = append(s.H, h)
		s.L = append(s.L, l)
		s.C = append(s.C, c)
		s.V = append(s.V, v)
		s.A = append(s.A, a)
	}
	if barsDescending(s.D) {
		reverseBars(&s) // MA、昨收、十字光标全依赖「旧→新」，宁可信日期也不信取数层的顺序
	}
	return s
}

// barsDescending 日期整体在往下走？（等值的脏数据不算降序）
func barsDescending(d []int) bool {
	up, down := 0, 0
	for i := 1; i < len(d); i++ {
		switch {
		case d[i] > d[i-1]:
			up++
		case d[i] < d[i-1]:
			down++
		}
	}
	return down > up
}

func reverseBars(s *barSeries) {
	reverseInts(s.D)
	for _, col := range []*[]float64{&s.O, &s.H, &s.L, &s.C, &s.V, &s.A} {
		reverseFloats(*col)
	}
}

func reverseInts(v []int) {
	for i, j := 0, len(v)-1; i < j; i, j = i+1, j-1 {
		v[i], v[j] = v[j], v[i]
	}
}

func reverseFloats(v []float64) {
	for i, j := 0, len(v)-1; i < j; i, j = i+1, j-1 {
		v[i], v[j] = v[j], v[i]
	}
}

// prevFromBars 日K 推昨收：在 bars 里找 wantDate（wantDate<=0 就用最后一根），取它**前一根**的收盘。
// 个股 ChartMinute 不带 prev（engine_source.go:1085-1101 那条只有 key/mode/points/src/date/err），
// 所以只能这样推；推不出就返回 ok=false，界面写「昨收未知」而不是画一条假基准线。
func prevFromBars(b barSeries, wantDate int) (float64, bool) {
	i := len(b.C) - 1
	if wantDate > 0 {
		found := -1
		for k, d := range b.D {
			if d == wantDate {
				found = k
				break
			}
		}
		if found < 0 {
			return 0, false
		}
		i = found
	}
	if i < 1 || i >= len(b.C) || b.C[i-1] <= 0 {
		return 0, false
	}
	return b.C[i-1], true
}

// ---------- 映射（值域 → DIP） ----------

// scaleY 把值 v 映成屏幕 y：hi 在顶（y0）、lo 在底（y0+h）。hi<=lo 时落中线 ——
// 一字板/只有一个价时不能让它除零飞出 ±Inf（MyGo 的 StrokePolyline 遇 NaN 会**断线**，
// polyline.go:20-21，等于线凭空消失，比画歪更难查）。
func scaleY(v, lo, hi float64, y0, h float32) float32 {
	if hi <= lo {
		return y0 + h/2
	}
	return y0 + float32((hi-v)/(hi-lo))*h
}

// invScaleY scaleY 的反函数（十字光标右侧那颗价签）。h<=0 或值域塌了 → 返回 lo，不返回 NaN。
func invScaleY(y, y0, h float32, lo, hi float64) float64 {
	if h <= 0 || hi <= lo {
		return lo
	}
	f := float64(y-y0) / float64(h)
	if f < 0 {
		f = 0
	}
	if f > 1 {
		f = 1
	}
	return hi - f*(hi-lo)
}

// scaleX 第 i 个点（共 n 个）**均匀**铺在 [x0, x0+w]（首尾顶到边）。n<=1 落在 x0。
// 分时用它：242 个点一分钟一个，均匀铺开与旧口一致（午间休市没有点，这条要清楚，见 labelTicks）。
func scaleX(i, n int, x0, w float32) float32 {
	if n <= 1 {
		return x0
	}
	return x0 + w*float32(i)/float32(n-1)
}

// bandX 第 i 根 K 线的**中心** x：每根占一个宽 step 的槽。
// 与 scaleX 的区别是故意的：K 线有宽度，最后一根的中心贴边会让实体被裁掉一半。
func bandX(i int, x0, step float32) float32 {
	return x0 + step*float32(i) + step/2
}

// bandStep n 根 K 线铺在宽 w 里：每根的槽宽 step 与实体宽 body。
// 两条钳制各有原因：槽够宽（step>=1）时实体至少 1 DIP，否则细到看不见；
// 槽本身不足 1 DIP（100 根挤在 500 DIP 里）时按 ratio 收窄，绝不超出槽宽 ——
// 超出就会左右糊连成一片色带，涨跌颜色全废。
func bandStep(n int, w float32, ratio float32) (step, body float32) {
	if n <= 0 || w <= 0 {
		return 0, 0
	}
	if ratio <= 0 || ratio > 1 {
		ratio = 0.62
	}
	step = w / float32(n)
	body = step * ratio
	if body < 1 && step >= 1 {
		body = 1
	}
	if body > step {
		body = step
	}
	return step, body
}

// idxClamp 下标钳到 [0,n-1]；n<=0 → -1（调用方按「没有命中」处理）。
func idxClamp(i, n int) int {
	if n <= 0 {
		return -1
	}
	if i < 0 {
		return 0
	}
	if i > n-1 {
		return n - 1
	}
	return i
}

// nearestIndexBand 指针 x → 最近的 K 线下标（带宽的槽）。
func nearestIndexBand(x, x0, step float32, n int) int {
	if n <= 0 || step <= 0 {
		return -1
	}
	return idxClamp(int(math.Floor(float64((x-x0)/step))), n)
}

// hitMinute / hitBar 十字光标的命中判定：**整个绘图区**（含下面那条量能）都算命中，
// 光标压在量上也要能读数 —— 旧界面就是这么用的。区外返回 ok=false（读数框不留屏）。
// 分时这边按**栅格**找点（nearestFracIdx），不再按「第几个点」均匀猜：轴是固定的 240 分钟，
// 均匀猜会在缺分钟/午休的地方把光标指错分钟。
func hitMinute(lay chartLayout, x, y float32, fracs []float64) (int, bool) {
	if !rectHas(lay.Plot, x, y) {
		return -1, false
	}
	i := nearestFracIdx(x, lay.Plot.X, lay.Plot.W, fracs)
	return i, i >= 0
}

func hitBar(lay chartLayout, x, y float32, n int, step float32) (int, bool) {
	if !rectHas(lay.Plot, x, y) {
		return -1, false
	}
	i := nearestIndexBand(x, lay.Plot.X, step, n)
	return i, i >= 0
}

// minuteBarUp 分时量能柱的颜色口径：相对**前一分**的价；首点相对昨收（没有昨收就按阳色）。
// 为什么不用「相对昨收」一律着色：那样全天 242 根柱子几乎同色，看不出这一分钟的主动买卖方向。
func minuteBarUp(p []float64, prev float64, i int) bool {
	if i < 0 || i >= len(p) {
		return true
	}
	if i == 0 {
		if prev > 0 {
			return p[0] >= prev
		}
		return true
	}
	return p[i] >= p[i-1]
}

// barPctAt 第 i 根相对**前一根收盘**的涨跌幅（%）。i<=0 时是 NaN：
// 序列第一根的昨收不在这 45 根里，硬按自己的开盘算就是编数。
func barPctAt(c []float64, i int) float64 {
	if i <= 0 || i >= len(c) {
		return math.NaN()
	}
	return pctOf(c[i], c[i-1])
}

// rectInset 从外框切出绘图区（左右上下各让出固定 DIP）。
func rectInset(r ui.Rect, l, right, top, bottom float32) ui.Rect {
	return ui.Rect{X: r.X + l, Y: r.Y + top, W: r.W - l - right, H: r.H - top - bottom}
}

// rectHas 点 (x,y) 在矩形内（含边界）。
func rectHas(r ui.Rect, x, y float32) bool {
	return x >= r.X && x <= r.X+r.W && y >= r.Y && y <= r.Y+r.H
}

// chartLayout 一张图的分区：绘图区 / 价格区 / 量能区。上下切分照 spike 的口径
// （量能占绘图高的一个比例，中间留 layoutVolGap），因为「价格在上、量在下」是旧界面的习惯。
type chartLayout struct {
	Plot     ui.Rect // 绘图区（不含刻度文字）
	Price    ui.Rect // 上半：价格
	Vol      ui.Rect // 下半：量能
	TooSmall bool    // 切完已经没法画（窗口/侧栏太窄太矮），界面要说明而不是留白
}

const (
	// 价格区与量能区之间的空档：要放得下「量（手）」这行 10pt 小字（约 13 DIP），
	// 所以不是随便留 6 DIP —— 留少了那行字就会压在蜡烛上。
	layoutVolGap   = float32(15)
	layoutMinPrice = float32(40) // 价格区低于这个高就别画了
	layoutMinVol   = float32(10)
	layoutMinPlotW = float32(60)
)

func layoutChart(r ui.Rect, padL, padR, padT, padB, legendH float32, volRatio float64) chartLayout {
	plot := rectInset(r, padL, padR, padT, padB)
	plot.H -= legendH
	lay := chartLayout{Plot: plot, TooSmall: true}
	if volRatio < 0 {
		volRatio = 0
	}
	if volRatio > 0.5 {
		volRatio = 0.5 // 量能吃掉大半屏就不叫分时图了
	}
	volH := float32(volRatio) * plot.H
	priceH := plot.H - volH - layoutVolGap
	lay.Price = ui.Rect{X: plot.X, Y: plot.Y, W: plot.W, H: priceH}
	lay.Vol = ui.Rect{X: plot.X, Y: plot.Y + priceH + layoutVolGap, W: plot.W, H: volH}
	if plot.W >= layoutMinPlotW && priceH >= layoutMinPrice && volH >= layoutMinVol {
		lay.TooSmall = false
	}
	return lay
}

// ---------- 纯计算：均线 / 均价 / 极值 / 刻度 ----------

// extentOf 若干组数的 min/max（跳过 NaN/±Inf）。一组有效值都没有 → ok=false。
func extentOf(groups ...[]float64) (lo, hi float64, ok bool) {
	lo, hi = math.Inf(1), math.Inf(-1)
	for _, g := range groups {
		for _, v := range g {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			if v < lo {
				lo = v
			}
			if v > hi {
				hi = v
			}
		}
	}
	if math.IsInf(lo, 1) || math.IsInf(hi, -1) {
		return 0, 0, false
	}
	return lo, hi, true
}

// maOf 简单移动平均：长度与输入一致，**前 n-1 位是 NaN**（窗口不够就不编数；
// StrokePolyline 遇 NaN 断线，正好画成「MA20 从第 20 根才开始」）。
func maOf(v []float64, n int) []float64 {
	out := make([]float64, len(v))
	for i := range out {
		out[i] = math.NaN()
	}
	if n <= 0 || len(v) < n {
		return out
	}
	sum := 0.0
	for i, x := range v {
		sum += x
		if i >= n {
			sum -= v[i-n]
		}
		if i >= n-1 {
			out[i] = sum / float64(n)
		}
	}
	return out
}

// vwapOf 分时均线。站点没给**每分钟成交额**（points 只有 t/p/v），所以只能按
// Σ(价×量)/Σ(量) 近似；量累计到 0（比如集合竞价那几个零量点）就退回累计简单均价，
// 避免除零出 NaN。界面上这条要标成「均价(近似)」，别叫它「成交额均价」。
func vwapOf(price, vol []float64) []float64 {
	out := make([]float64, len(price))
	var cumPV, cumV, cumP float64
	for i := range price {
		v := 0.0
		if i < len(vol) {
			v = vol[i]
		}
		if v < 0 {
			v = 0 // 零量是常态，负量是脏数据：都按 0 处理，别让分子分母打架
		}
		cumPV += price[i] * v
		cumV += v
		cumP += price[i]
		if cumV > 0 {
			out[i] = cumPV / cumV
		} else {
			out[i] = cumP / float64(i+1)
		}
	}
	return out
}

// volBarH 量能柱高：线性按最大量。vmax<=0 → 0（没有量就一条都不画，不画零高的假柱）。
func volBarH(v, vmax float64, h float32) float32 {
	if vmax <= 0 || v <= 0 || h <= 0 {
		return 0
	}
	return float32(v/vmax) * h
}

// niceTicks 在 [lo,hi] 里取**整齐**的刻度（步长 1/2/5×10^k），最多约 n 条。
// 为什么不用「min/max 硬切四份」：那会把 1438.7 这种数印到轴上，读的人还得自己估。
func niceTicks(lo, hi float64, n int) []float64 {
	if !(hi > lo) || n < 2 {
		return nil
	}
	raw := (hi - lo) / float64(n-1)
	exp := math.Pow(10, math.Floor(math.Log10(raw)))
	switch frac := raw / exp; {
	case frac < 1.5:
		exp *= 1
	case frac < 3:
		exp *= 2
	default:
		exp *= 5
	}
	step := exp
	first := math.Ceil(lo/step) * step
	out := make([]float64, 0, n+2)
	for k := 0; k < 128; k++ { // 128 是防溢出兜底，正常不会到
		v := first + float64(k)*step
		if v > hi+step*1e-6 {
			break
		}
		// 抹掉二进制累加噪声（0.1*3 = 0.30000000000000004），价格刻度要拿去印字。
		out = append(out, math.Round(v*1e6)/1e6)
	}
	return out
}

// evenIdx n 个下标里均匀取 k 个（含首尾），给日K 的 x 轴标签用。
func evenIdx(n, k int) []int {
	if n <= 0 {
		return nil
	}
	if k <= 1 || n == 1 {
		return []int{0}
	}
	out := make([]int, 0, k)
	seen := make(map[int]bool, k)
	for j := 0; j < k; j++ {
		i := idxClamp(int(math.Round(float64(j)*float64(n-1)/float64(k-1))), n)
		if !seen[i] {
			seen[i] = true
			out = append(out, i)
		}
	}
	return out
}

// ---------- 分时的两条轴（口径照旧界面抄，不是我自己发明的） ----------
//
// 出处：`frontend/assets/charts.js:64-116`（SESS_TICKS / mmOf / sessGridFrac / sessFrac / symHalf）
// 与 `:482-547`（值域与刻度），再往上是 Python 的 `paint_minute_axes`（zt_gui.py:108-120）。
// 换 MyGo 时这两条**漏掉了**，2026-12-01 按用户要求补回：
//
//	· 横轴 = 连续竞价 240 分钟的栅格（09:30-11:30 + 13:00-15:00），**午休不占位**：
//	  11:30 与 13:00 都落在 0.5，15:00 落在 1.0。所以轴的刻度位置与「现在几点」无关
//	  ——盘中任何时刻都是同一根轴，分时线只沿轴往前长，不会每来一个点就把已有的点往右挤。
//	· 纵轴 = 以昨收为 0 轴、上下区间**均衡**：半量程取「盘中最高/最低里离昨收较远的那一侧」×1.06，
//	  再兜一个「0.6% 昨收」的下限（一字板时量程不能塌成 0）。
//
// ⚠ 一处**故意**与回滚口不一致：旧 JS 口自 2026-11-28 起把上下量程改成**不**对称
// （charts.js:501-522，现场原因写在那儿：开盘一字板的票，对称轴会把线钉在顶上、下面九成空白）。
// 这次要求的是「上下区间均衡」，所以这边做回对称；两边行为不同是有记录的，不是漂移。
const (
	amOpen, amClose = 9*60 + 30, 11*60 + 30
	pmOpen, pmClose = 13 * 60, 15 * 60
	sessSpan        = 240.0 // 连续竞价分钟数（午休不占位）
	sessMid         = 120.0 // 上午那 120 分钟在栅格里占的格数
	minutePadFactor = 1.06  // 上下各留 6% 余量（旧口同数：charts.js:504-505）
	minuteFlatPct   = 0.006 // 至少 0.6% 昨收：全天一个价时量程不能退化成 0
)

// minuteTickLabels 分时 x 轴那五个刻度，文案照旧口 SESS_TICKS 一字不差
// （「11:30/13:00」合并写，因为它俩在栅格上是同一个位置）。
var minuteTickLabels = []struct {
	h, m int
	text string
}{
	{9, 30, "09:30"}, {10, 30, "10:30"}, {11, 30, "11:30/13:00"}, {14, 0, "14:00"}, {15, 0, "15:00"},
}

// hhmmOfLabel 时间戳 → 当天的分钟数。认 "09:31"、"0931"、"14:13:03"、"2026-11-30 09:31:00"
// （旧口 mmOf 也认 '0931'/'14:13:03'，charts.js:85-97）；认不出返回 ok=false，**不猜**。
// 特意不把「2026-11-30」这种只有日期的串当成 20:26 —— 旧口那里是会误认的（它只看前四位数字），
// 我们宁可走「按序补 + 报个数」那条明路。
func hhmmOfLabel(s string) (int, bool) {
	t := strings.TrimSpace(s)
	if i := strings.LastIndexByte(t, ' '); i >= 0 {
		t = t[i+1:] // 日期打头的时间戳：只留时间那截
	}
	if len(t) >= 5 && t[2] == ':' {
		t = t[:5] // "HH:MM"（后面的 :SS 丢掉）
	}
	d := strings.ReplaceAll(t, ":", "")
	if len(d) != 4 {
		return 0, false
	}
	for _, r := range d {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	h, e1 := strconv.Atoi(d[:2])
	m, e2 := strconv.Atoi(d[2:4])
	if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// minuteFracOf 时间戳 → 栅格比例 0..1（午休不占位）。旧口 sessFrac/sessGridFrac（charts.js:98-108）。
// 开盘前（9:25 那种集合竞价点）钳到 0，收盘后钳到 1：不钳就会画到绘图区外去。
func minuteFracOf(label string) (float64, bool) {
	m, ok := hhmmOfLabel(label)
	if !ok {
		return 0, false
	}
	x := float64(m - amOpen)
	if m > amClose {
		x = sessMid + math.Max(0, float64(m-pmOpen))
	}
	return gridFrac(x), true
}

// gridFrac 把「栅格上的第几分钟」夹进 [0,240] 再化成 0..1（两处调用共用）。
func gridFrac(x float64) float64 {
	if x < 0 {
		x = 0
	}
	if x > sessSpan {
		x = sessSpan
	}
	return x / sessSpan
}

// minuteSeqFrac 认不出时间时**按序补**的比例：i/240。
// 为什么这么补是合法的：tdx 0x0fb4 本来就是按连续竞价顺序发的（`tdx.MinLabel`：
// 09:30-11:29、13:00-14:59，commands.go:533-542），午休不占位之后「第 i 个点」就是「第 i 格」。
func minuteSeqFrac(i int) float64 {
	if i < 0 {
		i = 0
	}
	if float64(i) > sessSpan {
		i = int(sessSpan)
	}
	return float64(i) / sessSpan
}

// minuteGridFrac 刻度用的「(时,分) → 栅格比例」（旧口 sessGridFrac，charts.js:98-102）。
// 与 minuteFracOf 的差别只在入参：这个收 hh:mm 两个数，那个收时间戳字符串。
func minuteGridFrac(h, m int) float64 {
	mm := h*60 + m
	x := float64(mm - amOpen)
	if mm > amClose {
		x = sessMid + math.Max(0, float64(mm-pmOpen))
	}
	return gridFrac(x)
}

// sessionLabelOfFrac 栅格比例 → 「HH:MM」：栅格的反函数。
// 用来在**站点没给时间戳**时给十字光标的读数补上一分钟 —— 轴是固定的，反推得出的就是该在的那分钟。
func sessionLabelOfFrac(f float64) string {
	x := math.Round(float64(clampF(float32(f*sessSpan), 0, float32(sessSpan))))
	var mm int
	if x <= sessMid {
		mm = amOpen + int(x)
	} else {
		mm = pmOpen + int(x-sessMid)
	}
	return fmt.Sprintf("%02d:%02d", mm/60, mm%60)
}

// minuteFracsOf 每个点的栅格比例 + 有几个点是「按序补的」（站点没给 t 或格式不认识）。
// 补不算错，但**必须说出来**：轴的口径现在是「真实交易时间」，偷偷补就是假装数据完整。
func minuteFracsOf(labels []string) (fracs []float64, guessed int) {
	fracs = make([]float64, len(labels))
	for i, l := range labels {
		if f, ok := minuteFracOf(l); ok {
			fracs[i] = f
			continue
		}
		fracs[i] = minuteSeqFrac(i)
		guessed++
	}
	return fracs, guessed
}

// minuteFracX 栅格比例 → 屏幕 x。
func minuteFracX(f float64, x0, w float32) float32 {
	return x0 + float32(f)*w
}

// nearestFracIdx 指针 x → 最近的点下标（fracs 升序）。等距时取左边那个（与旧口一样：
// 午休那条线两边都是同一分钟）。x 在绘图区外钳到两端，十字光标滑出边缘读数也不会突然消失。
func nearestFracIdx(x, x0, w float32, fracs []float64) int {
	n := len(fracs)
	if n == 0 {
		return -1
	}
	if n == 1 || w <= 0 {
		return 0
	}
	f := float64(x-x0) / float64(w)
	if f < 0 {
		f = 0
	}
	if f > 1 {
		f = 1
	}
	lo, hi := 0, n-1 // 二分找第一个 >= f 的
	for lo < hi {
		mid := (lo + hi) / 2
		if fracs[mid] < f {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo > 0 && math.Abs(fracs[lo-1]-f) <= math.Abs(fracs[lo]-f) {
		lo--
	}
	return lo
}

// minuteYSpan 以昨收为中心的**对称**值域：半量程 = 离昨收较远那一侧 × minutePadFactor，
// 再兜 minuteFlatPct（全天一个价时也不塌成 0）。prev<=0 → ok=false，
// 调用方退回「就按点的最小/最大」（没有昨收就没有 0 轴可谈，这条要在图上说出来）。
func minuteYSpan(prev, lo, hi float64) (float64, float64, bool) {
	if !(prev > 0) || math.IsNaN(lo) || math.IsNaN(hi) || math.IsInf(lo, 0) || math.IsInf(hi, 0) {
		return 0, 0, false
	}
	half := math.Max(math.Abs(hi-prev), math.Abs(prev-lo)) * minutePadFactor
	if floor := math.Abs(prev) * minuteFlatPct; half < floor {
		half = floor
	}
	if !(half > 0) {
		return 0, 0, false
	}
	return prev - half, prev + half, true
}

// minuteTicks 纵轴那五档：中心 ±half、±half/2、0（旧口 kk=[1,.5,0,-.5,-1]，charts.js:541）。
// 值域不是 minuteYSpan 出来的（没昨收那条退路）也照这个切，只是 0 轴不叫昨收。
func minuteTicks(mid, lo, hi float64) []float64 {
	half := (hi - lo) / 2
	if half <= 0 {
		return []float64{mid}
	}
	return []float64{mid + half, mid + half/2, mid, mid - half/2, mid - half}
}

// ---------- 读数文案（纯函数，能测就测） ----------

// chartPrice 价格文字：NaN → "—"。两位小数是 A股价格的习惯（指数的点位也一样）。
func chartPrice(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "—"
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// chartPct 百分比文字（调用方给口径：相对昨收、还是相对前一根收盘）。
func chartPct(pct float64) string {
	if math.IsNaN(pct) || math.IsInf(pct, 0) {
		return "—"
	}
	return fmt.Sprintf("%+.2f%%", pct)
}

// pctOf 相对基准的涨跌幅（%）。base<=0 或任一非有限 → NaN（调用方画成 "—"，不画 +0.00%）。
func pctOf(v, base float64) float64 {
	if base <= 0 || math.IsNaN(v) || math.IsInf(v, 0) || math.IsNaN(base) || math.IsInf(base, 0) {
		return math.NaN()
	}
	return (v/base - 1) * 100
}

// chartVol 量能文字：亿/万 两档（与旧口读数的量级习惯一致；单位口径是「手」，这里不改口径）。
func chartVol(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "—"
	}
	a := math.Abs(v)
	switch {
	case a >= 1e8:
		return fmt.Sprintf("%.2f亿", v/1e8)
	case a >= 1e4:
		return fmt.Sprintf("%.2f万", v/1e4)
	default:
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
}

// chartDayInt 20261113 → "2026-11-13"；认不出来 → "-"（日期是 int，脏值必须说出来别印 0000-00-00）。
func chartDayInt(d int) string {
	y, m, day := d/10000, (d/100)%100, d%100
	if y < 1900 || m < 1 || m > 12 || day < 1 || day > 31 {
		return "-"
	}
	return fmt.Sprintf("%04d-%02d-%02d", y, m, day)
}

// chartDayShort 20261113 → "11-13"（x 轴标签要短，年份在标题里已经给了）。
func chartDayShort(d int) string {
	y, m, day := d/10000, (d/100)%100, d%100
	if y < 1900 || m < 1 || m > 12 || day < 1 || day > 31 {
		return "-"
	}
	return fmt.Sprintf("%02d-%02d", m, day)
}

// estTextWidth 文字宽度粗估：CJK 约 1em、ASCII 约 0.55em。
// 只在 Painter.MeasureText 给出 0（不指望它，但留兜底）时用，见 charts.go 的 textW。
func estTextWidth(s string, size float32) float32 {
	var em float64
	for _, r := range s {
		if r < 0x80 {
			em += 0.55
		} else {
			em += 1.0
		}
	}
	return float32(em) * size
}

// ---------- 空态句子（这条口径不许退化：空的就必须说清为什么是空的） ----------

// errOf 结果里的 err 字段（present 侧约定：取数失败写 err 字符串）。
func errOf(res map[string]any) string {
	if res == nil {
		return ""
	}
	if e, ok := res["err"].(string); ok {
		return e
	}
	return ""
}

// minuteEmptyMsg 分时为什么是空的。res==nil（没选中行）与「有 res 但 points 空」是两回事，
// 前者要写「没选中行」，后者要把 err / src / date 原样写出来 —— 空着不说是最大的坑。
func minuteEmptyMsg(res map[string]any, s minuteSeries) string {
	if res == nil {
		return "没有分时数据：没选中行 / 站点不给分时 / 非交易时段"
	}
	rows := len(rowsOf(res["points"]))
	msg := ""
	if e := errOf(res); e != "" {
		msg = "分时取数失败：" + e
	}
	switch {
	case rows == 0 && msg == "":
		msg = "站点没返回分时点"
	case rows > 0 && len(s.P) < 2:
		if s.Dropped > 0 {
			msg = fmt.Sprintf("%d 个分时点里只有 %d 个能取到价格（其余 p 不是数，已跳过）", rows, len(s.P))
		} else {
			msg = fmt.Sprintf("只有 %d 个分时点（开盘前？），画不出折线", len(s.P))
		}
	}
	if msg == "" {
		msg = "没有分时数据"
	}
	return withTag(msg, res)
}

// klineEmptyMsg 日K 为什么是空的（同上：先说 err，再说「站点没返回 bars」）。
// skip 是这一拍**明知取不到就没去请求**的原因（见 Model.chartSkip）：
// 没有指数代码的那些概念行，说「站点不给日K」就是骗人。
func klineEmptyMsg(res map[string]any, s barSeries, skip string) string {
	if res == nil {
		if skip != "" {
			return "没有日K：" + skip
		}
		return "没有日K：没选中行 / 站点不给日K"
	}
	rows := len(rowsOf(res["bars"]))
	msg := ""
	if e := errOf(res); e != "" {
		msg = "日K 取数失败：" + e
	}
	switch {
	case rows == 0 && msg == "":
		msg = "站点没返回日K"
	case rows > 0 && len(s.C) < 2:
		if s.Dropped > 0 {
			msg = fmt.Sprintf("%d 根里只有 %d 根 OHLC 可用（丢了 %d 根：缺数或 h<l）", rows, len(s.C), s.Dropped)
		} else {
			msg = fmt.Sprintf("只有 %d 根日K：一根画不出蜡烛（至少要 2 根才有昨收）", len(s.C))
		}
	}
	if msg == "" {
		msg = "没有日K"
	}
	return withTag(msg, res)
}

// withTag 把出处线索（日期/来源/条数）缀在句尾；线索什么都没有就别缀，别拖一条「｜无日期/无来源」的尾巴。
func withTag(msg string, res map[string]any) string {
	tag := resTag(res)
	if tag == "无结果" || tag == "无日期/无来源" {
		return msg
	}
	return msg + "｜" + tag
}

// resTag 结果里的出处线索（src / date），空态和标题都用它，免得「画的是哪天」看不出来。
func resTag(res map[string]any) string {
	if res == nil {
		return "无结果"
	}
	parts := []string{}
	if d := intOf(res["date"]); d > 0 {
		parts = append(parts, "日期 "+chartDayInt(d))
	}
	if src, _ := res["src"].(string); src != "" {
		parts = append(parts, "源 "+src)
	}
	if n := len(rowsOf(res["points"])) + len(rowsOf(res["bars"])); n > 0 {
		parts = append(parts, fmt.Sprintf("%d 条", n))
	}
	if len(parts) == 0 {
		return "无日期/无来源"
	}
	return strings.Join(parts, " · ")
}

// droppedNote 画完之后补一句「丢了几个点」，别让人以为数据是完整的。
func droppedNote(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("（已跳过 %d 个坏点）", n)
}
