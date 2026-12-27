package exec_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// DHF-TEST: keel/requirement-218, keel/ac-1016, keel/ac-1018, keel/ac-1030
func TestRunFacts(t *testing.T) {
	p, err := procexec.Start(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", "printf 0123456789; printf 01234 >&2; exit 3"}, Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	r, err := p.Wait()
	want := map[string]any{"exit_code": 3, "elapsed_ms": r.Duration.Milliseconds(), "kill_reason": "", "stdout_bytes": int64(10), "stderr_bytes": int64(5)}
	if !reflect.DeepEqual(r.Facts(), want) {
		t.Fatalf("facts = %#v, want %#v", r.Facts(), want)
	}
	f, ok := procexec.ResultOf(fmt.Errorf("outer: %w", err))
	if !ok || !reflect.DeepEqual(f.Facts(), want) {
		t.Fatalf("error facts = %#v, %v", f, ok)
	}
	facts := f.Facts()
	facts["exit_code"] = 9
	if !reflect.DeepEqual(r.Facts(), want) {
		t.Fatal("facts map shared")
	}
}

// DHF-TEST: keel/requirement-218, keel/ac-1017, keel/ac-1018
func TestRunFactsCounts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		out, err io.Writer
		limit    int
		a, b     int64
		reason   string
	}{
		{"writers", io.Discard, io.Discard, 0, 150, 0, ""},
		{"limit only", nil, nil, 1000, 150, 0, ""},
		{"limit", io.Discard, io.Discard, 100, 100, 0, "output_limit"},
		{"stdout only", io.Discard, nil, 0, 150, -1, ""},
		{"unobserved", nil, nil, 0, -1, -1, ""},
		{"writer failure", factsFailWriter{}, nil, 0, 150, -1, "writer_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := procexec.Start(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", "printf '%0150d' 0"}, Stdout: tc.out, Stderr: tc.err, MaxOutputBytes: tc.limit})
			if err != nil {
				t.Fatal(err)
			}
			r, _ := p.Wait()
			if r.StdoutBytes != tc.a || r.StderrBytes != tc.b || string(r.KillReason) != tc.reason {
				t.Fatalf("result = %+v", r)
			}
		})
	}
	var p *procexec.Process
	r, _ := p.Wait()
	if r.StdoutBytes != -1 || r.StderrBytes != -1 {
		t.Fatal(r)
	}
}

type factsFailWriter struct{}

func (factsFailWriter) Write(p []byte) (int, error) { return 0, io.ErrClosedPipe }

// DHF-TEST: keel/requirement-218, keel/ac-1019
func TestFactsPublicError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "directoryCanary")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p, err := procexec.Start(context.Background(), procexec.Request{Dir: dir, Program: "sh", Args: []string{"-c", "printf outputCanary; printf outputCanary >&2; exit 3", "argumentCanary"}, Env: procexec.NewEnv().Set("FACTS_CANARY", "environmentCanary"), Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	r, _ := p.Wait()
	b, err := json.Marshal(&logging.OperationalError{Public: r.Facts()})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"outputCanary", "argumentCanary", "environmentCanary", "directoryCanary", "REDACTED"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("leaked %s: %s", secret, b)
		}
	}
	var decoded struct{ Public map[string]any }
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(r.Facts())
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(wantJSON, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Public, want) {
		t.Fatalf("public = %s", b)
	}
}

// DHF-TEST: keel/requirement-218, keel/ac-1030
func TestFactsErrorWrapping(t *testing.T) {
	e := &os.PathError{Op: "read", Path: "stub", Err: io.ErrClosedPipe}
	r := procexec.Result{ExitCode: 3}
	wrapped := procexec.WithResult(e, r)
	if wrapped.Error() != e.Error() || !errors.Is(wrapped, e) {
		t.Fatal(wrapped)
	}
	var typed *os.PathError
	if !errors.As(wrapped, &typed) || typed != e {
		t.Fatal("typed error lost")
	}
	f, ok := procexec.ResultOf(fmt.Errorf("outer: %w", wrapped))
	if !ok || !reflect.DeepEqual(f.Facts(), r.Facts()) {
		t.Fatal(f, ok)
	}
	if procexec.WithResult(nil, r) != nil {
		t.Fatal("wrapped nil")
	}
	if f, ok := procexec.ResultOf(e); ok || f != (procexec.Result{}) {
		t.Fatal(f, ok)
	}
}

// DHF-TEST: keel/requirement-218, keel/ac-1016, keel/ac-1017, keel/ac-1018
func TestFactsEndRecord(t *testing.T) {
	for _, tc := range []struct {
		name, script, reason string
		writer               io.Writer
		limit                int
		deadline             bool
	}{
		{"normal", "printf x", "", io.Discard, 0, false},
		{"exit3", "printf x; exit 3", "", io.Discard, 0, false},
		{"writer", "while :; do printf x; done", "writer_error", factsFailWriter{}, 0, false},
		{"wrapped limit", "while :; do printf x; done", "output_limit", factsLimitWriter{}, 0, false},
		{"limit", "while :; do printf x; done", "output_limit", io.Discard, 100, false},
		{"deadline", "sleep 10", "context_cancel", io.Discard, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := mustLogger(t, logging.Config{Service: "facts", ConsoleLevel: slog.LevelDebug, Console: logging.ConsoleJSON, ConsoleWriter: &buf})
			ctx := context.Background()
			if tc.deadline {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 20*time.Millisecond)
				defer cancel()
			}
			p, err := procexec.Start(ctx, procexec.Request{Program: "sh", Args: []string{"-c", tc.script}, Stdout: tc.writer, MaxOutputBytes: tc.limit, Logger: logger, Configure: procexec.KillProcessGroupOnCancel(time.Millisecond)})
			if err != nil {
				t.Fatal(err)
			}
			r, _ := p.Wait()
			ends := recordsWithEvent(parseJSONLogRecords(t, buf.String()), "process_end")
			if len(ends) != 1 {
				t.Fatal(ends)
			}
			if string(r.KillReason) != tc.reason {
				t.Fatal(r)
			}
			if tc.reason == "" {
				if _, ok := ends[0]["kill_reason"]; ok {
					t.Fatal(ends)
				}
			} else if ends[0]["kill_reason"] != tc.reason {
				t.Fatal(ends)
			}
			if ends[0]["elapsed_ms"] != float64(r.Duration.Milliseconds()) {
				t.Fatal(ends, r)
			}
		})
	}
}

type factsLimitWriter struct{}

func (factsLimitWriter) Write(p []byte) (int, error) {
	return 0, fmt.Errorf("limit: %w", procexec.ErrOutputLimitExceeded)
}

// DHF-TEST: keel/requirement-218, keel/ac-1018
func TestFactsAdditionalCounts(t *testing.T) {
	t.Run("logger only", func(t *testing.T) {
		var buf bytes.Buffer
		logger := mustLogger(t, logging.Config{Service: "facts", ConsoleLevel: slog.LevelDebug, Console: logging.ConsoleJSON, ConsoleWriter: &buf})
		p, err := procexec.Start(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", "printf '%0150d' 0"}, Logger: logger})
		if err != nil {
			t.Fatal(err)
		}
		r, _ := p.Wait()
		if r.StdoutBytes != 150 || r.StderrBytes != 0 {
			t.Fatal(r)
		}
	})
	t.Run("second write fails", func(t *testing.T) {
		signal := filepath.Join(t.TempDir(), "continue")
		w := &factsSecondWriter{signal: signal}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p, err := procexec.Start(ctx, procexec.Request{Program: "sh", Args: []string{"-c", "printf '%050d' 0; while [ ! -f '" + signal + "' ]; do sleep 0.01; done; printf '%0100d' 0"}, Stdout: w})
		if err != nil {
			t.Fatal(err)
		}
		r, _ := p.Wait()
		if w.calls != 2 || w.second != 100 || r.StdoutBytes != int64(50+w.second) || r.KillReason != "writer_error" {
			t.Fatal(r, w)
		}
	})
	t.Run("dual stream limit", func(t *testing.T) {
		p, err := procexec.Start(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", "printf '%080d' 0 & printf '%080d' 0 >&2 & wait"}, MaxOutputBytes: 100})
		if err != nil {
			t.Fatal(err)
		}
		r, _ := p.Wait()
		if r.StdoutBytes+r.StderrBytes != 100 || r.KillReason != "output_limit" {
			t.Fatal(r)
		}
	})
}

type factsSecondWriter struct {
	signal        string
	calls, second int
}

func (w *factsSecondWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == 1 {
		if len(p) != 50 {
			return 0, fmt.Errorf("first read = %d", len(p))
		}
		return len(p), os.WriteFile(w.signal, nil, 0600)
	}
	w.second = len(p)
	return 0, io.ErrClosedPipe
}

// DHF-TEST: keel/requirement-218, keel/ac-1017
func TestFactsCallerCancellation(t *testing.T) {
	var buf bytes.Buffer
	logger := mustLogger(t, logging.Config{Service: "facts", ConsoleLevel: slog.LevelDebug, Console: logging.ConsoleJSON, ConsoleWriter: &buf})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{}, 1)
	p, err := procexec.Start(ctx, procexec.Request{Program: "sh", Args: []string{"-c", "printf ready; while :; do sleep 1; done"}, Stdout: factsReadyWriter{ready}, Logger: logger, Configure: procexec.KillProcessGroupOnCancel(time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		cancel()
		_, _ = p.Wait()
		t.Fatal("child did not start writing")
	}
	cancel()
	r, _ := p.Wait()
	ends := recordsWithEvent(parseJSONLogRecords(t, buf.String()), "process_end")
	if r.KillReason != "context_cancel" || len(ends) != 1 || ends[0]["kill_reason"] != string(r.KillReason) {
		t.Fatal(r, ends)
	}
}

type factsReadyWriter struct{ ready chan struct{} }

func (w factsReadyWriter) Write(p []byte) (int, error) {
	select {
	case w.ready <- struct{}{}:
	default:
	}
	return len(p), nil
}

// argsLogger records the args of every process end call it receives.
type argsLogger struct {
	mu   sync.Mutex
	ends [][]any
}

func (l *argsLogger) record(msg string, args []any) {
	if msg != "process end" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ends = append(l.ends, args)
}

func (l *argsLogger) Debug(msg string, args ...any) { l.record(msg, args) }
func (l *argsLogger) Error(msg string, args ...any) { l.record(msg, args) }
func (l *argsLogger) Info(msg string, args ...any)  { l.record(msg, args) }
func (l *argsLogger) InfoContext(_ context.Context, msg string, args ...any) {
	l.record(msg, args)
}

// TestEndRecordKillReasonIsPlainString proves the process end record carries
// kill_reason as a plain string value, not as the exec.KillReason type, so a
// handler that inspects attribute kinds sees slog.KindString.
//
// DHF-TEST: keel/requirement-218, keel/ac-1017
func TestEndRecordKillReasonIsPlainString(t *testing.T) {
	logger := &argsLogger{}
	p, err := procexec.Start(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", "printf x; sleep 5"}, Stdout: factsFailWriter{}, Logger: logger, Configure: procexec.KillProcessGroupOnCancel(time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	r, _ := p.Wait()
	if r.KillReason != procexec.KillReasonWriterError {
		t.Fatalf("KillReason = %q, want %q", r.KillReason, procexec.KillReasonWriterError)
	}
	logger.mu.Lock()
	defer logger.mu.Unlock()
	if len(logger.ends) != 1 {
		t.Fatalf("process end calls = %d, want 1", len(logger.ends))
	}
	rec := slog.NewRecord(time.Time{}, slog.LevelInfo, "process end", 0)
	rec.Add(logger.ends[0]...)
	found := false
	rec.Attrs(func(a slog.Attr) bool {
		if a.Key != "kill_reason" {
			return true
		}
		found = true
		if a.Value.Kind() != slog.KindString || a.Value.String() != "writer_error" {
			t.Errorf("kill_reason = %v (kind %v), want string writer_error", a.Value.Any(), a.Value.Kind())
		}
		return false
	})
	if !found {
		t.Fatalf("process end args %v carry no kill_reason", logger.ends[0])
	}
}

func (l *argsLogger) Warn(msg string, args ...any) { l.record(msg, args) }
