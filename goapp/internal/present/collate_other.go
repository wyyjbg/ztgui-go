//go:build !windows

package present

import "strings"

// 本包只发 Windows（Wails + 7709 + 通达信）。这里只是为了在别的平台也能编译与跑用例，
// 排序会退回字节序 —— 那不是拼音序，别把那边的结果当口径。
func collateKind() string { return "bytes" }

func nlsCompare(a, b string) int { return strings.Compare(a, b) }
