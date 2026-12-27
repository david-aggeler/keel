//go:build unix

package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"syscall"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/cancelstub"
	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-237 (keel/ac-1147)
func TestCancelPolicyHook(t *testing.T) {
	policy := cancelPolicy()
	if policy.Signal != syscall.SIGINT || policy.Grace != procexec.DefaultCancelGrace || procexec.DefaultCancelGrace != 5*time.Second {
		t.Fatalf("policy %+v", policy)
	}
}

// DHF-TEST: keel/requirement-237 (keel/ac-1149), keel/requirement-239 (keel/ac-1180)
func TestCancelLeavesNoDescendant(t *testing.T) {
	for _, cooperative := range []bool{true, false} {
		t.Run(map[bool]string{true: "cooperative", false: "forced"}[cooperative], func(t *testing.T) {
			if !cooperative {
				saved := cancelGrace
				cancelGrace = 300 * time.Millisecond
				defer func() { cancelGrace = saved }()
			}
			stub, err := cancelstub.Write(t.TempDir(), "INT", cooperative, cancelStubOutput)
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			logger, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &logs, ConsoleLevel: slog.LevelDebug})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := Run(ctx, Request{Bin: stub.Bin, Prompt: "p", Logger: logger})
				done <- err
			}()
			if err := stub.WaitReady(5 * time.Second); err != nil {
				t.Fatal(err)
			}
			pid, err := stub.SleepPID()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("run error: %v", err)
			}
			if gone := cancelstub.Gone(pid, time.Second); gone != cooperative {
				t.Fatalf("sleep pid %d gone=%v, want %v", pid, gone, cooperative)
			}
			var ends, warns []map[string]any
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				var rec map[string]any
				if json.Unmarshal([]byte(line), &rec) != nil {
					continue
				}
				switch rec["event_type"] {
				case "process_end":
					ends = append(ends, rec)
				case "process_possible_orphan":
					warns = append(warns, rec)
				}
			}
			if len(ends) != 1 || ends[0]["cancel_signal"] != "SIGINT" || ends[0]["cancel_force_killed"] != !cooperative {
				t.Fatalf("END: %#v", ends)
			}
			if cooperative && len(warns) != 0 || !cooperative && (len(warns) != 1 || warns[0]["level"] != "WARN") {
				t.Fatalf("possible-orphan records: %#v", warns)
			}
		})
	}
}

const cancelStubOutput = `{"type":"system","subtype":"init"}`
