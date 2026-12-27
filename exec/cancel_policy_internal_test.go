package exec

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// delivered stands in for a signal or SIGKILL that took effect: it closes
// reached at once, then holds the caller for a while, as a slow return from
// kill(2) would. A child that dies on delivery lets cmd.Wait return, and
// Wait reads the outcome, while the sender is still in that window.
func delivered(reached chan struct{}) {
	close(reached)
	time.Sleep(50 * time.Millisecond)
}

// readAfter returns the outcome that a reader sees right after reached
// closes, the way Process.Wait reads it right after cmd.Wait returns.
func readAfter(r *cancelRun, reached chan struct{}) chan cancelOutcome {
	got := make(chan cancelOutcome, 1)
	go func() {
		<-reached
		got <- r.outcome()
	}()
	return got
}

// TestCancelOutcomeRecordedWithDelivery checks that the outcome a reader
// sees after the group SIGKILL took effect already records the force kill,
// and after the policy signal took effect already names the signal. Without
// that, END and the possible-orphan Warn depend on goroutine scheduling.
//
// DHF-TEST: keel/requirement-237 (keel/ac-1146, keel/ac-1149)
func TestCancelOutcomeRecordedWithDelivery(t *testing.T) {
	t.Run("force kill", func(t *testing.T) {
		reached := make(chan struct{})
		restore := swapCancelSyscalls(t,
			func(int, os.Signal) (string, bool, error) { return "SIGTERM", true, nil },
			func(int) error { delivered(reached); return nil })
		defer restore()
		r := newCancelRun(&CancelPolicy{Signal: syscall.SIGTERM, Grace: time.Hour})
		r.used = true
		got := readAfter(r, reached)
		if err := r.forceKill(1, orphanReasonGraceExpired); err != nil {
			t.Fatal(err)
		}
		if o := <-got; !o.forceKilled || o.reason != orphanReasonGraceExpired {
			t.Fatalf("outcome after the SIGKILL took effect: %+v, want forceKilled with the grace reason", o)
		}
	})
	t.Run("signal", func(t *testing.T) {
		reached := make(chan struct{})
		restore := swapCancelSyscalls(t,
			func(int, os.Signal) (string, bool, error) { delivered(reached); return "SIGTERM", true, nil },
			func(int) error { return nil })
		defer restore()
		r := newCancelRun(&CancelPolicy{Signal: syscall.SIGTERM, Grace: time.Hour})
		got := readAfter(r, reached)
		cmd := &exec.Cmd{Process: &os.Process{Pid: 1}}
		if err := r.graceful(cmd); err != nil {
			t.Fatal(err)
		}
		close(r.exited)
		if o := <-got; !o.used || o.signal != "SIGTERM" {
			t.Fatalf("outcome after the signal took effect: %+v, want used with SIGTERM", o)
		}
	})
}

// swapCancelSyscalls replaces the signal and kill seams of cancelRun.
func swapCancelSyscalls(t *testing.T, signal func(int, os.Signal) (string, bool, error), kill func(int) error) func() {
	t.Helper()
	oldSignal, oldKill := cancelSignalGroup, cancelKillGroup
	cancelSignalGroup, cancelKillGroup = signal, kill
	return func() { cancelSignalGroup, cancelKillGroup = oldSignal, oldKill }
}
