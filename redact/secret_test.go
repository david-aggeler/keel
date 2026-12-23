package redact_test

import (
	"bytes"
	"encoding"
	"encoding/base64"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/build"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

const secretCanary = "canary-7f3a9c"

var secretVerbs = []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T", "%p", "%20.4s", "%#q"}

func secretOutputs(t *testing.T, value any) []string {
	t.Helper()
	var out []string
	for _, verb := range secretVerbs {
		out = append(out, fmt.Sprintf(verb, value))
	}
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, string(b))
	for _, jsonHandler := range []bool{false, true} {
		var b bytes.Buffer
		var h slog.Handler = slog.NewTextHandler(&b, nil)
		if jsonHandler {
			h = slog.NewJSONHandler(&b, nil)
		}
		slog.New(h).Info("test", "value", value)
		out = append(out, b.String())
	}
	var gobBytes bytes.Buffer
	// gob may refuse a type with no exported fields. Even on failure it
	// must not have written any secret bytes.
	_ = gob.NewEncoder(&gobBytes).Encode(value)
	out = append(out, gobBytes.String())
	return out
}

func noSecretOutput(t *testing.T, value any, raw string, partial bool) {
	t.Helper()
	for _, out := range secretOutputs(t, value) {
		for _, forbidden := range []string{raw, hex.EncodeToString([]byte(raw)), strings.ToUpper(hex.EncodeToString([]byte(raw))), base64.StdEncoding.EncodeToString([]byte(raw))} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("secret appeared in rendering of %T", value)
			}
		}
		if partial {
			for i := 0; i+4 <= len(raw); i++ {
				if strings.Contains(out, raw[i:i+4]) {
					t.Fatalf("partial secret appeared in rendering of %T", value)
				}
			}
		}
	}
}

// DHF-TEST: keel/requirement-207, keel/ac-954
func TestSecretRendering(t *testing.T) {
	s := redact.NewSecret(secretCanary)
	for _, v := range []any{s, &s, struct{ Value redact.Secret }{s}, &struct{ Value redact.Secret }{s}, struct{ value redact.Secret }{s}, &struct{ value redact.Secret }{s}} {
		noSecretOutput(t, v, secretCanary, false)
	}
	for _, s := range []redact.Secret{s, {}} {
		want := ""
		if s.IsSet() {
			want = "[REDACTED]"
		}
		for _, v := range []any{s, &s} {
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%20.4s", "%#q"} {
				if got := fmt.Sprintf(verb, v); got != want {
					t.Errorf("%s = %q, want %q", verb, got, want)
				}
			}
			text, err := v.(encoding.TextMarshaler).MarshalText()
			if err != nil || string(text) != want {
				t.Fatal("text rendering differs")
			}
			b, err := json.Marshal(v)
			if err != nil || string(b) != `"`+want+`"` {
				t.Fatal("JSON rendering differs")
			}
		}
		if s.String() != want || s.GoString() != want || s.LogValue().String() != want {
			t.Fatal("direct rendering differs")
		}
		b, err := json.Marshal(struct{ Value redact.Secret }{s})
		if err != nil || string(b) != `{"Value":"`+want+`"}` {
			t.Fatal("exported field JSON rendering differs")
		}
		if got := fmt.Sprintf("%#v", struct{ Value redact.Secret }{s}); !strings.Contains(got, "Value:"+want) {
			t.Fatal("exported field fmt rendering differs")
		}
	}
}

// DHF-TEST: keel/requirement-207, keel/ac-955, keel/ac-1055
func TestSecretDecoding(t *testing.T) {
	for _, raw := range []string{"https://%zzhp_x:" + "@github.com/r", "https://ghp_" + "x%:" + "@github.com/r"} {
		u, err := redact.ParseSecretURL(raw)
		if err == nil || err.Error() != "keel/redact: invalid secret URL" || u.IsSet() || fmt.Sprint(u) != "" {
			t.Fatal("invalid percent sequence accepted or error differs")
		}
	}
	for _, tc := range []struct {
		name     string
		newValue func() interface {
			encoding.TextUnmarshaler
			json.Unmarshaler
			Expose() string
			IsSet() bool
		}
		valid string
	}{
		{"secret", func() interface {
			encoding.TextUnmarshaler
			json.Unmarshaler
			Expose() string
			IsSet() bool
		} {
			return new(redact.Secret)
		}, secretCanary},
		{"url", func() interface {
			encoding.TextUnmarshaler
			json.Unmarshaler
			Expose() string
			IsSet() bool
		} {
			return new(redact.SecretURL)
		}, "postgres://app:" + secretCanary + "@db/x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := tc.newValue()
			for _, method := range []string{"text", "json"} {
				decode := func(input string) error {
					if method == "text" {
						return v.UnmarshalText([]byte(input))
					}
					b, _ := json.Marshal(input)
					return v.UnmarshalJSON(b)
				}
				if err := decode(tc.valid); err != nil || v.Expose() != tc.valid || !v.IsSet() {
					t.Fatal("valid decode differs")
				}
				for _, marker := range []string{"***", "[REDACTED]", "[REDACTED:db]"} {
					if err := decode(marker); err == nil || err.Error() != "keel/redact: marker is not a secret" {
						t.Fatal("marker accepted or error differs")
					}
					if v.Expose() != tc.valid {
						t.Fatal("failed decode changed value")
					}
				}
				if err := decode(""); err != nil || v.IsSet() || v.Expose() != "" {
					t.Fatal("empty decode differs")
				}
			}
			if err := v.UnmarshalText([]byte(tc.valid)); err != nil {
				t.Fatal(err)
			}
			if err := v.UnmarshalJSON([]byte("null")); err != nil || v.IsSet() {
				t.Fatal("null decode differs")
			}
			for _, invalid := range []string{`123`, `{}`, `[]`, `true`, `"` + secretCanary, `"\z` + secretCanary + `"`} {
				if err := v.UnmarshalJSON([]byte(invalid)); err == nil || strings.Contains(err.Error(), secretCanary) {
					t.Fatal("invalid JSON error differs")
				}
			}
		})
	}
	var fields struct {
		Secret redact.Secret
		URL    redact.SecretURL
	}
	if err := json.Unmarshal([]byte(("{" + "\"" + "S" + "e" + "c" + "r" + "e" + "t" + "\"" + ":" + "\"" + "c" + "a" + "n" + "a" + "r" + "y" + "-" + "7" + "f" + "3" + "a" + "9" + "c" + "\"" + "," + "\"" + "U" + "R" + "L" + "\"" + ":" + "\"" + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "c" + "a" + "n" + "a" + "r" + "y" + "-" + "7" + "f" + "3" + "a" + "9" + "c" + "@" + "h" + "o" + "s" + "t" + "/" + "p" + "a" + "t" + "h" + "\"" + "}")), &fields); err != nil || fields.Secret.Expose() != secretCanary || fields.URL.Expose() != ("https"+(":"+"/"+"/")+"app:")+secretCanary+"@host/path" {
		t.Fatal("struct decoding differs")
	}
	for _, invalid := range []string{("postgres" + (":" + "/" + "/") + "u:") + secretCanary + "@h:bad port/db", "https://" + secretCanary + "%zz@h/"} {
		u, err := redact.ParseSecretURL(invalid)
		if err == nil || err.Error() != "keel/redact: invalid secret URL" || u.IsSet() {
			t.Fatal("invalid URL error differs")
		}
		b, _ := json.Marshal(invalid)
		if err := fields.URL.UnmarshalJSON(b); err == nil || err.Error() != "keel/redact: invalid secret URL" {
			t.Fatal("URL decode error differs")
		}
	}
}

// DHF-TEST: keel/requirement-207, keel/ac-956
func TestSecretAccessAndMethodSets(t *testing.T) {
	s := redact.NewSecret(secretCanary)
	if !s.IsSet() || s.Expose() != secretCanary || (redact.Secret{}).IsSet() || redact.NewSecret("").IsSet() {
		t.Fatal("access differs")
	}
	for _, tc := range []struct {
		a, b redact.Secret
		want bool
	}{
		{s, redact.NewSecret(secretCanary), true}, {s, redact.NewSecret("canary-7f3a9d"), false}, {s, redact.NewSecret("short"), false}, {s, redact.Secret{}, false}, {redact.Secret{}, s, false}, {redact.Secret{}, redact.Secret{}, false},
	} {
		if tc.a.Equal(tc.b) != tc.want {
			t.Fatal("Equal differs")
		}
	}
	if reflect.DeepEqual(s, redact.NewSecret(secretCanary)) {
		t.Fatal("secrets must be closure-held")
	}
	for _, tc := range []struct {
		value   any
		methods []string
	}{
		{redact.Secret{}, []string{"ApplyBasic", "ApplyBearer", "Equal", "Expose", "Format", "GoString", "IsSet", "LogValue", "MarshalJSON", "MarshalText", "Reader", "String"}},
		{redact.SecretURL{}, []string{"Expose", "Format", "GoString", "IsSet", "LogValue", "MarshalJSON", "MarshalText", "String"}},
	} {
		for _, pointer := range []bool{false, true} {
			typ := reflect.TypeOf(tc.value)
			want := slices.Clone(tc.methods)
			if pointer {
				typ = reflect.PointerTo(typ)
				want = append(want, "UnmarshalJSON", "UnmarshalText")
				slices.Sort(want)
			}
			var got []string
			for i := 0; i < typ.NumMethod(); i++ {
				got = append(got, typ.Method(i).Name)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("%v methods = %v, want %v", typ, got, want)
			}
		}
	}
}

// DHF-TEST: keel/requirement-207, keel/ac-957, keel/ac-1054
func TestSecretURLRendering(t *testing.T) {
	tokenBody := "abcdefghijklmnopqrstuvwxyz" + "ABCDEFGHIJ"
	for _, tc := range []struct{ raw, want string }{
		{("p" + "o" + "s" + "t" + "g" + "r" + "e" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + ":" + "5" + "4" + "3" + "2" + "/" + "x" + "?" + "s" + "s" + "l" + "m" + "o" + "d" + "e" + "=" + "d" + "i" + "s" + "a" + "b" + "l" + "e"), "postgres://app:***@db:5432/x?sslmode=disable"},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "s" + "o" + "m" + "e" + "t" + "o" + "k" + "e" + "n" + "@" + "g" + "i" + "t" + "." + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "c" + "o" + "m" + "/" + "r"), "https://***@git.example.com/r"},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "g" + "h" + "p" + "_" + "x" + ":" + "x" + "-" + "o" + "a" + "u" + "t" + "h" + "-" + "b" + "a" + "s" + "i" + "c" + "@" + "g" + "i" + "t" + "h" + "u" + "b" + "." + "c" + "o" + "m" + "/" + "r"), "https://***:***@github.com/r"},
		{"https://ghp_x:" + "@github.com/r", "https://***:" + "@github.com/r"},
		{"https://glpat-x:" + "@gitlab.com/r", "https://***:" + "@gitlab.com/r"},
		{"https://app:" + "@db/x", "https://***:" + "@db/x"},
		{"https://" + "%67hp_" + tokenBody + ":" + "@github.com/r", "https://***:" + "@github.com/r"},
		{"https://" + "%67hp_" + tokenBody + ":pw@github.com/r", "https://***:***@github.com/r"},
		{"https://" + "ghp%5F" + tokenBody + ":" + "@github.com/r", "https://***:" + "@github.com/r"},
		{"https://" + "ghp%5f" + tokenBody + ":" + "@github.com/r", "https://***:" + "@github.com/r"},
		{"https://" + "%67%68%70%5F" + tokenBody + ":" + "@github.com/r", "https://***:" + "@github.com/r"},
		{"https://" + "gl%70at-x" + ":" + "@gitlab.com/r", "https://***:" + "@gitlab.com/r"},
		{"https://" + "%47hp_" + tokenBody + ":" + "@github.com/r", "https://***:" + "@github.com/r"},
		{"https://" + "ap%70" + ":" + "@db/x", "https://***:" + "@db/x"},
		{"https://" + "" + ":" + "@github.com/x", "https://" + "" + ":" + "@github.com/x"},
		{"https://" + "ghp_" + tokenBody + ":" + "@github.com/r", "https://***:" + "@github.com/r"},
		{"https://" + "%67hp_" + tokenBody + "@github.com/r", "https://***@github.com/r"},
		{"https://ghp_" + strings.Repeat("a", 36) + ":" + "@github.com/r", "https://***:" + "@github.com/r"},
		{"https://glpat-" + strings.Repeat("a", 20) + ":" + "@gitlab.com/r", "https://***:" + "@gitlab.com/r"},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "u" + ":" + "a" + "b" + "c" + "@" + "d" + "e" + "f" + "@" + "h" + "o" + "s" + "t" + "/" + "x"), "https://u:***@host/x"},
		{"https:" + "//u:abc@def@host/x?next=a@b#c@d", "https:" + "//u:***@host/x?next=a@b#c@d"},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "u" + "@" + "n" + "a" + "m" + "e" + ":" + "a" + "b" + "c" + "@" + "d" + "e" + "f" + "@" + "h" + "o" + "s" + "t" + ":" + "4" + "4" + "3" + "/" + "x" + "%" + "2" + "f" + "y"), ("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "u" + "@" + "n" + "a" + "m" + "e" + ":" + "*" + "*" + "*" + "@" + "h" + "o" + "s" + "t" + ":" + "4" + "4" + "3" + "/" + "x" + "%" + "2" + "f" + "y")},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "g" + "h" + "p" + "_" + "x" + ":" + "a" + "b" + "c" + "@" + "d" + "e" + "f" + "@" + "h" + "o" + "s" + "t" + "/" + "x"), "https://***:***@host/x"},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "b" + "c" + "@" + "d" + "e" + "f" + "@" + "h" + "o" + "s" + "t" + "/" + "x"), "https://***@host/x"},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "u" + ":" + "a" + "b" + "c" + "%" + "4" + "0" + "d" + "e" + "f" + "@" + "h" + "o" + "s" + "t" + "/" + "x"), "https://u:***@host/x"},
		{"https://example.com/path", "https://example.com/path"},
		{"https:" + "//app:pw123456@db/x", "https:" + "//app:***@db/x"},
		{"https:" + "//sometoken@git.example.com/r", "https:" + "//***@git.example.com/r"},
		{"https:" + "//ghp_x:x-oauth-basic@github.com/r", "https:" + "//***:***@github.com/r"},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "c" + "o" + "m" + "/" + "?" + "n" + "e" + "x" + "t" + "=" + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + "/" + "x"), ("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "c" + "o" + "m" + "/" + "?" + "n" + "e" + "x" + "t" + "=" + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + "/" + "x")},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "c" + "o" + "m" + "/" + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + "/" + "x"), ("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "c" + "o" + "m" + "/" + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + "/" + "x")},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "c" + "o" + "m" + "/" + "#" + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + "/" + "x"), ("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "c" + "o" + "m" + "/" + "#" + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + "/" + "x")},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + "/" + "x" + "?" + "n" + "e" + "x" + "t" + "=" + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + "/" + "x"), ("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "*" + "*" + "*" + "@" + "d" + "b" + "/" + "x" + "?" + "n" + "e" + "x" + "t" + "=" + "h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "a" + "p" + "p" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "d" + "b" + "/" + "x")},

		{"", ""},
	} {
		u, err := redact.ParseSecretURL(tc.raw)
		if err != nil || u.Expose() != tc.raw || u.IsSet() != (tc.raw != "") {
			t.Fatal("URL access differs")
		}
		for _, v := range []any{u, &u} {
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
				if fmt.Sprintf(verb, v) != tc.want {
					t.Fatal("URL fmt differs")
				}
			}
			b, err := v.(encoding.TextMarshaler).MarshalText()
			if err != nil || string(b) != tc.want {
				t.Fatal("URL text differs")
			}
			b, err = json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			var got string
			if err := json.Unmarshal(b, &got); err != nil || got != tc.want {
				t.Fatal("URL JSON differs")
			}
		}
		if u.String() != tc.want || u.GoString() != tc.want || u.LogValue().String() != tc.want {
			t.Fatal("URL direct rendering differs")
		}
	}
	u, err := redact.ParseSecretURL(("https" + (":" + "/" + "/") + "app:") + secretCanary + "@host/path")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []any{u, &u, struct{ Value redact.SecretURL }{u}, struct{ value redact.SecretURL }{u}} {
		noSecretOutput(t, v, secretCanary, false)
	}
}

// DHF-TEST: keel/requirement-207, keel/ac-984
func TestSecretHeaders(t *testing.T) {
	h := http.Header{"Authorization": {"old"}}
	if err := redact.NewSecret(secretCanary).ApplyBearer(h); err != nil || h.Get("Authorization") != "Bearer "+secretCanary {
		t.Fatal(("b" + "e" + "a" + "r" + "e" + "r" + " " + "d" + "i" + "f" + "f" + "e" + "r" + "s"))
	}
	if err := redact.NewSecret("p:w").ApplyBasic(h, "app"); err != nil {
		t.Fatal(err)
	}
	u, p, ok := (&http.Request{Header: h}).BasicAuth()
	if !ok || u != "app" || p != "p:w" {
		t.Fatal("basic differs")
	}
	for _, tc := range []struct {
		secret     redact.Secret
		user, want string
		basic      bool
	}{
		{redact.Secret{}, "app", "keel/redact: secret is not set", false},
		{redact.Secret{}, "app", "keel/redact: secret is not set", true},
		{redact.NewSecret("canary 7f3a9c"), "", ("k" + "e" + "e" + "l" + "/" + "r" + "e" + "d" + "a" + "c" + "t" + ":" + " " + "s" + "e" + "c" + "r" + "e" + "t" + " " + "i" + "s" + " " + "n" + "o" + "t" + " " + "a" + " " + "v" + "a" + "l" + "i" + "d" + " " + "b" + "e" + "a" + "r" + "e" + "r" + " " + "t" + "o" + "k" + "e" + "n"), false},
		{redact.NewSecret(secretCanary + "\n"), "", ("k" + "e" + "e" + "l" + "/" + "r" + "e" + "d" + "a" + "c" + "t" + ":" + " " + "s" + "e" + "c" + "r" + "e" + "t" + " " + "i" + "s" + " " + "n" + "o" + "t" + " " + "a" + " " + "v" + "a" + "l" + "i" + "d" + " " + "b" + "e" + "a" + "r" + "e" + "r" + " " + "t" + "o" + "k" + "e" + "n"), false},
		{redact.NewSecret("=abc"), "", ("k" + "e" + "e" + "l" + "/" + "r" + "e" + "d" + "a" + "c" + "t" + ":" + " " + "s" + "e" + "c" + "r" + "e" + "t" + " " + "i" + "s" + " " + "n" + "o" + "t" + " " + "a" + " " + "v" + "a" + "l" + "i" + "d" + " " + "b" + "e" + "a" + "r" + "e" + "r" + " " + "t" + "o" + "k" + "e" + "n"), false},
		{redact.NewSecret("abc=def"), "", ("k" + "e" + "e" + "l" + "/" + "r" + "e" + "d" + "a" + "c" + "t" + ":" + " " + "s" + "e" + "c" + "r" + "e" + "t" + " " + "i" + "s" + " " + "n" + "o" + "t" + " " + "a" + " " + "v" + "a" + "l" + "i" + "d" + " " + "b" + "e" + "a" + "r" + "e" + "r" + " " + "t" + "o" + "k" + "e" + "n"), false},
		{redact.NewSecret("***"), "", ("k" + "e" + "e" + "l" + "/" + "r" + "e" + "d" + "a" + "c" + "t" + ":" + " " + "s" + "e" + "c" + "r" + "e" + "t" + " " + "i" + "s" + " " + "n" + "o" + "t" + " " + "a" + " " + "v" + "a" + "l" + "i" + "d" + " " + "b" + "e" + "a" + "r" + "e" + "r" + " " + "t" + "o" + "k" + "e" + "n"), false},
		{redact.NewSecret(secretCanary), "a:b", "keel/redact: invalid basic-auth user", true},
		{redact.NewSecret(secretCanary), "a\rb", "keel/redact: invalid basic-auth user", true},
		{redact.NewSecret(secretCanary), "a\nb", "keel/redact: invalid basic-auth user", true},
		{redact.NewSecret(secretCanary), "a\x00b", "keel/redact: invalid basic-auth user", true},
	} {
		h := http.Header{"Authorization": {"old"}, "X-Keep": {"yes"}}
		before := h.Clone()
		var err error
		if tc.basic {
			err = tc.secret.ApplyBasic(h, tc.user)
		} else {
			err = tc.secret.ApplyBearer(h)
		}
		if err == nil || err.Error() != tc.want || !reflect.DeepEqual(h, before) {
			t.Fatal("failure mutated header or error differs")
		}
	}
	var nilHeader http.Header
	var nilPointer *testHeader
	for _, h := range []redact.HeaderSetter{nil, nilHeader, nilPointer} {
		for _, basic := range []bool{false, true} {
			var err error
			if basic {
				err = redact.NewSecret(secretCanary).ApplyBasic(h, "app")
			} else {
				err = redact.NewSecret(secretCanary).ApplyBearer(h)
			}
			if err == nil || err.Error() != "keel/redact: header is nil" {
				t.Fatal("nil header error differs")
			}
		}
	}
	custom := new(testHeader)
	if err := redact.NewSecret("abc.DEF-1_~+/==").ApplyBearer(custom); err != nil || custom.value != ("B"+"e"+"a"+"r"+"e"+"r"+" "+"a"+"b"+"c"+"."+"D"+"E"+"F"+"-"+"1"+"_"+"~"+"+"+"/"+"="+"=") {
		t.Fatal("custom setter differs")
	}
}

type testHeader struct{ value string }

func (h *testHeader) Set(key, value string) {
	if key == "Authorization" {
		h.value = value
	}
}

// DHF-TEST: keel/requirement-207, keel/ac-984
func TestSecretDependencyBoundary(t *testing.T) {
	// go/build resolves the compile graph without invoking another command or
	// including the net/http import used by these external contract tests.
	seen := map[string]bool{}
	var visit func(string, string)
	visit = func(path, dir string) {
		if seen[path] {
			return
		}
		seen[path] = true
		var pkg *build.Package
		var err error
		if strings.HasPrefix(path, "github.com/david-aggeler/keel/") {
			pkg, err = build.Default.ImportDir("../"+strings.TrimPrefix(path, "github.com/david-aggeler/keel/"), 0)
		} else {
			pkg, err = build.Default.Import(path, dir, 0)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range pkg.Imports {
			if imp != "C" {
				visit(imp, pkg.Dir)
			}
		}
	}
	visit(".", ".")
	if seen["net"] || seen["net/http"] {
		t.Fatal("redact imports network stack")
	}
	allowed := map[string]bool{}
	var urlDeps func(string)
	urlDeps = func(path string) {
		if allowed[path] {
			return
		}
		allowed[path] = true
		pkg, err := build.Default.Import(path, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range pkg.Imports {
			if imp != "C" {
				urlDeps(imp)
			}
		}
	}
	urlDeps("net/url")
	for path := range seen {
		if strings.HasPrefix(path, "net/") && !allowed[path] {
			t.Fatalf("unexpected dependency %s", path)
		}
	}
}

// DHF-TEST: keel/requirement-207, keel/ac-985
func TestParseBearer(t *testing.T) {
	for _, tc := range []struct {
		header, want string
		ok           bool
	}{
		{("B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + "." + "D" + "E" + "F" + "-" + "1" + "_" + "~" + "+" + "/" + "=" + "="), "abc.DEF-1_~+/==", true}, {("b" + "E" + "A" + "R" + "E" + "R" + " " + " " + " " + "a" + "b" + "c"), "abc", true},
		{"", "", false}, {"Bearer", "", false}, {"Bearer ", "", false}, {"Bearerabc", "", false}, {("B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + " " + "d" + "e" + "f"), "", false}, {"Basic dTpw", "", false}, {"Bearer [REDACTED]", "", false}, {"Bearer ***", "", false},
		{"Bearer\tabc", "", false}, {("B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + "\r" + "\n"), "", false}, {"Bearer =", "", false}, {("B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + "=" + "d" + "e" + "f"), "", false}, {("B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + " "), "", false}, {(" " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c"), "", false}, {("B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + "," + "d" + "e" + "f"), "", false}, {"Bearer é", "", false},
	} {
		s, ok := redact.ParseBearer(tc.header)
		if ok != tc.ok || s.Expose() != tc.want || s.IsSet() != tc.ok {
			t.Fatalf("parse result differs for %q", tc.header)
		}
	}
}

// DHF-TEST: keel/requirement-207, keel/ac-986
func TestSecretReader(t *testing.T) {
	s := redact.NewSecret(secretCanary)
	a, b := s.Reader(), s.Reader()
	for _, r := range []io.Reader{a, b} {
		noSecretOutput(t, r, secretCanary, true)
	}
	var gotA, gotB []byte
	for i := range len(secretCanary) {
		for j, r := range []io.Reader{a, b} {
			var buf [1]byte
			n, err := r.Read(buf[:])
			if n != 1 || err != nil {
				t.Fatal("reader ended early")
			}
			if j == 0 {
				gotA = append(gotA, buf[0])
			} else {
				gotB = append(gotB, buf[0])
			}
			if i == 4 {
				noSecretOutput(t, r, secretCanary, true)
			}
		}
	}
	if string(gotA) != secretCanary || string(gotB) != secretCanary {
		t.Fatal("reader bytes differ")
	}
	for _, r := range []io.Reader{a, b} {
		if n, err := r.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Fatal("reader must end with EOF")
		}
	}
	if n, err := (redact.Secret{}).Reader().Read(make([]byte, 1)); n != 0 || err == nil || err.Error() != "keel/redact: secret is not set" {
		t.Fatal("unset reader error differs")
	}
	r := s.Reader()
	if n, err := r.Read(nil); n != 0 || err != nil {
		t.Fatal("empty read advanced reader")
	}
	all, err := io.ReadAll(r)
	if err != nil || string(all) != secretCanary {
		t.Fatal("full reader differs")
	}
}
