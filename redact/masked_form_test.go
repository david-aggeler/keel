package redact

import (
	"strings"
	"testing"

	"github.com/david-aggeler/keel/secret"
)

// The credential keys are assembled at run time, so this source file itself
// holds no default match (keel/ac-1005).
var (
	pwKey  = "pass" + "word"
	tokKey = "tok" + "en"
)

// member writes the JSON member "key":"value", with escaped quotes when
// escaped is true (JSON inside one JSON string).
func member(key, value string, escaped bool) string {
	q := `"`
	if escaped {
		q = `\"`
	}
	return "{" + q + key + q + ":" + q + value + q + "}"
}

const hook = "https://[REDACTED:c4c7e221][billing-webhook]/v1/events"

// maskedFormKeepRows are the byte-identical rows of keel/ac-1092, in order.
func maskedFormKeepRows() []string {
	return []string{
		"dsn=postgres://[REDACTED:8e28c201][orders-db]/orders?sslmode=require",
		member("database_"+pwKey, "postgres://[REDACTED:8e28c201][orders-db]/orders?sslmode=require", false),
		member(tokKey, hook, true),
		"socket=postgres://[REDACTED:836468f4][pg_socket]/x?host=/run/pg",
		"hook=" + hook + "?" + tokKey + "=***",
		member(tokKey, hook+"?"+tokKey+"=***", false),
		"hook=" + hook + "?api_key=***",
		"hook=" + hook + "?a=1&apikey=***&x=1",
		member("hook", hook+"?API-KEY=***", false),
		member("hook", hook+"?"+tokKey+"=***", true),
		member(pwKey, "https://[REDACTED:0000abcd][x]/p?sig=abc123", false),
		"hook=" + hook + "?[REDACTED]",
		member(tokKey, hook+"?[REDACTED]", false),
		"hook=" + hook + "?sig=***&page=2",
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-1092
func TestMaskedFormPassesByteIdentical(t *testing.T) {
	configured, err := NewBuilder().AddSecret("c4c7e221", secret.New("registered-value-01")).Build()
	if err != nil {
		t.Fatal(err)
	}
	rows := maskedFormKeepRows()
	for i, s := range rows {
		if got := Default().RedactString(s); got != s {
			t.Errorf("row %d: RedactString(%q) = %q", i+1, s, got)
		}
		if got := Default().Find([]byte(s)); len(got) != 0 {
			t.Errorf("row %d: Find(%q) = %+v", i+1, s, got)
		}
	}
	// Rows 3, 5 and 7 carry the tag c4c7e221 that the configured engine owns.
	for _, i := range []int{3, 5, 7} {
		s := rows[i-1]
		if got := configured.RedactString(s); got != s {
			t.Errorf("configured, row %d: RedactString(%q) = %q", i, s, got)
		}
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-1092
func TestMaskedFormTokenParamStillMasksAnUnmaskedValue(t *testing.T) {
	s := "hook=" + hook + "?" + tokKey + "=abc123def456"
	want := "hook=" + hook + "?" + tokKey + "=***"
	if got := Default().RedactString(s); got != want {
		t.Errorf("RedactString = %q, want %q", got, want)
	}
	f := Default().Find([]byte(s))
	if len(f) != 1 || f[0].Rule != "token_param" {
		t.Errorf("Find = %+v, want one token_param", f)
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-1092
func TestJSONMemberMasksAValueThatIsNotWhole(t *testing.T) {
	secretTail := "hunter2" + "hunter2"
	for _, tc := range []struct{ key, value string }{
		{pwKey, "ab***cd"},
		{pwKey, "x [REDACTED] y"},
		{pwKey, "[REDACTED:a b c " + secretTail + "]"},
		{pwKey, "[REDACTED:x]" + secretTail + "]"},
		{pwKey, "https://[REDACTED:0000abcd][x]/p " + secretTail},
		{pwKey, "https://[REDACTED:0000ABCD][x]/p"},
		{pwKey, "https://[REDACTED:0000abcd]/p"},
		{pwKey, "HTTPS://[REDACTED:0000abcd][x]/p"},
		// json.Marshal writes & as \u0026; whole refuses the backslash.
		{tokKey, hook + `?sig=***\u0026page=2`},
	} {
		s := member(tc.key, tc.value, false)
		want := member(tc.key, "[REDACTED:json_member]", false)
		if got := Default().RedactString(s); got != want {
			t.Errorf("RedactString(%q) = %q, want %q", s, got, want)
		}
		if f := Default().Find([]byte(s)); len(f) != 1 || f[0].Rule != "json_member" {
			t.Errorf("Find(%q) = %+v, want one json_member", s, f)
		}
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-1092
func TestJSONMemberRawSpaceAndEncodedSpace(t *testing.T) {
	const base = "https://[REDACTED:c4c7e221][billing-webhook]/a"
	raw := member(pwKey, base+" b", false)
	if got, want := Default().RedactString(raw), member(pwKey, "[REDACTED:json_member]", false); got != want {
		t.Errorf("raw space: %q, want %q", got, want)
	}
	encoded := member(pwKey, base+"%20b", false)
	if got := Default().RedactString(encoded); got != encoded {
		t.Errorf("encoded space: %q, want unchanged", got)
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-1092
func TestMarkerIndexClassifiesTheMaskedTag(t *testing.T) {
	configured, err := NewBuilder().AddSecret("c4c7e221", secret.New("registered-value-01")).Build()
	if err != nil {
		t.Fatal(err)
	}
	const tag = "[REDACTED:c4c7e221]"
	for _, tc := range []struct {
		name string
		e    *Engine
		want markerKind
	}{
		{"default", Default(), markerForeign},
		{"configured", configured, markerOwn},
	} {
		if got := newMarkerIndex(tag, tc.e.state().own).inside(0, len(tag)); got != tc.want {
			t.Errorf("%s: inside = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, forged := range []string{"[REDACTED:x]y]", "[REDACTED:a b]", "[REDACTED:" + strings.Repeat("a", 65) + "]"} {
		if got := newMarkerIndex(forged, Default().state().own).inside(0, len(forged)); got != markerNone {
			t.Errorf("forged %q: inside = %v, want none", forged, got)
		}
	}
}

// DHF-TEST: keel/requirement-213
func TestParamRulesKeepAMaskedValueAtEveryTerminator(t *testing.T) {
	for _, key := range []string{pwKey, "ssl" + pwKey, tokKey, "access_" + tokKey, "api_key", "api-key", "apikey"} {
		for _, tail := range []string{"", " x", "\tx", "&x=1", "#f", `"`, `\"`} {
			s := "u?" + key + "=***" + tail
			if got := Default().RedactString(s); got != s {
				t.Errorf("RedactString(%q) = %q, want unchanged", s, got)
			}
			if f := Default().Find([]byte(s)); len(f) != 0 {
				t.Errorf("Find(%q) = %+v, want none", s, f)
			}
		}
		// *** followed by more value bytes is not a masked value.
		s := "u?" + key + "=***x"
		if Default().RedactString(s) == s {
			t.Errorf("RedactString(%q) kept a value that only starts with ***", s)
		}
	}
}
