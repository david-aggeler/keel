//go:build unix

package exec

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// KillProcessGroupOnCancel returns a [Request.Configure] function that starts
// the child in its own process group and, when the request's context is
// canceled or its deadline passes, sends SIGKILL to that whole group. A
// descendant that inherited the capture pipes therefore dies with the child,
// so Wait returns at the cancel rather than when the descendant exits.
// waitDelay bounds how long Wait then waits for the pipes to close; it is the
// fallback after the group kill, not the primary bound.
//
// DHF-REQ: keel/requirement-190
func KillProcessGroupOnCancel(waitDelay time.Duration) func(*exec.Cmd) {
	return func(cmd *exec.Cmd) {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
			return nil
		}
		cmd.WaitDelay = waitDelay
	}
}

// setProcessGroup starts the child in its own process group and keeps every
// other SysProcAttr field a Configure function set.
//
// DHF-REQ: keel/requirement-237
func setProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = 0
}

// validateSignal refuses a Cancel.Signal kill(2) cannot send: a value that is
// not a syscall.Signal, and signal 0, which only probes the process.
//
// DHF-REQ: keel/requirement-237
func validateSignal(sig os.Signal) error {
	s, ok := sig.(syscall.Signal)
	if !ok {
		return fmt.Errorf("keel/exec: Cancel.Signal %v is not a syscall.Signal", sig)
	}
	if s == 0 {
		return fmt.Errorf("keel/exec: Cancel.Signal is signal 0")
	}
	return nil
}

// signalGroup sends sig to the process group of pid. sent is true: this
// platform has process groups, so the grace period applies. Start has
// already refused a sig that is not a syscall.Signal (validateSignal).
//
// DHF-REQ: keel/requirement-237
func signalGroup(pid int, sig os.Signal) (name string, sent bool, err error) {
	s := sig.(syscall.Signal)
	return signalName(s), true, syscall.Kill(-pid, s)
}

// killGroup sends SIGKILL to the process group of pid.
//
// DHF-REQ: keel/requirement-237
func killGroup(pid int) error {
	return syscall.Kill(-pid, syscall.SIGKILL)
}

// signalName returns the conventional SIG name; Signal.String returns a
// description such as "terminated".
func signalName(s syscall.Signal) string {
	switch s {
	case syscall.SIGINT:
		return "SIGINT"
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGHUP:
		return "SIGHUP"
	case syscall.SIGQUIT:
		return "SIGQUIT"
	case syscall.SIGKILL:
		return "SIGKILL"
	case syscall.SIGUSR1:
		return "SIGUSR1"
	case syscall.SIGUSR2:
		return "SIGUSR2"
	}
	return s.String()
}
