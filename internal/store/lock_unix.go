//go:build unix

// OS-specific pieces for Linux/macOS: the exclusive data-directory lock and
// directory fsync.
package store

import (
	"os"
	"syscall"
)

// lockFile takes a non-blocking exclusive advisory lock (flock). The OS
// releases it automatically when the file is closed or the process dies,
// so a crash never leaves a stale lock behind.
func lockFile(f *os.File) error {
	// LOCK — Exclusive plus nonblocking makes a competing writer fail promptly.
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// syncDir flushes a directory's entries (file creations, deletions) to disk.
// Without it a newly created segment might be missing after a power loss
// even though its contents were synced.
func syncDir(dir string) error {
	// METADATA — Open the directory itself to persist file name changes.
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	// CLEANUP — Close d even when a later operation returns an error.
	defer d.Close()
	// SYNC — Ask the OS to flush those directory updates.
	return d.Sync()
}
