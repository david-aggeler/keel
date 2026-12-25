//go:build linux

package retention

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/david-aggeler/keel/lock"
)

// LockWriter takes a shared advisory lock on f for the lifetime of its open
// file descriptor. Multiple writers may hold the lock; retention probes with
// an exclusive lock and skips the file while any writer is active. Writers in
// other languages may use flock(fd, LOCK_SH).
//
// DHF-REQ: keel/requirement-199, keel/requirement-200
func LockWriter(f *os.File) error {
	if f == nil {
		return errors.New("keel/log/retention: writer file is nil")
	}
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH)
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
	return lock.Acquire(ctx, lock.Options{Dir: dir, MaxWait: 0}, "retention", lock.ModeExclusive)
}

func passLockHeld(err error) bool {
	var timeout *lock.WaitTimeoutError
	return errors.As(err, &timeout)
}

// DHF-REQ: keel/requirement-201
func acquireExistingPassLock(ctx context.Context, dir string) (passHandle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "retention.lock"), os.O_RDWR|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, &lock.WaitTimeoutError{Name: "retention"}
		}
		return nil, err
	}
	return existingPassHandle{file: f}, nil
}

type existingPassHandle struct{ file *os.File }

func (h existingPassHandle) Release() error { return h.file.Close() }

func releaseWriterProbe(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
