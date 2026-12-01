package engine

// 复盘 §7-E1：bars/tick/static/state 以前只在 `EngineSource.Stop()` 里写盘，
// 进程被杀（或窗口被强关）当天几 MB 的观察就全丢，重启后首轮又要全量重取。
// 现在多了一条**周期落盘**：有脏数据 且 距上次落盘 ≥ N 秒 才写，没脏就一个字节都不写。
// 这组用例钉四条：到点才写、没脏不写、N 可配/可关、落盘是 .tmp→rename 原子替换。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// flushEngine 造一台「时钟可控 + 缓存目录在临时目录」的引擎。
// 注意 CacheDir/OutDir 必须显式给：默认空串会让缓存落到进程当前目录（会污染仓库根）。
func flushEngine(t *testing.T, at *time.Time) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	m := newTestEngine(t, "20260105")
	m.Opts.CacheDir = dir
	m.Opts.OutDir = filepath.Join(dir, "output")
	m.Now = func() time.Time { return *at }
	return m, dir
}

// dirtyEverything 把三条缓存 + 断点状态都弄脏：静态快照 1 条、日K 1 条、轮次推进 1 次。
func dirtyEverything(m *Engine) {
	m.SetStaticQuote("600011", &Quote{
		Code: "600011", Name: "丁股", Price: 10.89, PrevClose: 9.90,
		LimitUp: 10.89, LimitDown: 8.91, Src: "tdx",
	}, true)
	k := barKey{date: m.Opts.Date, code: "600011"}
	m.barsMem[k] = []Bar{{D: 20260105, O: 9.9, H: 10.89, L: 9.9, C: 10.89, V: 100, A: 1089}}
	m.barsTS[k] = m.now()
	m.barsDirty[k] = true
	m.tickSum[tickKey{date: m.Opts.Date, code: "600011"}] = &tickSumRec{
		Limit: 10.89, Res: LimitResult{FirstSeal: "10:19:00"}, TS: m.now(), Src: "tick"}
	m.tickSumDirty = true
	m.RoundNo = 1 // state 的脏判据：轮次比上次落盘时新
}

// E1-1 脏了 → 到点才写；写出来的文件必须是完整可读的 JSON，且不留 .tmp。
func TestPeriodicCacheFlushWritesWhenDirtyAndDue(t *testing.T) {
	at := fixedTime
	m, dir := flushEngine(t, &at)
	dirtyEverything(m)

	// 第一次调用只记基准（刚启动时缓存是刚从盘上读回来的，写回去是纯浪费）
	if rep := m.FlushCachesIfDue(); rep.Kind != "init" || rep.Wrote {
		t.Fatalf("首轮应只记基准，得 %+v", rep)
	}
	at = at.Add(10 * time.Second)
	rep := m.FlushCachesIfDue()
	if rep.Kind != "wait" || rep.Wrote {
		t.Fatalf("距上次 10s（<45s）不该写盘，得 %+v", rep)
	}
	for _, f := range []string{"static_cache_20260105.json", "bars_cache_20260105.json",
		"tick_sum_20260105.json", filepath.Join("output", "state_20260105.json")} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("没到点却已经写了 %s（err=%v）", f, err)
		}
	}

	at = at.Add(40 * time.Second) // 合计 50s ≥ 默认 45s
	rep = m.FlushCachesIfDue()
	if rep.Kind != "wrote" || !rep.Wrote {
		t.Fatalf("到点且脏却没落盘：%+v", rep)
	}
	if rep.Bars != 1 || rep.Tick != 1 || rep.Static != 1 || !rep.State {
		t.Errorf("落盘计数不对：%+v（希望 bars=1 tick=1 static=1 state=true）", rep)
	}

	// 内容完整（不只是文件存在）
	var st struct {
		Date   string                    `json:"date"`
		Static map[string]map[string]any `json:"static"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "static_cache_20260105.json"))
	if err != nil {
		t.Fatalf("静态缓存没落盘：%v", err)
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("静态缓存不是合法 JSON：%v（%s）", err, raw)
	}
	if st.Date != "20260105" || st.Static["600011"]["limit_up"] != 10.89 {
		t.Errorf("静态缓存内容不对：%s", raw)
	}
	var bars struct {
		Date string           `json:"date"`
		Bars map[string][]Bar `json:"bars"`
	}
	raw, err = os.ReadFile(filepath.Join(dir, "bars_cache_20260105.json"))
	if err != nil {
		t.Fatalf("日K 缓存没落盘：%v", err)
	}
	if err := json.Unmarshal(raw, &bars); err != nil || len(bars.Bars["600011"]) != 1 {
		t.Errorf("日K 缓存不完整：%v %s", err, raw)
	}
	raw, err = os.ReadFile(filepath.Join(dir, "output", "state_20260105.json"))
	if err != nil {
		t.Fatalf("断点状态没跟着落盘：%v", err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Errorf("state 不是合法 JSON：%v（%s）", err, raw)
	}

	// 原子落盘的中间产物不能留在盘上
	left, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	left2, _ := filepath.Glob(filepath.Join(dir, "output", "*.tmp"))
	if len(left)+len(left2) != 0 {
		t.Errorf("落盘后残留 .tmp：%v %v", left, left2)
	}

	// 落过盘就不脏了：同一时刻再调一次必须是 clean
	if rep2 := m.FlushCachesIfDue(); rep2.Kind != "clean" || rep2.Wrote {
		t.Errorf("刚落完盘又判脏：%+v", rep2)
	}
}

// E1-2 没脏就不写（这条防的是「周期落盘」变成「每轮都写盘」）。
func TestPeriodicCacheFlushSkipsCleanCaches(t *testing.T) {
	at := fixedTime
	m, dir := flushEngine(t, &at)
	dirtyEverything(m)
	m.FlushCachesIfDue()          // init：记基准
	at = at.Add(60 * time.Second) // 到点
	if rep := m.FlushCachesIfDue(); !rep.Wrote {
		t.Fatalf("第一步就该落一次盘：%+v", rep)
	}
	// 把落好的文件换成哨兵：后面若再被写，哨兵就没了
	sentinel := []byte("SENTINEL")
	targets := []string{
		filepath.Join(dir, "static_cache_20260105.json"),
		filepath.Join(dir, "bars_cache_20260105.json"),
		filepath.Join(dir, "output", "state_20260105.json"),
	}
	for _, f := range targets {
		if err := os.WriteFile(f, sentinel, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		at = at.Add(time.Minute)
		if rep := m.FlushCachesIfDue(); rep.Kind != "clean" || rep.Wrote {
			t.Fatalf("没脏数据却写了盘（第 %d 次）：%+v", i+1, rep)
		}
	}
	for _, f := range targets {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("%s：%v", f, err)
		}
		if string(raw) != string(sentinel) {
			t.Errorf("%s 被重写了（没脏也应该不动它）", filepath.Base(f))
		}
	}
}

// E1-3 间隔可配（N 秒）、也可用负数关掉回到旧行为（只在 Stop() 写）。
func TestPeriodicCacheFlushGapConfigurableAndDisableable(t *testing.T) {
	t.Run("配成 5 秒", func(t *testing.T) {
		at := fixedTime
		m, dir := flushEngine(t, &at)
		m.Opts.CacheFlushSec = 5
		dirtyEverything(m)
		m.FlushCachesIfDue()
		at = at.Add(4 * time.Second)
		if rep := m.FlushCachesIfDue(); rep.Wrote {
			t.Errorf("4s<5s 却写了盘：%+v", rep)
		}
		at = at.Add(2 * time.Second)
		if rep := m.FlushCachesIfDue(); !rep.Wrote || rep.Kind != "wrote" {
			t.Errorf("6s≥5s 应该写盘：%+v", rep)
		}
		if _, err := os.Stat(filepath.Join(dir, "static_cache_20260105.json")); err != nil {
			t.Errorf("文件没出现：%v", err)
		}
	})
	t.Run("负数=关掉周期落盘", func(t *testing.T) {
		at := fixedTime
		m, dir := flushEngine(t, &at)
		m.Opts.CacheFlushSec = -1
		dirtyEverything(m)
		for i := 0; i < 4; i++ {
			at = at.Add(time.Hour)
			if rep := m.FlushCachesIfDue(); rep.Kind != "off" || rep.Wrote {
				t.Fatalf("关掉了还在动作：%+v", rep)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "static_cache_20260105.json")); !os.IsNotExist(err) {
			t.Errorf("关掉周期落盘后仍写了文件（err=%v）", err)
		}
	})
}

// E1-4 落盘一律 .tmp→rename：读方永远只会看到「旧的完整文件」或「新的完整文件」。
// 这条同时兜住了旧行为的一个隐患：以前直接 os.WriteFile 覆盖，进程被杀就留下半截 JSON，
// 下次启动 `json.Unmarshal` 失败 → 当天几 MB 缓存静默作废。
func TestCacheWritesAreAtomicRename(t *testing.T) {
	at := fixedTime
	m, dir := flushEngine(t, &at)
	fp := filepath.Join(dir, "static_cache_20260105.json")
	if err := os.WriteFile(fp, []byte(`{"date":"20260105","static":{"BROKEN":`), 0o644); err != nil {
		t.Fatal(err)
	}
	m.SetStaticQuote("600011", &Quote{Code: "600011", Name: "丁股", LimitUp: 10.89, PrevClose: 9.90}, true)
	if err := m.SaveStaticCache(); err != nil {
		t.Fatalf("SaveStaticCache：%v", err)
	}
	raw, err := os.ReadFile(fp)
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		Date   string                    `json:"date"`
		Static map[string]map[string]any `json:"static"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Errorf("覆盖写之后文件不是合法 JSON：%v（%s）", err, raw)
	}
	if len(top.Static) != 1 || top.Static["600011"] == nil {
		t.Errorf("新内容不对：%s", raw)
	}
	if _, err := os.Stat(fp + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("落盘后 .tmp 还在（err=%v）", err)
	}
	// state 同理
	m.RoundNo = 2
	if err := m.SaveState(); err != nil {
		t.Fatal(err)
	}
	sp := filepath.Join(dir, "output", "state_20260105.json")
	if _, err := os.Stat(sp + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("state 落盘后 .tmp 还在（err=%v）", err)
	}
	if _, err := os.Stat(sp); err != nil {
		t.Errorf("state 没落盘：%v", err)
	}
}

// E1-5 默认值：45 秒（写死在常量里，理由见 cache.go 的注释）。
func TestDefaultCacheFlushGapMatchesOptions(t *testing.T) {
	o := DefaultOptions()
	if o.CacheFlushSec != int(DefaultCacheFlushGap) {
		t.Errorf("DefaultOptions().CacheFlushSec=%d，希望 %v", o.CacheFlushSec, DefaultCacheFlushGap)
	}
	m := New(o)
	if got := m.cacheFlushGap(); got != time.Duration(int(DefaultCacheFlushGap))*time.Second {
		t.Errorf("cacheFlushGap()=%v", got)
	}
	m.Opts.CacheFlushSec = -3
	if got := m.cacheFlushGap(); got >= 0 {
		t.Errorf("负数应该关掉（返回负），得 %v", got)
	}
}
