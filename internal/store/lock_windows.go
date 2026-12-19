//go:build windows

// OS-specific pieces for Windows: the exclusive data-directory lock and
// directory fsync.
//
// Dependency decision (contracts.md open item 2): we call kernel32.dll
// through the standard library's syscall.NewLazyDLL instead of adding
// golang.org/x/sys/windows, to keep the module dependency-free. The cost is
// one hand-written call with a raw pointer, explained below.
package store

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx = kernel32.NewProc("LockFileEx")
)

// Flags for LockFileEx (from the Windows SDK, minwinbase.h).
const (
	lockfileFailImmediately = 0x00000001 // do not wait if someone holds it
	lockfileExclusiveLock   = 0x00000002 // exclusive, not shared
)

// lockFile takes an exclusive lock on the first byte of f with LockFileEx.
// Windows releases it when the handle is closed or the process exits.
//
// Arguments: handle, flags, reserved (0), bytes-to-lock low/high (1, 0), and
// a pointer to an OVERLAPPED structure whose zero offset means "byte 0".
// The unsafe.Pointer → uintptr conversion inside the Call expression is the
// pattern Go documents as safe for syscalls.
func lockFile(f *os.File) error {
	var ol syscall.Overlapped
	// LOCK — Ask Windows for exclusive ownership without waiting for release.
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		uintptr(lockfileExclusiveLock|lockfileFailImmediately),
		0, 1, 0,
		uintptr(unsafe.Pointer(&ol)),
	)
	// FAILURE — Another writer or an OS error prevents acquisition.
	if r1 == 0 { // LockFileEx returns FALSE (0) on failure
		return err
	}
	return nil
}

// syncDir is a no-op on Windows: Go cannot fsync a directory handle there
// (Sync on a directory returns an error). NTFS journals metadata, but a
// newly created or deleted segment is not guaranteed durable at the same
// instant as its contents. Documented as a known limitation.
// LIMIT — Windows skips directory sync here. Segment files still use Sync.
func syncDir(string) error { return nil }
