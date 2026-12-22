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
	for _, kind := range []string{"direct", "wrapped", "nested", "plain", "no cause", "joined"} {
		t.Run(kind, func(t *testing.T) {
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
			got := logging.FromSlog(l.Slog()).FailureContext(ctx, "tool failed", input, "tool", "sync", "root_cause", "spoof", "err", "spoof")
			if b, err := json.Marshal(got); err != nil || strings.Contains(string(b), "canary-7f3a9c") || strings.Contains(string(b), "refused") {
				t.Fatalf("public result: %s %v", b, err)
			}
			if strings.Contains(console.String(), "canary-7f3a9c") {
				t.Fatal(console.String())
			}
			if strings.Count(external.String(), "\n") != 1 {
				t.Fatal(external.String())
			}
			if *observer.seen != "request-context" {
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
				if want != "" && !strings.Contains(string(b), want) {
					t.Fatalf("file: %s", b)
				}
			}
		})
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
