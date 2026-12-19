//go:build unix

package exec_test

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
)

// DHF-TEST: keel/requirement-203
func TestOutputFailureEscalatesGracefulCancel(t *testing.T) {
	for _, volumeLimit := range []bool{false, true} {
		t.Run(map[bool]string{false: "writer", true: "volume"}[volumeLimit], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			sentinel := errors.New("caller writer refused output")
			var calls atomic.Int32
			var logs bytes.Buffer
			req := procexec.Request{
				Program: "sh",
				// Install handlers before output and keep the child alive without
				// descendants, so only WaitDelay escalation can reap it promptly.
				Args:   []string{"-c", `trap '' TERM PIPE; printf abcdef; while :; do :; done`},
				Stdout: outputWriterFunc(func([]byte) (int, error) { return 0, sentinel }),
				Logger: loggerWithTask(&logs),
				Configure: func(cmd *exec.Cmd) {
					cmd.WaitDelay = 50 * time.Millisecond
					cmd.Cancel = func() error {
						calls.Add(1)
						return cmd.Process.Signal(syscall.SIGTERM)
					}
				},
			}
			wantError, wantReason := sentinel, "writer_error"
			if volumeLimit {
				req.Stdout = nil
				req.MaxOutputBytes = 5
				wantError, wantReason = procexec.ErrOutputLimitExceeded, "output_limit"
			}
			start := time.Now()
			p, err := procexec.ProcessStart(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			result, err := p.Wait()
			if !errors.Is(err, wantError) || calls.Load() != 1 || time.Since(start) > time.Second || ctx.Err() != nil || result.ExitCode == 0 {
				t.Fatalf("Wait=%v cancels=%d elapsed=%v context=%v exit=%d", err, calls.Load(), time.Since(start), ctx.Err(), result.ExitCode)
			}
			ends := recordsWithEvent(parseJSONLogRecords(t, logs.String()), "process_end")
			if len(ends) != 1 || ends[0]["kill_reason"] != wantReason {
				t.Fatalf("END = %#v, want reason %s", ends, wantReason)
			}
		})
	}
}

// DHF-TEST: keel/requirement-203, keel/ac-935, keel/ac-936
func TestOutputFailureKillsSIGPIPEIgnoringProcessGroup(t *testing.T) {
	for _, volumeLimit := range []bool{false, true} {
		t.Run(map[bool]string{false: "writer", true: "volume"}[volumeLimit], func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "descendant.pid")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			sentinel := errors.New("caller writer refused output")
			var calls atomic.Int32
			var logs bytes.Buffer
			req := procexec.Request{
				Program: "sh",
				// The descendant inherits both pipes. Ignoring SIGPIPE keeps the
				// parent alive even after os/exec closes a failed writer's pipe.
				Args:   []string{"-c", `trap '' PIPE; sleep 30 & echo $! > "$1"; while :; do printf abcdef; sleep 0.01; done`, "sh", pidFile},
				Stdout: outputWriterFunc(func([]byte) (int, error) { return 0, sentinel }),
				Logger: loggerWithTask(&logs),
				Configure: func(cmd *exec.Cmd) {
					procexec.KillProcessGroupOnCancel(200 * time.Millisecond)(cmd)
					groupCancel := cmd.Cancel
					cmd.Cancel = func() error {
						calls.Add(1)
						return groupCancel()
					}
				},
			}
			wantReason := "writer_error"
			wantError := sentinel
			if volumeLimit {
				req.Stdout = nil
				req.MaxOutputBytes = 5
				wantReason = "output_limit"
				wantError = procexec.ErrOutputLimitExceeded
			}
			start := time.Now()
			p, err := procexec.ProcessStart(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			pid := waitForPID(t, pidFile)
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			_, err = p.Wait()
			if !errors.Is(err, wantError) || calls.Load() != 1 || time.Since(start) > time.Second {
				t.Fatalf("Wait=%v cancels=%d elapsed=%v", err, calls.Load(), time.Since(start))
			}
			deadline := time.Now().Add(time.Second)
			for syscall.Kill(pid, 0) == nil {
				if time.Now().After(deadline) {
					t.Fatalf("descendant %d survived output failure", pid)
				}
				time.Sleep(10 * time.Millisecond)
			}
			ends := recordsWithEvent(parseJSONLogRecords(t, logs.String()), "process_end")
			if len(ends) != 1 || ends[0]["kill_reason"] != wantReason {
				t.Fatalf("END = %#v, want reason %s", ends, wantReason)
			}
		})
	}
}

// DHF-TEST: keel/requirement-203
func TestOutputFailureFallsBackToProcessKillWithoutCancel(t *testing.T) {
	sentinel := errors.New("writer failure without Cancel")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p, err := procexec.ProcessStart(ctx, procexec.Request{
		Program: "sh", Args: []string{"-c", "printf fail; exec sleep 10"},
		Stdout:    outputWriterFunc(func([]byte) (int, error) { return 0, sentinel }),
		Configure: func(cmd *exec.Cmd) { cmd.Cancel = nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := p.Wait(); !errors.Is(err, sentinel) || time.Since(start) > time.Second {
		t.Fatalf("Wait=%v elapsed=%v", err, time.Since(start))
	}
}
