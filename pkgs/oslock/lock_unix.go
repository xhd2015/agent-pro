//go:build !windows

// Package oslock is the one cross-process file lock the agent packages take.
// Each caller has a lock file; the kernel decides who holds it, and the lock is
// released when the descriptor closes, including on process death.
package oslock

import (
	"errors"
	"os"
	"syscall"
)

// LockExclusive blocks until this process holds the file's exclusive lock.
func LockExclusive(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
}

// TryLockExclusive takes the same lock without waiting.
func TryLockExclusive(file *os.File) (bool, error) {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, syscall.EWOULDBLOCK), errors.Is(err, syscall.EAGAIN):
		return false, nil
	default:
		return false, err
	}
}

// Unlock releases the lock taken above.
func Unlock(file *os.File) {
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}
