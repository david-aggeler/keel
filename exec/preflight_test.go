package exec_test

import (
	"errors"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
)

// TestPreflightError names the closed reason, the CLI version and the
// duration, and wraps ErrPreflightFailed only.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1163)
func TestPreflightError(t *testing.T) {
	err := error(&procexec.PreflightError{Reason: procexec.PreflightFailureReasonDecode, CLIVersion: "0.179.0", Duration: 1500 * time.Millisecond, Detail: "model/list: bad"})
	want := `keel/exec: preflight failed: reason decode, cli version "0.179.0", after 1.5s: model/list: bad`
	if err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, procexec.ErrPreflightFailed) || errors.Is(err, procexec.ErrAuthFailed) {
		t.Errorf("errors.Is: want ErrPreflightFailed only")
	}
	bare := &procexec.PreflightError{Reason: procexec.PreflightFailureReasonTimeout}
	if bare.Error() != `keel/exec: preflight failed: reason timeout, cli version "", after 0s` {
		t.Errorf("Error() without detail = %q", bare.Error())
	}
	if procexec.DefaultPreflightTimeout != 30*time.Second {
		t.Errorf("DefaultPreflightTimeout = %s, want 30s", procexec.DefaultPreflightTimeout)
	}
}

// TestLimitReachedErrorEmptyWindows: a LimitReachedError with no window
// renders the ErrLimitReached text instead of panicking, and still wraps
// ErrLimitReached only.
//
// DHF-TEST: keel/requirement-235
func TestLimitReachedErrorEmptyWindows(t *testing.T) {
	err := error(&procexec.LimitReachedError{})
	if err.Error() != "keel/exec: executor usage limit reached" {
		t.Errorf("Error() = %q", err.Error())
	}
	if !errors.Is(err, procexec.ErrLimitReached) {
		t.Error("errors.Is ErrLimitReached = false")
	}
	if errors.Is(err, procexec.ErrPreflightFailed) {
		t.Error("errors.Is ErrPreflightFailed = true")
	}
}
