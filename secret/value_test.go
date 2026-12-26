package secret_test

import (
	"bytes"
	"encoding"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/david-aggeler/keel/secret"
)

const canary = "canary-7f3a9c"

// encodings returns the forms of s that a rendering must never contain.
func encodings(s string) []string {
	return []string{
		s,
		hex.EncodeToString([]byte(s)),
		strings.ToUpper(hex.EncodeToString([]byte(s))),
		base64.StdEncoding.EncodeToString([]byte(s)),
		base64.RawURLEncoding.EncodeToString([]byte(s)),
		url.QueryEscape(s),
	}
}

func assertNoCanary(t *testing.T, name, out string) {
	t.Helper()
	for _, enc := range encodings(canary) {
		if strings.Contains(out, enc) {
			t.Errorf("%s: output contains %q: %s", name, enc, out)
		}
	}
}

// noInputSubstring fails when msg holds a byte sequence of input of 4 or
// more bytes.
func noInputSubstring(t *testing.T, name, msg, input string) {
	t.Helper()
	for i := 0; i+4 <= len(input); i++ {
		if strings.Contains(msg, input[i:i+4]) {
			t.Errorf("%s: error %q repeats input bytes %q", name, msg, input[i:i+4])
			return
		}
	}
}

func slogOutputs(v any) map[string]string {
	var text, js bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("m", "k", v)
	slog.New(slog.NewJSONHandler(&js, nil)).Info("m", "k", v)
	return map[string]string{"slog-text": text.String(), "slog-json": js.String()}
}

// DHF-TEST: keel/requirement-226, keel/requirement-228, keel/ac-954
func TestNoRenderingPathShowsTheSecret(t *testing.T) {
	v := secret.New(canary)
	c := v.Cleartext()
	u := mustParse(t, "postgres://app:"+canary+"@db/x")
	b := secret.NewURLBuilder("https://app:"+canary+"@api.example.com/v1").AddQuery("note", canary).AddSecretQuery("api_key", secret.New(canary))
	type exported struct{ F any }
	verbs := []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%T", "%p"}
	subjects := map[string]struct {
		direct, ptr any
		mask        string // the rendering of the direct and the exported form; "" = not asserted
		jsonOK      bool   // encoding/json is in the encoder list
		textOK      bool
	}{
		"Value":      {v, &v, "[REDACTED]", true, true},
		"Cleartext":  {c, &c, "[REDACTED]", false, false},
		"URL":        {u, &u, "postgres://app:***@db/x", true, true},
		"URLBuilder": {*b, b, "", true, false},
	}
	for name, s := range subjects {
		forms := map[string]any{
			"direct":            s.direct,
			"pointer":           s.ptr,
			"exported":          exported{s.direct},
			"exported-pointer":  exported{s.ptr},
			"unexported":        struct{ f any }{s.direct},
			"unexported-ptr":    struct{ f any }{s.ptr},
			"unexported-struct": unexportedField(s.direct),
		}
		for form, x := range forms {
			label := name + "/" + form
			for _, verb := range verbs {
				out := fmt.Sprintf(verb, x)
				assertNoCanary(t, label+" "+verb, out)
				// fmt handles %T and %p itself; every other verb reaches Format.
				if want, ok := exactForm(form, s.mask, verb); ok && verb != "%T" && verb != "%p" && out != want {
					t.Errorf("%s %s = %q, want %q", label, verb, out, want)
				}
			}
			isStructField := form != "direct" && form != "pointer"
			for enc, out := range slogOutputs(x) {
				if name == "Cleartext" && isStructField && enc == "slog-json" {
					continue // MarshalJSON of a field writes the cleartext by intent.
				}
				assertNoCanary(t, label+" "+enc, out)
				if want, ok := exactSlog(form, s.mask, enc); ok && !strings.HasSuffix(out, want) {
					t.Errorf("%s %s = %q, want suffix %q", label, enc, out, want)
				}
			}
			if s.jsonOK {
				out, err := json.Marshal(x)
				if err != nil {
					t.Fatalf("%s json: %v", label, err)
				}
				assertNoCanary(t, label+" json", string(out))
				if want, ok := exactJSON(form, s.mask); ok && string(out) != want {
					t.Errorf("%s json = %s, want %s", label, out, want)
				}
			}
		}
		if s.textOK {
			out, _ := s.direct.(encoding.TextMarshaler).MarshalText()
			assertNoCanary(t, name+" MarshalText", string(out))
			if string(out) != s.mask {
				t.Errorf("%s MarshalText = %q", name, out)
			}
		}
	}
	// Unset carriers render the empty string and "" in JSON.
	for name, x := range map[string]any{"Value": secret.Value{}, "URL": secret.URL{}, "Cleartext": secret.Value{}.Cleartext()} {
		if got := fmt.Sprint(x); got != "" {
			t.Errorf("unset %s renders %q", name, got)
		}
		if got := slog.Any("k", x).Value.Resolve().String(); got != "" {
			t.Errorf("unset %s slog = %q", name, got)
		}
		out, _ := json.Marshal(x)
		if string(out) != `""` {
			t.Errorf("unset %s JSON = %s", name, out)
		}
	}
}

type holder struct{ v any }

// exactForm is the fmt rendering of mask in the direct, pointer, exported
// and exported-pointer forms (the exported struct type is exported{F any}).
// ok is false where the AC asserts no exact text.
func exactForm(form, mask, verb string) (string, bool) {
	if mask == "" {
		return "", false
	}
	switch form {
	case "direct", "pointer":
		return mask, true
	case "exported", "exported-pointer":
		switch verb {
		case "%+v":
			return "{F:" + mask + "}", true
		case "%#v":
			return "secret_test.exported{F:" + mask + "}", true
		}
		return "{" + mask + "}", true
	}
	return "", false
}

// exactJSON is the encoding/json output for mask in the direct, pointer,
// exported and exported-pointer forms.
func exactJSON(form, mask string) (string, bool) {
	if mask == "" {
		return "", false
	}
	q, _ := json.Marshal(mask)
	switch form {
	case "direct", "pointer":
		return string(q), true
	case "exported", "exported-pointer":
		return `{"F":` + string(q) + `}`, true
	}
	return "", false
}

// exactSlog is the tail of the slog record line for the attribute k.
func exactSlog(form, mask, enc string) (string, bool) {
	text, ok := exactForm(form, mask, "%+v")
	if !ok {
		return "", false
	}
	if enc == "slog-text" {
		return " k=" + text + "\n", true
	}
	js, _ := exactJSON(form, mask)
	return `"k":` + js + "}\n", true
}

func unexportedField(v any) holder { return holder{v} }

// DHF-TEST: keel/requirement-225, keel/ac-1094
func TestCarriersAreNotComparable(t *testing.T) {
	if reflect.TypeFor[secret.Value]().Comparable() || reflect.TypeFor[secret.URL]().Comparable() {
		t.Error("a carrier type is comparable")
	}
}

func methodNames(t reflect.Type) []string {
	var names []string
	for i := 0; i < t.NumMethod(); i++ {
		names = append(names, t.Method(i).Name)
	}
	slices.Sort(names)
	return names
}

func sorted(s ...string) []string { slices.Sort(s); return s }

// DHF-TEST: keel/requirement-225, keel/requirement-230, keel/ac-956
func TestExportedSurfaceIsExact(t *testing.T) {
	valueMethods := []string{"ApplyBasic", "ApplyBearer", "Cleartext", "Format", "IsSet", "IsZero", "LogValue", "MarshalJSON", "MarshalText", "Matches", "String", "Use"}
	urlMethods := []string{"Cleartext", "Format", "Host", "IsSet", "IsZero", "LogValue", "MarshalJSON", "MarshalText", "Scheme", "String", "Use", "WithMaskedAuthority", "WithMaskedQuery", "WithSecretQueryKeys"}
	for _, tc := range []struct {
		typ  reflect.Type
		want []string
	}{
		{reflect.TypeFor[secret.Value](), sorted(valueMethods...)},
		{reflect.TypeFor[*secret.Value](), sorted(append(slices.Clone(valueMethods), "UnmarshalJSON", "UnmarshalText")...)},
		{reflect.TypeFor[secret.URL](), sorted(urlMethods...)},
		{reflect.TypeFor[*secret.URL](), sorted(append(slices.Clone(urlMethods), "UnmarshalJSON", "UnmarshalText")...)},
		{reflect.TypeFor[secret.Cleartext](), sorted("Format", "IsZero", "LogValue", "MarshalJSON", "MarshalText", "String")},
		{reflect.TypeFor[*secret.Cleartext](), sorted("Format", "IsZero", "LogValue", "MarshalJSON", "MarshalText", "String")},
		{reflect.TypeFor[secret.URLBuilder](), nil},
		{reflect.TypeFor[*secret.URLBuilder](), sorted("AddQuery", "AddSecretQuery", "Build", "Format", "LogValue", "MarshalJSON", "String", "WithMaskedQuery")},
	} {
		if got := methodNames(tc.typ); !slices.Equal(got, tc.want) {
			t.Errorf("%v methods = %v, want %v", tc.typ, got, tc.want)
		}
	}
	bt := reflect.TypeFor[secret.URLBuilder]()
	for i := 0; i < bt.NumField(); i++ {
		if bt.Field(i).IsExported() {
			t.Errorf("URLBuilder has exported field %s", bt.Field(i).Name)
		}
	}
	ct := reflect.TypeFor[secret.Checker]()
	if ct.Kind() != reflect.Interface || ct.NumMethod() != 1 || ct.Method(0).Name != "Check" || ct.Method(0).Type != reflect.TypeFor[func([]byte) error]() {
		t.Errorf("Checker = %v", ct)
	}
	hs := reflect.TypeFor[secret.HeaderSetter]()
	if hs.NumMethod() != 1 || hs.Method(0).Type != reflect.TypeFor[func(string, string)]() {
		t.Errorf("HeaderSetter = %v", hs)
	}
	for name, pair := range map[string][2]reflect.Type{
		"New":           {reflect.TypeOf(secret.New), reflect.TypeFor[func(string) secret.Value]()},
		"LookupEnv":     {reflect.TypeOf(secret.LookupEnv), reflect.TypeFor[func(string) (secret.Value, bool, error)]()},
		"ReadFile":      {reflect.TypeOf(secret.ReadFile), reflect.TypeFor[func(string) (secret.Value, error)]()},
		"ParseURL":      {reflect.TypeOf(secret.ParseURL), reflect.TypeFor[func(string) (secret.URL, error)]()},
		"ParseBearer":   {reflect.TypeOf(secret.ParseBearer), reflect.TypeFor[func(string) (secret.Value, bool)]()},
		"NewURLBuilder": {reflect.TypeOf(secret.NewURLBuilder), reflect.TypeFor[func(string) *secret.URLBuilder]()},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s has type %v, want %v", name, pair[0], pair[1])
		}
	}
	funcs, types := exportedDecls(t)
	if want := sorted("LookupEnv", "New", "NewURLBuilder", "ParseBearer", "ParseURL", "ReadFile"); !slices.Equal(funcs, want) {
		t.Errorf("package functions = %v, want %v", funcs, want)
	}
	if want := sorted("Checker", "Cleartext", "HeaderSetter", "TokenExchanger", "URL", "URLBuilder", "Value"); !slices.Equal(types, want) {
		t.Errorf("package types = %v, want %v (no MaskOption, no DropQuery)", types, want)
	}
	if got, want := reflect.TypeFor[secret.Value]().Method(slices.Index(methodNames(reflect.TypeFor[secret.Value]()), "Cleartext")).Type.Out(0), reflect.TypeFor[secret.Cleartext](); got != want {
		t.Errorf("Cleartext returns %v", got)
	}
}

// DHF-TEST: keel/requirement-225, keel/ac-956
func TestMatchesAndIsSet(t *testing.T) {
	a, b := secret.New("same-value-01"), secret.New("same-value-01")
	sameLen, otherLen, unset := secret.New("diff-value-01"), secret.New("longer-value-001"), secret.Value{}
	if !a.Matches(b) || !b.Matches(a) {
		t.Error("equal values do not match")
	}
	for _, x := range []secret.Value{sameLen, otherLen, unset} {
		if a.Matches(x) || x.Matches(a) {
			t.Error("different values match")
		}
	}
	if unset.Matches(unset) || unset.Matches(secret.Value{}) {
		t.Error("two unset values match")
	}
	if !a.IsSet() || a.IsZero() || unset.IsSet() || !unset.IsZero() || secret.New("").IsSet() {
		t.Error("IsSet or IsZero wrong")
	}
	if useString(t, a) != "same-value-01" {
		t.Error("Use lends wrong bytes")
	}
}

// DHF-TEST: keel/requirement-228, keel/ac-1097
func TestUseLendsAndClears(t *testing.T) {
	v := secret.New(canary)
	var kept []byte
	calls := 0
	sentinel := errors.New("x")
	err := v.Use(func(b []byte) error {
		calls++
		if string(b) != canary {
			t.Errorf("Use lent %q", b)
		}
		kept = b
		return sentinel
	})
	if calls != 1 || err != sentinel {
		t.Errorf("calls %d, err %v", calls, err)
	}
	if !bytes.Equal(kept, make([]byte, len(canary))) {
		t.Errorf("lent slice not cleared: %q", kept)
	}
	if useString(t, v) != canary {
		t.Error("second Use does not give the value")
	}

	var panicked []byte
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v", r)
			}
			if !bytes.Equal(panicked, make([]byte, len(canary))) {
				t.Errorf("slice not cleared after panic: %q", panicked)
			}
		}()
		_ = v.Use(func(b []byte) error { panicked = b; panic("boom") })
	}()

	for name, c := range map[string]interface {
		Use(func([]byte) error) error
	}{"zero Value": secret.Value{}, "New(\"\")": secret.New(""), "zero URL": secret.URL{}} {
		called := false
		if err := c.Use(func([]byte) error { called = true; return nil }); !errors.Is(err, secret.ErrUnset) || called {
			t.Errorf("%s: err %v, called %v", name, err, called)
		}
	}
	if err := v.Use(nil); err == nil || err.Error() != "keel/secret: nil function" {
		t.Errorf("nil fn: %v", err)
	}
	if err := (secret.Value{}).Use(nil); !errors.Is(err, secret.ErrUnset) {
		t.Errorf("nil fn on unset: %v", err)
	}
	u := mustParse(t, "https://h.example/p")
	if err := u.Use(nil); err == nil || err.Error() != "keel/secret: nil function" {
		t.Errorf("URL nil fn: %v", err)
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = v.Use(func(b []byte) error {
				if string(b) != canary {
					t.Errorf("concurrent Use lent %q", b)
				}
				return nil
			})
		}()
	}
	wg.Wait()
}

// DHF-TEST: keel/requirement-228, keel/ac-1098
func TestCleartextIsWriteOnly(t *testing.T) {
	c := secret.New(canary).Cleartext()
	out, err := json.Marshal(struct{ P secret.Cleartext }{c})
	if err != nil || string(out) != `{"P":"`+canary+`"}` {
		t.Errorf("json: %s, %v", out, err)
	}
	if text, _ := c.MarshalText(); string(text) != canary {
		t.Errorf("MarshalText = %q", text)
	}
	raw := "postgres://app:" + canary + "@db/x"
	if text, _ := mustParse(t, raw).Cleartext().MarshalText(); string(text) != raw {
		t.Errorf("URL cleartext = %q", text)
	}
	var tb bytes.Buffer
	slog.New(slog.NewTextHandler(&tb, nil)).Info("m", "c", c)
	if fmt.Sprint(c) != "[REDACTED]" || fmt.Sprintf("%#v", c) != "[REDACTED]" || !strings.Contains(tb.String(), "c=[REDACTED]") {
		t.Errorf("masked paths: %q %q %q", fmt.Sprint(c), fmt.Sprintf("%#v", c), tb.String())
	}
	var target struct{ P secret.Cleartext }
	var typeErr *json.UnmarshalTypeError
	if err := json.Unmarshal([]byte(`{"P":"x"}`), &target); !errors.As(err, &typeErr) {
		t.Errorf("decode into Cleartext: %v", err)
	}
	z := secret.Value{}.Cleartext()
	if text, err := z.MarshalText(); err != nil || text == nil || len(text) != 0 || !z.IsZero() {
		t.Errorf("unset MarshalText = %q, %v", text, err)
	}
	if z := (secret.URL{}).Cleartext(); !z.IsZero() {
		t.Error("unset URL Cleartext is set")
	}
}

// DHF-TEST: keel/requirement-225, keel/ac-1095
func TestLookupEnvAndReadFile(t *testing.T) {
	t.Setenv("KEEL_SECRET_TEST_K", "")
	os.Unsetenv("KEEL_SECRET_TEST_K")
	if v, ok, err := secret.LookupEnv("KEEL_SECRET_TEST_K"); v.IsSet() || ok || err != nil {
		t.Errorf("absent: %v %v %v", v.IsSet(), ok, err)
	}
	t.Setenv("KEEL_SECRET_TEST_K", "")
	if v, ok, err := secret.LookupEnv("KEEL_SECRET_TEST_K"); v.IsSet() || !ok || err != nil {
		t.Errorf("empty: %v %v %v", v.IsSet(), ok, err)
	}
	t.Setenv("KEEL_SECRET_TEST_K", canary)
	if v, ok, err := secret.LookupEnv("KEEL_SECRET_TEST_K"); !ok || err != nil || useString(t, v) != canary {
		t.Errorf("set: %v %v", ok, err)
	}

	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		name, content string
		mode          os.FileMode
		want          string // "" = zero Value
	}{
		{"docker", canary + "\n", 0o444, canary},
		{"crlf", canary + "\r\n", 0o644, canary},
		{"two-lf", canary + "\n\n", 0o600, canary + "\n"},
		{"no-lf", canary, 0o600, canary},
		{"empty", "", 0o600, ""},
		{"lf-only", "\n", 0o600, ""},
	} {
		v, err := secret.ReadFile(write(tc.name, tc.content, tc.mode))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if tc.want == "" {
			if v.IsSet() {
				t.Errorf("%s: set", tc.name)
			}
			continue
		}
		if got := useString(t, v); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// Kubernetes secret volume: f -> ..data/f, ..data -> timestamped dir.
	k8s := filepath.Join(dir, "k8s")
	stamped := filepath.Join(k8s, "..2026_12_26_00_00_00.000000001")
	if err := os.MkdirAll(stamped, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stamped, "f"), []byte(canary), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(stamped), filepath.Join(k8s, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", "f"), filepath.Join(k8s, "f")); err != nil {
		t.Fatal(err)
	}
	if v, err := secret.ReadFile(filepath.Join(k8s, "f")); err != nil || useString(t, v) != canary {
		t.Errorf("k8s layout: %v", err)
	}
	v, err := secret.ReadFile(filepath.Join(dir, "missing"))
	if v.IsSet() || err == nil || !strings.HasPrefix(err.Error(), "keel/secret:") || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
}

// yamlScalar is a minimal TextUnmarshaler-driven decoder of one
// `key: "value"` line, standing in for a YAML library.
func yamlScalar(line string, target any) error {
	_, value, _ := strings.Cut(line, ": ")
	value = strings.Trim(value, `"`)
	if err := target.(encoding.TextUnmarshaler).UnmarshalText([]byte(value)); err != nil {
		return fmt.Errorf("yaml: line 1: %w", err)
	}
	return nil
}

const markerErr = "keel/secret: input contains a redaction marker"

// DHF-TEST: keel/requirement-227, keel/ac-1096
func TestLoadersRefuseMarkers(t *testing.T) {
	dir := t.TempDir()
	for _, content := range []string{`{"type":"service_account","private_key":"[REDACTED]"}` + "\n", "token=[REDACTED:gh]"} {
		p := filepath.Join(dir, "f")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		v, err := secret.ReadFile(p)
		if v.IsSet() || err == nil || err.Error() != markerErr {
			t.Errorf("ReadFile %q: %v", content, err)
		} else {
			noInputSubstring(t, "ReadFile", err.Error(), content)
		}
	}
	t.Setenv("KEEL_SECRET_TEST_K", "prefix***suffix")
	if v, ok, err := secret.LookupEnv("KEEL_SECRET_TEST_K"); v.IsSet() || !ok || err == nil || err.Error() != markerErr {
		t.Errorf("LookupEnv: %v %v", ok, err)
	}
	for _, raw := range []string{
		"postgres://app:%2A%2A%2A@db/x",
		"https://%5BREDACTED%5D@git.example/r",
		"orders-db [REDACTED] postgres://db:5432",
		"https://api.example.com/v1?[REDACTED]",
		"https://api.example.com/v1?page=2&api_key=***",
	} {
		u, err := secret.ParseURL(raw)
		if u.IsSet() || err == nil || err.Error() != markerErr {
			t.Errorf("ParseURL %q: %v", raw, err)
		} else {
			noInputSubstring(t, raw, err.Error(), raw)
		}
	}
	for _, h := range []string{"Bearer [REDACTED]", "Bearer ***"} {
		if v, ok := secret.ParseBearer(h); ok || v.IsSet() {
			t.Errorf("ParseBearer %q accepted", h)
		}
	}
	var cfg struct{ Token secret.Value }
	err := yamlScalar(`token: "[REDACTED]"`, &cfg.Token)
	if err == nil || !strings.Contains(err.Error(), markerErr) || errors.Unwrap(err) == nil || errors.Unwrap(err).Error() != markerErr {
		t.Errorf("yaml: %v", err)
	}
}

// DHF-TEST: keel/requirement-227, keel/ac-955
func TestDecodeNeverRepeatsInputAndRefusesMarkers(t *testing.T) {
	type cfg struct {
		V secret.Value
		U secret.URL
	}
	fresh := func() cfg {
		return cfg{V: secret.New("before-0000"), U: mustParse(t, "https://before@h.example/")}
	}
	c := fresh()
	if err := json.Unmarshal([]byte(`{"V":"`+canary+`","U":"postgres://app:`+canary+`@db/x"}`), &c); err != nil {
		t.Fatal(err)
	}
	if useString(t, c.V) != canary || useString(t, c.U) != "postgres://app:"+canary+"@db/x" {
		t.Error("decoded bytes differ")
	}
	for _, in := range []string{"***", "[REDACTED]", "[REDACTED:db]", "ab***cd", `{"private_key":"[REDACTED]"}`, "postgres://[REDACTED:8e28c201][orders-db]/orders?sslmode=require"} {
		c := fresh()
		quoted, _ := json.Marshal(in)
		err := json.Unmarshal([]byte(`{"V":`+string(quoted)+`}`), &c)
		if err == nil || !strings.Contains(err.Error(), markerErr) {
			t.Errorf("V %q: %v", in, err)
			continue
		}
		noInputSubstring(t, in, err.Error(), in)
		if useString(t, c.V) != "before-0000" {
			t.Errorf("V %q: receiver changed", in)
		}
	}
	for _, in := range []string{
		"postgres://app:***@db/x", "https://***@git.example/r", "https://h.example/p?token=***",
		"postgres://app:%2A%2A%2A@db/x", "https://h.example/p?token=%5BREDACTED%5D", "[REDACTED:db]",
		"https://[REDACTED:c4c7e221][billing-webhook]/v1/events?token=***",
		"https://hooks.example.com/v1/events?[REDACTED]",
		"https://[REDACTED:c4c7e221][billing-webhook]/v1/events?[REDACTED]",
	} {
		c := fresh()
		quoted, _ := json.Marshal(in)
		err := json.Unmarshal([]byte(`{"U":`+string(quoted)+`}`), &c)
		if err == nil || !strings.Contains(err.Error(), markerErr) {
			t.Errorf("U %q: %v", in, err)
			continue
		}
		if useString(t, c.U) != "https://before@h.example/" {
			t.Errorf("U %q: receiver changed", in)
		}
	}
	c = fresh()
	err := json.Unmarshal([]byte(`{"U":"postgres://u:`+canary+`@h:bad port/db"}`), &c)
	if err == nil || !strings.Contains(err.Error(), "keel/secret: invalid URL") || strings.Contains(err.Error(), canary) {
		t.Errorf("bad port: %v", err)
	}
	// null and the empty string give the zero value; other JSON is refused.
	c = fresh()
	if err := json.Unmarshal([]byte(`{"V":null,"U":""}`), &c); err != nil || c.V.IsSet() || c.U.IsSet() {
		t.Errorf("null/empty: %v", err)
	}
	for _, in := range []string{`{"V":12}`, `{"U":{"a":1}}`, `{"V":["` + canary + `"]}`} {
		c := fresh()
		err := json.Unmarshal([]byte(in), &c)
		if err == nil || !strings.Contains(err.Error(), "keel/secret: expected JSON string or null") || strings.Contains(err.Error(), canary) {
			t.Errorf("%s: %v", in, err)
		}
	}
	var v secret.Value
	if err := v.UnmarshalJSON([]byte(`"unterminated`)); err == nil || err.Error() != "keel/secret: expected JSON string or null" {
		t.Errorf("malformed string: %v", err)
	}
}

// DHF-TEST: keel/requirement-225, keel/ac-984
func TestApplyBearerAndApplyBasic(t *testing.T) {
	h := http.Header{"Authorization": {"old"}}
	if err := secret.New(canary).ApplyBearer(h); err != nil || h.Get("Authorization") != "Bearer "+canary {
		t.Errorf("bearer: %q, %v", h.Get("Authorization"), err)
	}
	if err := secret.New("p:w").ApplyBasic(h, "app"); err != nil {
		t.Fatal(err)
	}
	user, pass, ok := (&http.Request{Header: h}).BasicAuth()
	if !ok || user != "app" || pass != "p:w" {
		t.Errorf("basic: %q %q %v", user, pass, ok)
	}
	var nilHeader http.Header
	type call func(secret.HeaderSetter) error
	for _, tc := range []struct {
		name string
		h    secret.HeaderSetter
		fn   call
		want string
	}{
		{"bearer nil", nil, secret.New(canary).ApplyBearer, "keel/secret: header is nil"},
		{"bearer nil map", nilHeader, secret.New(canary).ApplyBearer, "keel/secret: header is nil"},
		{"basic nil", nil, func(h secret.HeaderSetter) error { return secret.New(canary).ApplyBasic(h, "app") }, "keel/secret: header is nil"},
		{"basic nil map", nilHeader, func(h secret.HeaderSetter) error { return secret.New(canary).ApplyBasic(h, "app") }, "keel/secret: header is nil"},
		{"bearer space", nil, secret.New("canary 7f3a9c").ApplyBearer, "keel/secret: secret is not a valid bearer token"},
		{"bearer lf", nil, secret.New("canary\n7f3a9c").ApplyBearer, "keel/secret: secret is not a valid bearer token"},
		{"basic colon", nil, func(h secret.HeaderSetter) error { return secret.New(canary).ApplyBasic(h, "a:b") }, "keel/secret: invalid basic-auth user"},
		{"basic cr", nil, func(h secret.HeaderSetter) error { return secret.New(canary).ApplyBasic(h, "a\rb") }, "keel/secret: invalid basic-auth user"},
		{"basic lf", nil, func(h secret.HeaderSetter) error { return secret.New(canary).ApplyBasic(h, "a\nb") }, "keel/secret: invalid basic-auth user"},
		{"basic nul", nil, func(h secret.HeaderSetter) error { return secret.New(canary).ApplyBasic(h, "a\x00b") }, "keel/secret: invalid basic-auth user"},
	} {
		dest := tc.h
		header := http.Header{"Authorization": {"old"}}
		if strings.Contains(tc.want, "not a valid") || strings.Contains(tc.want, "basic-auth") {
			dest = header
		}
		err := tc.fn(dest)
		if err == nil || err.Error() != tc.want || strings.Contains(err.Error(), "7f3a9c") {
			t.Errorf("%s: %v", tc.name, err)
		}
		if header.Get("Authorization") != "old" {
			t.Errorf("%s: header changed", tc.name)
		}
	}
	header := http.Header{"Authorization": {"old"}}
	for _, err := range []error{secret.Value{}.ApplyBearer(header), secret.Value{}.ApplyBasic(header, "app")} {
		if !errors.Is(err, secret.ErrUnset) || err.Error() != "keel/secret: secret is not set" {
			t.Errorf("unset: %v", err)
		}
	}
	if header.Get("Authorization") != "old" {
		t.Error("unset: header changed")
	}
}

// DHF-TEST: keel/requirement-225, keel/ac-985
func TestParseBearer(t *testing.T) {
	for _, tc := range []struct {
		header, want string
		ok           bool
	}{
		{"Bearer abc.DEF-1_~+/==", "abc.DEF-1_~+/==", true},
		{"bEARER   abc", "abc", true},
		{"", "", false},
		{"Bearer", "", false},
		{"Bearer ", "", false},
		{"Bearerabc", "", false},
		{"Bearer abc def", "", false},
		{"Basic dTpw", "", false},
		{"Bearer [REDACTED]", "", false},
		{"Bearer ***", "", false},
	} {
		v, ok := secret.ParseBearer(tc.header)
		if ok != tc.ok {
			t.Errorf("%q: ok %v", tc.header, ok)
		}
		if !tc.ok {
			if v.IsSet() {
				t.Errorf("%q: set", tc.header)
			}
			continue
		}
		if got := useString(t, v); got != tc.want {
			t.Errorf("%q: %q", tc.header, got)
		}
	}
}
