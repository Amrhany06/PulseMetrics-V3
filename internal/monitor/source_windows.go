//go:build windows

// Windows adapter: kernel32 GetSystemTimes and GlobalMemoryStatusEx, called
// through the standard library's syscall.NewLazyDLL (no extra dependency;
// see contracts.md open item 2).
package monitor

import (
	"syscall"
	"unsafe"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
)

// memoryStatusEx mirrors the Win32 MEMORYSTATUSEX structure field by field.
// Its first field must hold the structure's size before the call.
type memoryStatusEx struct {
	length               uint32
	memoryLoad           uint32
	totalPhys            uint64
	availPhys            uint64
	totalPageFile        uint64
	availPageFile        uint64
	totalVirtual         uint64
	availVirtual         uint64
	availExtendedVirtual uint64
}

// windowsSource implements source.
type windowsSource struct{}

// newSource checks that both procedures exist in kernel32.dll.
func newSource() (source, error) {
	// API — Verify the two Windows functions exist before sampling.
	if err := procGetSystemTimes.Find(); err != nil {
		return nil, err
	}
	if err := procGlobalMemoryStatusEx.Find(); err != nil {
		return nil, err
	}
	return windowsSource{}, nil
}

func (windowsSource) name() string { return "windows" }

// filetimeToUint64 joins the two 32-bit halves of a FILETIME (100 ns units).
func filetimeToUint64(ft syscall.Filetime) uint64 {
	// FILETIME — Join the high and low halves into one 64-bit counter.
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

// cpu reads idle, kernel and user time. On Windows, kernel time INCLUDES
// idle time, so total = kernel + user and busy = total − idle.
func (windowsSource) cpu() (cpuTimes, error) {
	var idle, kernel, user syscall.Filetime
	// CPU — Windows writes idle, kernel and user times into these addresses.
	r1, _, err := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	// RESULT — A zero Windows return value signals failure.
	if r1 == 0 {
		return cpuTimes{}, err
	}
	// TOTAL — Kernel time includes idle, so do not add idle again.
	return cpuTimes{
		idle:  filetimeToUint64(idle),
		total: filetimeToUint64(kernel) + filetimeToUint64(user),
	}, nil
}

// memory reads total and available physical memory.
func (windowsSource) memory() (memInfo, error) {
	var ms memoryStatusEx
	// SIZE — Windows needs the structure length before filling the fields.
	ms.length = uint32(unsafe.Sizeof(ms))
	// RAM — Pass the address of the structure that receives memory statistics.
	r1, _, err := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms)))
	if r1 == 0 {
		return memInfo{}, err
	}
	// HOST — Use physical totals, excluding page-file and virtual memory fields.
	return memInfo{total: ms.totalPhys, available: ms.availPhys}, nil
}
