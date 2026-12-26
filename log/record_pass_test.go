package log

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	redacted "github.com/david-aggeler/keel/internal/redact"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

type valueCapture struct{ values map[string]slog.Value }

func (h *valueCapture) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}
func (h *valueCapture) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool { h.values[a.Key] = a.Value; return true })
	return nil
}
func (h *valueCapture) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *valueCapture) WithGroup(string) slog.Handler      { return h }

// DHF-TEST: keel/requirement-212, keel/ac-971
func TestRecordPassIdentity(t *testing.T) {
	logger, console, capture, _ := newRecordBoundary(t)
	attrs := []slog.Attr{slog.Int("count", 3), slog.Bool("ok", true), slog.Time("time", time.Now()), slog.Duration("duration", time.Second), slog.Int("token", 5), slog.Any("struct", struct{ Count int }{3}), slog.Any("map", map[string]int{"count": 3}), slog.Any("bytes", []byte("clean"))}
	logger.Slog().LogAttrs(context.Background(), slog.LevelInfo, "record", attrs...)
	for _, a := range attrs {
		got := capture.values[a.Key]
		if got.Kind() != a.Value.Kind() || !reflect.DeepEqual(got.Any(), a.Value.Any()) {
			t.Errorf("identity changed for %s", a.Key)
		}
	}
	for _, output := range []string{boundaryOutputs(t, logger, console)[0], boundaryOutputs(t, logger, console)[2]} {
		var record map[string]any
		if err := json.Unmarshal([]byte(output), &record); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"struct", "map"} {
			if _, ok := record[key].(map[string]any); !ok {
				t.Fatalf("%s is not an object", key)
			}
		}
	}
}

type switchRender struct{ dirty *bool }

func (v switchRender) String() string {
	if *v.dirty {
		return "canary-7f3a9c"
	}
	return "clean"
}
func (v switchRender) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, v.String()) }
func (v switchRender) MarshalJSON() ([]byte, error) {
	return []byte(`{"value":"` + v.String() + `"}`), nil
}
func (v switchRender) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// DHF-TEST: keel/requirement-212, keel/ac-1025
func TestRecordPassCheckedRendering(t *testing.T) {
	dirty := false
	logger, console, capture, pass := newRecordBoundary(t)
	pass.after = func() { dirty = true }
	logger.Info("record", "value", switchRender{&dirty})
	for i, output := range boundaryOutputs(t, logger, console) {
		if strings.Contains(output, "canary-7f3a9c") || !strings.Contains(output, "clean") {
			t.Fatalf("sink %d did not reuse checked rendering", i)
		}
		if i != 1 && !strings.Contains(output, `"value":{"value":"clean"}`) {
			t.Fatal("checked JSON object lost")
		}
	}

	if _, ok := capture.values["value"].Any().(switchRender); !ok {
		t.Fatal("external identity lost")
	}
}

type countValuer struct{ calls *int }

func (v countValuer) LogValue() slog.Value { *v.calls++; return slog.StringValue("clean") }

// DHF-TEST: keel/requirement-212, keel/ac-973
func TestRecordPassCount(t *testing.T) {
	logger, _, _, pass := newRecordBoundary(t)
	l := logger.Slog()
	before := pass.scans.Load()
	l.Info("record", "one", "clean", "two", "clean")
	if got := pass.scans.Load() - before; got != 3 {
		t.Fatalf("scan count %d, want 3", got)
	}
	calls := 0
	l.Debug("disabled", "value", countValuer{&calls})
	if pass.scans.Load()-before != 3 || calls != 0 {
		t.Fatal("disabled record evaluated")
	}
}

// DHF-TEST: keel/requirement-212
func TestRecordPassLargeValuePerformance(t *testing.T) {
	if os.Getenv("KEEL_REDACT_BENCH") == "" {
		t.Skip("on-demand 1 MiB benchmark")
	}
	value := slog.AnyValue(struct{ Payload string }{strings.Repeat("x", 1<<20)})
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			(*redactionPass)(nil).value("object", value)
		}
	})
	t.Logf("1 MiB object check: %s; %s", result.String(), result.MemString())
}

type verboseSecret struct{}

func (verboseSecret) Format(state fmt.State, _ rune) {
	s := "clean"
	if state.Flag('+') {
		s = "canary-7f3a9c"
	}
	_, _ = io.WriteString(state, s)
}

// DHF-TEST: keel/requirement-212, keel/ac-1025
func TestRecordPassVerboseRendering(t *testing.T) {
	engine, err := redact.NewBuilder().AddSecret("fixture", secret.New("canary-7f3a9c")).Build()
	if err != nil {
		t.Fatal(err)
	}
	logger, console, capture, pass := newRecordBoundary(t)
	pass.engine = engine
	logger.Info("record", "object", verboseSecret{})
	for _, output := range boundaryOutputs(t, logger, console) {
		if strings.Contains(output, "canary-7f3a9c") || !strings.Contains(output, "REDACTED") {
			t.Fatal("verbose-only secret not masked")
		}
	}
	got := capture.values["object"]
	if got.Kind() != slog.KindString || strings.Contains(got.String(), "canary-7f3a9c") {
		t.Fatal("injected verbose secret not masked")
	}
}

// newRecordBoundary exercises the public sink configuration with per-pass hooks.
func newRecordBoundary(t *testing.T) (*Logger, *bytes.Buffer, *valueCapture, *redactionPass) {
	t.Helper()
	console := &bytes.Buffer{}
	capture := &valueCapture{values: map[string]slog.Value{}}
	dir := t.TempDir()
	logger, err := New(Config{Console: ConsoleJSON, ConsoleWriter: console, TextDir: dir, JSONLDir: dir, FileLevel: slog.LevelInfo, Handlers: []slog.Handler{capture}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logger.Close() })
	pass := logger.base.Handler().(redacted.Handler).Handler.(multiHandler).pass
	return logger, console, capture, pass
}

func boundaryOutputs(t *testing.T, logger *Logger, console *bytes.Buffer) []string {
	t.Helper()
	outputs := []string{console.String()}
	for _, path := range []string{logger.TextLogPath(), logger.RunLogPath()} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, string(body))
	}
	return outputs
}

type mutateBytes struct {
	target      []byte
	replacement string
}

func (m mutateBytes) String() string { copy(m.target, m.replacement); return "clean" }

// DHF-TEST: keel/requirement-212, keel/ac-1025
func TestRecordPassMutableBytes(t *testing.T) {
	logger, console, capture, _ := newRecordBoundary(t)
	dirty := "postgres://u:canary-7f3a9c@h/db"
	original := strings.Repeat("x", len(dirty))
	buffer := []byte(original)
	logger.Info("record", "bytes", buffer, "mutator", mutateBytes{buffer, dirty})
	outputs := boundaryOutputs(t, logger, console)
	for i, output := range outputs {
		if strings.Contains(output, "canary-7f3a9c") {
			t.Fatalf("sink %d leaked bytes", i)
		}
		if i != 1 {
			var record map[string]json.RawMessage
			if err := json.Unmarshal([]byte(output), &record); err != nil {
				t.Fatal(err)
			}
			var got []byte
			if err := json.Unmarshal(record["bytes"], &got); err != nil {
				t.Fatal(err)
			}
			if string(got) != original {
				t.Fatalf("sink %d wrote unchecked bytes", i)
			}
		}
	}
	got := capture.values["bytes"].Any().([]byte)
	if &got[0] != &buffer[0] {
		t.Fatal("injected byte identity lost")
	}
}
