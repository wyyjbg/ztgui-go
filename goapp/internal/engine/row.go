package engine

import (
	"encoding/json"
	"strconv"
	"strings"
)

// FIELDS 是输出列名与列序，逐字照抄 Python 的 Monitor.FIELDS（CSV/XLSX/GUI 都按它）。
var FIELDS = []string{
	"date", "code", "name", "market", "status", "limit_up", "price", "chg_pct",
	"first_touch", "first_seal", "last_seal", "last_open", "open_times", "board_type",
	"seal_vol_hand", "seal_amount", "max_seal_amount", "seal_pct_floatmv", "turnover_pct",
	"float_mv", "amount", "lianban", "n_day_n_board", "lianban_src",
	"style_blocks", "style_blocks_full", "style_count", "concept_blocks", "concept_blocks_full",
	"concept_hot", "tdx_industry", "em_industry",
	"tick_first_touch", "tick_first_seal", "tick_opens", "seal_minutes", "seal_segments",
	"open_times_src", "first_seal_src", "obs_time", "reason",
}

// Row 一行盯盘状态。JSON 字段名与 Python 行字典完全一致（api 层可直接序列化给前端）。
//
// lianban 是 any：Python 里它既可能是 ”（未知）也可能是 int（连板数）。
// 时间列（first_seal/first_touch/last_seal/last_open/tick_*/obs_time）一律 'HH:MM:SS' 或 '-'。
type Row struct {
	Date           string  `json:"date"`
	Code           string  `json:"code"`
	Name           string  `json:"name"`
	Market         string  `json:"market"`
	Status         string  `json:"status"`
	LimitUp        float64 `json:"limit_up"`
	Price          float64 `json:"price"`
	ChgPct         float64 `json:"chg_pct"`
	FirstTouch     string  `json:"first_touch"`
	FirstSeal      string  `json:"first_seal"`
	LastSeal       string  `json:"last_seal"`
	LastOpen       string  `json:"last_open"`
	OpenTimes      int     `json:"open_times"`
	BoardTypeV     string  `json:"board_type"`
	SealVolHand    float64 `json:"seal_vol_hand"`
	SealAmount     float64 `json:"seal_amount"`
	MaxSealAmt     float64 `json:"max_seal_amount"`
	SealPctFloat   float64 `json:"seal_pct_floatmv"`
	TurnoverPct    float64 `json:"turnover_pct"`
	FloatMv        float64 `json:"float_mv"`
	Amount         float64 `json:"amount"`
	Lianban        any     `json:"lianban"`
	NDayNBoard     string  `json:"n_day_n_board"`
	LianbanSrc     string  `json:"lianban_src"`
	StyleBlocks    string  `json:"style_blocks"`
	StyleFull      string  `json:"style_blocks_full"`
	StyleCount     int     `json:"style_count"`
	ConceptBlocks  string  `json:"concept_blocks"`
	ConceptFull    string  `json:"concept_blocks_full"`
	ConceptHot     string  `json:"concept_hot"`
	TdxIndustry    string  `json:"tdx_industry"`
	EmIndustry     string  `json:"em_industry"`
	TickFirstTouch string  `json:"tick_first_touch"`
	TickFirstSeal  string  `json:"tick_first_seal"`
	TickOpens      int     `json:"tick_opens"`
	SealMinutes    int     `json:"seal_minutes"`
	SealSegments   string  `json:"seal_segments"`
	OpenTimesSrc   string  `json:"open_times_src"`
	FirstSealSrc   string  `json:"first_seal_src"`
	ObsTime        string  `json:"obs_time"`
	Reason         string  `json:"reason"`

	// ---- 非 FIELDS 列：引擎内部要用（Python 也把它们放在同一个字典里）----
	PrevClose float64      `json:"prev_close,omitempty"`
	Mkt       int          `json:"mkt,omitempty"`
	OpenPrice float64      `json:"open_price,omitempty"`
	Segs      []LimitSeg   `json:"_segs,omitempty"`
	BarsInfo  *LianbanInfo `json:"_barsinfo,omitempty"`
	TOld      string       `json:"_t_old,omitempty"`
	// OpensSrc 「开板」这个数是**谁数的**：'tick'（逐笔，秒级）/ 'minute'（当日 1 分钟分时，下限）。
	// 为什么不复用 41 列里的 `open_times_src`：那一段归 poll 状态机（`monitor.go:519-534` 每次数到
	// 一次开板就把它改成 'poll'），借过来会在界面上给分时数出来的数字挂个「盯盘轮询」的假标签。
	// 不进 41 列 CSV（与 `_segs` 同性质），但进 `RowMap` ⇒ 界面详情句拿得到。
	OpensSrc string `json:"_opens_src,omitempty"`
}

// Blank 新建一行，对应 Monitor._blank。状态字符串 'touch' 与 '-' 占位都原样保留。
func (m *Engine) Blank(code, name string, mkt int) *Row {
	return &Row{
		Date: m.Opts.Date, Code: code, Name: name, Mkt: mkt,
		Market: MKTEM[mkt],
		Status: "touch", LimitUp: 0, Price: 0, ChgPct: 0, PrevClose: 0,
		FirstTouch: "-", FirstSeal: "-", LastSeal: "-", LastOpen: "-", OpenTimes: 0,
		BoardTypeV: "-", SealVolHand: 0, SealAmount: 0, MaxSealAmt: 0,
		SealPctFloat: 0, TurnoverPct: 0, FloatMv: 0, Amount: 0,
		Lianban: "", NDayNBoard: "", LianbanSrc: "-",
		StyleBlocks: "-", StyleFull: "-", StyleCount: 0,
		ConceptBlocks: "-", ConceptFull: "-", ConceptHot: "-",
		TdxIndustry: "-", EmIndustry: "-",
		FirstSealSrc: "-", ObsTime: "-", Reason: "",
		TickFirstTouch: "-", TickFirstSeal: "-", TickOpens: 0,
		SealMinutes: 0, SealSegments: "-", OpenTimesSrc: "-",
	}
}

// MKTEM 市场号 → 交易所标签（Python 的 MKT_EM）。
var MKTEM = map[int]string{0: "SZ", 1: "SH", 2: "BJ"}

// MKTRev 是 MKTEM 的反向表（row_mkt / apply_precise 用）。
var MKTRev = map[string]int{"SZ": 0, "SH": 1, "BJ": 2}

// RowMkt 行上的市场号：优先 market 列，其次按代码前缀推。对应 Monitor.row_mkt。
func RowMkt(r *Row) int {
	if v, ok := MKTRev[r.Market]; ok {
		return v
	}
	return MarketOf(r.Code)
}

// Columns 输出这一行的 39 个 FIELDS 列（保持列序）。
func (r *Row) Columns() []any {
	return []any{
		r.Date, r.Code, r.Name, r.Market, r.Status, r.LimitUp, r.Price, r.ChgPct,
		r.FirstTouch, r.FirstSeal, r.LastSeal, r.LastOpen, r.OpenTimes, r.BoardTypeV,
		r.SealVolHand, r.SealAmount, r.MaxSealAmt, r.SealPctFloat, r.TurnoverPct,
		r.FloatMv, r.Amount, r.Lianban, r.NDayNBoard, r.LianbanSrc,
		r.StyleBlocks, r.StyleFull, r.StyleCount, r.ConceptBlocks, r.ConceptFull,
		r.ConceptHot, r.TdxIndustry, r.EmIndustry,
		r.TickFirstTouch, r.TickFirstSeal, r.TickOpens, r.SealMinutes, r.SealSegments,
		r.OpenTimesSrc, r.FirstSealSrc, r.ObsTime, r.Reason,
	}
}

// MarshalJSON 按 FIELDS 顺序输出 39 列（内部列不进 JSON，和 Python 的 CSV extrasaction='ignore' 一致）。
func (r Row) MarshalJSON() ([]byte, error) {
	return buildObject(FIELDS, r.Columns())
}

// MarshalFullJSON 输出 39 列 + 内部列（prev_close/mkt/open_price/_t_old/_segs/_barsinfo），
// 对应 Python save_state 把整个行字典 dump 出来的样子。
func (r Row) MarshalFullJSON() ([]byte, error) {
	segs := r.Segs
	if segs == nil {
		segs = []LimitSeg{}
	}
	keys := append([]string{}, FIELDS...)
	keys = append(keys, "prev_close", "mkt", "open_price", "_t_old", "_segs", "_barsinfo")
	vals := append(r.Columns(), r.PrevClose, r.Mkt, r.OpenPrice, r.TOld, segs, r.BarsInfo)
	return buildObject(keys, vals)
}

func buildObject(keys []string, vals []any) ([]byte, error) {
	buf := strings.Builder{}
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		var v any
		if i < len(vals) {
			v = vals[i]
		}
		vb, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return []byte(buf.String()), nil
}

// UnmarshalJSON 读入 FIELDS 列，另外认 prev_close/mkt/open_price/_segs/_t_old（断点续跑/夹具都用它）。
func (r *Row) UnmarshalJSON(b []byte) error {
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	r.unmarshalMap(raw)
	return nil
}

func (r *Row) unmarshalMap(raw map[string]any) {
	s := func(k string) string {
		v, ok := raw[k]
		if !ok {
			return ""
		}
		return normCell(v)
	}
	num := func(k string) float64 {
		v, ok := raw[k]
		if !ok {
			return 0
		}
		return ofFloat(v)
	}
	intv := func(k string) int {
		v, ok := raw[k]
		if !ok {
			return 0
		}
		return int(ofFloat(v))
	}
	strPtr := func(k string, dst *string) {
		if v, ok := raw[k]; ok {
			*dst = normCell(v)
		}
	}

	r.Date = s("date")
	r.Code = s("code")
	r.Name = s("name")
	r.Market = s("market")
	r.Status = s("status")
	r.LimitUp = num("limit_up")
	r.Price = num("price")
	r.ChgPct = num("chg_pct")
	strPtr("first_touch", &r.FirstTouch)
	strPtr("first_seal", &r.FirstSeal)
	strPtr("last_seal", &r.LastSeal)
	strPtr("last_open", &r.LastOpen)
	r.OpenTimes = intv("open_times")
	strPtr("board_type", &r.BoardTypeV)
	r.SealVolHand = num("seal_vol_hand")
	r.SealAmount = num("seal_amount")
	r.MaxSealAmt = num("max_seal_amount")
	r.SealPctFloat = num("seal_pct_floatmv")
	r.TurnoverPct = num("turnover_pct")
	r.FloatMv = num("float_mv")
	r.Amount = num("amount")
	if v, ok := raw["lianban"]; ok {
		r.Lianban = lianbanValue(v)
	}
	strPtr("n_day_n_board", &r.NDayNBoard)
	strPtr("lianban_src", &r.LianbanSrc)
	strPtr("style_blocks", &r.StyleBlocks)
	strPtr("style_blocks_full", &r.StyleFull)
	r.StyleCount = intv("style_count")
	strPtr("concept_blocks", &r.ConceptBlocks)
	strPtr("concept_blocks_full", &r.ConceptFull)
	strPtr("concept_hot", &r.ConceptHot)
	strPtr("tdx_industry", &r.TdxIndustry)
	strPtr("em_industry", &r.EmIndustry)
	strPtr("tick_first_touch", &r.TickFirstTouch)
	strPtr("tick_first_seal", &r.TickFirstSeal)
	r.TickOpens = intv("tick_opens")
	r.SealMinutes = intv("seal_minutes")
	strPtr("seal_segments", &r.SealSegments)
	strPtr("open_times_src", &r.OpenTimesSrc)
	strPtr("first_seal_src", &r.FirstSealSrc)
	strPtr("obs_time", &r.ObsTime)
	strPtr("reason", &r.Reason)

	// 内部列
	r.PrevClose = num("prev_close")
	r.Mkt = intv("mkt")
	r.OpenPrice = num("open_price")
	strPtr("_t_old", &r.TOld)
	strPtr("_opens_src", &r.OpensSrc)
	if v, ok := raw["_segs"]; ok {
		bs, err := json.Marshal(v)
		if err == nil {
			var segs []LimitSeg
			if json.Unmarshal(bs, &segs) == nil {
				r.Segs = segs
			}
		}
	}
}

// lianbanValue 保持 Python 的联合类型：整数就留整数，否则留字符串。
func lianbanValue(v any) any {
	switch x := v.(type) {
	case nil:
		return ""
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i)
		}
		return ofFloat(x)
	case float64:
		if x == float64(int64(x)) {
			return int(x)
		}
		return x
	case int:
		return x
	case string:
		if x == "" {
			return ""
		}
		if i, err := strconv.Atoi(x); err == nil {
			return i
		}
		return x
	}
	return v
}

// RowsJSON 把行数组转成「字段名与 Python 完全一致」的可序列化值，api 层直接 json.Marshal 即可。
func RowsJSON(rows []*Row) any { return rows }

// RowMap 把一行摊平成 map（含内部列），给调试/回放用。
func (r *Row) RowMap() map[string]any {
	out := map[string]any{}
	cols := r.Columns()
	for i, k := range FIELDS {
		out[k] = cols[i]
	}
	out["prev_close"] = r.PrevClose
	out["mkt"] = r.Mkt
	out["open_price"] = r.OpenPrice
	if len(r.Segs) > 0 {
		out["_segs"] = r.Segs
	}
	if r.OpensSrc != "" {
		out["_opens_src"] = r.OpensSrc // 开板这个数是谁数的（详情句要用，见 present/text.go）
	}
	return out
}

// ---------------- 板块归属（由 internal/blocks 实现，本包只依赖接口） ----------------

// Blocks 一只票的板块归属，字段对应 tdx_blocks.describe 的返回。
type Blocks struct {
	StyleAll   []string // 风格板块（去重后全部，列示时截断）
	ConceptAll []string // 概念板块（去重后全部）
	Industry   string   // 通达信行业名，缺省 '-'
	Market     string   // 'SZ'/'SH'/'BJ'/'?'
}

// BlocksProvider 代码 → 板块归属。blocks 同事的实现接上即可；为 nil 时相关列留占位符。
type BlocksProvider interface {
	BlocksOf(code string) Blocks
}

// ofFloat 把 JSON 里的任意标量转成 float64（bool 按 1/0，字符串按 Python float() 宽松处理）。
func ofFloat(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0
		}
		return f
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0
		}
		return f
	}
	return 0
}

// ToFloat 对应 Python 的 to_float(v, default)：空串/'-'/'None' 走默认值。
func ToFloat(v any, def float64) float64 {
	switch x := v.(type) {
	case nil:
		return def
	case string:
		s := strings.TrimSpace(x)
		if s == "" || s == "-" || s == "None" {
			return def
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return def
		}
		return f
	}
	return ofFloat(v)
}
