package redact_test

import (
	"testing"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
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

// DHF-TEST: keel/requirement-209, keel/ac-1067
func TestAddSecretURLRegistersQueryValuesAndOAuthUser(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		declared []string
		value    string
	}{
		{"https://h.example/p?" + qToken + "=hunter2secret", nil, "hunter2secret"},
		{"https://h.example/p?a=1&" + qAPIKey + "=k3y%2Bv4lue", nil, "k3y+v4lue"},
		{"https://h.example/p?a=1&" + qAPIKey + "=k3y%2bv4lue", nil, "k3y+v4lue"},
		// The spelling the URL uses, not the QueryEscape form k3y%2Bv4lue.
		{"https://h.example/p?a=1&" + qAPIKey + "=k3y%2bv4lue", nil, "k3y%2bv4lue"},
		{"https://h.example/p?%74oken=hunter2secret&a+b=sp4ce-value01", []string{"a b"}, "hunter2secret"},
		{"https://h.example/p?%74oken=hunter2secret&a+b=sp4ce-value01", []string{"a b"}, "sp4ce-value01"},
		{"https://" + hexToken + ":" + oauth + "@git.example/r.git", nil, hexToken},
	} {
		u, err := secret.ParseURL(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if tc.declared != nil {
			if u, err = u.WithSecretQueryKeys(tc.declared...); err != nil {
				t.Fatal(err)
			}
		}
		e, err := redact.NewBuilder().AddSecretURL("u", u).Build()
		if err != nil {
			t.Fatal(err)
		}
		if got := e.RedactString("echo " + tc.value); got != "echo [REDACTED:u]" {
			t.Errorf("%q %v: got %q", tc.raw, tc.declared, got)
		}
		if len(e.Skipped()) != 0 {
			t.Errorf("%q: skipped %v", tc.raw, e.Skipped())
		}
	}
	// Token matches the built-in key token without regard to case; sig is
	// neither declared nor built in.
	u, err := secret.ParseURL("https://h.example/p?To" + "ken=hunter2secret&sig=s-zyxwvu98765")
	if err != nil {
		t.Fatal(err)
	}
	e, err := redact.NewBuilder().AddSecretURL("u", u).Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := e.RedactString("echo hunter2secret"); got != "echo [REDACTED:u]" {
		t.Errorf("built-in key in other case: %q", got)
	}
	if got := e.RedactString("echo s-zyxwvu98765"); got != "echo s-zyxwvu98765" {
		t.Errorf("undeclared key registered: %q", got)
	}
	// The constant password of the token form is public and stays readable.
	o, _ := secret.ParseURL("https://" + hexToken + ":" + oauth + "@git.example/r.git")
	e, _ = redact.NewBuilder().AddSecretURL("u", o).Build()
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

// DHF-TEST: keel/requirement-209, keel/requirement-213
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
	u, err := secret.ParseURL(raw)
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

// keel/secret and keel/redact read one query grammar: the fragment ends the
// URL before the query search, so a '?' inside the fragment starts no query
// (keel/ac-1067).
//
// DHF-TEST: keel/requirement-209, keel/ac-1067
func TestAddSecretURLFragmentHoldsNoQuery(t *testing.T) {
	frag, err := secret.ParseURL("https://h.example/p#frag?" + qToken + "=hunter2secret")
	if err != nil {
		t.Fatal(err)
	}
	real, err := secret.ParseURL("https://h.example/p?" + qToken + "=hunter2secret#frag?x=frag-value-0451")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		u    secret.URL
		line string
		want string
	}{
		{"fragment only", frag, "echo hunter2secret", "echo hunter2secret"},
		{"fragment only, masked query", frag.WithMaskedQuery(), "echo " + qToken + "=hunter2secret", "echo " + qToken + "=hunter2secret"},
		{"query then fragment", real, "echo hunter2secret", "echo [REDACTED:u]"},
		{"query then fragment, masked query", real.WithMaskedQuery(), "echo x=frag-value-0451", "echo x=frag-value-0451"},
		{"query then fragment, masked query value", real.WithMaskedQuery(), "echo " + qToken + "=hunter2secret", "echo [REDACTED:u]"},
	} {
		e, err := redact.NewBuilder().AddSecretURL("u", tc.u).Build()
		if err != nil {
			t.Fatal(err)
		}
		if got := e.RedactString(tc.line); got != tc.want {
			t.Errorf("%s: %q -> %q, want %q", tc.name, tc.line, got, tc.want)
		}
	}
}
