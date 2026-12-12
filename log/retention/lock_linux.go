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

func acquireWriterFile(path string) (*os.File, bool, bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		return nil, false, true, nil
	}
	if err != nil {
		return nil, false, false, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		if closeErr := f.Close(); closeErr != nil {
			return nil, false, false, closeErr
		}
		return nil, true, false, nil
	}
	if err != nil {
		_ = f.Close()
		return nil, false, false, err
	}
	return f, false, false, nil
}

type passHandle interface{ Release() error }

func acquirePassLock(ctx context.Context, dir string) (passHandle, error) {
	return lock.Acquire(ctx, lock.Options{Dir: dir, MaxWait: 0}, "retention", lock.Exclusive)
}

func passLockHeld(err error) bool {
	var timeout *lock.WaitTimeoutError
	return errors.As(err, &timeout)
}
