package log_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// DHF-TEST: keel/requirement-210, keel/ac-964, keel/ac-989, keel/ac-990, keel/ac-991, keel/ac-1024
func TestLoggerFamily(t *testing.T) {
	e, err := redact.NewBuilder().AddSecret("c", redact.NewSecret("canary-7f3a9c")).Build()
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	l, err := logging.New(logging.Config{Redactor: e, Console: logging.ConsoleJSON, ConsoleWriter: &b})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.Redactor() != e {
		t.Fatal("configured engine not returned")
	}
	bound := l.With("bound", "second-1b2c3d")
	family := []*logging.Logger{l, bound, l.WithGroup("g"), logging.FromSlog(l.Slog()), logging.FromSlog(l.Slog().With("k", "v")), logging.FromSlog(logging.FromContext(logging.WithLogger(context.Background(), l.Slog())))}
	for _, x := range family {
		if x.Redactor() != e {
			t.Fatal("engine not shared")
		}
		x.Info("canary-7f3a9c")
	}
	if strings.Contains(b.String(), "canary-7f3a9c") || !strings.Contains(b.String(), "[REDACTED:c]") {
		t.Fatal("configured value not masked")
	}
	if !strings.Contains(b.String(), `"k":"v"`) {
		t.Fatal("FromSlog lost bound attribute")
	}
	if err := bound.RegisterSecret("late", redact.NewSecret("second-1b2c3d")); err != nil {
		t.Fatal(err)
	}
	b.Reset()
	for _, x := range append(family, l.With("after", true)) {
		x.Info("second-1b2c3d")
		if x.Redactor() != l.Redactor() {
			t.Fatal("stale engine")
		}
	}
	if strings.Contains(b.String(), "second-1b2c3d") || !strings.Contains(b.String(), "[REDACTED:late]") {
		t.Fatal("late value not masked")
	}
	if !strings.Contains(b.String(), `"bound":"[REDACTED:late]"`) {
		t.Fatal("lost masked bound attribute")
	}
	if err := logging.FromSlog(l.Slog()).RegisterSecret("converted", redact.NewSecret("converted-canary")); err != nil {
		t.Fatal(err)
	}
	b.Reset()
	l.Info("converted-canary")
	if !strings.Contains(b.String(), "[REDACTED:converted]") || strings.Contains(b.String(), "converted-canary") {
		t.Fatal("conversion did not update family")
	}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := l.RegisterSecret(fmt.Sprintf("v%d", i), redact.NewSecret(fmt.Sprintf("unique-canary-%03d", i))); err != nil {
				t.Error(err)
			}
			l.Info("concurrent")
		}(i)
	}
	wg.Wait()
	b.Reset()
	for i := 0; i < 50; i++ {
		l.Info(fmt.Sprintf("unique-canary-%03d", i))
	}
	if strings.Contains(b.String(), "unique-canary-") {
		t.Fatal("lost concurrent registration")
	}
	for _, tc := range []struct{ label, value, reason string }{{"a b", "valid-canary", "invalid secret label"}, {"x", "", "too_short"}, {"x", "1234567", "too_short"}, {"x", "long\ncanary", "multiline"}, {"x", strings.Repeat("x", 4097), "too_long"}} {
		old := l.Redactor()
		err := l.RegisterSecret(tc.label, redact.NewSecret(tc.value))
		if err == nil || !strings.HasPrefix(err.Error(), "keel/log: ") || !strings.Contains(err.Error(), tc.reason) || l.Redactor() != old {
			t.Fatalf("atomic rejection: %v", err)
		}
		if (tc.value != "" && strings.Contains(err.Error(), tc.value)) || (tc.label == "a b" && strings.Contains(err.Error(), tc.label)) || (tc.label == "x" && !strings.Contains(err.Error(), "x")) {
			t.Fatal("unsafe rejection error")
		}
	}
	var foreign bytes.Buffer
	f := logging.FromSlog(slog.New(slog.NewTextHandler(&foreign, nil)))
	f.Info("Bearer synthetic.token")
	if strings.Contains(foreign.String(), "synthetic.token") || !strings.Contains(foreign.String(), "[REDACTED]") {
		t.Fatal("foreign logger not redacted")
	}
	plain, err := logging.New(logging.Config{ConsoleWriter: &b})
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if plain.Redactor() != redact.Default() {
		t.Fatal("New default engine")
	}
	u, err := redact.ParseSecretURL("postgres://app:valid-canary@h/x")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []*logging.Logger{nil, f} {
		if x.Redactor() != redact.Default() {
			t.Fatal("default engine")
		}
		if err := x.RegisterSecret("x", redact.NewSecret("valid-canary")); err == nil || err.Error() != "keel/log: logger is not a keel logger" {
			t.Fatal(err)
		}
		if err := x.RegisterSecretURL("db", u); err == nil || err.Error() != "keel/log: logger is not a keel logger" {
			t.Fatal(err)
		}
	}
	if logging.FromSlog(nil) != nil {
		t.Fatal("nil conversion")
	}
}

// DHF-TEST: keel/requirement-210, keel/ac-989, keel/ac-990, keel/ac-991
func TestFamilyWarningsAndURL(t *testing.T) {
	e, err := redact.NewBuilder().AddSecret("a", redact.NewSecret("tiny")).AddSecret("b", redact.NewSecret("long\nvalue")).AddSecret("c", redact.NewSecret("public-canary")).ExcludePublicDefaults("public-canary").Build()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	l, err := logging.New(logging.Config{Redactor: e, Console: logging.ConsoleJSON, ConsoleWriter: &out})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if strings.Count(out.String(), "redaction value not registered") != 2 || !strings.Contains(out.String(), "too_short") || !strings.Contains(out.String(), "multiline") || strings.Contains(out.String(), "public_default") {
		t.Fatal("incorrect skipped warnings")
	}
	rows := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(rows) != 2 {
		t.Fatal("warning count")
	}
	for i, row := range rows {
		var record map[string]any
		if err := json.Unmarshal([]byte(row), &record); err != nil {
			t.Fatal(err)
		}
		label, reason := "a", "too_short"
		if i == 1 {
			label, reason = "b", "multiline"
		}
		if record["level"] != "WARN" || record["label"] != label || record["reason"] != reason || record["msg"] != "redaction value not registered" {
			t.Fatalf("wrong warning: %v", record)
		}
		for _, value := range []string{"tiny", "long\nvalue", "public-canary"} {
			if strings.Contains(row, value) {
				t.Fatal("warning exposed skipped value")
			}
		}
	}
	old := l.Redactor()
	err = l.RegisterSecret("x", redact.NewSecret("public-canary"))
	if err == nil || !strings.Contains(err.Error(), "public_default") || !strings.Contains(err.Error(), "x") || strings.Contains(err.Error(), "public-canary") || l.Redactor() != old {
		t.Fatal("exclusion lost in family registration")
	}
	u, err := redact.ParseSecretURL("postgres://app:pw-canary-7f3a9c@h/x")
	if err != nil {
		t.Fatal(err)
	}
	if err = l.RegisterSecretURL("db", u); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"pw-canary-7f3a9c", url.QueryEscape("pw-canary-7f3a9c"), base64.StdEncoding.EncodeToString([]byte("app:pw-canary-7f3a9c")), base64.StdEncoding.EncodeToString([]byte("pw-canary-7f3a9c"))} {
		out.Reset()
		l.Info(value)
		var record map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &record); err != nil {
			t.Fatal(err)
		}
		if strings.TrimRight(record["msg"].(string), "=") != "[REDACTED:db]" {
			t.Fatalf("URL form not masked: %v", record)
		}
	}
}

type familyValueFunc func() slog.Value

func (f familyValueFunc) LogValue() slog.Value { return f() }

// DHF-TEST: keel/requirement-210, keel/ac-989
func TestFamilyBoundValueSnapshot(t *testing.T) {
	var out bytes.Buffer
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &out})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	value := "snapshot-canary"
	var child *slog.Logger
	calls := 0
	child = l.Slog().With(slog.Group("nested", slog.Any("bound", familyValueFunc(func() slog.Value {
		calls++
		if child != nil {
			child.Info("callback")
		}
		return slog.StringValue(value)
	}))))
	value = "changed-value"
	if err := l.RegisterSecret("late", redact.NewSecret("snapshot-canary")); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { child.Info("after registration"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("bound callback reentry deadlocked")
	}
	if calls != 1 {
		t.Fatalf("bound value resolved %d times, want once", calls)
	}
	if !strings.Contains(out.String(), `"bound":"[REDACTED:late]"`) || strings.Contains(out.String(), "changed-value") || strings.Contains(out.String(), "snapshot-canary") {
		t.Fatalf("bound snapshot was not preserved and masked: %s", out.String())
	}
}

type familyStringFunc func() string

func (f familyStringFunc) String() string { return f() }

// DHF-TEST: keel/requirement-210, keel/ac-989
func TestFamilyBoundAnySnapshot(t *testing.T) {
	var out bytes.Buffer
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &out})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	value := "snapshot-canary"
	var child *slog.Logger
	calls := 0
	child = l.Slog().With("bound", familyStringFunc(func() string {
		calls++
		if child != nil {
			child.Info("callback")
		}
		return value
	}))
	boundCalls := calls
	value = "changed-value"
	if err := l.RegisterSecret("late", redact.NewSecret("snapshot-canary")); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { child.Info("after registration"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Any callback reentry deadlocked")
	}
	if calls != boundCalls {
		t.Fatalf("bound rendering repeated: %d -> %d", boundCalls, calls)
	}
	if strings.Contains(out.String(), "changed-value") || strings.Contains(out.String(), "snapshot-canary") || !strings.Contains(out.String(), "[REDACTED:late]") {
		t.Fatalf("snapshot lost: %s", out.String())
	}
}

type familyEnabledHandler struct {
	bound   bool
	inverse bool
	count   *int
}

func (h familyEnabledHandler) Enabled(context.Context, slog.Level) bool  { return h.bound != h.inverse }
func (h familyEnabledHandler) Handle(context.Context, slog.Record) error { *h.count++; return nil }
func (h familyEnabledHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	for _, a := range attrs {
		if a.Key == "tenant" {
			h.bound = true
		}
	}
	return h
}
func (h familyEnabledHandler) WithGroup(string) slog.Handler { return h }

// DHF-TEST: keel/requirement-210, keel/ac-964
func TestFamilyDerivedEnabled(t *testing.T) {
	for _, inverse := range []bool{false, true} {
		t.Run(fmt.Sprint(inverse), func(t *testing.T) {
			var out bytes.Buffer
			count := 0
			l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &out, Handlers: []slog.Handler{familyEnabledHandler{inverse: inverse, count: &count}}})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			l.Slog().WithGroup("g").With("tenant", "a").Info("bound")
			want := 1
			if inverse {
				want = 0
			}
			if count != want {
				t.Fatalf("handled %d records, want %d", count, want)
			}
		})
	}
}
