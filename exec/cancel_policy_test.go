//go:build unix

package exec_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
			ready := make(chan struct{})
			var logs bytes.Buffer
			trap := "trap '' TERM"
			if cooperative {
				trap = "trap 'sleep 0.05; exit 0' TERM"
			}
			req := procexec.Request{
				Program: "sh",
				Args:    []string{"-c", trap + "; echo ready; while :; do sleep 0.02; done"},
				Stdout:  firstWriteSignal{ready: ready},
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

type firstWriteSignal struct{ ready chan struct{} }

func (w firstWriteSignal) Write(p []byte) (int, error) {
	select {
	case <-w.ready:
	default:
		close(w.ready)
	}
	return len(p), nil
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("sink closed") }
