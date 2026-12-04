//go:build !linux

package lock

import (
	"context"
	"errors"
)

func acquirePlatform(context.Context, Options, string, Mode) (*Handle, error) {
	return nil, errors.New("keel/lock: unsupported platform")
}
