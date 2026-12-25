//go:build !linux

package lock_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/david-aggeler/keel/lock"
)

// DHF-TEST: keel/requirement-180
func TestMatchingInheritedTokenDoesNotBypassUnsupportedPlatform(t *testing.T) {
	const tokenEnv = "KEEL_LOCK_UNSUPPORTED_PLATFORM_TOKEN"
	t.Setenv(tokenEnv, `[{"name":"a","run_id":"run-1"}]`)

	handle, err := lock.Acquire(context.Background(), lock.Options{
		Dir:      t.TempDir(),
		MaxWait:  time.Second,
		TokenEnv: tokenEnv,
		Holder:   lock.Holder{RunID: "run-1"},
	}, "a", lock.ModeExclusive)
	if handle != nil {
		_ = handle.Release()
	}
	if err == nil || !strings.Contains(err.Error(), "unsupported platform") {
		t.Fatalf("matching-token acquire error = %v, want unsupported platform", err)
	}
}
