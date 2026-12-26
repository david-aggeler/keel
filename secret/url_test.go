package secret_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/internal/redaction"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// renderings returns every display path of a carrier: fmt.Sprint, %#v,
// MarshalText, the decoded JSON string of json.Marshal and the slog value.
func renderings(t *testing.T, v any) map[string]string {
	t.Helper()
	out := map[string]string{
		"Sprint": fmt.Sprint(v),
		"%#v":    fmt.Sprintf("%#v", v),
	}
	if m, ok := v.(interface{ MarshalText() ([]byte, error) }); ok {
		b, err := m.MarshalText()
		if err != nil {
			t.Fatalf("MarshalText: %v", err)
		}
		out["MarshalText"] = string(b)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("json output %s is not a string: %v", b, err)
	}
	out["json"] = s
	out["slog"] = slog.Any("k", v).Value.Resolve().String()
	return out
}

func assertRenders(t *testing.T, name string, v any, want string) {
	t.Helper()
	for path, got := range renderings(t, v) {
		if got != want {
			t.Errorf("%s: %s = %q, want %q", name, path, got, want)
		}
	}
}

func mustParse(t *testing.T, raw string) secret.URL {
	t.Helper()
	u, err := secret.ParseURL(raw)
	if err != nil {
		t.Fatalf("ParseURL(%q): %v", raw, err)
	}
	return u
}

func useString(t *testing.T, c interface {
	Use(func([]byte) error) error
}) string {
	t.Helper()
	var got string
	if err := c.Use(func(b []byte) error { got = string(b); return nil }); err != nil {
		t.Fatalf("Use: %v", err)
	}
	return got
}

// DHF-TEST: keel/requirement-226, keel/ac-957
func TestURLDefaultRenderingMasksCredentialSpansAndBuiltInKeys(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"postgres://app:pw123456@db:5432/x?sslmode=disable", "postgres://app:***@db:5432/x?sslmode=disable"},
		{"https://sometoken@git.example.com/r", "https://***@git.example.com/r"},
		{"https://ghp_x:x-oauth-basic@github.com/r", "https://***:***@github.com/r"},
		{"https://example.com/path", "https://example.com/path"},
		{"https://ghp_x:@github.com/r", "https://***:@github.com/r"},
		{"https://glpat-x:@gitlab.com/r", "https://***:@gitlab.com/r"},
		{"https://app:@db/x", "https://***:@db/x"},
		{"https://0123456789abcdef0123456789abcdef01234567:@git.example/r.git", "https://***:@git.example/r.git"},
		{"https://:@db/x", "https://:@db/x"},
		{"https://0123456789abcdef0123456789abcdef01234567:x-oauth-basic@git.example/r.git", "https://***:***@git.example/r.git"},
		{"https://tok:X-OAuth-Basic@git.example/r", "https://***:***@git.example/r"},
		{"https://h.example/p?token=hunter2secret", "https://h.example/p?token=***"},
		{"https://h.example/p?a=1&API_KEY=k1&apikey=k2&api-key=k3#f", "https://h.example/p?a=1&API_KEY=***&apikey=***&api-key=***#f"},
		{"postgres://db/x?sslmode=disable&password=pw&sslpassword=sp&access_token=at", "postgres://db/x?sslmode=disable&password=***&sslpassword=***&access_token=***"},
		{"https://app:pw123456@h.example/p?token=t1#f", "https://app:***@h.example/p?token=***#f"},
		{"https://h.example/p?%50ASSWORD=pw&Token=t1", "https://h.example/p?%50ASSWORD=***&Token=***"},
		{"https://h.example/p?sig=s1&password=", "https://h.example/p?sig=s1&password="},
		{"https://h.example/p?x=%zz&password=%zz&token=t1", "https://h.example/p?x=%zz&password=***&token=***"},
	} {
		u := mustParse(t, tc.raw)
		for path, got := range map[string]string{
			"Sprint":      fmt.Sprint(u),
			"MarshalText": string(must(u.MarshalText())),
			"slog":        slog.Any("u", u).Value.Resolve().String(),
		} {
			if got != tc.want {
				t.Errorf("%q: %s = %q, want %q", tc.raw, path, got, tc.want)
			}
		}
		if got := useString(t, u); got != tc.raw {
			t.Errorf("%q: Use = %q", tc.raw, got)
		}
		// Class check: no span that the default engine masks stays visible.
		rendered := u.String()
		for _, f := range redact.Default().Find([]byte(tc.raw)) {
			// The same bytes may also stand in a public part of the URL
			// (x=%zz next to password=%zz); only the masked occurrence counts.
			span := tc.raw[f.Offset : f.Offset+f.Length]
			public := strings.Count(tc.raw[:f.Offset]+"\x00"+tc.raw[f.Offset+f.Length:], span)
			if strings.Count(rendered, span) > public {
				t.Errorf("%q: rendering %q keeps %q, which the default engine masks (%s)", tc.raw, rendered, span, f.Rule)
			}
		}
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// DHF-TEST: keel/requirement-226, keel/ac-1054
func TestURLMasksDecodedTokenPrefixUser(t *testing.T) {
	const tok = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJ"
	for _, tc := range []struct{ raw, want string }{
		{"https://%67hp_" + tok + ":@github.com/r", "https://***:@github.com/r"},
		{"https://%67hp_" + tok + ":pw@github.com/r", "https://***:***@github.com/r"},
		{"https://ghp%5F" + tok + ":@github.com/r", "https://***:@github.com/r"},
		{"https://ghp%5f" + tok + ":@github.com/r", "https://***:@github.com/r"},
		{"https://%67%68%70%5F" + tok + ":@github.com/r", "https://***:@github.com/r"},
		{"https://gl%70at-x:@gitlab.com/r", "https://***:@gitlab.com/r"},
		{"https://%47hp_" + tok + ":@github.com/r", "https://***:@github.com/r"},
		{"https://%47hp_" + tok + ":pw@github.com/r", "https://%47hp_" + tok + ":***@github.com/r"},
		{"https://ap%70:@db/x", "https://***:@db/x"},
		{"https://ap%70:pw@db/x", "https://ap%70:***@db/x"},
		{"https://:@github.com/x", "https://:@github.com/x"},
		{"https://ghp_" + tok + ":@github.com/r", "https://***:@github.com/r"},
	} {
		u := mustParse(t, tc.raw)
		if got := fmt.Sprint(u); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.raw, got, tc.want)
		}
		if got := useString(t, u); got != tc.raw {
			t.Errorf("%q: Use = %q", tc.raw, got)
		}
	}
}

// DHF-TEST: keel/requirement-225, keel/ac-1055
func TestParseURLRefusesInvalidPercentInUser(t *testing.T) {
	for _, tc := range []struct{ raw, user string }{
		{"https://%zzhp_x:@github.com/r", "zzhp_x"},
		{"https://ghp_x%:@github.com/r", "ghp_x"},
	} {
		u, err := secret.ParseURL(tc.raw)
		if err == nil || err.Error() != "keel/secret: invalid URL" {
			t.Fatalf("%q: err = %v", tc.raw, err)
		}
		if u.IsSet() || fmt.Sprint(u) != "" {
			t.Errorf("%q: URL is set", tc.raw)
		}
		if strings.Contains(err.Error(), tc.user) {
			t.Errorf("%q: error repeats the user", tc.raw)
		}
	}
}

// DHF-TEST: keel/requirement-225, keel/ac-1066
func TestParseURLRefusesInputWithoutSchemeAndAuthority(t *testing.T) {
	for _, raw := range []string{
		"user=app password=hunter2secret host=db",
		"host=db password='a b'",
		"db/x?password=hunter2secret",
		"db:5432",
		"mailto:app@example.com",
		"//db/x",
	} {
		u, err := secret.ParseURL(raw)
		if err == nil || err.Error() != "keel/secret: invalid URL" || u.IsSet() {
			t.Errorf("%q: got %v, %v", raw, u.IsSet(), err)
		}
		before := mustParse(t, "https://before@h.example/")
		if err := before.UnmarshalText([]byte(raw)); err == nil {
			t.Errorf("%q: UnmarshalText accepted", raw)
		}
		if got := useString(t, before); got != "https://before@h.example/" {
			t.Errorf("%q: receiver changed to %q", raw, got)
		}
	}
	if u := mustParse(t, "postgres:///x?host=/run/pg"); !u.IsSet() {
		t.Error("empty authority refused")
	}
}

// DHF-TEST: keel/requirement-226, keel/ac-1091
func TestWithMaskedAuthorityRendersSchemeTagAliasPathQuery(t *testing.T) {
	k := secret.New("k-test-0123456789")
	for _, tc := range []struct{ raw, alias, declared, want string }{
		{"postgres://app:pw123456@db.internal:5432/orders?sslmode=disable", "orders-db", "", "postgres://[REDACTED:8e28c201][orders-db]/orders?sslmode=disable"},
		{"postgres://app:pw123456@DB.Internal:5432/orders", "orders-db", "", "postgres://[REDACTED:8e28c201][orders-db]/orders"},
		{"postgres://app:pw123456@db.internal/orders", "orders-db", "", "postgres://[REDACTED:05a2ce7b][orders-db]/orders"},
		{"https://hooks.example.com/v1/events?sig=abc123def456#top", "billing-webhook", "sig", "https://[REDACTED:c4c7e221][billing-webhook]/v1/events?sig=***"},
		{"https://hooks.example.com/v1/events?token=abc123def456#top", "billing-webhook", "", "https://[REDACTED:c4c7e221][billing-webhook]/v1/events?token=***"},
		{"https://hooks.example.com/v1/events?sig=abc123def456#top", "billing-webhook", "", "https://[REDACTED:c4c7e221][billing-webhook]/v1/events?sig=abc123def456"},
		{"HTTPS://[::1]:8443/p", "local.v6", "", "https://[REDACTED:182360fb][local.v6]/p"},
		{"postgres:///x?host=/run/pg", "pg_socket", "", "postgres://[REDACTED:836468f4][pg_socket]/x?host=/run/pg"},
		{"https://user:pw@api.example.com", "api", "", "https://[REDACTED:a124a727][api]"},
		{"https://api.example.com?", "api", "", "https://[REDACTED:a124a727][api]"},
		{"https://api.example.com?#top", "api", "", "https://[REDACTED:a124a727][api]"},
		{"https://hooks.example.com/v1/events?#top", "billing-webhook", "", "https://[REDACTED:c4c7e221][billing-webhook]/v1/events"},
		{"https://hooks.example.com?a=b", "billing-webhook", "", "https://[REDACTED:c4c7e221][billing-webhook]?a=b"},
		{"https://hooks.example.com/a%2Fb/c%20d", "billing-webhook", "", "https://[REDACTED:c4c7e221][billing-webhook]/a%2Fb/c%20d"},
	} {
		u := mustParse(t, tc.raw)
		defaultRendering := fmt.Sprint(u)
		if tc.declared != "" {
			var err error
			if u, err = u.WithSecretQueryKeys(tc.declared); err != nil {
				t.Fatalf("%q: WithSecretQueryKeys: %v", tc.raw, err)
			}
			defaultRendering = fmt.Sprint(u)
		}
		m, err := u.WithMaskedAuthority(tc.alias, k)
		if err != nil {
			t.Fatalf("%q: %v", tc.raw, err)
		}
		assertRenders(t, tc.raw, m, tc.want)
		if got := fmt.Sprint(u); got != defaultRendering {
			t.Errorf("%q: receiver rendering changed to %q", tc.raw, got)
		}
		if u.Scheme() != m.Scheme() || u.Host() != m.Host() || useString(t, u) != useString(t, m) || useString(t, m) != tc.raw {
			t.Errorf("%q: Scheme, Host or Use differ between u and m", tc.raw)
		}
	}

	row1 := "postgres://app:pw123456@db.internal:5432/orders?sslmode=disable"
	a, _ := mustParse(t, row1).WithMaskedAuthority("orders-db", k)
	b, _ := mustParse(t, row1).WithMaskedAuthority("orders-db", k)
	if fmt.Sprint(a) != fmt.Sprint(b) {
		t.Error("same key and host gave different renderings")
	}
	if s := fmt.Sprint(a); strings.Contains(s, "k-test-0123456789") || strings.Contains(s, "db.internal") {
		t.Errorf("rendering leaks key or host: %q", s)
	}
	other, _ := mustParse(t, row1).WithMaskedAuthority("orders-db", secret.New("k-test-other-0123"))
	if got, want := fmt.Sprint(other), "postgres://[REDACTED:2467b61c][orders-db]/orders?sslmode=disable"; got != want {
		t.Errorf("other key: %q, want %q", got, want)
	}
	again, err := a.WithMaskedAuthority("orders-ro", k)
	if err != nil || fmt.Sprint(again) != "postgres://[REDACTED:8e28c201][orders-ro]/orders?sslmode=disable" {
		t.Errorf("second call: %q, %v", fmt.Sprint(again), err)
	}
	d, _ := mustParse(t, "https://hooks.example.com/v1/events?sig=abc123def456#top").WithSecretQueryKeys("sig")
	dm, _ := d.WithMaskedAuthority("billing-webhook", k)
	dm2, err := dm.WithMaskedAuthority("billing-ro", k)
	if err != nil || fmt.Sprint(dm2) != "https://[REDACTED:c4c7e221][billing-ro]/v1/events?sig=***" {
		t.Errorf("declared key lost: %q, %v", fmt.Sprint(dm2), err)
	}
	for _, alias := range []string{"", "orders db", "a/b", "[REDACTED]", strings.Repeat("a", 65)} {
		m, err := a.WithMaskedAuthority(alias, k)
		if err == nil || err.Error() != "keel/secret: invalid URL alias" || m.IsSet() {
			t.Errorf("alias %q: %v", alias, err)
		}
	}
	if m, err := mustParse(t, row1).WithMaskedAuthority("orders-db", secret.New("k-test-01234567")); err == nil || err.Error() != "keel/secret: masking key is shorter than 16 bytes" || m.IsSet() {
		t.Errorf("short key: %v", err)
	}
	if _, err := mustParse(t, row1).WithMaskedAuthority("orders db", secret.Value{}); !errors.Is(err, secret.ErrUnset) {
		t.Errorf("unset key before alias: %v", err)
	}
	if m, err := (secret.URL{}).WithMaskedAuthority("orders-db", k); !errors.Is(err, secret.ErrUnset) || m.IsSet() {
		t.Errorf("unset receiver: %v", err)
	}
	if m, err := mustParse(t, row1).WithMaskedAuthority("orders-db", secret.Value{}); !errors.Is(err, secret.ErrUnset) || m.IsSet() {
		t.Errorf("unset key: %v", err)
	}
}

// The tag is computed once: a masked URL renders the same after the caller's
// key copy is cleared.
//
// DHF-TEST: keel/requirement-226
func TestWithMaskedAuthorityKeepsTagNotKey(t *testing.T) {
	keyBytes := []byte("k-test-0123456789")
	k := secret.New(string(keyBytes))
	m, err := mustParse(t, "postgres://app:pw123456@db.internal:5432/orders").WithMaskedAuthority("orders-db", k)
	if err != nil {
		t.Fatal(err)
	}
	clear(keyBytes)
	k = secret.Value{}
	if got := fmt.Sprint(m); got != "postgres://[REDACTED:8e28c201][orders-db]/orders" {
		t.Errorf("got %q", got)
	}
	_ = k
}

// DHF-TEST: keel/requirement-230, keel/ac-1111
func TestWithSecretQueryKeys(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		keys    []string
		want    string // rendering, or the error text when unset
		isError bool
	}{
		{"https://h.example/p?%73ig=s1-abcdef01&sig=s2-abcdef02&Sig=pub", []string{"sig"}, "https://h.example/p?%73ig=***&sig=***&Sig=pub", false},
		{"https://h.example/p?%74oken=t1-abcdef01&Token=t2-abcdef02", []string{"token"}, "https://h.example/p?%74oken=***&Token=***", false},
		{"postgres://db/x?sslmode=disable&password=pw-7f3a9c11", []string{"password"}, "postgres://db/x?sslmode=disable&password=***", false},
		{"https://h.example/p?a=1&sig=s-abcdef0123#frag", []string{"sig"}, "https://h.example/p?a=1&sig=***#frag", false},
		{"https://h.example/p?sig=s-abcdef0123", []string{"sig", "sig"}, "https://h.example/p?sig=***", false},
		{"https://h.example/p?a=1", []string{"sig"}, `keel/secret: URL has no query parameter "sig"`, true},
		{"https://h.example/p?sig=", []string{"sig"}, `keel/secret: secret for query parameter "sig" is not set`, true},
		{"https://h.example/p?sig", []string{"sig"}, `keel/secret: secret for query parameter "sig" is not set`, true},
		{"https://h.example/p?sig=s-abcdef0123", nil, "keel/secret: no query key given", true},
		{"https://h.example/p?sig=s-abcdef0123", []string{""}, "keel/secret: empty query key", true},
		{"https://h.example/p?sig=%zz", []string{"sig"}, "keel/secret: invalid URL", true},
		{"https://h.example/p?sig=s-abcdef0123&password=", []string{"sig"}, "https://h.example/p?sig=***&password=", false},
		{"https://h.example/p?password=", []string{"password"}, `keel/secret: secret for query parameter "password" is not set`, true},
		{"https://h.example/p?Token=t2-abcdef02", []string{"token"}, `keel/secret: URL has no query parameter "token"`, true},
	} {
		u := mustParse(t, tc.raw)
		got, err := u.WithSecretQueryKeys(tc.keys...)
		if tc.isError {
			if err == nil || err.Error() != tc.want || got.IsSet() {
				t.Errorf("%q %q: got %v, %v; want error %q", tc.raw, tc.keys, got.IsSet(), err, tc.want)
			}
			if strings.Contains(tc.want, "is not set") && !errors.Is(err, secret.ErrUnset) {
				t.Errorf("%q: error does not wrap ErrUnset", tc.raw)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", tc.raw, err)
		}
		assertRenders(t, tc.raw, got, tc.want)
		if useString(t, got) != tc.raw {
			t.Errorf("%q: Use changed", tc.raw)
		}
	}
	if u, err := (secret.URL{}).WithSecretQueryKeys("sig"); !errors.Is(err, secret.ErrUnset) || u.IsSet() {
		t.Errorf("unset receiver: %v", err)
	}
	two, err := mustParse(t, "https://h.example/p?a=a-abcdef0123&sig=s-abcdef0123").WithSecretQueryKeys("a")
	if err == nil {
		two, err = two.WithSecretQueryKeys("sig")
	}
	if err != nil || fmt.Sprint(two) != "https://h.example/p?a=***&sig=***" {
		t.Errorf("second call: %q, %v", fmt.Sprint(two), err)
	}

	k := secret.New("k-test-0123456789")
	u := mustParse(t, "https://app:pw@hooks.example.com/v1/events?sig=s-abcdef0123&page=2")
	m1, _ := u.WithSecretQueryKeys("sig")
	m1, _ = m1.WithMaskedAuthority("billing-webhook", k)
	m2, _ := u.WithMaskedAuthority("billing-webhook", k)
	m2, _ = m2.WithSecretQueryKeys("sig")
	for _, m := range []secret.URL{m1, m2} {
		if got := fmt.Sprint(m); got != "https://[REDACTED:c4c7e221][billing-webhook]/v1/events?sig=***&page=2" {
			t.Errorf("order: %q", got)
		}
	}
	mq, err := u.WithMaskedQuery().WithSecretQueryKeys("sig")
	if err != nil || fmt.Sprint(mq) != "https://app:***@hooks.example.com/v1/events?[REDACTED]" {
		t.Errorf("masked query: %q, %v", fmt.Sprint(mq), err)
	}

	var cfg struct{ Endpoint secret.URL }
	if err := json.Unmarshal([]byte(`{"endpoint":"https://h.example/p?sig=s-abcdef0123"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoint, err = cfg.Endpoint.WithSecretQueryKeys("sig"); err != nil || fmt.Sprint(cfg.Endpoint) != "https://h.example/p?sig=***" {
		t.Errorf("decoded config: %q, %v", fmt.Sprint(cfg.Endpoint), err)
	}
}

// DHF-TEST: keel/requirement-226, keel/ac-1112
func TestWithMaskedQuery(t *testing.T) {
	k := secret.New("k-test-0123456789")
	for _, tc := range []struct{ raw, alias, wantM, wantA string }{
		{"https://hooks.example.com/v1/events?token=abc123def456#top", "billing-webhook", "https://hooks.example.com/v1/events?[REDACTED]#top", "https://[REDACTED:c4c7e221][billing-webhook]/v1/events?[REDACTED]"},
		{"postgres://app:pw123456@db.internal:5432/orders?sslmode=disable", "orders-db", "postgres://app:***@db.internal:5432/orders?[REDACTED]", "postgres://[REDACTED:8e28c201][orders-db]/orders?[REDACTED]"},
		{"https://api.example.com/v1", "api", "https://api.example.com/v1", "https://[REDACTED:a124a727][api]/v1"},
		{"https://api.example.com?", "api", "https://api.example.com?", "https://[REDACTED:a124a727][api]"},
	} {
		u := mustParse(t, tc.raw)
		before := fmt.Sprint(u)
		m := u.WithMaskedQuery()
		a, err := m.WithMaskedAuthority(tc.alias, k)
		if err != nil {
			t.Fatal(err)
		}
		assertRenders(t, tc.raw+" m", m, tc.wantM)
		assertRenders(t, tc.raw+" a", a, tc.wantA)
		if fmt.Sprint(u) != before {
			t.Errorf("%q: receiver changed", tc.raw)
		}
		if useString(t, u) != tc.raw || useString(t, m) != tc.raw || useString(t, a) != tc.raw {
			t.Errorf("%q: Use differs", tc.raw)
		}
	}
	row1 := "https://hooks.example.com/v1/events?token=abc123def456#top"
	am, _ := mustParse(t, row1).WithMaskedAuthority("billing-webhook", k)
	if got := fmt.Sprint(am.WithMaskedQuery()); got != "https://[REDACTED:c4c7e221][billing-webhook]/v1/events?[REDACTED]" {
		t.Errorf("order: %q", got)
	}
	m := mustParse(t, row1).WithMaskedQuery()
	if fmt.Sprint(m.WithMaskedQuery()) != fmt.Sprint(m) {
		t.Error("second WithMaskedQuery changed the rendering")
	}
	if z := (secret.URL{}).WithMaskedQuery(); z.IsSet() || fmt.Sprint(z) != "" {
		t.Error("unset receiver gave a set URL")
	}
	a, _ := m.WithMaskedAuthority("billing-webhook", k)
	for _, s := range []string{fmt.Sprint(m), fmt.Sprint(a)} {
		if got := redact.Default().RedactString(s); got != s {
			t.Errorf("default engine changed %q to %q", s, got)
		}
		if f := redact.Default().Find([]byte(s)); len(f) != 0 {
			t.Errorf("default engine finds %v in %q", f, s)
		}
	}
}

// DHF-TEST: keel/requirement-225
func TestURLSchemeAndHost(t *testing.T) {
	u := mustParse(t, "HTTPS://user:pw@h.example:8443/p?q=1#f")
	if u.Scheme() != "https" || u.Host() != "h.example:8443" {
		t.Errorf("Scheme %q, Host %q", u.Scheme(), u.Host())
	}
	var z secret.URL
	if z.Scheme() != "" || z.Host() != "" || !z.IsZero() || z.IsSet() {
		t.Error("unset URL reports a value")
	}
}

// keel/secret installs the URL properties accessor of internal/redaction at
// init, so keel/redact can read declared keys and properties.
//
// DHF-TEST: keel/requirement-226
func TestURLPropertiesAccessorIsInstalled(t *testing.T) {
	u := mustParse(t, "https://h.example/p?sig=s-abcdef0123")
	d, _ := u.WithSecretQueryKeys("sig")
	m, _ := d.WithMaskedQuery().WithMaskedAuthority("api", secret.New("k-test-0123456789"))
	for name, tc := range map[string]struct {
		v    any
		want redaction.URLProperties
		ok   bool
	}{
		"plain":   {u, redaction.URLProperties{}, true},
		"pointer": {&d, redaction.URLProperties{DeclaredQueryKeys: []string{"sig"}}, true},
		"all":     {m, redaction.URLProperties{DeclaredQueryKeys: []string{"sig"}, MaskedQuery: true, MaskedAuthority: true}, true},
		"unset":   {secret.URL{}, redaction.URLProperties{}, true},
		"nil":     {(*secret.URL)(nil), redaction.URLProperties{}, false},
		"other":   {secret.New("x"), redaction.URLProperties{}, false},
	} {
		got, ok := redaction.URLPropertiesOf(tc.v)
		if ok != tc.ok || !slices.Equal(got.DeclaredQueryKeys, tc.want.DeclaredQueryKeys) || got.MaskedQuery != tc.want.MaskedQuery || got.MaskedAuthority != tc.want.MaskedAuthority {
			t.Errorf("%s: got %+v, %v; want %+v, %v", name, got, ok, tc.want, tc.ok)
		}
	}
}
