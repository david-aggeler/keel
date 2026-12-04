//go:build !linux

package lock

import (
	"context"
	"errors"
)

func checkPlatform() error {
	return errors.New("keel/lock: unsupported platform")
}

func acquirePlatform(context.Context, Options, string, Mode) (*Handle, error) {
	return nil, checkPlatform()
}
