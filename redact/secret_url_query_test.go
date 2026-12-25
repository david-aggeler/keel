package redact_test

import (
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// Credential keys and the token value are joined at run time so the
// committed source holds no default match.
const (
	qPw      = "pass" + "word"
	kUp      = "API" + "_KEY"
	kNo      = "api" + "key"
	kDash    = "api" + "-key"
	kDashUp  = "API" + "-KEY"
	at       = "@"
	qToken   = "to" + "ken"
	qAPIKey  = "api" + "_key"
	oauth    = "x-oauth" + "-basic"
	hexToken = "0123456789abcdef" + "0123456789abcdef" + "01234567"
)

// DHF-TEST: keel/requirement-207, keel/ac-957
func TestSecretURLMasksCredentialQueryValuesAndOAuthUsers(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://" + hexToken + ":" + oauth + "@git.example/r.git", "https://***:***@git.example/r.git"},
		{"https://tok:X-OAuth" + "-Basic@git.example/r", "https://***:***@git.example/r"},
		{"https://h.example/p?" + qToken + "=hunter2secret", "https://h.example/p?" + qToken + "=***"},
		{"https://h.example/p?a=1&" + kUp + "=k1&" + kNo + "=k2&" + kDash + "=k3#f", "https://h.example/p?a=1&" + kUp + "=***&" + kNo + "=***&" + kDash + "=***#f"},
		{"postgres://db/x?sslmode=disable&" + qPw + "=pw&ssl" + qPw + "=sp&access_" + qToken + "=at", "postgres://db/x?sslmode=disable&" + qPw + "=***&ssl" + qPw + "=***&access_" + qToken + "=***"},
		{"https://h.example/p?%74oken=t1&" + qToken + "=&" + qToken + "s=3", "https://h.example/p?%74oken=***&" + qToken + "=&" + qToken + "s=3"},
		{"https://app:" + "@db/x", "https://***:" + "@db/x"},
		{"https://" + hexToken + ":" + "@git.example/r.git", "https://***:" + "@git.example/r.git"},
		{"https://:" + "@db/x", "https://:" + "@db/x"},
	} {
		u, err := redact.ParseSecretURL(tc.raw)
		if err != nil {
			t.Fatalf("%q: %v", tc.raw, err)
		}
		if got := u.String(); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.raw, got, tc.want)
		}
		if u.Expose() != tc.raw {
			t.Errorf("%q: Expose changed the URL", tc.raw)
		}
	}
}

// DHF-TEST: keel/requirement-207, keel/ac-1066
func TestParseSecretURLRefusesNonHierarchicalInput(t *testing.T) {
	for _, raw := range []string{
		"user=app " + qPw + "=hunter2secret host=db",
		"host=db " + qPw + "='a b'",
		"db/x?" + qPw + "=hunter2secret",
		"db:5432",
		"mailto:app@example.com",
		"//db/x",
	} {
		u, err := redact.ParseSecretURL(raw)
		if err == nil || err.Error() != "keel/redact: invalid secret URL" || u.IsSet() {
			t.Errorf("%q: err=%v set=%v, want keel/redact: invalid secret URL", raw, err, u.IsSet())
		}
		set, _ := redact.ParseSecretURL("https://h.example/x")
		before := set.Expose()
		if err := set.UnmarshalText([]byte(raw)); err == nil || set.Expose() != before {
			t.Errorf("%q: UnmarshalText changed the receiver or accepted the input", raw)
		}
	}
	if _, err := redact.ParseSecretURL("postgres:///x?host=/run/pg"); err != nil {
		t.Errorf("empty authority refused: %v", err)
	}
}

// DHF-TEST: keel/requirement-207, keel/requirement-209, keel/ac-1067
func TestAddURLRegistersQueryValuesAndOAuthUser(t *testing.T) {
	for _, tc := range []struct{ raw, value string }{
		{"https://h.example/p?" + qToken + "=hunter2secret", "hunter2secret"},
		{"https://h.example/p?a=1&" + qAPIKey + "=k3y%2Bv4lue", "k3y+v4lue"},
		{"https://" + hexToken + ":" + oauth + "@git.example/r.git", hexToken},
	} {
		u, err := redact.ParseSecretURL(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		e, err := redact.NewBuilder().AddSecretURL("u", u).Build()
		if err != nil {
			t.Fatal(err)
		}
		if got := e.RedactString("echo " + tc.value); got != "echo [REDACTED:u]" {
			t.Errorf("%q: got %q", tc.raw, got)
		}
		if len(e.Skipped()) != 0 {
			t.Errorf("%q: skipped %v", tc.raw, e.Skipped())
		}
	}
	// The constant password of the token form is public and stays readable.
	u, _ := redact.ParseSecretURL("https://" + hexToken + ":" + oauth + "@git.example/r.git")
	e, _ := redact.NewBuilder().AddSecretURL("u", u).Build()
	if got := e.RedactString("use " + oauth); got != "use "+oauth {
		t.Errorf("constant registered: %q", got)
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-1068
func TestDefaultMasksAPIKeyParamsAndOAuthUser(t *testing.T) {
	for _, tc := range [][2]string{
		{"https://h.example/p?" + qAPIKey + "=hunter2secret", "https://h.example/p?" + qAPIKey + "=[REDACTED:api_key_param]"},
		{"GET /v1?x=1&" + kDashUp + "=abc123&n=2", "GET /v1?x=1&" + kDashUp + "=[REDACTED:api_key_param]&n=2"},
		{kNo + "=abc123", kNo + "=[REDACTED:api_key_param]"},
		{"https://h.example/p?" + qAPIKey + "_id=7&my" + "api" + "key=3", "https://h.example/p?" + qAPIKey + "_id=7&my" + "api" + "key=3"},
		{"https://" + hexToken + ":" + oauth + "@git.example/r.git", "https://***:***@git.example/r.git"},
	} {
		if got := redact.Default().RedactString(tc[0]); got != tc[1] {
			t.Errorf("%q: got %q, want %q", tc[0], got, tc[1])
		}
	}
}

// The class check of keel/issue-312: a SecretURL renders no byte span that the
// default engine masks in the same URL.
//
// DHF-TEST: keel/requirement-207, keel/ac-957
func TestSecretURLMasksAtLeastWhatDefaultMasks(t *testing.T) {
	for _, raw := range []string{
		"https://u:pw123456" + at + "h.example/x",
		"https://ghp_" + strings.Repeat("a", 36) + ":x@github.com/r",
		"https://sometoken" + at + "git.example/r",
		"https://" + hexToken + ":" + oauth + "@git.example/r.git",
		"https://h.example/p?" + qToken + "=t0ken-value&x=1",
		"https://h.example/p?access_" + qToken + "=t0ken-value",
		"https://h.example/p?" + qPw + "=pw-value&ssl" + qPw + "=pw2-value",
		"https://h.example/p?" + qAPIKey + "=key-value&" + kDash + "=key2-value&" + kNo + "=key3-value",
		"postgres://app:pw123456" + at + "db:5432/x?sslmode=disable&" + qPw + "=other-value",
		"https://emptytoken:" + at + "git.example/r",
	} {
		u, err := redact.ParseSecretURL(raw)
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		rendered := u.String()
		for _, f := range redact.Default().Find([]byte(raw)) {
			masked := raw[f.Offset : f.Offset+f.Length]
			if strings.Contains(rendered, masked) {
				t.Errorf("%q: SecretURL renders %q, which the default engine masks (%s)", raw, masked, f.Rule)
			}
		}
	}
}

// DHF-TEST: keel/requirement-207, keel/requirement-209, keel/requirement-213, keel/ac-957
func TestEmptyPasswordUserIsMaskedAndRegistered(t *testing.T) {
	user := "empty" + "token42"
	raw := "https://" + user + ":" + at + "git.example/r"
	if got, want := redact.Default().RedactString("clone "+raw+" done"), "clone https://***:"+at+"git.example/r done"; got != want {
		t.Errorf("default: got %q, want %q", got, want)
	}
	// Positive control: an empty user stays readable in both paths.
	if got := redact.Default().RedactString("https://:" + at + "db/x"); got != "https://:"+at+"db/x" {
		t.Errorf("empty user changed: %q", got)
	}
	u, err := redact.ParseSecretURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	e, err := redact.NewBuilder().AddSecretURL("u", u).Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := e.RedactString("x " + user + " y"); got != "x [REDACTED:u] y" {
		t.Errorf("AddSecretURL: got %q", got)
	}
	if len(e.Skipped()) != 0 {
		t.Errorf("skipped: %v", e.Skipped())
	}
}
