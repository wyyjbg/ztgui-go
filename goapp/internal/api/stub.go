package api

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"sort"
	"sync"
	"time"

	"dingpan/internal/tdx"
)

// StubSource 是 P0 的最小可用取数器：连站点 → 抓证券列表 → 全市场五档扫描 → 涨停/涨幅榜。
//
// 它的定位是「协议 + 推送链路」的可运行验证（对应工作表里的 P0 spike）：
// 引擎包 internal/engine 到位后，App 会切到真正的 Monitor，StubSource 保留给冒烟测试。
type StubSource struct {
	cfg Config

	netMu      sync.Mutex
	workers    sync.WaitGroup
	cancel     context.CancelFunc
	mu         sync.Mutex
	cli        *tdx.Client
	universe   []tdx.CodeReq
	names      map[string]string
	rows       map[string]map[string]any
	scan       []map[string]any // 本轮全市场快照（涨幅榜用）
	status     map[string]any
	mode       string
	running    bool
	round      uint64
	firstSeal  map[string]string
	firstTouch map[string]string
	openCount  map[string]int
	lastSeen   map[string]bool
}

// NewStubSource 构造。
func NewStubSource(cfg Config) *StubSource {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 80
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 2000
	}
	if cfg.Mode == "" {
		cfg.Mode = "full"
	}
	return &StubSource{
		cfg:        cfg,
		names:      map[string]string{},
		rows:       map[string]map[string]any{},
		status:     map[string]any{"running": false, "mode": cfg.Mode},
		mode:       cfg.Mode,
		firstSeal:  map[string]string{},
		firstTouch: map[string]string{},
		openCount:  map[string]int{},
		lastSeen:   map[string]bool{},
	}
}

// SetMode 切换模式（full/zt/off）。
func (s *StubSource) SetMode(mode string) {
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}

// Mode 当前模式。
func (s *StubSource) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// Start 连接 + 抓列表 + 起循环。
func (s *StubSource) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.running = true
	s.mu.Unlock()

	if err := s.connect(); err != nil {
		s.Stop()
		s.setStatus(map[string]any{"running": false, "err": err.Error()})
		return err
	}
	s.workers.Go(func() { s.loop(ctx) })
	return nil
}

// Stop 停循环（连接留着复用）。
func (s *StubSource) Stop() {
	s.mu.Lock()
	s.running = false
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.mu.Unlock()
	s.workers.Wait()
	s.closeSource()
}

func (s *StubSource) closeSource() {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	s.mu.Lock()
	c := s.cli
	s.cli = nil
	s.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (s *StubSource) connect() error {
	s.mu.Lock()
	cli := s.cli
	s.mu.Unlock()
	if cli != nil {
		return nil
	}
	var c *tdx.Client
	if s.cfg.Host != "" {
		c = tdx.NewClient(s.cfg.Host, s.cfg.Port, 6*time.Second)
		if err := c.Connect(); err != nil {
			return fmt.Errorf("连接 %s 失败: %w", s.cfg.Host, err)
		}
	} else {
		c = tdx.ConnectBest(nil, 5*time.Second, true, 8)
		if c == nil {
			return fmt.Errorf("没有可用的 7709 站点")
		}
	}
	s.emitLog("已连接通达信行情站 " + c.Host + ":" + itoa(c.Port) + fmt.Sprintf("（握手 %.2fs）", c.Elapsed))

	n0 := c.SecurityNames(0, 40, 40000)
	n1 := c.SecurityNames(1, 40, 40000)
	univ := make([]tdx.CodeReq, 0, 6000)
	for code, name := range n0 {
		if isASZ(code) {
			univ = append(univ, tdx.CodeReq{Market: 0, Code: code})
			s.names[code] = name
		}
	}
	for code, name := range n1 {
		if isASH(code) {
			univ = append(univ, tdx.CodeReq{Market: 1, Code: code})
			s.names[code] = name
		}
	}
	sort.Slice(univ, func(i, j int) bool {
		if univ[i].Market != univ[j].Market {
			return univ[i].Market < univ[j].Market
		}
		return univ[i].Code < univ[j].Code
	})
	s.mu.Lock()
	s.cli = c
	s.universe = univ
	s.mu.Unlock()
	s.emitLog(fmt.Sprintf("证券列表就绪：A 股 %d 只（深 %d / 沪 %d）",
		len(univ), countMkt(univ, 0), countMkt(univ, 1)))
	return nil
}

func countMkt(v []tdx.CodeReq, m int) int {
	n := 0
	for _, x := range v {
		if x.Market == m {
			n++
		}
	}
	return n
}

// isASZ 深市 A 股：00 主板 / 30 创业板。
func isASZ(code string) bool {
	return len(code) == 6 && (code[:2] == "00" || code[:2] == "30")
}

// isASH 沪市 A 股：60 主板 / 68 科创板。
func isASH(code string) bool {
	return len(code) == 6 && (code[:2] == "60" || code[:2] == "68")
}

// LimitRate 涨跌停幅度：创业板/科创板 20%，ST 5%，其余 10%。
// （引擎包里会有更完整的口径：北交所 30%、新股不设限等。）
func LimitRate(code, name string) float64 {
	if len(code) >= 2 && (code[:2] == "30" || code[:2] == "68") {
		return 0.20
	}
	if name != "" && containsST(name) {
		return 0.05
	}
	return 0.10
}

func containsST(name string) bool {
	up := ""
	for _, r := range name {
		if r >= 'a' && r <= 'z' {
			up += string(r - 32)
		} else {
			up += string(r)
		}
	}
	return len(up) >= 2 && (up[:2] == "ST" || up[:4] == "*ST " || (len(up) >= 3 && up[:3] == "*ST"))
}

// LimitUpPrice 涨停价（与 Python 一致：四舍五入到分）。
func LimitUpPrice(prevClose float64, rate float64) float64 {
	if prevClose <= 0 {
		return 0
	}
	return tdx.PyRound(prevClose*(1+rate), 2)
}

func (s *StubSource) loop(ctx context.Context) {
	for {
		s.mu.Lock()
		running := s.running
		mode := s.mode
		interval := time.Duration(s.cfg.Interval) * time.Millisecond
		s.mu.Unlock()
		if !running || mode == "off" {
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		default:
		}
		t0 := time.Now()
		n, err := s.scanOnce()
		ms := time.Since(t0).Milliseconds()
		if err != nil {
			s.setStatus(map[string]any{"err": err.Error(), "scan_ms": ms})
			s.emitLog("扫描失败：" + err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			s.closeSource()
			_ = s.connect()
			continue
		}
		s.round++
		s.setStatus(map[string]any{
			"running": true, "mode": mode, "scan_ms": ms, "codes": n,
			"rows": len(s.Rows()), "round": s.round,
			"obs_time": time.Now().Format("15:04:05"),
			"site":     s.siteName(), "date": ymd(time.Now()),
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (s *StubSource) siteName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cli == nil {
		return "-"
	}
	return s.cli.Host + ":" + itoa(s.cli.Port)
}

// scanOnce 全市场五档扫描，返回扫到的只数。
func (s *StubSource) scanOnce() (int, error) {
	s.mu.Lock()
	cli := s.cli
	univ := s.universe
	s.mu.Unlock()
	if cli == nil || len(univ) == 0 {
		return 0, fmt.Errorf("未连接或列表为空")
	}
	now := time.Now().Format("15:04:05")
	scanned := 0
	var changed []map[string]any
	snap := make([]map[string]any, 0, len(univ))
	for i := 0; i < len(univ); i += s.cfg.BatchSize {
		end := i + s.cfg.BatchSize
		if end > len(univ) {
			end = len(univ)
		}
		s.netMu.Lock()
		qs, err := cli.Quotes(univ[i:end])
		s.netMu.Unlock()
		if err != nil {
			return scanned, err
		}
		scanned += len(qs)
		for _, q := range qs {
			prev := q.LastClose
			lim := LimitUpPrice(prev, LimitRate(q.Code, s.names[q.Code]))
			chg := 0.0
			if prev > 0 {
				chg = tdx.PyRound((q.Price/prev-1)*100, 2)
			}
			one := map[string]any{
				"code": q.Code, "name": s.names[q.Code], "mkt": q.Market,
				"price": q.Price, "prev_close": prev, "chg_pct": chg,
				"limit_up": lim, "open": q.Open, "high": q.High, "low": q.Low,
				"amount": q.Amount, "vol": q.Vol, "cur_vol": q.CurVol,
				"bid1": q.Bid1, "bid_vol1": q.BidVol1, "ask1": q.Ask1, "ask_vol1": q.AskVol1,
				"obs_time": now,
			}
			snap = append(snap, one)
			if lim > 0 && q.Price+0.004 >= lim {
				sealed := q.AskVol1 == 0 || q.Ask1 >= lim-0.004 && q.AskVol1 == 0
				_ = sealed
				row := s.touch(q.Code, one, lim, now)
				if row != nil {
					changed = append(changed, row)
				}
			} else if s.lastSeen[q.Code] {
				s.openCount[q.Code]++
				row := s.drop(q.Code, one, lim, now)
				if row != nil {
					changed = append(changed, row)
				}
			}
		}
	}
	s.mu.Lock()
	s.scan = snap
	s.mu.Unlock()
	if s.cfg.Emit != nil {
		if len(changed) > 0 {
			s.cfg.Emit("rows:delta", map[string]any{"ts": now, "upsert": changed})
		}
		s.cfg.Emit("rows:full", map[string]any{"ts": now, "rows": s.Rows()})
	}
	return scanned, nil
}

// touch 记一只新触板/封板的股票。
func (s *StubSource) touch(code string, one map[string]any, lim float64, now string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.rows[code]; !ok {
		if _, ok2 := s.firstTouch[code]; !ok2 {
			s.firstTouch[code] = now
		}
		if _, ok2 := s.firstSeal[code]; !ok2 {
			s.firstSeal[code] = now
		}
	}
	wasSealed := s.lastSeen[code]
	s.lastSeen[code] = true
	amt := 0.0
	if bv, ok := one["bid_vol1"].(int64); ok {
		if bp, ok2 := one["bid1"].(float64); ok2 {
			amt = bp * float64(bv) * 100.0
		}
	}
	row := map[string]any{
		"code": code, "name": one["name"], "mkt": one["mkt"], "status": "sealed",
		"price": one["price"], "prev_close": one["prev_close"], "chg_pct": one["chg_pct"],
		"limit_up": lim, "seal_amount": amt, "obs_time": now,
		"first_touch": s.firstTouch[code], "first_seal": s.firstSeal[code],
		"last_seal": now, "open_times": s.openCount[code],
		"first_seal_src": "poll", "lianban": "", "style_blocks": "-", "concept_blocks": "-",
	}
	s.rows[code] = row
	if s.cfg.Emit != nil && !wasSealed {
		kind := "首次封板"
		if s.openCount[code] > 0 {
			kind = "回封"
		}
		s.cfg.Emit("alert:seal", map[string]any{"time": now, "event": kind, "name": row["name"],
			"code": code, "price": row["price"], "seal_amount": amt})
	}
	return row
}

// drop 从涨停掉下来的股票（炸板）。
func (s *StubSource) drop(code string, one map[string]any, lim float64, now string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[code]
	if !ok {
		return nil
	}
	row = maps.Clone(row)
	s.rows[code] = row
	s.lastSeen[code] = false
	row["status"] = "fall"
	row["price"] = one["price"]
	row["chg_pct"] = one["chg_pct"]
	row["seal_amount"] = 0.0
	row["obs_time"] = now
	row["last_open"] = now
	row["open_times"] = s.openCount[code]
	return row
}

// Rows 当前全部输出行（按 status→seal_amount 排序，与 Python rows_for_output 同规则）。
func (s *StubSource) Rows() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]any, 0, len(s.rows))
	for _, r := range s.rows {
		out = append(out, maps.Clone(r))
	}
	order := map[string]int{"sealed": 0, "touch": 1, "fall": 2}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := order[strOf(out[i]["status"])], order[strOf(out[j]["status"])]
		if a != b {
			return a < b
		}
		return numF(out[i]["seal_amount"]) > numF(out[j]["seal_amount"])
	})
	return out
}

// TopMovers 本轮涨幅榜前 n（周末/休市时界面上得有东西看）。
func (s *StubSource) TopMovers(n int) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]map[string]any, len(s.scan))
	copy(cp, s.scan)
	sort.SliceStable(cp, func(i, j int) bool { return numF(cp[i]["chg_pct"]) > numF(cp[j]["chg_pct"]) })
	if n > len(cp) {
		n = len(cp)
	}
	return cp[:n]
}

// Status 最近一次状态。
func (s *StubSource) Status() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{}
	for k, v := range s.status {
		out[k] = v
	}
	return out
}

func (s *StubSource) setStatus(patch map[string]any) {
	s.mu.Lock()
	for k, v := range patch {
		s.status[k] = v
	}
	s.mu.Unlock()
	if s.cfg.Emit != nil {
		s.cfg.Emit("status", s.Status())
	}
}

func (s *StubSource) emitLog(text string) {
	if s.cfg.Emit == nil {
		return
	}
	s.cfg.Emit("log:line", map[string]any{"ts": time.Now().Format("15:04:05"), "level": "info", "text": text})
}

// ChartMinute 某天分时（0x0fb4，含当天）。
func (s *StubSource) ChartMinute(market int, code string, date int) map[string]any {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	s.mu.Lock()
	cli := s.cli
	s.mu.Unlock()
	if cli == nil {
		return map[string]any{"key": fmt.Sprintf("%d:%s", market, code), "points": []any{}, "err": "未连接"}
	}
	var pts []tdx.MinutePoint
	var err error
	if date == ymdInt(time.Now()) {
		pts, err = cli.MinuteAt(market, code, date)
	} else {
		pts, err = cli.MinuteAt(market, code, date)
	}
	out := make([]map[string]any, 0, len(pts))
	for _, p := range pts {
		out = append(out, map[string]any{"t": p.Time, "p": p.Price, "v": p.Vol})
	}
	res := map[string]any{"key": fmt.Sprintf("%d:%s", market, code), "mode": "minute", "points": out}
	if err != nil {
		res["err"] = err.Error()
	}
	return res
}

// ChartDay 日K（0x052d）。
func (s *StubSource) ChartDay(market int, code string, count int) map[string]any {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	s.mu.Lock()
	cli := s.cli
	s.mu.Unlock()
	if cli == nil {
		return map[string]any{"key": fmt.Sprintf("%d:%s", market, code), "bars": []any{}, "err": "未连接"}
	}
	if count <= 0 {
		count = 45
	}
	bars, err := cli.Bars(market, code, 9, 0, count, nil)
	out := make([]map[string]any, 0, len(bars))
	for _, b := range bars {
		d := b.D
		out = append(out, map[string]any{"d": d, "o": b.O, "h": b.H, "l": b.L, "c": b.C,
			"v": b.Vol, "a": b.Amount, "up": b.Up, "down": b.Down})
	}
	res := map[string]any{"key": fmt.Sprintf("%d:%s", market, code), "mode": "day", "bars": out}
	if err != nil {
		res["err"] = err.Error()
	}
	return res
}

// Smoke 无界面冒烟：连接 → 抓列表 → 扫一轮 → 取一次日K/分时，把结果写进 w。
// 用途：CI/命令行验证「协议 + 取数 + 推送」链路，不依赖 WebView。
func (s *StubSource) Smoke(w io.Writer) error {
	fmt.Fprintf(w, "[1/5] 连接站点…\n")
	if err := s.connect(); err != nil {
		return err
	}
	s.mu.Lock()
	cli, univ := s.cli, s.universe
	s.mu.Unlock()
	fmt.Fprintf(w, "[1/5] 站点 %s:%d 握手 %.2fs，A 股 %d 只\n", cli.Host, cli.Port, cli.Elapsed, len(univ))
	t0 := time.Now()
	n, err := s.scanOnce()
	if err != nil {
		return fmt.Errorf("扫描失败: %w", err)
	}
	fmt.Fprintf(w, "[2/5] 全市场五档扫描 %d 只，耗时 %.2fs，涨停/触板 %d 只\n",
		n, time.Since(t0).Seconds(), len(s.Rows()))
	for _, r := range s.Rows()[:min(5, len(s.Rows()))] {
		fmt.Fprintf(w, "      %s %-8s 现价 %8.2f 涨停价 %8.2f 封单 %12.0f 首封 %s\n",
			r["code"], strOf(r["name"]), numOr(r["price"]), numOr(r["limit_up"]), numOr(r["seal_amount"]), strOf(r["first_seal"]))
	}
	t0 = time.Now()
	bars := s.ChartDay(1, "600519", 45)
	nb := len(bars["bars"].([]map[string]any))
	fmt.Fprintf(w, "[3/5] 日K 600519：%d 根，%.2fs，最后一根 %v\n", nb, time.Since(t0).Seconds(),
		lastOf(bars["bars"].([]map[string]any)))
	t0 = time.Now()
	mins := s.ChartMinute(1, "600519", ymdInt(time.Now()))
	fmt.Fprintf(w, "[4/5] 分时 600519：%d 点，%.2fs\n", len(mins["points"].([]map[string]any)), time.Since(t0).Seconds())
	t0 = time.Now()
	b2 := s.ChartDay(1, "880904", 45)
	list := b2["bars"].([]map[string]any)
	fmt.Fprintf(w, "[5/5] 板块指数 880904：%d 根，%.2fs，最后一根 %v\n",
		len(list), time.Since(t0).Seconds(), lastOf(list))
	s.Stop()
	return nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func lastOf(v []map[string]any) map[string]any {
	if len(v) == 0 {
		return nil
	}
	return v[len(v)-1]
}

func numOr(v any) float64 {
	f := numF(v)
	if math.IsNaN(f) {
		return 0
	}
	return f
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func numF(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return math.NaN()
}

func ymd(t time.Time) int { return ymdInt(t) }

func ymdInt(t time.Time) int {
	return t.Year()*10000 + int(t.Month())*100 + t.Day()
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [24]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
