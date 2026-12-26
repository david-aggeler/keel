package log

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/david-aggeler/keel/secret"
)

// recordingHandler keeps every attribute it receives, groups flattened to
// dotted keys, for assertions on what an injected handler sees.
type recordingHandler struct {
	mu    *sync.Mutex
	attrs map[string]slog.Value
}

func newRecordingHandler() recordingHandler {
	return recordingHandler{mu: &sync.Mutex{}, attrs: map[string]slog.Value{}}
}

func (h recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h recordingHandler) WithGroup(string) slog.Handler            { return h }
func (h recordingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range attrs {
		h.attrs[a.Key] = a.Value
	}
	return h
}
func (h recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var add func(prefix string, a slog.Attr)
	add = func(prefix string, a slog.Attr) {
		if a.Value.Kind() == slog.KindGroup {
			for _, m := range a.Value.Group() {
				add(prefix+a.Key+".", m)
			}
			return
		}
		h.attrs[prefix+a.Key] = a.Value
	}
	r.Attrs(func(a slog.Attr) bool { add("", a); return true })
	return nil
}

type cleartextField struct{ C secret.Cleartext }

// cleartextValuer would hand its field to slog; the record pass must not let
// LogValue run.
type cleartextValuer struct {
	C   secret.Cleartext
	ran *bool
}

func (v cleartextValuer) LogValue() slog.Value {
	*v.ran = true
	return slog.AnyValue(v.C)
}

func readDirText(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out.Write(b)
	}
	return out.String()
}

// TestRecordPassMasksPlantedCleartextByType writes one record that holds an
// unregistered 4-byte Cleartext in five places. Only the type walk of the
// record pass can find it: it is too short to register and has no known shape.
//
// DHF-TEST: keel/requirement-212 (keel/ac-1103)
func TestRecordPassMasksPlantedCleartextByType(t *testing.T) {
	const planted = "q7Zx"
	c := secret.New(planted).Cleartext()
	jsonDir, textDir := t.TempDir(), t.TempDir()
	rec := newRecordingHandler()
	var console bytes.Buffer
	logger, err := New(Config{Console: ConsoleJSON, ConsoleWriter: &console, TextDir: textDir, JSONLDir: jsonDir, Handlers: []slog.Handler{rec}})
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	logger.Info("planted",
		"direct", c,
		"field", cleartextField{C: c},
		slog.Group("grp", "member", c),
		"list", []any{"x", c},
		"valuer", cleartextValuer{C: c, ran: &ran},
	)
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	if ran {
		t.Fatal("LogValue of the containing struct ran")
	}
	const marker = "[REDACTED:cleartext]"
	for name, out := range map[string]string{"JSON sink": readDirText(t, jsonDir), "text sink": readDirText(t, textDir), "console": console.String()} {
		if strings.Contains(out, planted) {
			t.Errorf("%s holds the planted cleartext:\n%s", name, out)
		}
		if n := strings.Count(out, marker); n != 5 {
			t.Errorf("%s shows %d markers, want 5:\n%s", name, n, out)
		}
	}
	for _, key := range []string{"direct", "field", "grp.member", "list", "valuer"} {
		v, ok := rec.attrs[key]
		if !ok {
			t.Errorf("injected handler got no attribute %s", key)
			continue
		}
		if got := fmt.Sprint(v.Any()); got != marker {
			t.Errorf("injected handler attribute %s = %q, want %q", key, got, marker)
		}
	}
}

// TestRecordPassCleartextEdges masks a bound attribute, keeps the
// credential-key row first, and leaves an unset Cleartext and a clean struct unchanged.
//
// DHF-TEST: keel/requirement-212 (keel/ac-1103)
func TestRecordPassCleartextEdges(t *testing.T) {
	rec := newRecordingHandler()
	logger, err := New(Config{Console: ConsoleNone, Handlers: []slog.Handler{rec}})
	if err != nil {
		t.Fatal(err)
	}
	type node struct {
		Next *node
		Name string
	}
	cycle := &node{Name: "n"}
	cycle.Next = cycle
	held := map[string]any{"k": []secret.Cleartext{secret.New("abc").Cleartext()}}
	logger.With("bound", cleartextField{C: secret.New("q7Zx").Cleartext()}).Info("bound")
	if got := fmt.Sprint(rec.attrs["bound"].Any()); got != "[REDACTED:cleartext]" {
		t.Errorf("bound attribute = %q, want [REDACTED:cleartext]", got)
	}
	logger.Info("edges",
		"password", secret.New("q7Zx").Cleartext(),
		"unset", secret.Cleartext{},
		"cycle", cycle,
		"map", held,
		"ptr", &cleartextField{C: secret.New("q7Zx").Cleartext()},
	)
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	if got := rec.attrs["password"].String(); got != "[REDACTED]" {
		t.Errorf("credential key = %q, want [REDACTED]", got)
	}
	if got := fmt.Sprint(rec.attrs["unset"].Any()); got == "[REDACTED:cleartext]" {
		t.Errorf("unset Cleartext masked as cleartext")
	}
	if got := fmt.Sprint(rec.attrs["cycle"].Any()); strings.Contains(got, "cleartext") {
		t.Errorf("clean cyclic value changed: %q", got)
	}
	for _, key := range []string{"map", "ptr"} {
		if got := fmt.Sprint(rec.attrs[key].Any()); got != "[REDACTED:cleartext]" {
			t.Errorf("%s = %q, want [REDACTED:cleartext]", key, got)
		}
	}
}

type benchLeaf struct {
	Name  string
	Data  []byte
	Child *benchNode
}

type benchNode struct {
	Leaves []benchLeaf
	Any    any
}

// nestedValue builds a nested value of about 1 MiB: 1024 leaves of 1 KiB,
// each behind a pointer and an interface, so the walk visits every level.
func nestedValue() *benchNode {
	root := &benchNode{}
	for i := 0; i < 1024; i++ {
		root.Leaves = append(root.Leaves, benchLeaf{Name: fmt.Sprintf("leaf-%04d", i), Data: bytes.Repeat([]byte{'x'}, 1024), Child: &benchNode{Any: i}})
	}
	root.Any = []any{root.Leaves[0]}
	return root
}

var benchHeld bool

// BenchmarkRecordPassTypeWalk measures, on demand, the record pass for a
// nested value of 1 MiB, type walk included, beside the engine benchmark of
// keel/ac-947 (redact.BenchmarkRedaction).
//
// DHF-TEST: keel/requirement-212
func BenchmarkRecordPassTypeWalk(b *testing.B) {
	if os.Getenv("KEEL_REDACT_BENCH") != "1" {
		b.Skip("on demand: KEEL_REDACT_BENCH=1")
	}
	value := nestedValue()
	b.Run("walk", func(b *testing.B) {
		b.SetBytes(1 << 20)
		b.ReportAllocs()
		for b.Loop() {
			benchHeld = holdsCleartext(value)
		}
	})
	b.Run("pass", func(b *testing.B) {
		pass := &redactionPass{}
		attr := slog.Any("value", value)
		b.SetBytes(1 << 20)
		b.ReportAllocs()
		for b.Loop() {
			_ = pass.attr(attr)
		}
	})
}
