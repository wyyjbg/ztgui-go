package present

// 字符串比较口径：**按拼音**（2026-11-30 定调）。
//
// 为什么不用 Go 默认的字节序：界面上一直是浏览器在排 —— `localeCompare(_, 'zh')`，
// 中文按拼音。字节序排出来是「上 北 广 成」这种 Unicode 码位顺序，用户看就是「乱的」。
// 所以这一层要么复现拼音，要么换 UI 时行为倒退。（原先这里默认字节序并把它列为「已知差异」，
// 现已按决定改成拼音；见 docs/GO_在线取数地图.md §10.6。）
//
// Windows 上没有 ICU 也能拿到拼音序：NLS 的 `CompareStringEx("zh-CN", …)` 就是按拼音的
// 语言学排序，纯 syscall（无 cgo、不新增依赖、`CGO_ENABLED=0` 照编）。
// 非 Windows 编不过就退回字节序（本包只发 Windows，退回只是给编译期兜底）。
//
// 两条要说清的代价：
//   - **排序稳定但跨机器不保证逐字一致**：NLS 的排序表跟着 Windows 版本走，生僻字/全角/
//     中英混排可能与浏览器里的 ICU 有出入（Chromium 用的是 ICU 的 zh 排序键）。
//     常用汉字（姓名、概念名）实测一致。
//   - 每次比较是一个 syscall：241 行排序约 1.9k 次比较、约 2ms 量级，比多存一份
//     排序键便宜，也不改变 `Grid` 的内存形状。真嫌慢就在 `Resort` 前把 key 预计算一次。

import "strings"

// CollateKind 报告当前实际生效的排序口径（"zh-pinyin-nls" / "bytes"），给日志与用例用。
func CollateKind() string { return collateKind() }

// cmpStr 按当前口径比较两个显示字符串。
func cmpStr(a, b string) int {
	if a == b {
		return 0
	}
	return nlsCompare(a, b)
}

// stringsCompare 是给平台实现退回用的字节序（也用于数字串这类不该按拼音排的东西）。
func stringsCompare(a, b string) int { return strings.Compare(a, b) }
