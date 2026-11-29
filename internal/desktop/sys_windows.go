//go:build windows

package desktop

import (
	"runtime"
	"syscall"
	"unsafe"
)

func goos() string { return runtime.GOOS }

var procGetProcessMemoryInfo = syscall.NewLazyDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

// rssMB is this process's working set, in MB.
func rssMB() int {
	var c struct {
		cb                                                                                   uint32
		PageFaultCount                                                                       uint32
		PeakWorkingSetSize, WorkingSetSize, QuotaPeakPagedPoolUsage, QuotaPagedPoolUsage     uintptr
		QuotaPeakNonPagedPoolUsage, QuotaNonPagedPoolUsage, PagefileUsage, PeakPagefileUsage uintptr
	}
	c.cb = uint32(unsafe.Sizeof(c))
	h, _ := syscall.GetCurrentProcess()
	if r, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&c)), uintptr(c.cb)); r == 0 {
		return 0
	}
	return int(c.WorkingSetSize / (1 << 20))
}
