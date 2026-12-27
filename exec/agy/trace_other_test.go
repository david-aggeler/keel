//go:build !linux

package agy_test

import "testing"

// watchOpens has no file-access trace off Linux; it reports no access.
func watchOpens(t *testing.T, dirs ...string) func() bool {
	t.Helper()
	t.Log("no file-access trace on this platform")
	return func() bool { return false }
}
