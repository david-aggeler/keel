package log_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1012
func TestFailureHostSinks(t *testing.T) {
	for _, mode := range []string{"direct", "context", "from-slog"} {
		for _, kind := range []string{"direct", "wrapped", "nested", "plain", "no cause", "joined"} {
			t.Run(mode+"/"+kind, func(t *testing.T) {
				var console, external bytes.Buffer
				dir := t.TempDir()
				ctx := context.WithValue(context.Background(), failureTestKey{}, "request-context")
				var seen any
				observer := &failureContextObserver{Handler: slog.NewJSONHandler(&external, nil), seen: &seen}
				l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: &console, TextDir: dir, JSONLDir: dir, Handlers: []slog.Handler{observer}})
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
				if err := l.RegisterSecret("c", redact.NewSecret("canary-7f3a9c")); err != nil {
					t.Fatal(err)
				}
				e := logging.NewOperationalError("db.down", errors.New("pw canary-7f3a9c refused"))
				e.CorrelationID = "req-1"
				var input error = e
				want := "pw [REDACTED:c] refused"
				switch kind {
				case "joined":
					input = errors.Join(e, errors.New("other"))
					want = "pw [REDACTED:c] refused"
				case "wrapped":
					input = fmt.Errorf("sync a: %w", e)
					want = "sync a: db.down (correlation_id=req-1): pw [REDACTED:c] refused"
				case "nested":
					input = logging.NewOperationalError("outer", e)
					want = "db.down (correlation_id=req-1): pw [REDACTED:c] refused"
				case "plain":
					input = errors.New("plain canary-7f3a9c")
					want = "plain [REDACTED:c]"
				case "no cause":
					input = logging.NewOperationalError("none", nil)
					want = ""
				}
				var got error
				switch mode {
				case "direct":
					got = l.Failure("tool failed", input, "tool", "sync")
				case "context":
					got = l.FailureContext(ctx, "tool failed", input, "tool", "sync")
				case "from-slog":
					got = logging.FromSlog(l.Slog()).Failure("tool failed", input, "tool", "sync")
				}
				if b, err := json.Marshal(got); err != nil || strings.Contains(string(b), "canary-7f3a9c") || strings.Contains(string(b), "refused") {
					t.Fatalf("public result: %s %v", b, err)
				}
				if strings.Contains(console.String(), "canary-7f3a9c") {
					t.Fatal(console.String())
				}
				if strings.Count(external.String(), "\n") != 1 {
					t.Fatal(external.String())
				}
				if mode == "context" && *observer.seen != "request-context" {
					t.Fatal("context lost")
				}
				if got == nil {
					t.Fatal("nil result")
				}
				if strings.Contains(external.String(), "root_cause") || strings.Contains(external.String(), "private refused") || strings.Contains(external.String(), "spoof") {
					t.Fatal(external.String())
				}
				if want != "" && !strings.Contains(console.String(), want) {
					t.Fatalf("console: %s; want %s", console.String(), want)
				}
				if strings.Contains(got.Error(), "refused") || strings.Contains(got.Error(), "canary-7f3a9c") {
					t.Fatal(got.Error())
				}
				id := got.(*logging.OperationalError).CorrelationID
				assertFailureRecord(t, console.Bytes(), id, want, true, true)
				assertFailureRecord(t, external.Bytes(), id, "", false, true)
				files, err := filepath.Glob(filepath.Join(dir, "*"))
				if err != nil {
					t.Fatal(err)
				}
				if len(files) != 2 {
					t.Fatalf("files: %v", files)
				}
				for _, path := range files {
					b, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					assertFailureRecord(t, b, id, want, true, strings.HasSuffix(path, ".jsonl"))
					if want != "" && !strings.Contains(string(b), want) {
						t.Fatalf("file: %s", b)
					}
				}
			})
		}
	}
}

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1013
func TestFailureIdentityMatrix(t *testing.T) {
	for _, kind := range []string{"nil", "typed nil", "wrapped nil", "valid", "empty", "invalid", "foreign"} {
		t.Run(kind, func(t *testing.T) {
			var out bytes.Buffer
			l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: &out})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			e := logging.NewOperationalError("fs.missing", fs.ErrNotExist)
			e.CorrelationID = "req-1"
			var input error = e
			var empty *logging.OperationalError
			switch kind {
			case "nil":
				input = nil
			case "typed nil":
				input = empty
			case "wrapped nil":
				input = fmt.Errorf("wrapped: %w", empty)
			case "empty":
				e.CorrelationID = ""
			case "invalid":
				e.CorrelationID = "a b"
			case "foreign":
				input = fs.ErrNotExist
			}
			original := e.CorrelationID
			got := l.Failure("m", input, "code", "spoof", "correlation_id", "spoof", "public", "spoof", "err", "spoof", "root_cause", "spoof", "correlation_id_replaced", "spoof", "tool", "sync")
			if kind == "nil" || kind == "typed nil" {
				if got != nil || out.Len() != 0 {
					t.Fatal("nil must log nothing")
				}
				return
			}
			op, ok := got.(*logging.OperationalError)
			if !ok {
				t.Fatal("missing operational error")
			}
			if strings.Count(out.String(), "\n") != 1 || strings.Contains(out.String(), "spoof") || !strings.Contains(out.String(), `"tool":"sync"`) {
				t.Fatal(out.String())
			}
			if kind == "valid" && op != e {
				t.Fatal("valid id must retain pointer")
			}
			if kind == "empty" || kind == "invalid" {
				if op == e || e.CorrelationID != original || !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(op.CorrelationID) {
					t.Fatal("copy/id invariant")
				}
			}
			if strings.Contains(out.String(), `"correlation_id_replaced":true`) != (kind == "invalid") {
				t.Fatal(out.String())
			}
			if kind == "foreign" && (!errors.Is(got, fs.ErrNotExist) || op.Code != "") {
				t.Fatal("foreign chain")
			}
			if kind == "wrapped nil" && op.Code != "" {
				t.Fatal("wrapped nil code")
			}
		})
	}
}

type failureTestKey struct{}
type failureContextObserver struct {
	slog.Handler
	seen *any
}

func (h *failureContextObserver) Handle(ctx context.Context, r slog.Record) error {
	*h.seen = ctx.Value(failureTestKey{})
	return h.Handler.Handle(ctx, r)
}

func (h *failureContextObserver) WithAttrs(a []slog.Attr) slog.Handler {
	return &failureContextObserver{Handler: h.Handler.WithAttrs(a), seen: h.seen}
}
func (h *failureContextObserver) WithGroup(n string) slog.Handler {
	return &failureContextObserver{Handler: h.Handler.WithGroup(n), seen: h.seen}
}

// assertFailureRecord verifies one sink record and its public/host boundary.
func assertFailureRecord(t *testing.T, b []byte, id, cause string, host, structured bool) {
	t.Helper()
	if (structured && strings.Count(string(b), "\n") != 1) || (!structured && strings.Count(string(b), "\tERROR\t") != 1) {
		t.Fatalf("record count: %s", b)
	}
	if structured {
		var r map[string]any
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		e, ok := r["err"].(map[string]any)
		if !ok || e["correlation_id"] != id || r["level"] != "ERROR" || r["msg"] != "tool failed" || r["tool"] != "sync" {
			t.Fatalf("shape: %s", b)
		}
		root, exists := r["root_cause"]
		if exists != (host && cause != "") || (exists && !strings.Contains(root.(string), cause)) {
			t.Fatalf("cause: %s", b)
		}
	} else {
		for _, want := range []string{"ERROR", "tool failed", "tool=sync", "correlation_id=" + id} {
			if !strings.Contains(string(b), want) {
				t.Fatalf("missing %s: %s", want, b)
			}
		}
		if strings.Contains(string(b), "root_cause=") != (cause != "") {
			t.Fatalf("cause presence: %s", b)
		}
	}
}

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1011
func TestOrdinaryErrorAllSinks(t *testing.T) {
	var console, external bytes.Buffer
	dir := t.TempDir()
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: &console, TextDir: dir, JSONLDir: dir, Handlers: []slog.Handler{slog.NewJSONHandler(&external, nil)}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	e := logging.NewOperationalError("fs.missing", &fs.PathError{Op: "open", Path: "/canary-7f3a9c", Err: fs.ErrNotExist})
	e.CorrelationID = "req-1"
	e.Public = map[string]any{"attempt": 3}
	e.Op, e.Task, e.LogFile, e.Hint = "open", "sync", "run.log", "inspect"
	e.StartLine, e.ExitCode = 3, 4
	e.Message = "postgres://u:pw123456@h"
	e.Metadata = map[string]any{"detail": "postgres://u:pw123456@h"}
	l.Error("failed", "err", e)
	l.Error("failed", "err", fmt.Errorf("sync: %w", e))
	sinks := map[string][]byte{"console": console.Bytes(), "external": external.Bytes()}
	files, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil || len(files) != 2 {
		t.Fatalf("files: %v %v", files, err)
	}
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sinks[path] = b
	}
	for name, b := range sinks {
		t.Run(name, func(t *testing.T) {
			text := string(b)
			for _, forbidden := range []string{"canary-7f3a9c", "root_cause", "pw123456"} {
				if strings.Contains(text, forbidden) {
					t.Fatalf("leak %s: %s", forbidden, b)
				}
			}
			if strings.HasSuffix(name, ".log") {
				for _, want := range []string{"code=fs.missing", "correlation_id=req-1", "public={attempt=3}", "op=open", "task=sync", "log_file=run.log", "start_line=3", "exit_code=4", "hint=inspect", "postgres://u:***@h"} {
					if !strings.Contains(text, want) {
						t.Fatalf("missing %s: %s", want, b)
					}
				}
				return
			}
			lines := bytes.Split(bytes.TrimSpace(b), []byte("\n"))
			if len(lines) != 2 {
				t.Fatalf("count: %s", b)
			}
			var r map[string]any
			if err := json.Unmarshal(lines[0], &r); err != nil {
				t.Fatal(err)
			}
			attrs, ok := r["err"].(map[string]any)
			if !ok {
				t.Fatalf("missing error: %s", b)
			}
			for key, want := range map[string]any{"code": "fs.missing", "correlation_id": "req-1", "op": "open", "task": "sync", "log_file": "run.log", "start_line": float64(3), "exit_code": float64(4), "hint": "inspect", "message": "postgres://u:***@h", "detail": "postgres://u:***@h"} {
				if attrs[key] != want {
					t.Fatalf("%s: got %v want %v", key, attrs[key], want)
				}
			}
			pub, ok := attrs["public"].(map[string]any)
			if !ok || pub["attempt"] != float64(3) {
				t.Fatalf("public: %v", attrs)
			}
		})
	}
}

type inlineFailureValue struct{ value slog.Value }

func (v inlineFailureValue) LogValue() slog.Value { return v.value }

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1013
// DHF-TEST: keel/ac-1012
func TestFailureInlineGroups(t *testing.T) {
	for _, mode := range []string{"inline", "nested", "valuer"} {
		t.Run(mode, func(t *testing.T) {
			var host, injected bytes.Buffer
			l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: &host, Handlers: []slog.Handler{slog.NewJSONHandler(&injected, nil)}})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			fields := []any{"code", "spoof", "correlation_id", "spoof", "public", "spoof", "err", "spoof", "root_cause", "spoof", "correlation_id_replaced", "spoof", "tool", "sync", slog.Group("named", "code", "allowed")}
			a := slog.Group("", fields...)
			if mode == "nested" {
				a = slog.Group("", a)
			}
			if mode == "valuer" {
				a = slog.Any("", inlineFailureValue{value: slog.GroupValue(a)})
			}
			got := l.Failure("tool failed", logging.NewOperationalError("db.down", errors.New("private cause")), a)
			id := got.(*logging.OperationalError).CorrelationID
			assertFailureRecord(t, host.Bytes(), id, "private cause", true, true)
			assertFailureRecord(t, injected.Bytes(), id, "", false, true)
			for _, b := range []*bytes.Buffer{&host, &injected} {
				if strings.Contains(b.String(), "spoof") || !strings.Contains(b.String(), `"named":{"code":"allowed"}`) {
					t.Fatal(b.String())
				}
			}
		})
	}
}
