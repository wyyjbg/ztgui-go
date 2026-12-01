package tdx

import (
	"net"
	"sync"
	"time"
)

// Hosts 是本机实测可连通且应答正常的站点（含券商版免费查询通道）。
var Hosts = [][2]string{
	{"116.128.203.70", "7709"}, {"180.153.18.170", "7709"}, {"180.153.18.172", "80"},
	{"110.41.147.114", "7709"}, {"121.36.225.169", "7709"}, {"123.60.70.228", "7709"},
	{"123.60.73.44", "7709"}, {"123.60.84.66", "7709"}, {"124.70.133.119", "7709"},
	{"124.70.199.56", "7709"}, {"124.71.187.72", "7709"}, {"124.71.187.122", "7709"},
	{"124.71.9.153", "7709"}, {"116.205.163.254", "7709"}, {"116.205.171.132", "7709"},
	{"116.205.183.150", "7709"}, {"119.97.185.59", "7709"}, {"60.191.117.167", "7709"},
	{"115.238.56.198", "7709"}, {"218.75.126.9", "7709"}, {"115.238.90.165", "7709"},
	{"124.160.88.183", "7709"}, {"60.12.136.250", "7709"}, {"202.108.253.139", "80"},
	{"109.244.70.121", "7709"}, {"123.125.108.149", "7709"}, {"58.210.106.50", "7709"},
	{"219.131.125.123", "7709"}, {"109.244.14.31", "7709"},
}

// ConnectBest 并发挑选一个真正能出数据的站点。
//
// 校验用**五档行情(0x053e) 的 last_close**，不要用当日分时(0x053d)：
// 0x053d 已被证伪，而且 09:15~09:30 之前没有分时点，用它校验会导致开盘前一个站点都连不上。
func ConnectBest(hosts [][2]string, timeout time.Duration, verify bool, tries int) *Client {
	if len(hosts) == 0 {
		hosts = Hosts
	}
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	if tries < 1 {
		tries = 1
	}
	n := tries
	if n < 12 {
		n = 12
	}
	if n > len(hosts) {
		n = len(hosts)
	}
	type slot struct {
		c   *Client
		env *Client
	}
	res := make([]*Client, n)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 12)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			host, port := hosts[i][0], hosts[i][1]
			c := NewClient(host, atoiQuick(port), timeout)
			if err := c.Connect(); err != nil {
				return
			}
			if verify {
				data, err := c.Quotes([]CodeReq{{1, "600519"}})
				if err != nil || len(data) == 0 || data[0].LastClose == 0 {
					c.Close()
					return
				}
			}
			res[i] = c
		}(i)
	}
	wg.Wait()
	return pickBestClient(res)
}

// pickBestClient 取第一条成功的连接，**其余成功但没被选中的连接一律 Close**。
//
// 2026-11-29 复盘 §7-C1：以前这里只 `return` 第一条非 nil，另外那 ~11 条已经握完手、
// 还各发过一次 0x053e 校验的会话就没人管了 —— 每次 ConnectBest 都残留一批半空闲连接
// （调用点：启动、板块文件下载、换站重试）。
func pickBestClient(res []*Client) *Client {
	var best *Client
	for _, c := range res {
		if c != nil && best == nil {
			best = c
		}
	}
	for _, c := range res {
		if c != nil && c != best {
			_ = c.Close()
		}
	}
	return best
}

// Dial 连接指定站点（host:port）。
func Dial(host, port string, timeout time.Duration) (*Client, error) {
	c := NewClient(host, atoiQuick(port), timeout)
	if err := c.Connect(); err != nil {
		return nil, err
	}
	return c, nil
}

var _ = net.JoinHostPort
