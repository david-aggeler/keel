package exec

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"time"
)

// DefaultCancelGrace is the time a [CancelPolicy] waits between its first
// signal and the SIGKILL to the process group. The claude and codex adapters
// pass it as Grace.
//
// DHF-REQ: keel/requirement-237
const DefaultCancelGrace = 5 * time.Second

// CancelPolicy is the graceful cancel of [Request.Cancel]. On a context
// cancel, keel/exec sends Signal to the child's process group, waits up to
// Grace for the child to exit, and then sends SIGKILL to the process group.
// keel/exec applies the policy after [Request.Configure], so a Configure
// function cannot replace it. The writer-failure and output-limit stops keep
// the immediate group SIGKILL.
//
// On a platform without process groups, a policy sends no signal: the cancel
// kills the child at once and the END record carries cancel_signal "kill".
//
// DHF-REQ: keel/requirement-237
type CancelPolicy struct {
	// Signal is the first signal sent on cancel. Nil is refused by [Start].
	Signal os.Signal
	// Grace is the time between Signal and SIGKILL. A value of 0 or less is
	// refused by [Start].
	Grace time.Duration
}

// validateCancelPolicy refuses an unusable policy before any process starts.
//
// DHF-REQ: keel/requirement-237
func validateCancelPolicy(policy *CancelPolicy) error {
	if policy == nil {
		return nil
	}
	if policy.Signal == nil {
		return errors.New("keel/exec: Cancel.Signal is nil")
	}
	if policy.Grace <= 0 {
		return errors.New("keel/exec: Cancel.Grace must be positive")
	}
	return nil
}

// cancelRun is the per-process state of one [CancelPolicy].
//
// DHF-REQ: keel/requirement-237
type cancelRun struct {
	policy CancelPolicy
	// exited is closed when cmd.Wait returns; it stops the grace timer.
	exited chan struct{}

	mu          sync.Mutex
	used        bool
	signalName  string
	forceKilled bool
}

func newCancelRun(policy *CancelPolicy) *cancelRun {
	if policy == nil {
		return nil
	}
	return &cancelRun{policy: *policy, exited: make(chan struct{})}
}

// configure starts the child in its own process group and bounds the pipe
// wait after the cancel. The bound is longer than Grace, so os/exec never
// kills the child before the policy does.
func (r *cancelRun) configure(cmd *exec.Cmd) {
	setProcessGroup(cmd)
	if bound := r.policy.Grace + time.Second; cmd.WaitDelay < bound {
		cmd.WaitDelay = bound
	}
}

// graceful is the context-cancel path: the policy signal, then SIGKILL to
// the group when the child has not exited within Grace.
func (r *cancelRun) graceful(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	name, sent, err := signalGroup(pid, r.policy.Signal)
	r.mu.Lock()
	r.used = true
	r.signalName = name
	r.forceKilled = !sent
	r.mu.Unlock()
	if !sent {
		return err
	}
	go func() {
		timer := time.NewTimer(r.policy.Grace)
		defer timer.Stop()
		select {
		case <-r.exited:
		case <-timer.C:
			r.mu.Lock()
			r.forceKilled = true
			r.mu.Unlock()
			_ = killGroup(pid)
		}
	}()
	return err
}

// immediate is the writer-failure and output-limit path: group SIGKILL with
// no signal first (keel/requirement-203).
func (r *cancelRun) immediate(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return killGroup(cmd.Process.Pid)
}

// outcome reports whether a context cancel used the policy, the signal name,
// and whether the SIGKILL fallback fired.
func (r *cancelRun) outcome() (used bool, signal string, forceKilled bool) {
	if r == nil {
		return false, "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.used, r.signalName, r.forceKilled
}
