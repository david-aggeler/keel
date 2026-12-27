package redact_test

import (
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-208, keel/ac-1100
func TestAddConfigRefusesCleartextAndURLBuilder(t *testing.T) {
	const canary = "canary-7f3a9c"
	c := secret.New(canary).Cleartext()
	b := secret.NewURLBuilder("https://h.example/p?c=" + canary)
	var nested struct{ DB struct{ P secret.Cleartext } }
	nested.DB.P = c
	for _, tc := range []struct {
		cfg  any
		path string
	}{
		{&struct{ P secret.Cleartext }{c}, "P"},
		{&nested, "DB.P"},
		{&struct{ L []secret.Cleartext }{[]secret.Cleartext{c}}, "L.0"},
		{&struct{ B *secret.URLBuilder }{b}, "B"},
		{&struct{ B secret.URLBuilder }{}, "B"},
	} {
		e, err := redact.NewBuilder().AddConfig(tc.cfg).Build()
		if e != nil || err == nil {
			t.Errorf("%T: engine=%v err=%v, want a nil engine and an error", tc.cfg, e, err)
			continue
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "keel/redact:") || !strings.HasSuffix(msg, " "+tc.path) || strings.Contains(msg, canary) {
			t.Errorf("%T: error %q, want keel/redact: ... naming path %s and no value", tc.cfg, msg, tc.path)
		}
	}
}

// maskedURLs returns the carriers of keel/ac-1101: the default URL u, its
// masked-authority copy m and the masked-query copy d of m.
func maskedURLs(t *testing.T) (u, m, d secret.URL) {
	t.Helper()
	u, err := secret.ParseURL("postgres://app:" + "pw-7f3a9c" + "@" + "db.internal:5432/orders_9c1?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	m, err = u.WithMaskedAuthority("orders-db", secret.New("k-test-0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	return u, m, m.WithMaskedQuery()
}

// assertTagAndKeyPublic checks the last atom of keel/ac-1101 on one engine:
// AddSecretURL registers neither the public tag nor the alias key.
func assertTagAndKeyPublic(t *testing.T, name string, e *redact.Engine) {
	t.Helper()
	const line = "tag=8e28c201 key=k-test-0123456789"
	if got := e.RedactString(line); got != line {
		t.Errorf("%s: tag or key registered: %q", name, got)
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-1101
func TestAddSecretURLMaskedAuthority(t *testing.T) {
	_, m, d := maskedURLs(t)
	e, err := redact.NewBuilder().AddSecretURL("db", m).Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"dial postgres://app:" + "pw-7f3a9c" + "@" + "db.internal:5432/orders_9c1?sslmode=disable failed",
		"password pw-7f3a9c",
		"dial tcp db.internal:5432: connect: connection refused",
		"lookup db.internal: no such host",
	} {
		got := e.RedactString(line)
		if strings.Contains(got, "pw-7f3a9c") || strings.Contains(got, "db.internal:5432/orders_9c1?sslmode=disable") || strings.Contains(got, "db.internal") || !strings.Contains(got, "[REDACTED:db]") {
			t.Errorf("%q -> %q", line, got)
		}
	}
	for _, line := range []string{"query=sslmode=disable", "path=/orders_9c1"} {
		if got := e.RedactString(line); got != line {
			t.Errorf("masked authority: %q -> %q, want unchanged", line, got)
		}
	}
	assertTagAndKeyPublic(t, "m", e)
	short, err := secret.ParseURL("https://db/x")
	if err != nil {
		t.Fatal(err)
	}
	s, err := short.WithMaskedAuthority("short-host", secret.New("k-test-0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := redact.NewBuilder().AddSecretURL("h", s).Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Skipped(); len(got) != 0 {
		t.Errorf("short host candidates gave skip entries: %v", got)
	}
	q, err := redact.NewBuilder().AddSecretURL("db", d).Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := q.RedactString("query=sslmode=disable"); !strings.Contains(got, "[REDACTED:db]") || strings.Contains(got, "sslmode=disable") {
		t.Errorf("masked query not registered: %q", got)
	}
	if got := q.RedactString("path=/orders_9c1"); got != "path=/orders_9c1" {
		t.Errorf("path registered: %q", got)
	}
	assertTagAndKeyPublic(t, "d", q)
}

// DHF-TEST: keel/requirement-209, keel/ac-1101
func TestAddSecretURLDefaultAndDeclared(t *testing.T) {
	u, _, _ := maskedURLs(t)
	e, err := redact.NewBuilder().AddSecretURL("db", u).Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := e.RedactString("query=sslmode=disable"); got != "query=sslmode=disable" {
		t.Errorf("default URL registered its query: %q", got)
	}
	if got := e.RedactString("password pw-7f3a9c"); got != "password [REDACTED:db]" {
		t.Errorf("password: %q", got)
	}
	assertTagAndKeyPublic(t, "u", e)
	s, err := secret.ParseURL("https://api.example.com/v1?page=2&key=k-live-abcdef0123456789&sig=s-zyxwvu98765")
	if err != nil {
		t.Fatal(err)
	}
	sd, err := s.WithSecretQueryKeys("key")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		u        secret.URL
		keyLine  string
		sigLines string
	}{
		{"declared", sd, "echo [REDACTED:api]", "echo s-zyxwvu98765"},
		{"undeclared", s, "echo k-live-abcdef0123456789", "echo s-zyxwvu98765"},
	} {
		e, err := redact.NewBuilder().AddSecretURL("api", tc.u).Build()
		if err != nil {
			t.Fatal(err)
		}
		if got := e.RedactString("echo k-live-abcdef0123456789"); got != tc.keyLine {
			t.Errorf("%s: key line %q, want %q", tc.name, got, tc.keyLine)
		}
		if got := e.RedactString("echo s-zyxwvu98765"); got != tc.sigLines {
			t.Errorf("%s: sig line %q, want %q", tc.name, got, tc.sigLines)
		}
		assertTagAndKeyPublic(t, tc.name, e)
	}
}

// DHF-TEST: keel/requirement-208, keel/requirement-209, keel/ac-1101
func TestAddConfigRegistersUnionOfURLCopies(t *testing.T) {
	u, m, d := maskedURLs(t)
	type forward struct{ U, M, D secret.URL }
	type backward struct{ D, M, U secret.URL }
	// Every copy holds one raw URL, so the union registers under the label
	// of the first field walked.
	for _, tc := range []struct {
		name, label string
		cfg         any
	}{
		{"u,m,d", "U", &forward{u, m, d}},
		{"d,m,u", "D", &backward{d, m, u}},
	} {
		e, err := redact.NewBuilder().AddConfig(tc.cfg).Build()
		if err != nil {
			t.Fatal(err)
		}
		marker := "[REDACTED:" + tc.label + "]"
		for _, row := range []struct{ line, want string }{
			{"password pw-7f3a9c", "password " + marker},
			// The whole raw URL of m is one span: the password and the raw
			// query alone leave the host and the path in the output.
			{"dial postgres://app:" + "pw-7f3a9c" + "@" + "db.internal:5432/orders_9c1?sslmode=disable failed", "dial " + marker + " failed"},
			{"query=sslmode=disable", "query=" + marker},
			{"path=/orders_9c1", "path=/orders_9c1"},
		} {
			if got := e.RedactString(row.line); got != row.want {
				t.Errorf("%s: %q -> %q, want %q", tc.name, row.line, got, row.want)
			}
		}
		assertTagAndKeyPublic(t, tc.name, e)
	}
	s, err := secret.ParseURL("https://api.example.com/v1?page=2&key=k-live-abcdef0123456789&sig=s-zyxwvu98765")
	if err != nil {
		t.Fatal(err)
	}
	sd, err := s.WithSecretQueryKeys("key")
	if err != nil {
		t.Fatal(err)
	}
	cfg := struct{ U, D, SD secret.URL }{u, d, sd}
	e, err := redact.NewBuilder().AddConfig(&cfg).Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := e.RedactString("echo k-live-abcdef0123456789"); got != "echo [REDACTED:SD]" {
		t.Errorf("declared value of a configuration URL: %q", got)
	}
	if got := e.RedactString("echo s-zyxwvu98765"); got != "echo s-zyxwvu98765" {
		t.Errorf("undeclared value registered: %q", got)
	}
	assertTagAndKeyPublic(t, "u,d,sd", e)
}
