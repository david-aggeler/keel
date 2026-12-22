//go:build linux

package lock

import (
	"testing"
	"time"
)

// CountRetryWaits observes retry waits in serial tests and restores the seam.
func CountRetryWaits(t *testing.T) func() int {
	t.Helper()
	original := retryWait
	calls := 0
	retryWait = func(d time.Duration) <-chan time.Time {
		calls++
		return time.After(d)
	}
	t.Cleanup(func() { retryWait = original })
	return func() int { return calls }
}
