//go:build unix

package exec_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-237 (keel/ac-1146)
func TestCancelPolicy(t *testing.T) {
	for _, cooperative := range []bool{true, false} {
		t.Run(map[bool]string{true: "cooperative", false: "forced"}[cooperative], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ready := make(chan struct{}, 1)
			var logs bytes.Buffer
			trap := "trap '' TERM"
			if cooperative {
				trap = "trap 'sleep 0.05; exit 0' TERM"
			}
			req := procexec.Request{
				Program: "sh",
				Args:    []string{"-c", trap + "; echo ready; while :; do sleep 0.02; done"},
				Stdout:  readyWriter{ready: ready},
				Logger:  mustLogger(t, logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &logs}),
				Cancel:  &procexec.CancelPolicy{Signal: syscall.SIGTERM, Grace: 300 * time.Millisecond},
			}
			proc, err := procexec.Start(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-ready:
			case <-time.After(5 * time.Second):
				t.Fatal("no readiness")
			}
			began := time.Now()
			cancel()
			res, err := proc.Wait()
			elapsed := time.Since(began)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel error: %v", err)
			}
			if !cooperative && (elapsed < 300*time.Millisecond || elapsed > 3*time.Second) {
				t.Fatalf("grace elapsed %s", elapsed)
			}
			// A cooperative child exits 0 on SIGTERM; a SIGKILLed one has no exit status.
			if cooperative && res.ExitCode != 0 {
				t.Fatalf("cooperative exit code %d, want 0 (no SIGKILL)", res.ExitCode)
			}
			if !cooperative && res.ExitCode != -1 {
				t.Fatalf("forced exit code %d, want -1 (SIGKILL)", res.ExitCode)
			}
			ends := recordsWithEvent(parseJSONLogRecords(t, logs.String()), "process_end")
			if len(ends) != 1 || ends[0]["cancel_signal"] != "SIGTERM" || ends[0]["cancel_force_killed"] != !cooperative {
				t.Fatalf("END: %#v", ends)
			}
			warns := recordsWithEvent(parseJSONLogRecords(t, logs.String()), "process_possible_orphan")
			if (!cooperative && len(warns) != 1) || (cooperative && len(warns) != 0) {
				t.Fatalf("possible-orphan records: %#v", warns)
			}
			if !cooperative && warns[0]["level"] != "WARN" {
				t.Fatalf("possible-orphan level: %#v", warns[0])
			}
		})
	}
}

// DHF-TEST: keel/requirement-237 (keel/ac-1146)
func TestCancelPolicyWriterFailureKillsAtOnce(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "got-term")
	var logs bytes.Buffer
	proc, err := procexec.Start(context.Background(), procexec.Request{
		Program: "sh",
		Args:    []string{"-c", "trap 'touch \"$0\"; exit 0' TERM; echo first; while :; do sleep 0.02; done", marker},
		Stdout:  failingWriter{},
		Logger:  mustLogger(t, logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &logs}),
		Cancel:  &procexec.CancelPolicy{Signal: syscall.SIGTERM, Grace: 300 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, _ := proc.Wait()
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("child received SIGTERM before the writer-failure kill")
	}
	if res.KillReason != procexec.KillReasonWriterError || res.ExitCode != -1 {
		t.Fatalf("result: %#v", res)
	}
	ends := recordsWithEvent(parseJSONLogRecords(t, logs.String()), "process_end")
	if len(ends) != 1 || ends[0]["kill_reason"] != "writer_error" {
		t.Fatalf("END: %#v", ends)
	}
	if _, ok := ends[0]["cancel_signal"]; ok {
		t.Fatalf("writer failure END carries cancel_signal: %#v", ends[0])
	}
}

// An output-limit or writer-failure stop inside a running cancel grace keeps
// the immediate group SIGKILL (keel/requirement-203); the run error is still
// the cancellation, joined with the output failure.
//
// DHF-TEST: keel/requirement-237 (keel/ac-1146)
func TestCancelPolicyOutputStopDuringGrace(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason procexec.KillReason
		want   error
	}{
		{"output_limit", procexec.KillReasonOutputLimit, procexec.ErrOutputLimitExceeded},
		{"writer_error", procexec.KillReasonWriterError, errSinkClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ready := make(chan struct{}, 1)
			out := &failLaterWriter{ready: ready}
			var logs bytes.Buffer
			req := procexec.Request{
				Program: "sh",
				Args:    []string{"-c", "trap 'yes flood' TERM; echo ready; while :; do sleep 0.02; done"},
				Stdout:  out,
				Logger:  mustLogger(t, logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &logs}),
				Cancel:  &procexec.CancelPolicy{Signal: syscall.SIGTERM, Grace: 10 * time.Second},
			}
			if tc.reason == procexec.KillReasonOutputLimit {
				req.MaxOutputBytes = 64 << 10
			}
			proc, err := procexec.Start(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-ready:
			case <-time.After(5 * time.Second):
				t.Fatal("no readiness")
			}
			if tc.reason == procexec.KillReasonWriterError {
				out.fail.Store(true)
			}
			began := time.Now()
			cancel()
			res, err := proc.Wait()
			if elapsed := time.Since(began); elapsed > 3*time.Second {
				t.Fatalf("output stop waited for the grace: %s", elapsed)
			}
			if !errors.Is(err, context.Canceled) || !errors.Is(err, tc.want) {
				t.Fatalf("run error %v, want cancellation and %v", err, tc.want)
			}
			if res.KillReason != tc.reason || res.ExitCode != -1 {
				t.Fatalf("result: %#v", res)
			}
			records := parseJSONLogRecords(t, logs.String())
			ends := recordsWithEvent(records, "process_end")
			if len(ends) != 1 || ends[0]["kill_reason"] != string(tc.reason) || ends[0]["cancel_signal"] != "SIGTERM" || ends[0]["cancel_force_killed"] != true {
				t.Fatalf("END: %#v", ends)
			}
			warns := recordsWithEvent(records, "process_possible_orphan")
			if len(warns) != 1 || !strings.Contains(fmt.Sprint(warns[0]["reason"]), "output stop") {
				t.Fatalf("possible-orphan records: %#v", warns)
			}
		})
	}
}

// DHF-TEST: keel/requirement-237 (keel/ac-1147)
func TestCancelPolicyRefusedBeforeStart(t *testing.T) {
	if procexec.DefaultCancelGrace != 5*time.Second {
		t.Fatalf("DefaultCancelGrace = %s", procexec.DefaultCancelGrace)
	}
	for _, tc := range []struct {
		policy procexec.CancelPolicy
		field  string
	}{
		{procexec.CancelPolicy{Signal: syscall.SIGTERM, Grace: 0}, "Cancel.Grace"},
		{procexec.CancelPolicy{Signal: syscall.SIGTERM, Grace: -time.Second}, "Cancel.Grace"},
		{procexec.CancelPolicy{Signal: nil, Grace: time.Second}, "Cancel.Signal"},
		{procexec.CancelPolicy{Signal: syscall.Signal(0), Grace: time.Second}, "Cancel.Signal"},
		{procexec.CancelPolicy{Signal: notSyscallSignal{}, Grace: time.Second}, "Cancel.Signal"},
	} {
		policy := tc.policy
		configured := false
		_, err := procexec.Start(context.Background(), procexec.Request{
			Program:   "sh",
			Args:      []string{"-c", "exit 0"},
			Cancel:    &policy,
			Configure: func(*exec.Cmd) { configured = true },
		})
		if err == nil || !strings.HasPrefix(err.Error(), "keel/exec:") || !strings.Contains(err.Error(), tc.field) || configured {
			t.Fatalf("policy %+v: err=%v configured=%v", tc.policy, err, configured)
		}
	}
}

// notSyscallSignal is an os.Signal kill(2) cannot send.
type notSyscallSignal struct{}

func (notSyscallSignal) Signal()        {}
func (notSyscallSignal) String() string { return "not-a-syscall-signal" }

var errSinkClosed = errors.New("sink closed")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errSinkClosed }

// failLaterWriter signals readiness on its first write and fails every write
// once fail is set.
type failLaterWriter struct {
	ready chan struct{}
	fail  atomic.Bool
}

func (w *failLaterWriter) Write(p []byte) (int, error) {
	if w.fail.Load() {
		return 0, errSinkClosed
	}
	select {
	case w.ready <- struct{}{}:
	default:
	}
	return len(p), nil
}
