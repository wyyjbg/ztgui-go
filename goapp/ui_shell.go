package main

import "time"

// UIOptions：main.go 交给界面实现的参数。两套界面（默认 MyGo / -tags wailsui 的 Wails）
// 共用同一个签名，切界面时 main.go 一行不用动。
type UIOptions struct {
	// Dev 只在 Wails 回滚口有意义：从磁盘目录读前端（不打包）。MyGo 界面忽略它。
	Dev string
	// StartScan 来自 --start：窗口起来后是否立刻开始扫描。
	StartScan bool
	// IntervalMS 是扫描节拍（--interval），界面取数节拍由它推出来（见 uiInterval）。
	IntervalMS int
	// StartTab 来自 --ui-tab：窗口起来时先显示哪个页签（按**标签**找，找不到就用默认页并记日志）。
	// 截图 A/B 与现场排障都要能直接落到某一页，而不是靠手点。**只有 MyGo 界面吃它**
	// （旧 Wails 页的页签是 DOM 里写死的，回滚口忽略）。
	StartTab string
	// SelectKey 来自 --select <代码>：第一轮行到手就选中这一行（等价于用户点它一下）。
	// 右侧分时/日K 跟着选中行走，排障要看的常常不是第一行（涨停表按连板数排，第一行多半是深市，
	// 「只有沪市读不到」那类毛病因此看不出来）。找不到就空着并记日志，不擅自选别的行。
	SelectKey string
}

// uiInterval 界面侧「多久取一次快照」的节拍：
//
//	下限 700ms（更快只是白刷，MyGo 每帧重建 view）；
//	取扫描节拍的一半（数据到手后最多再等半个节拍就上图），上限 2s。
//
// 注意这与引擎的推送节拍是两回事：MyGo 口是「按拍取快照」（见 internal/uiapp 包注释），
// 不是 Wails 口那种 rows:delta 增量。
func uiInterval(ms int) time.Duration {
	if ms <= 0 {
		ms = 2000
	}
	d := time.Duration(ms/2) * time.Millisecond
	if d < 700*time.Millisecond {
		d = 700 * time.Millisecond
	}
	if d > 2*time.Second {
		d = 2 * time.Second
	}
	return d
}
