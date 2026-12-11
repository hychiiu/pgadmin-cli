//go:build !windows

package state

import (
	"os"
	"syscall"
)

// tryLock takes an exclusive advisory lock without blocking.
func tryLock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }

func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
