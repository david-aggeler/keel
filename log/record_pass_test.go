package log

import (
	"bytes"
	"context"
	"fmt"
	redaction "github.com/david-aggeler/keel/redact"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type valueCapture struct{ values map[string]slog.Value }

func (h *valueCapture) Enabled(context.Context, slog.Level) bool { return true }
func (h *valueCapture) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool { h.values[a.Key] = a.Value; return true })
	return nil
}
func (h *valueCapture) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *valueCapture) WithGroup(string) slog.Handler      { return h }

// DHF-TEST: keel/requirement-212, keel/ac-971
func TestRecordPassIdentity(t *testing.T) {
	capture := &valueCapture{values: map[string]slog.Value{}}
	logger, err := New(Config{Console: ConsoleNone, Handlers: []slog.Handler{capture}})
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()
	attrs := []slog.Attr{slog.Int("count", 3), slog.Bool("ok", true), slog.Time("time", time.Now()), slog.Duration("duration", time.Second), slog.Int("token", 5), slog.Any("struct", struct{ Count int }{3}), slog.Any("map", map[string]int{"count": 3}), slog.Any("bytes", []byte("clean"))}
	logger.Slog().LogAttrs(context.Background(), slog.LevelInfo, "record", attrs...)
	for _, a := range attrs {
		got := capture.values[a.Key]
		if got.Kind() != a.Value.Kind() || !reflect.DeepEqual(got.Any(), a.Value.Any()) {
			t.Errorf("identity changed for %s", a.Key)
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
func (v switchRender) MarshalJSON() ([]byte, error) {
	return []byte(`{"value":"` + v.String() + `"}`), nil
}
func (v switchRender) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// DHF-TEST: keel/requirement-212, keel/ac-1025
func TestRecordPassCheckedRendering(t *testing.T) {
	dirty := false
	var jsonOut, textOut bytes.Buffer
	capture := &valueCapture{values: map[string]slog.Value{}}
	pass := &redactionPass{after: func() { dirty = true }}
	h := multiHandler{handlers: []slog.Handler{slog.NewJSONHandler(&jsonOut, nil), newConsoleHandler(&textOut, slog.LevelInfo, false, nil), capture}, mandatoryHandlers: 2, pass: pass}
	slog.New(h).Info("record", "value", switchRender{&dirty})
	if strings.Contains(jsonOut.String()+textOut.String(), "canary-7f3a9c") || !strings.Contains(jsonOut.String(), `"value":{"value":"clean"}`) {
		t.Fatal("checked rendering not reused")
	}
	if _, ok := capture.values["value"].Any().(switchRender); !ok {
		t.Fatal("external identity lost")
	}
}

type countValuer struct{ calls *int }

func (v countValuer) LogValue() slog.Value { *v.calls++; return slog.StringValue("clean") }

// DHF-TEST: keel/requirement-212, keel/ac-973
func TestRecordPassCount(t *testing.T) {
	var a, b bytes.Buffer
	pass := &redactionPass{}
	h := multiHandler{handlers: []slog.Handler{slog.NewJSONHandler(&a, nil), slog.NewTextHandler(&b, nil)}, mandatoryHandlers: 2, pass: pass}
	l := slog.New(h)
	l.Info("record", "one", "clean", "two", "clean")
	if got := pass.scans.Load(); got != 3 {
		t.Fatalf("scan count %d, want 3", got)
	}
	calls := 0
	l.Debug("disabled", "value", countValuer{&calls})
	if pass.scans.Load() != 3 || calls != 0 {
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
	engine, err := redaction.NewBuilder().AddSecret("fixture", redaction.NewSecret("canary-7f3a9c")).Build()
	if err != nil {
		t.Fatal(err)
	}
	pass := &redactionPass{engine: engine}
	got := pass.value("object", slog.AnyValue(verboseSecret{}))
	if got.Kind() != slog.KindString || strings.Contains(got.String(), "canary-7f3a9c") || !strings.Contains(got.String(), "REDACTED") {
		t.Fatal("verbose-only secret not masked")
	}
}
