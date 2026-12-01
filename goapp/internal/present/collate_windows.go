//go:build windows

package present

import (
	"strings"
	"syscall"
	"unsafe"
)

// NLS 的字符串比较：zh-CN 的语言学排序就是拼音序，纯 syscall（无 cgo、无新依赖）。
var (
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	procCompareString = kernel32.NewProc("CompareStringEx")
)

// CompareStringEx 的返回值。
const (
	cstrLessThan    = 1
	cstrEqual       = 2
	cstrGreaterThan = 3
	cstrIdentical   = 4
)

// nlsReady 在包加载时判一次：极老的 Windows（Vista 之前）没有这个导出，退回字节序。
var nlsReady = procCompareString.Find() == nil

func collateKind() string {
	if nlsReady {
		return "zh-pinyin-nls"
	}
	return "bytes"
}

func nlsCompare(a, b string) int {
	if !nlsReady {
		return strings.Compare(a, b)
	}
	// UTF16PtrFromString 对含 NUL 的串报错：那种值不该出现在行情字段里，出现了就退回字节序
	pa, e1 := syscall.UTF16PtrFromString(a)
	pb, e2 := syscall.UTF16PtrFromString(b)
	loc, e3 := syscall.UTF16PtrFromString("zh-CN")
	if e1 != nil || e2 != nil || e3 != nil {
		return strings.Compare(a, b)
	}
	// cchCount 给 -1 = 「按 NUL 结尾自己数」；低 32 位是 0xFFFFFFFF，正是 API 要的 -1
	r, _, _ := procCompareString.Call(
		uintptr(unsafe.Pointer(loc)),
		0, // dwFlags=0：语言学排序（zh-CN 默认按拼音）；不要 NLS_SORT_BINARY
		uintptr(unsafe.Pointer(pa)), ^uintptr(0),
		uintptr(unsafe.Pointer(pb)), ^uintptr(0),
		0, // lpVersionInformation：保留，必须 NULL
		0, // lpReserved
		0, // param（大小写敏感钩子），不用
	)
	switch r {
	case cstrLessThan:
		return -1
	case cstrGreaterThan:
		return 1
	case cstrEqual, cstrIdentical:
		return 0
	}
	return strings.Compare(a, b) // r==0 是调用失败，保守退回
}
