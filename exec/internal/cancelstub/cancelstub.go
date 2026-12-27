//go:build unix

// Package cancelstub writes stub agent CLIs for the cancel-policy tests of
// the keel/exec adapters. A stub starts `sleep 60` in its own session with
// setsid, so the sleep is outside the stub's process group, as claude's Bash
// tool child is (keel/issue-328). It is test support only.
//
// DHF-REQ: keel/requirement-237
package cancelstub

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Stub is one written stub CLI and its state directory.
type Stub struct {
	// Bin is the executable stub path.
	Bin string
	dir string
}

// Write writes a stub into dir. signal is the trap name of the adapter's
// cancel signal ("INT" or "TERM"). A cooperative stub kills its sleep and
// exits 0 on that signal; a non-cooperative stub ignores it. stdout is
// written once after readiness, for an adapter that needs output to decode.
func Write(dir, signal string, cooperative bool, stdout string) (*Stub, error) {
	trap := "trap '' " + signal
	if cooperative {
		trap = "trap 'kill \"$(cat \"$dir/pid\")\"; exit 0' " + signal
	}
	script := "#!/bin/sh\n" +
		"dir=" + quote(dir) + "\n" +
		trap + "\n" +
		"setsid sh -c 'echo $$ > \"$1/pid.tmp\"; mv \"$1/pid.tmp\" \"$1/pid\"; exec sleep 60' sh \"$dir\" </dev/null >/dev/null 2>&1 &\n" +
		"while [ ! -s \"$dir/pid\" ]; do sleep 0.01; done\n" +
		"printf '%s\\n' " + quote(stdout) + "\n" +
		": > \"$dir/ready\"\n" +
		"while :; do sleep 0.02; done\n"
	bin := filepath.Join(dir, "stub-cli")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		return nil, err
	}
	return &Stub{Bin: bin, dir: dir}, nil
}

// WaitReady blocks until the stub has set its trap and recorded the sleep
// pid, or until limit passes.
func (s *Stub) WaitReady(limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		if _, err := os.Stat(filepath.Join(s.dir, "ready")); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("cancelstub: stub not ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// SleepPID returns the pid of the setsid sleep.
func (s *Stub) SleepPID() (int, error) {
	raw, err := os.ReadFile(filepath.Join(s.dir, "pid"))
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(raw)))
}

// Gone reports whether pid no longer exists within limit. A zombie still
// exists until init reaps it, so Gone polls.
func Gone(pid int, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
