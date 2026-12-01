package engine

import (
	"encoding/csv"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dingpan/internal/blocks"
	"dingpan/internal/goldcmp"
)

// realBlocks 把真实板块数据（风格/概念/行业）接到引擎上。
// 首选 testdata 里的 **blocks_cache_20261113.json** —— 它是 tools\gen_go_golden_promo.py
// 与 e2e 夹具**同一轮**复制出来的板块宇宙，所以 concept_blocks/style_blocks/concept_hot
// 这类列才有可比性。仓库根的 tdx_blocks_cache.json 只当兜底（读的是 `blocks.LoadStaleCache`：
// 2026-12-01 起那是**本程序自己**由在线字节解析出来的缓存，Python 时代它会被客户端刷新而变，
// 2026-11-28 实测：安装目录 11-27 13:15 被客户端刷新后，拿仓库根那份当板块源假红 96 处）。
func realBlocks(t *testing.T) BlocksProvider {
	t.Helper()
	cands := []string{goldcmp.Path(t, "blocks_cache_20261113.json"),
		goldcmp.Path(t, "probe_go_blocks_cache.json")}
	if wd, err := os.Getwd(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(wd))),
			"tdx_blocks_cache.json"))
	}
	for _, p := range cands {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		d, _, err := blocks.LoadStaleCache(p)
		if err != nil || d == nil {
			continue
		}
		t.Logf("板块宇宙：%s（GN %d / FG %d）", filepath.Base(p), len(d.Blocks["GN"]), len(d.Blocks["FG"]))
		return &blocksAdapter{d: d, max: 5}
	}
	return nil
}

type blocksAdapter struct {
	d   *blocks.Data
	max int
}

func (b *blocksAdapter) BlocksOf(code string) Blocks {
	m := blocks.Describe(code, b.d, b.max)
	s := func(k string) string { v, _ := m[k].(string); return v }
	sl := func(k string) []string { v, _ := m[k].([]string); return v }
	return Blocks{StyleAll: sl("style_all"), ConceptAll: sl("concept_all"),
		Industry: s("industry"), Market: s("market")}
}

// ---------------------------------------------------------------------------
// 端到端回归：Python 发布的当日状态 + 当日 CSV ↔ Go 的 LoadState + RowsForOutput
//   夹具：testdata/golden/e2e_state_20261113.json（Monitor.save_state 全量）
//         testdata/golden/e2e_zt_20261113.csv  （Python 写的 41 列 CSV，utf-8-sig）
// ---------------------------------------------------------------------------

func TestE2EStateToCSV(t *testing.T) {
	statePath := goldcmp.Path(t, "e2e_state_20261113.json")
	csvPath := goldcmp.Path(t, "e2e_zt_20261113.csv")
	if _, err := os.Stat(statePath); err != nil {
		t.Skipf("缺夹具 %s", statePath)
	}
	if _, err := os.Stat(csvPath); err != nil {
		t.Skipf("缺夹具 %s", csvPath)
	}
	// OutDir 指到临时目录的拷贝，绝不写脏 Python 原文件
	dir := t.TempDir()
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("读状态夹具: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("解析状态夹具: %v", err)
	}
	date := strings.Trim(normCell(top["date"]), `"`)
	if date == "" {
		date = "20261113"
	}
	if err := os.WriteFile(filepath.Join(dir, "state_"+date+".json"), raw, 0o644); err != nil {
		t.Fatalf("写临时状态: %v", err)
	}

	bl := realBlocks(t)
	if bl == nil {
		t.Skip("没有板块数据（probe_go_blocks_cache.json / tdx_blocks_cache.json 都读不到）")
	}
	m := New(DefaultOptions())
	m.Opts.Date = date
	m.Opts.OutDir = dir
	m.Opts.Fresh = false
	m.Bl = bl
	m.Now = fixedClock
	if err := m.LoadState(); err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if len(m.State) == 0 {
		t.Fatalf("LoadState 后状态为空")
	}
	rows := m.RowsForOutput()

	f, err := os.Open(csvPath)
	if err != nil {
		t.Fatalf("打开 CSV: %v", err)
	}
	defer f.Close()
	rdr := csv.NewReader(f)
	rdr.FieldsPerRecord = -1
	recs, err := rdr.ReadAll()
	if err != nil {
		t.Fatalf("读 CSV: %v", err)
	}
	if len(recs) < 2 {
		t.Fatalf("CSV 没有数据行")
	}
	header := []string{}
	for i, h := range recs[0] {
		if i == 0 {
			h = strings.TrimPrefix(h, "\ufeff")
		}
		header = append(header, h)
	}
	if strings.Join(header, ",") != strings.Join(FIELDS, ",") {
		t.Errorf("CSV 列名/列序与 engine.FIELDS 不一致\ngolden=%v\ngot  =%v", header, FIELDS)
	}
	if len(recs)-1 != len(rows) {
		t.Fatalf("行数不一致：CSV=%d Go=%d", len(recs)-1, len(rows))
	}

	idx := map[string]int{}
	for i, h := range header {
		idx[h] = i
	}
	bad := 0
	perCol := map[string]int{}
	for ri, rec := range recs[1:] {
		cols := rows[ri].Columns()
		for ci, key := range header {
			if ci >= len(rec) {
				t.Errorf("行 %d 列 %s 缺字段", ri, key)
				bad++
				continue
			}
			if ci >= len(cols) {
				t.Errorf("Go 行缺列 %s", key)
				bad++
				continue
			}
			if ok, why := cmpCell(cols[ci], rec[ci]); !ok {
				if bad < 25 {
					t.Errorf("行%d %s(%s) %s", ri, rows[ri].Code, key, why)
				}
				perCol[key]++
				bad++
			}
		}
	}
	t.Logf("对拍行数=%d 列数=%d 不一致单元格=%d", len(recs)-1, len(header), bad)
	if bad > 0 {
		t.Errorf("端到端 CSV 对拍失败 %d 处（按列：%v）", bad, perCol)
	}

	// 五个历史回归点单独出断言：连板数 / 首封 / 开板次数 / 封单金额 / 概念风格
	regression := []struct {
		col    string
		what   string
		accept func(string) bool
	}{
		{"lianban", "连板数（曾出现「无 7709 时把连板清空」）", func(s string) bool {
			if s == "" {
				return true
			}
			_, err := strconv.Atoi(s)
			return err == nil
		}},
		{"first_seal", "首封时间（曾被 poll 污染成软件打开时刻；必须 HH:MM:SS）", func(s string) bool {
			return s == "-" || (len(s) == 8 && s[2] == ':' && s[5] == ':')
		}},
		{"open_times", "开板次数（炸板未回封曾恒为 0）", func(s string) bool {
			_, err := strconv.Atoi(s)
			return err == nil
		}},
		{"seal_amount", "封单金额（=涨停价×买一量×100）", func(s string) bool {
			_, err := strconv.ParseFloat(s, 64)
			return err == nil
		}},
		{"concept_blocks", "所属概念（按共现热度排序 + …(+N) 截断）", func(s string) bool {
			return s != ""
		}},
		{"style_blocks", "所属风格（同上）", func(s string) bool { return s != "" }},
	}
	for _, rg := range regression {
		ci, ok := idx[rg.col]
		if !ok {
			t.Errorf("CSV 缺列 %s", rg.col)
			continue
		}
		for ri, rec := range recs[1:] {
			if ci >= len(rec) {
				continue
			}
			if !rg.accept(rec[ci]) {
				t.Errorf("回归列 %s 行%d(%s) 值异常: %q —— %s", rg.col, ri,
					rows[ri].Code, rec[ci], rg.what)
			}
		}
	}

	// 炸板未回封（fall）必须出现在输出里：曾经的 bug 是整行被丢掉
	falls := 0
	for _, r := range rows {
		if r.Status == "fall" {
			falls++
		}
	}
	if falls == 0 {
		t.Errorf("输出里没有 fall 行（炸板未回封）——这是 20261112 的老 bug")
	}
	t.Logf("输出行 status 分布：fall=%d 总数=%d", falls, len(rows))
}

// cmpCell 按「数字按数值、字符串按字面」比一个单元格。
func cmpCell(got any, want string) (bool, string) {
	switch v := got.(type) {
	case nil:
		return want == "" || want == "None", "want=" + want
	case string:
		if v == want {
			return true, ""
		}
		return false, "want=" + strconv.Quote(want) + " got=" + strconv.Quote(v)
	case bool:
		w := "False"
		if v {
			w = "True"
		}
		return want == w, "want=" + want
	case float64:
		w, err := strconv.ParseFloat(strings.TrimSpace(want), 64)
		if err != nil {
			return false, "want 不是数字: " + want
		}
		if v == w {
			return true, ""
		}
		d := math.Abs(v - w)
		if d <= 1e-9 || d/math.Max(1, math.Abs(w)) <= 1e-9 {
			return true, ""
		}
		return false, "want=" + want + " got=" + strconv.FormatFloat(v, 'g', -1, 64)
	case int:
		w, err := strconv.Atoi(strings.TrimSpace(want))
		if err != nil {
			// CSV 里 Python 可能写成 '1.0'
			if f, err2 := strconv.ParseFloat(strings.TrimSpace(want), 64); err2 == nil &&
				f == float64(v) {
				return true, ""
			}
			return false, "want 不是整数: " + want
		}
		return w == v, "want=" + want
	case json.Number:
		f, _ := v.Float64()
		return cmpCell(f, want)
	}
	return false, "未知类型"
}
