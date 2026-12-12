//go:build !linux

package retention

import (
	"context"
	"errors"
	"os"
)

// LockWriter is a no-op off Linux, where retention relies on name timestamps
// and the plain-file window instead of kernel advisory locks.
func LockWriter(f *os.File) error {
	if f == nil {
		return errors.New("keel/log/retention: writer file is nil")
	}
	return nil
}

func writerAvailable(string) (bool, bool, error) { return true, false, nil }

type passHandle interface{ Release() error }
type noopPassHandle struct{}

func (noopPassHandle) Release() error                             { return nil }
func acquirePassLock(context.Context, string) (passHandle, error) { return noopPassHandle{}, nil }
func passLockHeld(error) bool                                     { return false }
