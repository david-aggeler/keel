//go:build !unix

package exec

import (
	"os"
	"os/exec"
	"time"
)

// KillProcessGroupOnCancel returns a [Request.Configure] function. Process
// groups exist on unix only, so on this platform the cancel stays the os/exec
// default (kill the direct child) and only waitDelay is applied.
//
// DHF-REQ: keel/requirement-190
func KillProcessGroupOnCancel(waitDelay time.Duration) func(*exec.Cmd) {
	return func(cmd *exec.Cmd) {
		cmd.WaitDelay = waitDelay
	}
}

// setProcessGroup does nothing: this platform has no process groups.
//
// DHF-REQ: keel/requirement-237
func setProcessGroup(*exec.Cmd) {}

// killChild kills the direct child: this platform cannot signal a group.
func killChild(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

// validateSignal accepts any non-nil signal: this platform sends none.
func validateSignal(os.Signal) error { return nil }

// signalGroup sends no signal: the cancel kills the child at once and END
// carries cancel_signal "kill". sent is false, so no grace period applies.
//
// DHF-REQ: keel/requirement-237
func signalGroup(pid int, _ os.Signal) (name string, sent bool, err error) {
	return "kill", false, killChild(pid)
}

// killGroup kills the direct child.
//
// DHF-REQ: keel/requirement-237
func killGroup(pid int) error {
	return killChild(pid)
}
