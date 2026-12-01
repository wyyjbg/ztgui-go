package tdx

// 在线下载板块文件的连通性探针（默认跳过，设 TDX_NET=1 才连真站点）。
// 现场：2026-11-28 接上 EnsureOnlineFiles 后，Go 侧一次下载四个文件全空，而 Python
// `get_block_file` 同一站点能下（tdxhy.cfg 150664 / infoharbor_block.dat 802879 / zhb.zip 1345416）。
// 这条探针把 FileTicket / 首个 FileChunk 的**错误与字节数**打出来，用来定位是协议帧还是会话状态。

import (
	"os"
	"testing"
	"time"
)

func TestProbeBlockFileDownload(t *testing.T) {
	if os.Getenv("TDX_NET") == "" {
		t.Skip("设 TDX_NET=1 才连真站点")
	}
	c := ConnectBest(nil, 5*time.Second, true, 8)
	if c == nil {
		t.Fatal("没有可用的 7709 站点")
	}
	t.Logf("站点 %s:%d", c.Host, c.Port)
	for _, fn := range []string{"tdxhy.cfg", "infoharbor_block.dat", "zhb.zip"} {
		tk, err := c.FileTicket(fn)
		t.Logf("%-22s FileTicket → %d 字节 err=%v", fn, len(tk), err)
		chunk, err := c.FileChunk(fn, 0, BlockChunk)
		if err != nil {
			t.Errorf("%-22s FileChunk(0) err=%v", fn, err)
			continue
		}
		t.Logf("%-22s FileChunk(0) → %d 字节 前 8 字节=% x", fn, len(chunk), head(chunk, 8))
		if got := c.GetBlockFile(fn, 200); len(got) == 0 {
			t.Errorf("%-22s GetBlockFile 返回空", fn)
		} else {
			t.Logf("%-22s GetBlockFile → %d 字节", fn, len(got))
		}
	}
	c.Close()
}

func head(b []byte, n int) []byte {
	if len(b) < n {
		n = len(b)
	}
	return b[:n]
}
