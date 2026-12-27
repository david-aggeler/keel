//go:build unix

package agy

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/cancelstub"
	logging "github.com/david-aggeler/keel/log"
)

// agyInit is the first stdout line of an agy run.
const agyInit = `{"event":"init","conversation_id":"c","init":{"model":"m","permission_mode":"request-review"}}`

// The adapter passes SIGTERM and exec.DefaultCancelGrace (5 s), read through
// the internal hook.
//
// DHF-TEST: keel/requirement-237 (keel/ac-1147)
func TestCancelPolicyHook(t *testing.T) {
	policy := cancelPolicy()
	if policy.Signal != syscall.SIGTERM || policy.Grace != procexec.DefaultCancelGrace || procexec.DefaultCancelGrace != 5*time.Second {
		t.Fatalf("policy %+v", policy)
	}
}

func runCanceled(ctx context.Context, bin string, logger *logging.Logger) error {
	_, err := Run(ctx, Request{Prompt: "p", Mode: ModeAuto, Timeout: time.Minute, Bin: bin, Logger: logger})
	return err
}

// DHF-TEST: keel/requirement-237 (keel/ac-1149)
func TestCancelLeavesNoDescendant(t *testing.T) {
	cancelstub.CheckNoDescendant(t, cancelstub.Adapter{
		Trap:       "TERM",
		SignalName: "SIGTERM",
		Output:     agyInit,
		ShortenGrace: func(grace time.Duration) func() {
			saved := cancelGrace
			cancelGrace = grace
			return func() { cancelGrace = saved }
		},
		Run: runCanceled,
	})
}

// DHF-TEST: keel/requirement-237 (keel/ac-1150)
func TestCancelSignalAndProcessGroup(t *testing.T) {
	cancelstub.CheckSignalAndGroup(t, cancelstub.Adapter{SignalName: "SIGTERM", Output: agyInit, Run: runCanceled})
}

// A canceled agy run returns the result agy wrote on SIGTERM in the grace
// period (status ERROR, finished_reason interrupted, exit 1, the recorded
// shape), and the error is the cancellation.
//
// DHF-TEST: keel/requirement-237 (keel/ac-1148)
func TestCancelReturnsGracePeriodResult(t *testing.T) {
	const interrupted = `{"event":"result","result":{"conversation_id":"c","status":"ERROR","response":"","error":"interrupted","duration_seconds":4.3,"num_turns":1,"finished_reason":"interrupted"}}`
	stub, err := cancelstub.WriteSignalReporter(t.TempDir(), agyInit, interrupted, 1)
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
		res, err := Run(ctx, Request{Prompt: "p", Mode: ModeAuto, Timeout: time.Minute, Bin: stub.Bin})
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
	if signal, _, _, err := stub.Reported(); err != nil || signal != "SIGTERM" {
		t.Fatalf("stub signal = %q, %v; want SIGTERM", signal, err)
	}
	if got.res == nil || got.res.Final == nil || string(got.res.Final.Raw) != interrupted {
		t.Fatalf("Result = %+v, want Final = the interrupted result", got.res)
	}
	if got.res.FinishedReason != "interrupted" || got.res.Status != StatusError || got.res.Process.ExitCode != 1 {
		t.Fatalf("FinishedReason %q Status %s exit %d", got.res.FinishedReason, got.res.Status, got.res.Process.ExitCode)
	}
}
