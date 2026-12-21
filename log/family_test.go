package log_test

import (
	"bytes"
	"context"
	"fmt"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// DHF-TEST: keel/requirement-210, keel/ac-964, keel/ac-989, keel/ac-990, keel/ac-991, keel/ac-1024
func TestLoggerFamily(t *testing.T) {
	e, err := redact.NewBuilder().AddSecret("c", redact.NewSecret("canary-7f3a9c")).Build()
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	l, err := logging.New(logging.Config{Redactor: e, Console: logging.ConsoleJSON, Writer: &b})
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
	}
	var foreign bytes.Buffer
	f := logging.FromSlog(slog.New(slog.NewTextHandler(&foreign, nil)))
	f.Info("Bearer synthetic.token")
	if strings.Contains(foreign.String(), "synthetic.token") || !strings.Contains(foreign.String(), "[REDACTED]") {
		t.Fatal("foreign logger not redacted")
	}
	for _, x := range []*logging.Logger{nil, f} {
		if x.Redactor() != redact.Default() {
			t.Fatal("default engine")
		}
		if err := x.RegisterSecret("x", redact.NewSecret("valid-canary")); err == nil || err.Error() != "keel/log: logger is not a keel logger" {
			t.Fatal(err)
		}
	}
	if logging.FromSlog(nil) != nil {
		t.Fatal("nil conversion")
	}
}

// DHF-TEST: keel/requirement-210, keel/ac-989, keel/ac-990, keel/ac-991
func TestFamilyWarningsAndURL(t *testing.T) {
	e, err := redact.NewBuilder().AddSecret("a", redact.NewSecret("short")).AddSecret("b", redact.NewSecret("long\nvalue")).AddSecret("c", redact.NewSecret("public-canary")).ExcludePublicDefaults("public-canary").Build()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	l, err := logging.New(logging.Config{Redactor: e, Console: logging.ConsoleJSON, Writer: &out})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if strings.Count(out.String(), "redaction value not registered") != 2 || !strings.Contains(out.String(), "too_short") || !strings.Contains(out.String(), "multiline") || strings.Contains(out.String(), "public_default") {
		t.Fatal("incorrect skipped warnings")
	}
	old := l.Redactor()
	err = l.RegisterSecret("x", redact.NewSecret("public-canary"))
	if err == nil || !strings.Contains(err.Error(), "public_default") || l.Redactor() != old {
		t.Fatal("exclusion lost in family registration")
	}
	u, err := redact.ParseSecretURL("postgres://app:pw-canary-7f3a9c@h/x")
	if err != nil {
		t.Fatal(err)
	}
	if err = l.RegisterURL("db", u); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	// cspell:disable-next-line -- encoded URL credential fixtures
	l.Info("pw-canary-7f3a9c cHctY2FuYXJ5LTdmM2E5Yw== YXBwOnB3LWNhbmFyeS03ZjNhOWM=")
	if strings.Contains(out.String(), "pw-canary") || !strings.Contains(out.String(), "[REDACTED:db]") {
		t.Fatal("URL registration missing")
	}
}
