package redact_test

import (
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-242, keel/ac-1199, keel/ac-1200, keel/ac-1209
func TestRedactErrorContract(t *testing.T) {
	type errorRedactor interface{ RedactError(error) error }
	call := func(e *redact.Engine, err error) error {
		t.Helper()
		r, ok := any(e).(errorRedactor)
		if !ok {
			t.Fatal("Engine.RedactError is missing")
		}
		return r.RedactError(err)
	}
	clean := errors.New("file not found")
	var nilEngine *redact.Engine
	for _, e := range []*redact.Engine{redact.Default(), nilEngine} {
		if call(e, nil) != nil {
			t.Fatal("nil error changed")
		}
		if call(e, clean) != clean {
			t.Fatal("clean error lost identity")
		}
	}
	token := "ghp_" + strings.Repeat("aB3", 12)
	bare := fmt.Errorf("push with %s: %w", token, fs.ErrPermission)
	defaultResult := call(redact.Default(), bare)
	nilResult := call(nilEngine, bare)
	if defaultResult.Error() != nilResult.Error() {
		t.Fatal("nil and default engines mask differently")
	}
	for _, result := range []error{defaultResult, nilResult} {
		if strings.Contains(result.Error(), "ghp_") {
			t.Fatal("bare token not masked")
		}
		if !errors.Is(result, fs.ErrPermission) {
			t.Fatal("bare token error lost permission cause")
		}
	}
	pe := &fs.PathError{Op: "open", Path: "missing", Err: fs.ErrNotExist}
	original := fmt.Errorf("push https:"+"//%s"+"@h/r: %w", token, pe)
	for _, e := range []*redact.Engine{redact.Default(), nilEngine} {
		w := call(e, original)
		if w.Error() != redact.Default().RedactString(original.Error()) || strings.Contains(w.Error(), "ghp_") {
			t.Fatal("token not masked")
		}
		for _, verb := range []string{"%v", "%s", "%+v", "%#v", "%x", "%d"} {
			if got := fmt.Sprintf(verb, w); got != w.Error() {
				t.Errorf("%s: got %q want masked text", verb, got)
			}
		}
		if fmt.Sprintf("%q", w) != strconv.Quote(w.Error()) {
			t.Error("quoted formatting")
		}
		var target *fs.PathError
		if errors.Unwrap(w) != original || !errors.Is(w, fs.ErrNotExist) || !errors.As(w, &target) || target != pe {
			t.Fatal("cause chain lost")
		}
	}
	const raw = "db-pw-0123456789"
	b := redact.NewBuilder().AddSecret("db", secret.New(raw))
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	original = fmt.Errorf("connect with %s: %w", raw, fs.ErrPermission)
	w := call(e, original)
	if w.Error() != "connect with [REDACTED:db]: permission denied" || !errors.Is(w, fs.ErrPermission) {
		t.Fatalf("registered value: %v", w)
	}
	for i := 0; i+4 <= len(raw); i++ {
		if strings.Contains(w.Error(), raw[i:i+4]) {
			t.Fatal("registered fragment exposed")
		}
	}
	for _, e := range []*redact.Engine{redact.Default(), nilEngine} {
		if call(e, original) != original {
			t.Fatal("default unexpectedly knows value")
		}
	}
	b.AddSecret("later", secret.New("connect"))
	if _, err := b.Build(); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(w.Error(), "connect with ") {
		t.Fatal("masked text changed after call")
	}
}
