package engine

// ---------------------------------------------------------------------------
// pool_scan_test.go —— 全市场涨停池的**续扫**与**并行**（2026-12-01）
//
// 现场：昨日涨停池取不到 ⇒ 晋级率曲线整页空白。两处叠在一起的死结
// （只有一条会话串行扫、一遍扫不完就整份丢掉）写在 pool_scan.go 的文件头。
// 这两条各钉一条测试，外加「会话全断 ⇒ 进度清零」这条防呆。
// ---------------------------------------------------------------------------

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"dingpan/internal/tdx"
)

// slowPoolSrc 每次问答都留一点真实耗时（wall 到点要用真的墙钟），
// 并且把**每只代码被问过几次**记下来：续扫对不对，就看这个数是不是 1。
type slowPoolSrc struct {
	mu      sync.Mutex
	calls   map[string]int
	delay   time.Duration
	wantErr string // 非空 = 一只都问不到（会话断掉的形状）
}

func newSlowSrc(delay time.Duration) *slowPoolSrc {
	return &slowPoolSrc{calls: map[string]int{}, delay: delay}
}

func (s *slowPoolSrc) Bars(market int, code string, category, start, count int) ([]tdx.Bar, error) {
	s.mu.Lock()
	s.calls[code]++
	if s.wantErr != "" {
		err := fmt.Errorf("%s", s.wantErr)
		s.mu.Unlock()
		return nil, err
	}
	delay := s.delay
	s.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	// 两根：昨收 10.0 → 当日 11.0 正好 +10%（主板涨停）。只给一根的话 `LianbanFromBars`
	// 没有昨收可比较，池子会是空的，测不到「发布」这一步。
	return []tdx.Bar{
		{D: "20261111", O: 9.5, H: 10, L: 9.4, C: 10, Vol: 90, Amount: 900},
		{D: "20261112", O: 10, H: 11, L: 10, C: 11, Vol: 100, Amount: 1100},
	}, nil
}

func (s *slowPoolSrc) asked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c > 0 {
			n++
		}
	}
	return n
}

func (s *slowPoolSrc) maxCalls() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	best, who := 0, ""
	for c, n := range s.calls {
		if n > best {
			best, who = n, c
		}
	}
	return best, who
}

// MinuteAt/HistoryTicks/Quotes：这条路径用不到，给空实现就够（Source 接口要齐）。
func (s *slowPoolSrc) MinuteAt(market int, code string, date int) ([]tdx.MinutePoint, error) {
	return nil, nil
}
func (s *slowPoolSrc) HistoryTicks(market int, code string, date, maxRows int) ([]tdx.Tick, error) {
	return nil, nil
}
func (s *slowPoolSrc) Quotes(pairs []tdx.CodeReq) ([]tdx.Quote, error) { return nil, nil }

func poolCodes(n int) []CodeMkt {
	out := make([]CodeMkt, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, CodeMkt{Code: fmt.Sprintf("60%04d", i), Mkt: 1})
	}
	return out
}

// TestPoolScanResumesWhereItStopped 一遍扫不完（墙钟到点）时**不许**把进度丢掉：
// 下一遍只扫剩下的，问过的不再重问。以前是 `if !meta.Partial` 才写缓存 ⇒
// 半份连内存都不留，下一遍从第一只重来，慢站点上永远到不了终点。
func TestPoolScanResumesWhereItStopped(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	src := newSlowSrc(3 * time.Millisecond)
	m.Src = src
	codes := poolCodes(200) // 200 只 × 3ms ≈ 0.6 秒：第一遍只给 60 毫秒，必然扫不完

	_, meta := m.scanPool(codes, []string{"20261112"}, 45, PoolGap, PoolWindow, 1, 0.06)
	if !meta.Partial {
		t.Fatalf("第一遍应当被判 partial（墙钟 0.06 秒 / 单只 3 毫秒 / 200 只），meta=%+v", meta)
	}
	asked1 := src.asked()
	if asked1 == 0 || asked1 >= len(codes) {
		t.Fatalf("第一遍问了 %d 只，不在 (0,200) 区间，测试前提没了", asked1)
	}
	if meta.Got == 0 {
		t.Errorf("第一遍问到的那些至少要有日线结果（meta.Got=%d）", meta.Got)
	}
	if _, ok := m.poolProg["20261112"]; !ok {
		t.Fatalf("一遍扫不完必须留下续扫进度（不然下一遍又从第一只开始）")
	}

	_, meta = m.scanPool(codes, []string{"20261112"}, 45, PoolGap, PoolWindow, 1, 10)
	if meta.Partial {
		t.Fatalf("第二遍该扫完，却还是 partial：meta=%+v", meta)
	}
	if got, who := src.maxCalls(); got > 1 {
		t.Errorf("续扫坏了：%s 被问了 %d 次（问过的不该重问）", who, got)
	}
	if src.asked() != len(codes) {
		t.Errorf("两遍加起来应当覆盖 %d 只，实际 %d", len(codes), src.asked())
	}
	// meta.Got 是**这一遍**的数（不是累计）：第二遍只该问剩下的那些。
	if meta.Got != len(codes)-asked1 {
		t.Errorf("第二遍应当只问剩下的 %d 只并全部答上，实际 Got=%d（第一遍问了 %d）", len(codes)-asked1, meta.Got, asked1)
	}
	if _, ok := m.poolProg["20261112"]; ok {
		t.Errorf("扫完就该把续扫进度清掉，还留着")
	}
}

// TestPoolScanStateSurvivesRestart 续扫进度**落盘 + 读回**：换了进程也不重问。
// 现场（2026-12-01）：今天六次启动就从零重扫六遍 5,593 只日线，每遍 240 秒站点时间，
// 而且全压在开盘最忙的时候 —— 账本以前只在扫完那一刻才变成可用的池。
func TestPoolScanStateSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	m := newEngineFor("20261113", nil, nil)
	m.Opts.CacheDir = dir
	src := newSlowSrc(3 * time.Millisecond)
	m.Src = src
	codes := poolCodes(200)

	if _, meta := m.scanPool(codes, []string{"20261112"}, 45, PoolGap, PoolWindow, 1, 0.06); !meta.Partial {
		t.Fatalf("第一遍应当 partial（0.06 秒墙钟 / 单只 3 毫秒 / 200 只）")
	}
	asked1 := src.asked()
	if asked1 == 0 || asked1 >= len(codes) {
		t.Fatalf("第一遍问了 %d 只，不在 (0,200) 区间，测试前提没了", asked1)
	}
	if _, err := os.Stat(filepath.Join(dir, "zt_pool_scan_state.json")); err != nil {
		t.Fatalf("一遍没扫完就该把续扫账本落盘，否则重启又是从零开始：%v", err)
	}
	// 半份池**不许**进与 Python 共用那份缓存（残缺当结论比空白更坏）
	if _, err := os.Stat(filepath.Join(dir, POOLCacheFile)); err == nil {
		t.Errorf("没扫完就写了 %s：半份分母会被当成当天的池", POOLCacheFile)
	}

	// 假一个新进程：同样的参数，先读账本，再扫剩下
	m2 := newEngineFor("20261113", nil, nil)
	m2.Opts.CacheDir = dir
	src2 := newSlowSrc(0)
	m2.Src = src2
	if err := m2.LoadPoolScanState(); err != nil {
		t.Fatalf("读账本失败：%v", err)
	}
	if _, ok := m2.poolProg["20261112"]; !ok {
		t.Fatalf("续扫账本没读回来（CacheDir=%s）", dir)
	}
	if _, meta2 := m2.scanPool(codes, []string{"20261112"}, 45, PoolGap, PoolWindow, 1, 10); meta2.Partial {
		t.Fatalf("第二遍该扫完：%+v", meta2)
	}
	if src2.asked() != len(codes)-asked1 {
		t.Errorf("重启后问了 %d 只，只该问剩下的 %d 只 ⇒ 账本没接上", src2.asked(), len(codes)-asked1)
	}
	if _, ok := m2.poolProg["20261112"]; ok {
		t.Errorf("扫完了还留着续扫进度（该清账）")
	}
	// 清账也要落到盘上：下一次启动不该再看见这一天的进度
	m3 := newEngineFor("20261113", nil, nil)
	m3.Opts.CacheDir = dir
	if err := m3.LoadPoolScanState(); err != nil {
		t.Fatalf("%v", err)
	}
	if len(m3.poolProg) != 0 {
		t.Errorf("扫完那天还留着进度：%d 条", len(m3.poolProg))
	}
}

// TestPoolScanParallelUsesItsOwnConnections 并行度真的生效：每个分片各一条会话
// （`PoolDial`），互不抢锁；合并后的 meta 是全市场的数。
func TestPoolScanParallelUsesItsOwnConnections(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	var mu sync.Mutex
	sources := []*slowPoolSrc{}
	m.PoolDial = func() Source {
		mu.Lock()
		defer mu.Unlock()
		s := newSlowSrc(0) // 并行这条不靠延时，靠分片本身
		sources = append(sources, s)
		return s
	}
	codes := poolCodes(40)
	_, meta := m.scanPool(codes, []string{"20261112"}, 45, PoolGap, PoolWindow, 4, 10)
	if meta.Threads != 4 {
		t.Errorf("meta.Threads 应当报真实并行度，得 %d", meta.Threads)
	}
	mu.Lock()
	nSrc := len(sources)
	total := 0
	for _, s := range sources {
		total += s.asked()
	}
	mu.Unlock()
	if nSrc != 4 {
		t.Errorf("应当拨 4 条独立会话，实际 %d 条", nSrc)
	}
	if total != len(codes) {
		t.Errorf("四个分片加起来应当覆盖 %d 只，实际 %d", len(codes), total)
	}
	if meta.Partial {
		t.Errorf("都答得快，不该 partial：%+v", meta)
	}
}

// TestPoolScanRetriesFailedAsks 请求**失败**的代码不能记成「问过」：
// 那样池子会永远缺这几只，分母就是错数（比空白更坏）；而且全失败那一遍绝不能宣布扫完
// —— 扫完就等于把空池当结论缓存住（历史日永久），正是分时那次踩过的那类坑。
func TestPoolScanRetriesFailedAsks(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	bad := newSlowSrc(0)
	bad.wantErr = "连接断了"
	m.Src = bad
	codes := poolCodes(12)
	_, meta := m.scanPool(codes, []string{"20261112"}, 45, PoolGap, PoolWindow, 1, 10)
	if !meta.Partial {
		t.Errorf("全都请求失败时不能宣布扫完（那样空池就当结论缓存了）：%+v", meta)
	}
	if n := len(m.poolProg["20261112"].scanned); n != 0 {
		t.Errorf("失败的不该记成问过（scanned=%d，应当 0）", n)
	}
	if meta.Err == "" {
		t.Errorf("失败的错误原因要留在 meta.Err 里，现场才知道是会话断了")
	}
	// 第二遍换成能答的会话：应当把 12 只全部重问一遍并补齐。
	good := newSlowSrc(0)
	m.Src = good
	_, meta = m.scanPool(codes, []string{"20261112"}, 45, PoolGap, PoolWindow, 1, 10)
	if meta.Partial {
		t.Fatalf("补齐后这一遍应当扫完：%+v", meta)
	}
	if good.asked() != len(codes) {
		t.Errorf("第一遍没答上的 %d 只都要重问，实际问了 %d", len(codes), good.asked())
	}
	if _, ok := m.poolProg["20261112"]; ok {
		t.Errorf("扫完就该把续扫进度清掉")
	}
}

// TestPoolShardSkipsClosedSource 分片用完的会话要关掉（`TDXSource.Close`），
// 不能一次扫描留四条连接在那儿。
func TestPoolShardSkipsClosedSource(t *testing.T) {
	m := newEngineFor("20261113", nil, nil)
	var closed int
	var mu sync.Mutex
	m.PoolDial = func() Source {
		return &closeCountingSource{slowPoolSrc: newSlowSrc(0), onClose: func() {
			mu.Lock()
			closed++
			mu.Unlock()
		}}
	}
	m.scanPool(poolCodes(8), []string{"20261112"}, 45, PoolGap, PoolWindow, 2, 10)
	mu.Lock()
	n := closed
	mu.Unlock()
	if n != 2 {
		t.Errorf("两条分片会话扫完都该关掉，实际关了 %d 条", n)
	}
}

// closeCountingSource 带 Close 的 Source（scanPool 靠接口断言关连接）。
type closeCountingSource struct {
	*slowPoolSrc
	onClose func()
}

func (c *closeCountingSource) Close() error {
	if c.onClose != nil {
		c.onClose()
	}
	return nil
}
