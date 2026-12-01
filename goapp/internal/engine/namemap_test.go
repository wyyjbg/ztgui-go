package engine

import (
	"strconv"
	"sync"
	"testing"
)

// TestNameMapConcurrent 钉死「fatal error: concurrent map read and map write」。
//
// 现场：GUI 里 boot() 之后 fillNames 在后台补证券名称（要十几秒），
// 同一时刻扫描循环、周期快照、行渲染都在读同一张名称表。裸 map 的并发读写
// 是 Go 运行时**不可 recover** 的致命错误（recover 都拦不住），整个进程当场没了 ——
// 表现是周期页永远空白 / 界面莫名其妙消失。
//
// 这里不依赖 -race（Windows 上 CGO 关闭用不了 race 检测器）：
// 运行时自带的并发 map 检测在读写交叉打到同一张表时就会 fatal，足够稳定地复现。
func TestNameMapConcurrent(t *testing.T) {
	nm := NewNameMap()
	nm.Set(0, "000001", "平安银行")
	nm.SetCode("000001", "平安银行")

	var wg sync.WaitGroup
	const N = 4000
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < N; i++ {
				code := "0000" + strconv.Itoa(i%500)
				nm.Set(w, code, "名"+strconv.Itoa(i))
				nm.SetCode(code, "名"+strconv.Itoa(i))
			}
		}(w)
	}
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < N; i++ {
				code := "0000" + strconv.Itoa(i%500)
				_ = nm.Get(i%3, code)
				_ = nm.GetCode(code)
				_, _ = nm.Len()
			}
		}()
	}
	wg.Wait()

	if nm.Get(0, "000001") != "平安银行" {
		t.Fatal("并发读写后原有数据丢了")
	}
	mk, cd := nm.Len()
	if mk < 500 || cd < 500 {
		t.Fatalf("写入条数不对：byMkt=%d byCode=%d", mk, cd)
	}
}

// TestNameMapFallbackCodeKey 保住 Python 口径：先按 (market,code)，取不到再按 code。
func TestNameMapFallbackCodeKey(t *testing.T) {
	nm := NewNameMap()
	nm.SetCode("600519", "贵州茅台")
	if got := nm.Get(1, "600519"); got != "贵州茅台" {
		t.Fatalf("(market,code) 缺失时应回落到 code 键，得到 %q", got)
	}
	nm.Set(1, "600519", "茅台")
	if got := nm.Get(1, "600519"); got != "茅台" {
		t.Fatalf("(market,code) 命中时应优先用它，得到 %q", got)
	}
	if got := nm.Get(0, "不存在"); got != "" {
		t.Fatalf("查不到应返回空串，得到 %q", got)
	}
	// 按值复制（MarketZTPool 就是按值收 NameMap）必须共享同一份数据
	cp := nm
	cp.SetCode("000001", "平安银行")
	if nm.GetCode("000001") != "平安银行" {
		t.Fatal("NameMap 按值传递后写入没共享到原表")
	}
}
