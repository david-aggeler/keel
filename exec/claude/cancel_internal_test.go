//go:build unix

package claude

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/cancelstub"
	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-237 (keel/ac-1147)
func TestCancelPolicyHook(t *testing.T) {
	policy := cancelPolicy()
	if policy.Signal != syscall.SIGINT || policy.Grace != procexec.DefaultCancelGrace || procexec.DefaultCancelGrace != 5*time.Second {
		t.Fatalf("policy %+v", policy)
	}
}

// DHF-TEST: keel/requirement-237 (keel/ac-1149), keel/requirement-239 (keel/ac-1180)
func TestCancelLeavesNoDescendant(t *testing.T) {
	cancelstub.CheckNoDescendant(t, cancelstub.Adapter{
		Trap:       "INT",
		SignalName: "SIGINT",
		Output:     `{"type":"system","subtype":"init"}`,
		ShortenGrace: func(grace time.Duration) func() {
			saved := cancelGrace
			cancelGrace = grace
			return func() { cancelGrace = saved }
		},
		Run: func(ctx context.Context, bin string, logger *logging.Logger) error {
			_, err := Run(ctx, Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: bin, Prompt: "p", Logger: logger})
			return err
		},
	})
}

// DHF-TEST: keel/requirement-237 (keel/ac-1150)
func TestCancelSignalAndProcessGroup(t *testing.T) {
	cancelstub.CheckSignalAndGroup(t, cancelstub.Adapter{
		SignalName: "SIGINT",
		Output:     `{"type":"system","subtype":"init"}`,
		Run: func(ctx context.Context, bin string, logger *logging.Logger) error {
			_, err := Run(ctx, Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: bin, Prompt: "p", Logger: logger})
			return err
		},
	})
}

// A canceled claude run returns the result event claude wrote on SIGINT in
// the grace period (the recorded aborted_tools result, exit 0), and the
// error is the cancellation.
//
// DHF-TEST: keel/requirement-237 (keel/ac-1148)
func TestCancelReturnsGracePeriodResult(t *testing.T) {
	const aborted = `{"type":"result","subtype":"success","is_error":true,"result":"","num_turns":2,"permission_denials":[],"terminal_reason":"aborted_tools"}`
	stub, err := cancelstub.WriteSignalReporter(t.TempDir(), `{"type":"system","subtype":"init"}`, aborted, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		res *Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := Run(ctx, Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: stub.Bin, Prompt: "p"})
		done <- outcome{res, err}
	}()
	if err := stub.WaitReady(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	cancel()
	got := <-done
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", got.err)
	}
	if signal, _, _, err := stub.Reported(); err != nil || signal != "SIGINT" {
		t.Fatalf("stub signal = %q, %v; want SIGINT", signal, err)
	}
	if got.res == nil || got.res.Final == nil || !strings.Contains(string(got.res.Final.Raw), `"terminal_reason":"aborted_tools"`) || !got.res.IsError {
		t.Fatalf("Result = %+v, want Final = the aborted_tools result", got.res)
	}
	if got.res.Process.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", got.res.Process.ExitCode)
	}
}
