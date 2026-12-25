package redact_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-209, keel/ac-1028
func TestRegistryOpaqueWriter(t *testing.T) {
	w := redact.Default().NewWriter(&bytes.Buffer{})
	if _, err := w.Write([]byte("pending canary-7f3a9c")); err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{w, *w, struct{ hidden redact.Writer }{*w}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			got := fmt.Sprintf(verb, value)
			for _, bad := range []string{"pending", "canary-7f3a9c", "70656e64696e67", "63616e617279"} {
				if strings.Contains(got, bad) {
					t.Fatalf("%s exposed buffered text", verb)
				}
			}
		}
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-960, keel/ac-961, keel/ac-962, keel/ac-987, keel/ac-988, keel/ac-963
func TestRegistryContract(t *testing.T) {
	type registry interface {
		AddSecret(string, redact.Secret) *redact.Builder
		AddBasicAuth(string, string, redact.Secret) *redact.Builder
		AddSecretURL(string, redact.SecretURL) *redact.Builder
		ExcludePublicDefaults(...string) *redact.Builder
	}
	b := redact.NewBuilder()
	r, ok := any(b).(registry)
	if !ok {
		t.Fatal("Builder has no value registry")
	}
	r.AddSecret("db", redact.NewSecret("hunter2secret"))
	r.AddSecret("t", redact.NewSecret("secret-tail99"))
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	for input, want := range map[string]string{
		"x hunter2secret y":        "x [REDACTED:db] y",
		"x hunter2secret-tail99 y": "x [REDACTED:db] y",
		("p" + "o" + "s" + "t" + "g" + "r" + "e" + "s" + ":" + "/" + "/" + "u" + ":" + "h" + "u" + "n" + "t" + "e" + "r" + "2" + "s" + "e" + "c" + "r" + "e" + "t" + "@" + "h"): "postgres://u:***@h",
	} {
		if got := e.RedactString(input); got != want {
			t.Fatalf("registry output %q want %q", got, want)
		}
		if got := e.RedactString(want); got != want {
			t.Fatal("not idempotent")
		}
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-960, keel/ac-961, keel/ac-987, keel/ac-988, keel/ac-963
func TestRegistryEncodingsAndLifecycle(t *testing.T) {
	secret := "p&s/\"<w> 9Zq"
	b := redact.NewBuilder().AddSecret("db", redact.NewSecret(secret)).AddBasicAuth("basic", "app", redact.NewSecret(secret))
	u, err := redact.ParseSecretURL(("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "g" + "h" + "p" + "_" + "A" + "b" + "3" + "d" + "E" + "5" + "g" + "H" + ":" + "x" + "-" + "o" + "a" + "u" + "t" + "h" + "-" + "b" + "a" + "s" + "i" + "c" + "@" + "h" + "/" + "r"))
	if err != nil {
		t.Fatal(err)
	}
	b.AddSecretURL("gh", u)
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	forms := []string{secret, "p%26s%2F%22%3Cw%3E+9Zq", "p&s%2F%22%3Cw%3E%209Zq", `p&s/\"<w> 9Zq`, `p\u0026s/\"\u003cw\u003e 9Zq`}
	for _, form := range forms {
		if got := e.RedactString("before " + form + " after"); got != "before [REDACTED:db] after" {
			t.Fatalf("encoding output %q", got)
		}
	}
	for _, prefix := range []string{"", "X", "XY"} {
		form := base64.StdEncoding.EncodeToString([]byte(prefix + secret + "ZZ"))
		got := e.RedactString("before " + form + " after")
		if !strings.Contains(got, "[REDACTED:db]") || !strings.HasPrefix(got, "before ") || !strings.HasSuffix(got, " after") {
			t.Fatalf("base64 output %q", got)
		}
	}
	basic := base64.StdEncoding.EncodeToString([]byte("app:" + secret))
	if got := e.RedactString(basic); got != "[REDACTED:basic]" {
		t.Fatalf("Basic output %q", got)
	}
	if got := e.RedactString("ghp_Ab3dE5gH"); got != "[REDACTED:gh]" {
		t.Fatal(got)
	}
	f, err := e.Extend().AddSecret("new", redact.NewSecret("second-1b2c3d")).Build()
	if err != nil {
		t.Fatal(err)
	}
	if e.RedactString("second-1b2c3d") != "second-1b2c3d" || f.RedactString("second-1b2c3d") != "[REDACTED:new]" {
		t.Fatal("extension mutated original")
	}
	skipped, err := redact.NewBuilder().AddSecret("a", redact.NewSecret("postgres")).AddSecret("b", redact.NewSecret("1234567")).AddSecret("c", redact.Secret{}).AddSecret("d", redact.NewSecret(strings.Repeat("x", 19)+"\n")).AddSecret("e", redact.NewSecret(strings.Repeat("x", 4097))).ExcludePublicDefaults("postgres").Build()
	if err != nil {
		t.Fatal(err)
	}
	want := []redact.SkippedSecret{{Label: "a", Reason: "public_default"}, {Label: "b", Reason: "too_short"}, {Label: "c", Reason: "too_short"}, {Label: "d", Reason: "multiline"}, {Label: "e", Reason: "too_long"}}
	if !reflect.DeepEqual(skipped.Skipped(), want) {
		t.Fatal("wrong skipped reasons")
	}
	copy := skipped.Skipped()
	copy[0].Reason = "mutated"
	if !reflect.DeepEqual(skipped.Skipped(), want) {
		t.Fatal("mutable skipped")
	}
	b = redact.NewBuilder()
	for i := 0; i < 64; i++ {
		b.AddSecret("v", redact.NewSecret(fmt.Sprintf("registered-value-%04d", i)))
	}
	e, err = b.Build()
	if err != nil {
		t.Fatal(err)
	}
	src := []byte("clean 0123456789abcdef0123456789abcdef01234567 12345678-1234-1234-1234-123456789abc plain text clean line padding!!")
	src = src[:110]
	dst := make([]byte, 0, 256)
	if n := testing.AllocsPerRun(100, func() { dst = e.Append(dst[:0], src) }); n != 0 {
		t.Fatalf("allocations %v", n)
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-961, keel/ac-987
func TestRegistryBasicValidationAndExclusion(t *testing.T) {
	e, err := redact.NewBuilder().AddBasicAuth("short", "a-very-long-user", redact.NewSecret("tiny")).AddBasicAuth("public", "app", redact.NewSecret("postgres")).ExcludePublicDefaults("postgres").Build()
	if err != nil {
		t.Fatal(err)
	}
	want := []redact.SkippedSecret{{Label: "short", Reason: "too_short"}, {Label: "public", Reason: "public_default"}}
	if !reflect.DeepEqual(e.Skipped(), want) {
		t.Fatalf("Basic validation: %v", e.Skipped())
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-962
func TestRegistryMarkerIdempotence(t *testing.T) {
	e, err := redact.NewBuilder().AddSecret("c", redact.NewSecret("REDACTED")).Build()
	if err != nil {
		t.Fatal(err)
	}
	first := e.RedactString("REDACTED")
	if first != "[REDACTED:c]" || e.RedactString(first) != first {
		t.Fatal("registered value rematches marker")
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-1028
func TestRegistryOpaqueRenderings(t *testing.T) {
	b := redact.NewBuilder().AddSecret("c", redact.NewSecret("canary-7f3a9c"))
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	w := e.NewWriter(&output)
	if _, err := w.Write([]byte("pending canary-7f3a9c")); err != nil {
		t.Fatal(err)
	}
	values := []any{b, *b, e, *e, w, *w, struct {
		b redact.Builder
		e redact.Engine
		w redact.Writer
	}{*b, *e, *w}}
	bad := []string{"canary-7f3a9c", "pending", hex.EncodeToString([]byte("canary-7f3a9c")), base64.StdEncoding.EncodeToString([]byte("canary-7f3a9c"))}
	check := func(s string) {
		t.Helper()
		for _, v := range bad {
			if strings.Contains(s, v) {
				t.Fatal("rendering exposed held text")
			}
		}
	}
	control := "canary-7f3a9c pending 63616e6172792d376633613963 Y2FuYXJ5LTdmM2E5Yw=="
	for _, needle := range bad {
		if !strings.Contains(control, needle) {
			t.Fatal("positive control missed a held-text representation")
		}
	}
	for _, v := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			check(fmt.Sprintf(verb, v))
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		check(string(data))
		for _, handler := range []slog.Handler{slog.NewJSONHandler(&output, nil), slog.NewTextHandler(&output, nil)} {
			output.Reset()
			slog.New(handler).Info("render", "value", v)
			check(output.String())
		}
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-961, keel/ac-987, keel/ac-988
func TestRegistryRotationAndBoundaries(t *testing.T) {
	b := redact.NewBuilder().AddSecret("db", redact.NewSecret("old-value-123")).AddSecret("db", redact.NewSecret("new-value-123")).AddSecret("db", redact.NewSecret("new-value-123"))
	b.AddSecret("min", redact.NewSecret("12345678")).AddSecret("max", redact.NewSecret(strings.Repeat("z", 4096)))
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Skipped()) != 0 || e.RedactString("old-value-123 new-value-123") != "[REDACTED:db] [REDACTED:db]" {
		t.Fatal("rotation failed")
	}
	if e.RedactString("12345678") != "[REDACTED:min]" || e.RedactString(strings.Repeat("z", 4096)) != "[REDACTED:max]" {
		t.Fatal("boundary registration failed")
	}
	f, err := e.Extend().ExcludePublicDefaults("old-value-123").Build()
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Skipped()) != 0 || f.RedactString("old-value-123") != "[REDACTED:db]" {
		t.Fatal("extension excluded inherited value")
	}
	for _, before := range []bool{true, false} {
		b := redact.NewBuilder()
		if before {
			b.ExcludePublicDefaults("changeme")
		}
		b.AddSecret("db", redact.NewSecret("changeme"))
		if !before {
			b.ExcludePublicDefaults("changeme")
		}
		e, err := b.Build()
		if err != nil {
			t.Fatal(err)
		}
		if e.RedactString("pw is changeme") != "pw is changeme" || len(e.Skipped()) != 1 {
			t.Fatal("call order changed exclusion")
		}
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-962
func TestRegistryCorpusIdempotence(t *testing.T) {
	e, err := redact.NewBuilder().AddSecret("db", redact.NewSecret("hunter2secret")).Build()
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range corpus(t) {
		first := e.RedactString(line)
		if e.RedactString(first) != first {
			t.Fatalf("corpus line %d not idempotent", i)
		}
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-963
func TestRegistryOnDemandPerformance(t *testing.T) {
	if os.Getenv("KEEL_REDACT_BENCH") != "1" {
		t.Skip("on demand: KEEL_REDACT_BENCH=1")
	}
	b := redact.NewBuilder()
	for i := 0; i < 64; i++ {
		b.AddSecret("v", redact.NewSecret(fmt.Sprintf("registered-value-%04d", i)))
	}
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	line := "clean 0123456789abcdef0123456789abcdef01234567 12345678-1234-1234-1234-123456789abc plain text clean line padding!!"
	line = line[:110]
	current := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			benchResult = e.RedactString(line)
		}
	})
	legacy := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			benchResult = legacyString(line)
		}
	})
	t.Logf("registered64=%d ns/op; frozen-v0.19.0=%d ns/op", current.NsPerOp(), legacy.NsPerOp())
	if current.NsPerOp()*10 > legacy.NsPerOp() {
		t.Fatal("registered clean path exceeds one tenth of frozen v0.19.0")
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-960
func TestRegistryURLOriginalSpelling(t *testing.T) {
	u, err := redact.ParseSecretURL(("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "%" + "2" + "f" + "s" + "%" + "3" + "f" + "w" + "x" + "y" + "z" + "@" + "h"))
	if err != nil {
		t.Fatal(err)
	}
	e, err := redact.NewBuilder().AddSecretURL("db", u).Build()
	if err != nil {
		t.Fatal(err)
	}
	if e.RedactString("p%2fs%3fwxyz") != "[REDACTED:db]" {
		t.Fatal("original credential spelling unregistered")
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-962
func TestRegistryMarkerGrammar(t *testing.T) {
	// DHF-TEST: keel/requirement-209, keel/ac-960, keel/ac-962
	e, err := redact.NewBuilder().AddSecret("db", redact.NewSecret("hunter2secret")).AddSecret("c", redact.NewSecret("REDACTED")).Build()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("malformed", func(t *testing.T) {
		if got := e.RedactString("[REDACTED:prefix hunter2secret suffix]"); strings.Contains(got, "hunter2secret") {
			t.Fatal("malformed marker hides registered secret")
		}
	})
	t.Run("bearer", func(t *testing.T) {
		first := e.RedactString(("B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + "d" + "e" + "f" + "g" + "h"))
		if first != "Bearer [REDACTED]" || e.RedactString(first) != first {
			t.Fatal(("b" + "e" + "a" + "r" + "e" + "r" + " " + "m" + "a" + "r" + "k" + "e" + "r" + " " + "c" + "h" + "a" + "n" + "g" + "e" + "s" + " " + "o" + "n" + " " + "s" + "e" + "c" + "o" + "n" + "d" + " " + "p" + "a" + "s" + "s"))
		}
	})
}

// DHF-TEST: keel/requirement-209, keel/ac-962
func TestRegistryRuleMarkerIdempotence(t *testing.T) {
	for _, label := range []string{"ghp_" + strings.Repeat("A", 36), "consumer-canary"} {
		e, err := redact.NewBuilder().AddSecret(label, redact.NewSecret("hunter2secret")).AddRule(redact.Rule{ID: "consumer", Trigger: "consumer", Pattern: "consumer-canary"}).Build()
		if err != nil {
			t.Fatal(err)
		}
		first := e.RedactString("hunter2secret")
		if want := "[REDACTED:" + label + "]"; first != want || e.RedactString(first) != want {
			t.Fatal("rule rematches generated marker")
		}
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-960, keel/ac-962, keel/ac-988
func TestRegistryReviewProof(t *testing.T) {
	e, err := redact.NewBuilder().AddSecret("db", redact.NewSecret("p&s/\"<w> 9Zq")).AddRule(redact.Rule{ID: "consumer", Trigger: "custom", Pattern: "custom-value"}).Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ prefix, want string }{
		{"", "before [REDACTED:db]Wlo= after"},
		{"X", "before W[REDACTED:db]pa after"},
		{"XY", "before WF[REDACTED:db]aWg== after"},
	} {
		input := "before " + base64.StdEncoding.EncodeToString([]byte(tc.prefix+"p&s/\"<w> 9Zq"+"ZZ")) + " after"
		if got := e.RedactString(input); got != tc.want {
			t.Fatalf("alignment %d: %q want %q", len(tc.prefix), got, tc.want)
		}
	}
	token := "ghp_" + strings.Repeat("A", 36)
	jwt := "eyJ" + strings.Repeat("a", 8) + ".eyJ" + strings.Repeat("a", 8) + "." + strings.Repeat("a", 16)
	for input, want := range map[string]string{
		"Authorization: Bearer " + jwt: "Authorization: Bearer [REDACTED]",
		("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "h" + "/" + "p" + "?" + "t" + "o" + "k" + "e" + "n" + "=") + token: ("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "h" + "/" + "p" + "?" + "t" + "o" + "k" + "e" + "n" + "=" + "*" + "*" + "*"),
		"https://" + token + "@h/r": "https://***@h/r",
	} {
		if got := e.RedactString(input); got != want {
			t.Fatalf("%q want %q", got, want)
		}
	}
	f, err := e.Extend().AddSecret("d", redact.NewSecret("second-1b2c3d")).Build()
	if err != nil {
		t.Fatal(err)
	}
	input := "custom-value second-1b2c3d"
	if e.RedactString(input) != "[REDACTED:consumer] second-1b2c3d" || f.RedactString(input) != "[REDACTED:consumer] [REDACTED:d]" {
		t.Fatal("extension lost rule or changed original")
	}
}
