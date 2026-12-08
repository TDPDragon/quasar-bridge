//go:build unix

package main

import (
	"os"
	"syscall"
)

// ringLocked reports whether led-painter holds its lock file: it keeps an
// exclusive flock for as long as it lives, so a failed attempt means it runs.
func ringLocked(path string) bool {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err == syscall.EWOULDBLOCK
	}
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return false
}
