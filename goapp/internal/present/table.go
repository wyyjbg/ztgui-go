package present

// 表格模型：table.js 的**去 DOM 版**（frontend/assets/table.js）。
//
// table.js 里跟「显示口径」有关的部分全是纯逻辑 —— 行签名、过滤、增量 upsert、
// 顺序维护、点列头排序、CSV 导出；跟 DOM 有关的只有「往 <td> 里塞什么」。
// 这里把前者搬过来（可单测），后者压成 Cell 这种**中性结构**：
// HTML 前端按它生成 <td class=...>，MyGo 前端按它画一行 —— 两边共用同一份判断。

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// Col 一列的定义。对齐 table.js 的列对象（t/w/num/align/cls/dec/titleOf/html）。
//
//	HTML  ← 语义化之后由前端决定；这里只给「该显示的文本 + 该上的样式 token」
//	Sem ← 特殊语义列（status / price / chg / divergent / reason / phase），
//	      这些列在 JS 里是 `html:` 回调，规则写在 Semantic* 函数里，别再在模板里写一遍
type Col struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Width   string `json:"w,omitempty"`        // 给前端的宽度提示（"78px"）；Go 侧不参与逻辑
	Align   string `json:"align,omitempty"`    // left / right / center（照 Python Treeview 的 anchor）
	Class   string `json:"cls,omitempty"`      // mono / wrap / dim …（多 token 用空格分隔）
	Num     bool   `json:"num,omitempty"`      // 右对齐 + 数字列
	Dec     *int   `json:"dec,omitempty"`      // 定点小数位（table.js 的 col.dec；当前列定义没用到，留着对齐）
	TitleOf string `json:"title_of,omitempty"` // 悬浮全文取哪个字段（"" = wrap 列取本列）
	Sem     string `json:"sem,omitempty"`      // 语义列名，见 Cell()
	// NumSort：这一列排序时**两边都试着认成数**（含 "+10.00" 这种带符号数串）。
	// 只有明确开闸的列才走这条路，cmpVals 的 JS 口径一个字节都不改（见 cmpNumStr）。
	// 不进 JSON：这是 Go 侧的比较提示，旧口那张表的列头本来不可点，用不着它。
	NumSort bool `json:"-"`
}

// Cell 一个单元格的渲染意图。
type Cell struct {
	Text  string `json:"text"`
	Class string `json:"class,omitempty"` // 「列类 + 值类」拼好的 token 串
	Title string `json:"title,omitempty"` // 悬浮全文（原生 tooltip / 原生 UI 的 detail）
	Mark  string `json:"mark,omitempty"`  // 语义标记：badge 名（sealed/touch/fall/S1…）或 "!"
	Empty bool   `json:"empty,omitempty"` // 该格不该画东西（如背离列为假）
}

// Grid 一张表：行数据 + 当前顺序 + 过滤 + 排序 + 选中。非并发安全（与 Engine 同规矩）。
type Grid struct {
	Cols    []Col
	Key     string // 主键字段（默认 code / concept / name）
	SortKey string
	SortAsc bool
	Filter  func(Row) bool

	data  map[string]Row
	order []string
	sel   string
}

func NewGrid(cols []Col, key string) *Grid {
	if key == "" {
		key = "code"
	}
	return &Grid{Cols: cols, Key: key, data: map[string]Row{}, order: nil}
}

// KeyOf 行的主键（JS: String(r[this.key])）。
func (g *Grid) KeyOf(r Row) string { return Str(r[g.Key]) }

// Sig 行签名（table.js `_sig`：按可见列拼一遍，\x01 分隔）。
// 增量刷新就靠它决定「这一行的单元格要不要重写」。
func (g *Grid) Sig(r Row) string {
	var b strings.Builder
	for _, c := range g.Cols {
		v := r[c.Key]
		if v != nil {
			b.WriteString(Str(v))
		}
		b.WriteByte(1)
	}
	return b.String()
}

func (g *Grid) pass(r Row) bool {
	if g.Filter == nil {
		return true
	}
	return g.Filter(r)
}

// SetAll 全量设定（首次 / 排序变了 / 过滤变了）。返回留下的行数。
func (g *Grid) SetAll(rows []Row) int {
	g.data = map[string]Row{}
	g.order = g.order[:0]
	for _, r := range rows {
		if !g.pass(r) {
			continue
		}
		k := g.KeyOf(r)
		g.data[k] = r
		g.order = append(g.order, k)
	}
	if g.SortKey != "" {
		g.Resort() // 全量刷新也要保住用户点出来的排序
	}
	return len(g.order)
}

// Upsert 增量更新（table.js `upsert`）。返回「真正变了/新增」的行数。
//
// 语义要点（都在 JS 里踩过坑）：
//   - data 先写（哪怕被过滤掉，选中行还要能取到）；
//   - 过滤掉的行要从显示里摘掉；
//   - 用户点过列头排序时，后端每轮推来的 order 只能**补新行**，不能把用户排序冲掉；
//   - 本轮 order 里没有的行要删掉。
func (g *Grid) Upsert(list []Row, order []string) int {
	changed := 0
	for _, r := range list {
		k := g.KeyOf(r)
		old, seen := g.data[k]
		g.data[k] = r
		if !g.pass(r) {
			g.Remove(k)
			continue
		}
		if !seen {
			g.order = append(g.order, k)
			changed++
			continue
		}
		if g.Sig(old) != g.Sig(r) {
			changed++ // 签名变了才重写单元格（JS: tr.dataset.sig !== _sig(r)）
		}
	}
	if len(order) > 0 {
		if g.SortKey != "" {
			// 只把本轮新出现的行补进顺序，其余照用户的排序
			known := map[string]bool{}
			for _, k := range g.order {
				known[k] = true
			}
			for _, k := range order {
				if _, ok := g.data[k]; ok && !known[k] {
					if g.pass(g.data[k]) {
						g.order = append(g.order, k)
						known[k] = true
					}
				}
			}
			g.Resort()
		} else {
			g.ApplyOrder(order)
		}
		want := map[string]bool{}
		for _, k := range order {
			want[k] = true
		}
		for _, k := range g.keysAll() {
			if !want[k] {
				g.Remove(k)
			}
		}
	} else {
		g.Resort()
	}
	return changed
}

// keysAll 当前 data 的全部键（删除本轮消失的行时用；对齐 JS 的 Array.from(nodes.keys())）。
func (g *Grid) keysAll() []string {
	out := make([]string, 0, len(g.data))
	for k := range g.data {
		out = append(out, k)
	}
	return out
}

func (g *Grid) indexOf(k string) (int, bool) {
	for i, x := range g.order {
		if x == k {
			return i, true
		}
	}
	return -1, false
}

// Remove 摘掉一行（显示层；data 里也一起删，与 JS 一致）。
func (g *Grid) Remove(k string) {
	if i, ok := g.indexOf(k); ok {
		g.order = append(g.order[:i], g.order[i+1:]...)
	}
	delete(g.data, k)
	if g.sel == k {
		g.sel = ""
	}
}

// ApplyOrder 按后端给的顺序重排；不在顺序里的行放末尾（不丢）。
func (g *Grid) ApplyOrder(order []string) {
	want := make([]string, 0, len(order))
	in := map[string]bool{}
	for _, k := range order {
		if _, ok := g.data[k]; ok && !in[k] {
			want = append(want, k)
			in[k] = true
		}
	}
	for _, k := range g.keysAll() {
		if !in[k] {
			want = append(want, k)
			in[k] = true
		}
	}
	g.order = want
}

// Sort 点列头：同一列翻转方向，换列默认降序（JS 的 sort()）。
func (g *Grid) Sort(k string) {
	if g.SortKey == k {
		g.SortAsc = !g.SortAsc
	} else {
		g.SortKey = k
		g.SortAsc = false
	}
	g.Resort()
}

// 字符串排序口径见 collate.go：**按拼音**（对齐浏览器 `localeCompare(_, 'zh')`，2026-11-30 定调）。
// 数字仍按数值比（与 JS 的 `va - vb` 一致），混合类型时数字优先。
// cmpVals 两个值的先后 —— **JS 口径**（table.js:只有两边都是数字才按数值比，混合退回文本）。
// 这条口径钉在 collate_test.go::TestCollateKindIsReported，别在这里顺手"改进"。
// 需要按数值比**字符串数**的列（走势表今日% 那种 PySigned 过的带符号串）走 cmpNumStr，
// 由列上 NumSort=true 明确开闸，不影响别的列。
func cmpVals(a, b any) int {
	na, aok := Num(a)
	nb, bok := Num(b)
	if aok && bok {
		switch {
		case na < nb:
			return -1
		case na > nb:
			return 1
		}
		return 0
	}
	return cmpStr(Str(a), Str(b))
}

// cmpNumStr 先试着**两边都认成数**（含 "+10.00" 这种带符号数串），认不出再退回 JS 口径。
//
// 为什么需要它：今日%/5日%/区间% 在 TrendRows 里是 PySigned 过的**字符串**（显示没问题），
// 按字典序比就会把 "-3.14" 排到 "+0.50" 后面（'-'=0x2D > '+'=0x2B），
// 还会让 "+10.00" 排在 "+7.00" 前面（逐字符 '1'<'7'）。2026-12-01「默认按今日% 排」要的
// 是数值序，所以这一列单独开闸（Col.NumSort）。空串不冒充 0（ParseFloat 不吃空串）；
// "09:40:00"、"1.2亿" 这类认不出数 → 行为与 cmpVals 完全一致。
func cmpNumStr(a, b any) int {
	na, aok := asNum(a)
	nb, bok := asNum(b)
	if aok && bok {
		switch {
		case na < nb:
			return -1
		case na > nb:
			return 1
		}
		return 0
	}
	return cmpVals(a, b)
}

// asNum 先按真数认（Num），不行再试**数字字符串**（ParseFloat 必须整串吃完）。
func asNum(v any) (float64, bool) {
	if n, ok := Num(v); ok {
		return n, true
	}
	s, ok := v.(string)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// colOf 按 Key 找列定义（排序要知道这一列开没开 NumSort）。
func (g *Grid) colOf(key string) (Col, bool) {
	for _, c := range g.Cols {
		if c.Key == key {
			return c, true
		}
	}
	return Col{}, false
}

// Resort 按当前 SortKey 重排（稳定排序，和 V8 一致）。
func (g *Grid) Resort() {
	if g.SortKey == "" {
		return
	}
	idx := map[string]int{}
	for i, k := range g.order {
		idx[k] = i
	}
	// 比较器按列选：默认是 JS 口径（cmpVals），列上开了 NumSort 才认数串（cmpNumStr）。
	cmp := cmpVals
	if c, ok := g.colOf(g.SortKey); ok && c.NumSort {
		cmp = cmpNumStr
	}
	sort.SliceStable(g.order, func(i, j int) bool {
		ra, rb := g.data[g.order[i]], g.data[g.order[j]]
		c := cmp(ra[g.SortKey], rb[g.SortKey])
		if c == 0 {
			return idx[g.order[i]] < idx[g.order[j]] // 稳定：保上一次的顺序
		}
		if g.SortAsc {
			return c < 0
		}
		return c > 0
	})
}

// Rows 当前显示顺序的行。
func (g *Grid) Rows() []Row {
	out := make([]Row, 0, len(g.order))
	for _, k := range g.order {
		if r, ok := g.data[k]; ok {
			out = append(out, r)
		}
	}
	return out
}

func (g *Grid) Count() int   { return len(g.data) }
func (g *Grid) Visible() int { return len(g.order) }
func (g *Grid) FirstKey() string {
	if len(g.order) == 0 {
		return ""
	}
	return g.order[0]
}
func (g *Grid) Has(k string) bool { _, ok := g.data[k]; return ok }
func (g *Grid) Selected() Row     { return g.data[g.sel] }
func (g *Grid) SelKey() string    { return g.sel }
func (g *Grid) Select(k string)   { g.sel = k }

// Cells 一行的单元格意图（列顺序 = Cols 顺序）。前端的渲染层只该消费这个。
func (g *Grid) Cells(r Row) []Cell {
	out := make([]Cell, 0, len(g.Cols))
	for _, c := range g.Cols {
		out = append(out, g.Cell(c, r))
	}
	return out
}

// Cell 单元格的文本 + 样式 token（对齐 _colCls + 值着色 + _titleOf + `html:` 回调）。
func (g *Grid) Cell(c Col, r Row) Cell {
	v := r[c.Key]
	cl := colCls(c)
	cell := Cell{}
	valueCls := "" // 值着色（up/down），与列类分开
	switch c.Sem {
	case "status":
		cell.Mark, cell.Text = StatusClass(r), StatusLabel(r)
	case "price":
		cell.Text, valueCls = F2(v), ChgClass(r)
	case "chg":
		cell.Text, valueCls = Pct(v, true), PctClass(v)
	case "divergent":
		if truthy(v) {
			cell.Mark, cell.Text = "!", "!"
		} else {
			cell.Empty = true
		}
	case "reason":
		cell.Text = Str(v)
		if q := Str(r["qtext"]); q != "" {
			cell.Title = cell.Text + " ｜ " + q
		}
	case "phase":
		cell.Mark, cell.Text = Str(v), Str(v)
	case "kind":
		// 走势表的「类型」列（2026-12-02 三类板块合并）：wire 层给的是口径码
		// （concept/style/industry，界面拿它决定去查哪张表找指数码），这里只负责显示成人话。
		cell.Text = KindLabel(Str(v))
	case "wan":
		cell.Text = Wan(v)
	case "f2":
		cell.Text = F2(v)
	case "pct":
		// 相位表的 chg/chg5/dd5：只有 pct(v,true)，**没有** up/down 着色（与个股表不同）
		cell.Text = Pct(v, true)
	case "heat":
		// 走势表的「今日%」（2026-12-01 用户要求：默认按它排 + 动态色块）。
		// 这一层的口径只有两件事：文本照旧、class 给方向（up/down）——
		//   * 到这儿值多半**已经是 TrendRows 里 PySigned 过的带符号串**（"+0.50"），
		//     原样印，不再二次格式化（改了就和旧口对不上）；
		//   * 万一送来的是**数**（别的调用方、测试），补成同样的带符号口径（Signed2），
		//     两条路出来的字一模一样；
		//   * 空/缺 → "-" 且**不给方向**：没数不许画成"持平"。
		// 那块深浅随幅度变的底色归界面（uiapp/theme.go::heatOf），这里只发意图。
		if v == nil || isUndef(v) {
			cell.Text = "-"
		} else if n, ok := Num(v); ok {
			cell.Text, valueCls = Signed2(n), PctClass(n)
		} else if s := Str(v); s != "" {
			cell.Text = s
			if n2, ok2 := Coerce(s); ok2 {
				valueCls = PctClass(n2)
			}
		} else {
			cell.Text = "-"
		}
	case "round":
		cell.Text = RoundIntStr(v)
	case "opens":
		// 「开板」：负数 = **今天没数过**（逐笔和分时都没给东西），印 `-` 而不是 0。
		// 0 的读法是"数过了，一次没开板"，两者不能混（engine 的 unknownOpens）。
		if n, ok := Num(v); ok && n < 0 {
			cell.Text = "-"
		} else {
			cell.Text = DefFmt(v, c.Dec) // 非负：与无 Sem 时完全一致（千分位），不改既有对拍口径
		}
	case "raw":
		// hotCols 的 codes：String(v ?? '')，空值显示空串而不是 '-'
		cell.Text = Str(v)
	default:
		cell.Text = DefFmt(v, c.Dec)
	}
	cell.Class = strings.TrimSpace(join(cl, valueCls))
	if cell.Title == "" {
		cell.Title = titleOf(c, r, v)
	}
	return cell
}

// 行级样式（app.js 的 rowClass：整行按状态着色）。
func RowClass(r Row) string {
	switch Str(r["status"]) {
	case "sealed":
		return "rk-sealed"
	case "touch":
		return "rk-touch"
	}
	return "rk-fall"
}

func join(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + " " + b
}

func colCls(c Col) string {
	var parts []string
	if c.Num || c.Align == "right" {
		parts = append(parts, "num")
	}
	if c.Align == "center" {
		parts = append(parts, "ctr")
	}
	if c.Class != "" {
		parts = append(parts, c.Class)
	}
	return strings.Join(parts, " ")
}

func titleOf(c Col, r Row, v any) string {
	if c.TitleOf != "" {
		return Str(r[c.TitleOf])
	}
	if strings.Contains(c.Class, "wrap") {
		return Str(v)
	}
	return ""
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != "" && x != "0" && x != "false"
	}
	n, ok := Num(v)
	return ok && n != 0
}

// CSV = table.js `csv()`：带引号转义（""  doubling）、CRLF 行尾、当前显示顺序。
// 界面「导出 CSV」按钮用的就是它（41 列那个 CSV 走引擎侧的 engine.FIELDS，另一条路）。
func (g *Grid) CSV() string {
	head := make([]string, 0, len(g.Cols))
	for _, c := range g.Cols {
		head = append(head, `"`+strings.ReplaceAll(c.Title, `"`, `""`)+`"`)
	}
	lines := []string{strings.Join(head, ",")}
	for _, r := range g.Rows() {
		cells := make([]string, 0, len(g.Cols))
		for _, c := range g.Cols {
			v := r[c.Key]
			s := ""
			if v != nil {
				s = Str(v)
			}
			cells = append(cells, `"`+strings.ReplaceAll(s, `"`, `""`)+`"`)
		}
		lines = append(lines, strings.Join(cells, ","))
	}
	return strings.Join(lines, "\r\n")
}
