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
	// Signal is the first signal sent on cancel. Nil, signal 0 and, on unix,
	// a value that is not a syscall.Signal are refused by [Start].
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
	return validateSignal(policy.Signal)
}

// Reasons of the possible-orphan Warn record, one per way the group SIGKILL
// can follow a context cancel.
const (
	orphanReasonGraceExpired = "cancel grace expired; SIGKILL sent to the process group; a descendant outside the group may survive"
	orphanReasonOutputStop   = "output stop during the cancel grace; SIGKILL sent to the process group; a descendant outside the group may survive"
	orphanReasonNoGroups     = "no process groups on this platform; the child was killed at once without a signal; a descendant may survive"
)

// cancelSignalGroup and cancelKillGroup are the platform calls of
// cancelRun; a test replaces them to widen the delivery window.
var (
	cancelSignalGroup = signalGroup
	cancelKillGroup   = killGroup
)

// cancelRun is the per-process state of one [CancelPolicy].
//
// DHF-REQ: keel/requirement-237
type cancelRun struct {
	policy CancelPolicy
	// exited is closed when cmd.Wait returns; it stops the grace timer.
	exited chan struct{}

	mu sync.Mutex
	// used is set when a context cancel started the policy.
	used bool
	// killed is set when an output stop sent the immediate group SIGKILL.
	killed      bool
	signalName  string
	forceKilled bool
	forceReason string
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
// the group when the child has not exited within Grace. It does nothing after
// an output stop already killed the group, or on a second call.
func (r *cancelRun) graceful(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	r.mu.Lock()
	if r.used || r.killed {
		r.mu.Unlock()
		return nil
	}
	r.used = true
	pid := cmd.Process.Pid
	// The lock is held across the send: the child can exit on the signal,
	// and Wait reads the outcome right after, so the signal name must be
	// recorded before any reader can see the run.
	name, sent, err := cancelSignalGroup(pid, r.policy.Signal)
	r.signalName = name
	if !sent && err == nil {
		r.forceKilled = true
		r.forceReason = orphanReasonNoGroups
	}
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
			_ = r.forceKill(pid, orphanReasonGraceExpired)
		}
	}()
	return err
}

// immediate is the writer-failure and output-limit path: group SIGKILL with
// no signal first (keel/requirement-203). It also applies while a cancel
// grace is running, so an output stop never waits for the grace.
func (r *cancelRun) immediate(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	r.mu.Lock()
	graceRunning := r.used
	r.killed = true
	r.mu.Unlock()
	if !graceRunning {
		return killGroup(cmd.Process.Pid)
	}
	return r.forceKill(cmd.Process.Pid, orphanReasonOutputStop)
}

// forceKill sends the group SIGKILL after a policy signal. It records the
// force kill only when the kill reached the group: ESRCH means the group was
// already gone, for example when a descendant outside it holds the pipe.
// The lock is held across the kill: the child dies on it, and Wait reads the
// outcome right after cmd.Wait returns, so the record must exist first.
func (r *cancelRun) forceKill(pid int, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := cancelKillGroup(pid)
	if err == nil && !r.forceKilled {
		r.forceKilled = true
		r.forceReason = reason
	}
	return err
}

// cancelOutcome is what one context cancel under a policy did.
type cancelOutcome struct {
	used        bool
	signal      string
	forceKilled bool
	reason      string
}

// outcome reports whether a context cancel used the policy, the signal name,
// whether a group SIGKILL followed the signal, and why.
func (r *cancelRun) outcome() cancelOutcome {
	if r == nil {
		return cancelOutcome{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return cancelOutcome{used: r.used, signal: r.signalName, forceKilled: r.forceKilled, reason: r.forceReason}
}
