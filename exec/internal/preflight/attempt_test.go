package preflight

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
)

// TestBegin_FailedVersionWarnsOnce: a --version that exits non-zero leaves
// the version empty, returns no error and logs one Warn with the cause.
//
// DHF-TEST: keel/requirement-235
func TestBegin_FailedVersionWarnsOnce(t *testing.T) {
	l, buf := capture(t)
	a, err := Begin(context.Background(), "keel/exec/test", "cli", procexec.NewEnv,
		procexec.PreflightRequest{Bin: script(t, "exit 3\n"), Timeout: 10 * time.Second, Logger: l})
	if err != nil || a.Res.CLIVersion != "" {
		t.Fatalf("Begin = %q, %v; want empty version and nil", a.Res.CLIVersion, err)
	}
	defer a.Close()
	if n := strings.Count(buf.String(), "preflight --version failed"); n != 1 {
		t.Errorf("--version Warn records = %d, want 1: %s", n, buf.String())
	}
}

// TestAttemptFail_MapsCancelDeadlineAndReason: a caller cancel wraps the
// caller's context error and is no *PreflightError; the Preflight deadline
// is reason timeout; otherwise the Fail reason holds.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1163)
func TestAttemptFail_MapsCancelDeadlineAndReason(t *testing.T) {
	bin := script(t, "echo 1.2.3\n")
	req := procexec.PreflightRequest{Bin: bin, Timeout: 10 * time.Second}

	a, err := Begin(context.Background(), "keel/exec/test", "cli", procexec.NewEnv, req)
	if err != nil {
		t.Fatal(err)
	}
	var pe *procexec.PreflightError
	if err := a.Fail(NewFail(procexec.PreflightFailureReasonDecode, "x")); !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonDecode || pe.CLIVersion != "1.2.3" {
		t.Errorf("Fail(decode) = %v; want a decode PreflightError with version 1.2.3", err)
	}
	a.Close()
	if err := a.Fail(errors.New("boom")); !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonTimeout {
		t.Errorf("Fail after the deadline ended = %v; want reason timeout", err)
	}

	parent, cancel := context.WithCancel(context.Background())
	a, err = Begin(parent, "keel/exec/test", "cli", procexec.NewEnv, req)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	cancel()
	err = a.Fail(NewFail(procexec.PreflightFailureReasonTimeout, "waiting"))
	if !errors.Is(err, context.Canceled) || errors.As(err, &pe) || !strings.HasPrefix(err.Error(), "keel/exec/test: ") {
		t.Errorf("Fail after a caller cancel = %v; want a prefixed context.Canceled and no *PreflightError", err)
	}
}
