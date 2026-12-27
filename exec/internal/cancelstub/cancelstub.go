//go:build unix

// Package cancelstub writes stub agent CLIs for the cancel-policy tests of
// the keel/exec adapters. A stub starts `sleep 60` in its own session with
// setsid, so the sleep is outside the stub's process group, as claude's Bash
// tool child is (keel/issue-328). It is test support only.
//
// DHF-REQ: keel/requirement-237
package cancelstub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	logging "github.com/david-aggeler/keel/log"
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
	// The prelude answers the Preflight every adapter Run performs first.
	script := preflightstub.Both().Prelude() +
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

// Adapter describes one adapter under the shared no-descendant cancel case.
type Adapter struct {
	// Trap is the shell trap name of the adapter's cancel signal ("INT").
	Trap string
	// SignalName is the END cancel_signal value ("SIGINT").
	SignalName string
	// Output is the stub's one stdout line, for an adapter that must decode.
	Output string
	// ShortenGrace sets the adapter's internal grace hook and returns the
	// restore function.
	ShortenGrace func(time.Duration) (restore func())
	// Run runs the adapter against bin with logger and returns the run error.
	Run func(ctx context.Context, bin string, logger *logging.Logger) error
}

// forcedGrace is the shortened grace of the forced case; forcedBound bounds
// cancel-to-return, so an adapter that ignores its grace hook fails.
const (
	forcedGrace = 300 * time.Millisecond
	forcedBound = 3 * time.Second
)

// CheckNoDescendant runs the cooperative and the forced (signal-ignoring)
// stub against a, cancels after readiness, and checks the run error, the
// setsid sleep, END cancel_signal and cancel_force_killed, and the
// possible-orphan Warn.
//
// DHF-REQ: keel/requirement-237
func CheckNoDescendant(t *testing.T, a Adapter) {
	t.Helper()
	for _, cooperative := range []bool{true, false} {
		t.Run(map[bool]string{true: "cooperative", false: "forced"}[cooperative], func(t *testing.T) {
			if !cooperative {
				defer a.ShortenGrace(forcedGrace)()
			}
			stub, err := Write(t.TempDir(), a.Trap, cooperative, a.Output)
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
			go func() { done <- a.Run(ctx, stub.Bin, logger) }()
			if err := stub.WaitReady(5 * time.Second); err != nil {
				t.Fatal(err)
			}
			pid, err := stub.SleepPID()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
			began := time.Now()
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("run error: %v", err)
			}
			if elapsed := time.Since(began); !cooperative && (elapsed < forcedGrace || elapsed > forcedBound) {
				t.Fatalf("forced cancel returned after %s, want %s to %s", elapsed, forcedGrace, forcedBound)
			}
			if gone := Gone(pid, time.Second); gone != cooperative {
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
					// Only the run's END carries the Preflight snapshot;
					// the Preflight processes end before it starts.
					if _, run := rec["catalog_size"]; run {
						ends = append(ends, rec)
					}
				case "process_possible_orphan":
					warns = append(warns, rec)
				}
			}
			if len(ends) != 1 || ends[0]["cancel_signal"] != a.SignalName || ends[0]["cancel_force_killed"] != !cooperative {
				t.Fatalf("END: %#v", ends)
			}
			if cooperative && len(warns) != 0 || !cooperative && (len(warns) != 1 || warns[0]["level"] != "WARN") {
				t.Fatalf("possible-orphan records: %#v", warns)
			}
		})
	}
}

// WriteSignalReporter writes a stub CLI into dir that answers the Preflight
// of every adapter, then, on its first SIGINT or SIGTERM, records the signal
// name, its own pid and its process group id, prints onSignal (when
// non-empty) on stdout and exits with code exit. Before the signal it prints
// ready on stdout (when non-empty) and creates its readiness file.
//
// DHF-REQ: keel/requirement-237
func WriteSignalReporter(dir, ready, onSignal string, exit int) (*Stub, error) {
	report := "report() {\n" +
		"  echo $$ > \"$dir/self\"\n" +
		"  awk '{print $5}' /proc/$$/stat > \"$dir/pgid\"\n" +
		"  echo \"$1\" > \"$dir/signal.tmp\"; mv \"$dir/signal.tmp\" \"$dir/signal\"\n"
	if onSignal != "" {
		report += "  printf '%s\\n' " + quote(onSignal) + "\n"
	}
	report += "  exit " + strconv.Itoa(exit) + "\n}\n"
	script := preflightstub.Both().Prelude() +
		"dir=" + quote(dir) + "\n" + report +
		"trap 'report SIGINT' INT\n" +
		"trap 'report SIGTERM' TERM\n"
	if ready != "" {
		script += "printf '%s\\n' " + quote(ready) + "\n"
	}
	script += ": > \"$dir/ready\"\n" +
		"while :; do sleep 0.02; done\n"
	bin := filepath.Join(dir, "stub-cli")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		return nil, err
	}
	return &Stub{Bin: bin, dir: dir}, nil
}

// Reported returns the first signal a WriteSignalReporter stub received, its
// pid and its process group id.
func (s *Stub) Reported() (signal string, pid, pgid int, err error) {
	read := func(name string) (string, error) {
		raw, err := os.ReadFile(filepath.Join(s.dir, name))
		return strings.TrimSpace(string(raw)), err
	}
	if signal, err = read("signal"); err != nil {
		return "", 0, 0, err
	}
	self, err := read("self")
	if err != nil {
		return "", 0, 0, err
	}
	group, err := read("pgid")
	if err != nil {
		return "", 0, 0, err
	}
	if pid, err = strconv.Atoi(self); err != nil {
		return "", 0, 0, err
	}
	pgid, err = strconv.Atoi(group)
	return signal, pid, pgid, err
}

// CheckSignalAndGroup cancels a's run on a WriteSignalReporter stub and
// checks that the stub's first signal is a.SignalName and that it leads its
// own process group.
//
// DHF-REQ: keel/requirement-237
func CheckSignalAndGroup(t *testing.T, a Adapter) {
	t.Helper()
	stub, err := WriteSignalReporter(t.TempDir(), a.Output, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, stub.Bin, nil) }()
	if err := stub.WaitReady(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("run error: %v", err)
	}
	signal, pid, pgid, err := stub.Reported()
	if err != nil {
		t.Fatal(err)
	}
	if signal != a.SignalName || pgid != pid {
		t.Fatalf("stub reported signal %s pid %d pgid %d; want %s and pgid == pid", signal, pid, pgid, a.SignalName)
	}
}
