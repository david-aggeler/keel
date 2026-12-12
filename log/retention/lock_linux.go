//go:build linux

package retention

import (
	"context"
	"errors"
	"os"
	"syscall"

	"github.com/david-aggeler/keel/lock"
)

// LockWriter takes an exclusive advisory lock on f for the lifetime of its
// open file descriptor. Retention skips a file while another process holds
// this lock. Writers in other languages may use flock(fd, LOCK_EX).
func LockWriter(f *os.File) error {
	if f == nil {
		return errors.New("keel/log/retention: writer file is nil")
	}
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

func writerAvailable(path string) (bool, bool, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return false, true, nil
	}
	if err != nil {
		return false, false, err
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		return false, false, err
	}
	return true, false, nil
}

type passHandle interface{ Release() error }

func acquirePassLock(ctx context.Context, dir string) (passHandle, error) {
	return lock.Acquire(ctx, lock.Options{Dir: dir, MaxWait: 0}, "retention", lock.Exclusive)
}

func passLockHeld(err error) bool {
	var timeout *lock.WaitTimeoutError
	return errors.As(err, &timeout)
}
