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
	"testing"
	"time"
)

// DHF-TEST: keel/requirement-218, keel/ac-1016, keel/ac-1018, keel/ac-1030
func TestRunFacts(t *testing.T) {
	p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", "printf 0123456789; printf 01234 >&2; exit 3"}, Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	r, err := p.Wait()
	want := map[string]any{"exit_code": 3, "elapsed_ms": r.Duration.Milliseconds(), "kill_reason": "", "stdout_bytes": int64(10), "stderr_bytes": int64(5)}
	if !reflect.DeepEqual(r.Facts(), want) {
		t.Fatalf("facts = %#v, want %#v", r.Facts(), want)
	}
	f, ok := procexec.FactsOf(fmt.Errorf("outer: %w", err))
	if !ok || !reflect.DeepEqual(f, want) {
		t.Fatalf("error facts = %#v, %v", f, ok)
	}
	f["exit_code"] = 9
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
			p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", "printf '%0150d' 0"}, Stdout: tc.out, Stderr: tc.err, MaxOutputBytes: tc.limit})
			if err != nil {
				t.Fatal(err)
			}
			r, _ := p.Wait()
			if r.StdoutBytes != tc.a || r.StderrBytes != tc.b || r.KillReason != tc.reason {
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
	p, err := procexec.ProcessStart(context.Background(), procexec.Request{Dir: dir, Program: "sh", Args: []string{"-c", "printf outputCanary; printf outputCanary >&2; exit 3", "argumentCanary"}, Env: []string{"FACTS_CANARY=environmentCanary"}, Stdout: io.Discard, Stderr: io.Discard})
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
	e := io.ErrClosedPipe
	r := procexec.Result{ExitCode: 3}
	wrapped := procexec.WithResult(e, r)
	if wrapped.Error() != e.Error() || !errors.Is(wrapped, e) {
		t.Fatal(wrapped)
	}
	f, ok := procexec.FactsOf(fmt.Errorf("outer: %w", wrapped))
	if !ok || !reflect.DeepEqual(f, r.Facts()) {
		t.Fatal(f, ok)
	}
	if procexec.WithResult(nil, r) != nil {
		t.Fatal("wrapped nil")
	}
	if f, ok := procexec.FactsOf(e); ok || f != nil {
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
			logger := mustLogger(t, logging.Config{Service: "facts", ConsoleVerbosity: slog.LevelDebug, Console: logging.ConsoleJSON, Writer: &buf})
			ctx := context.Background()
			if tc.deadline {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 20*time.Millisecond)
				defer cancel()
			}
			p, err := procexec.ProcessStart(ctx, procexec.Request{Program: "sh", Args: []string{"-c", tc.script}, Stdout: tc.writer, MaxOutputBytes: tc.limit, Logger: logger, Configure: procexec.KillProcessGroupOnCancel(time.Millisecond)})
			if err != nil {
				t.Fatal(err)
			}
			r, _ := p.Wait()
			ends := recordsWithEvent(parseJSONLogRecords(t, buf.String()), "process_end")
			if len(ends) != 1 {
				t.Fatal(ends)
			}
			if r.KillReason != tc.reason {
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
