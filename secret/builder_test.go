package secret_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

const (
	liveKey  = "k-live-abcdef0123456789"
	liveKey2 = "k-live-zyxwvu9876543210"
)

// ghToken has the default-rule shape of a GitHub token; it is joined at run
// time so the committed source holds none.
var ghToken = "gh" + "p_" + strings.Repeat("a", 36)

// DHF-TEST: keel/requirement-230, keel/ac-1108
// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestBuildAssemblesAndMasksDeclaredValues(t *testing.T) {
	k, k2 := secret.New(liveKey), secret.New(liveKey2)
	for i, tc := range []struct {
		base      string
		calls     func(*secret.URLBuilder)
		use, want string
	}{
		{fixtureURL(t, 23, urlParts{host: "api.example.com", path: "/v1/items"}), func(b *secret.URLBuilder) { b.AddQuery("page", "2").AddSecretQuery("api_key", k) },
			"https://api.example.com/v1/items?page=2&api_key=" + liveKey, "https://api.example.com/v1/items?page=2&api_key=***"},
		{fixtureURL(t, 32, urlParts{host: "api.example.com", path: "/v1", query: "version=2"}), func(b *secret.URLBuilder) { b.AddSecretQuery("token", k) },
			"https://api.example.com/v1?version=2&token=" + liveKey, "https://api.example.com/v1?version=2&token=***"},
		{fixtureURL(t, 3, urlParts{host: "api.example.com", path: "/v1", forceQuery: true}), func(b *secret.URLBuilder) { b.AddQuery("q", "a b&c") },
			"https://api.example.com/v1?q=a+b%26c", "https://api.example.com/v1?q=a+b%26c"},
		{fixtureURL(t, 3, urlParts{host: "api.example.com", path: "/v1"}), func(b *secret.URLBuilder) { b.AddSecretQuery("sig", k).AddSecretQuery("sig", k2) },
			"https://api.example.com/v1?sig=" + liveKey + "&sig=" + liveKey2, "https://api.example.com/v1?sig=***&sig=***"},
		{fixtureURL(t, 3, urlParts{host: "api.example.com", path: "/v1"}), func(b *secret.URLBuilder) { b.AddQuery("page", "2").AddSecretQuery("sig", k).WithMaskedQuery() },
			"https://api.example.com/v1?page=2&sig=" + liveKey, "https://api.example.com/v1?[REDACTED]"},
		{fixtureURL(t, 2, urlParts{user: "app:pw-7f3a9c11", host: "api.example.com", path: "/v1"}), func(b *secret.URLBuilder) { b.AddQuery("page", "2") },
			"https://app:pw-7f3a9c11@api.example.com/v1?page=2", "https://app:***@api.example.com/v1?page=2"},
		{fixtureURL(t, 33, urlParts{host: "api.example.com", path: "/v1", query: "q=why?"}), func(b *secret.URLBuilder) { b.AddSecretQuery("sig", k) },
			"https://api.example.com/v1?q=why?&sig=" + liveKey, "https://api.example.com/v1?q=why?&sig=***"},
		{fixtureURL(t, 29, urlParts{host: "api.example.com", path: "/v1", query: "a=1&"}), func(b *secret.URLBuilder) { b.AddQuery("b", "2") },
			"https://api.example.com/v1?a=1&b=2", "https://api.example.com/v1?a=1&b=2"},
		{fixtureURL(t, 34, urlParts{host: "api.example.com", path: "/v1", query: "a=1&&b=2"}), func(b *secret.URLBuilder) { b.AddSecretQuery("sig", k) },
			"https://api.example.com/v1?a=1&&b=2&sig=" + liveKey, "https://api.example.com/v1?a=1&&b=2&sig=***"},
		{fixtureURL(t, 31, urlParts{host: "api.example.com", path: "/v1", query: "Token=plainvalue-01"}), func(b *secret.URLBuilder) { b.AddQuery("page", "2") },
			"https://api.example.com/v1?Token=plainvalue-01&page=2", "https://api.example.com/v1?Token=***&page=2"},
		{fixtureURL(t, 3, urlParts{host: "api.example.com", path: "/v1"}), func(b *secret.URLBuilder) { b.AddQuery("Token", "plainvalue-01").AddSecretQuery("token", k) },
			"https://api.example.com/v1?Token=plainvalue-01&token=" + liveKey, "https://api.example.com/v1?Token=***&token=***"},
	} {
		b := secret.NewURLBuilder(tc.base)
		tc.calls(b)
		u, err := b.Build(redact.Default())
		if err != nil {
			t.Fatalf("row %d: %v", i+1, err)
		}
		if got := useString(t, u); got != tc.use {
			t.Errorf("row %d: Use = %q, want %q", i+1, got, tc.use)
		}
		assertRenders(t, fmt.Sprintf("row %d", i+1), u, tc.want)
		again, err := b.Build(redact.Default())
		if err != nil || useString(t, again) != tc.use || fmt.Sprint(again) != tc.want {
			t.Errorf("row %d: second Build differs: %v", i+1, err)
		}
	}

	// Row 7 equals ParseURL of its bytes with WithSecretQueryKeys("sig"); row 3
	// equals ParseURL alone.
	u7, _ := secret.NewURLBuilder(fixtureURL(t, 33, urlParts{host: "api.example.com", path: "/v1", query: "q=why?"})).AddSecretQuery("sig", k).Build(redact.Default())
	p7, _ := mustParse(t, useString(t, u7)).WithSecretQueryKeys("sig")
	u3, _ := secret.NewURLBuilder(fixtureURL(t, 3, urlParts{host: "api.example.com", path: "/v1", forceQuery: true})).AddQuery("q", "a b&c").Build(redact.Default())
	p3 := mustParse(t, useString(t, u3))
	for _, pair := range [][2]secret.URL{{u7, p7}, {u3, p3}} {
		if useString(t, pair[0]) != useString(t, pair[1]) || fmt.Sprint(pair[0]) != fmt.Sprint(pair[1]) {
			t.Errorf("built %q differs from parsed %q", fmt.Sprint(pair[0]), fmt.Sprint(pair[1]))
		}
	}

	b := secret.NewURLBuilder(fixtureURL(t, 3, urlParts{host: "api.example.com", path: "/v1"}))
	if b.WithMaskedQuery() != b {
		t.Error("WithMaskedQuery returned another pointer")
	}
}

// DHF-TEST: keel/requirement-230, keel/requirement-227, keel/ac-1109
func TestBuildRefusals(t *testing.T) {
	k := secret.New(liveKey)
	def := redact.Default()
	for i, tc := range []struct {
		base  string
		calls func(*secret.URLBuilder)
		c     secret.Checker
		want  string
	}{
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddQuery("page", "2") }, nil, "keel/secret: checker is nil"},
		{"", nil, def, "keel/secret: invalid URL"},
		{"api.example.com/v1", nil, def, "keel/secret: invalid URL"},
		{"https://api.example.com/v1#top", nil, def, "keel/secret: base URL has a fragment"},
		{"https://api.example.com/v1#", nil, def, "keel/secret: base URL has a fragment"},
		{"https://api.example.com/v1?a=%zz", nil, def, "keel/secret: invalid URL"},
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddQuery("", "x") }, def, "keel/secret: empty query key"},
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddSecretQuery("", k) }, def, "keel/secret: empty query key"},
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddQuery("sig", "a").AddSecretQuery("sig", k) }, def, `keel/secret: query parameter "sig" is both plain and secret`},
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddSecretQuery("sig", k).AddQuery("sig", "a") }, def, `keel/secret: query parameter "sig" is both plain and secret`},
		{"https://api.example.com/v1?%73ig=a", func(b *secret.URLBuilder) { b.AddSecretQuery("sig", k) }, def, `keel/secret: query parameter "sig" is both plain and secret`},
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddSecretQuery("api_key", secret.Value{}) }, def, `keel/secret: secret for query parameter "api_key" is not set`},
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddQuery("note", "x[REDACTED]y") }, def, markerErr},
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddSecretQuery("api_key", secret.New("hunter2hunter2***")) }, def, markerErr},
		{"https://app:pw-7f3a9c11@api.example.com/v1", func(b *secret.URLBuilder) { b.AddQuery("", "x") }, nil, "keel/secret: checker is nil"},
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddQuery("a***b", "x") }, def, markerErr},
		{"https://api.example.com/v1?x=[REDACTED]", nil, def, markerErr},
		{"https://api.example.com/v1", func(b *secret.URLBuilder) { b.AddQuery("sig", "a").AddSecretQuery("sig", secret.Value{}) }, def, `keel/secret: query parameter "sig" is both plain and secret`},
	} {
		b := secret.NewURLBuilder(tc.base)
		if b == nil {
			t.Fatalf("row %d: nil builder", i+1)
		}
		if tc.calls != nil {
			tc.calls(b)
		}
		u, err := b.Build(tc.c)
		if err == nil || err.Error() != tc.want || u.IsSet() {
			t.Errorf("row %d: got %v, %v; want %q", i+1, u.IsSet(), err, tc.want)
			continue
		}
		for _, v := range []string{liveKey, "hunter2hunter2", "pw-7f3a9c11"} {
			if strings.Contains(err.Error(), v) {
				t.Errorf("row %d: error holds %q", i+1, v)
			}
		}
		if got, want := errors.Is(err, secret.ErrUnset), strings.HasSuffix(tc.want, "is not set"); got != want {
			t.Errorf("row %d: errors.Is(ErrUnset) = %v", i+1, got)
		}
	}
}

type sentinelChecker struct{ err error }

func (c sentinelChecker) Check([]byte) error { return c.err }

// DHF-TEST: keel/requirement-230, keel/ac-1110
func TestBuildRefusesFlaggedPlainKeysAndValues(t *testing.T) {
	// The engine of the criterion registers the value; the builder on main
	// takes the redact carrier.
	e, err := redact.NewBuilder().AddSecret("api", redact.NewSecret(liveKey)).Build()
	if err != nil {
		t.Fatal(err)
	}
	k := secret.New(liveKey2)
	var nilEngine *redact.Engine
	for i, tc := range []struct {
		calls func(*secret.URLBuilder)
		c     secret.Checker
		want  string // error text; "" = success
		rend  string // rendering on success, when asserted
	}{
		{func(b *secret.URLBuilder) { b.AddQuery("api_key", liveKey) }, e, `keel/secret: query parameter "api_key" holds a secret; use AddSecretQuery`, ""},
		{func(b *secret.URLBuilder) { b.AddQuery("page", "2").AddQuery("note", "x-"+liveKey+"-y") }, e, `keel/secret: query parameter "note" holds a secret; use AddSecretQuery`, ""},
		{func(b *secret.URLBuilder) { b.AddQuery("t", ghToken) }, redact.Default(), `keel/secret: query parameter "t" holds a secret; use AddSecretQuery`, ""},
		{func(b *secret.URLBuilder) { b.AddQuery("page", "2").AddQuery(liveKey, "x") }, e, "keel/secret: query key at position 2 holds a secret", ""},
		{func(b *secret.URLBuilder) { b.AddSecretQuery(ghToken, secret.New(liveKey2)) }, redact.Default(), "keel/secret: query key at position 1 holds a secret", ""},
		{func(b *secret.URLBuilder) { b.AddQuery("api_key", liveKey).WithMaskedQuery() }, e, `keel/secret: query parameter "api_key" holds a secret; use AddSecretQuery`, ""},
		{func(b *secret.URLBuilder) { b.AddSecretQuery("api_key", secret.New(liveKey)) }, e, "", ""},
		{func(b *secret.URLBuilder) { b.AddQuery("password", "plainvalue-01") }, redact.Default(), "", "https://api.example.com/v1?password=***"},
		{func(b *secret.URLBuilder) { b.AddQuery("page", "2") }, nilEngine, "", ""},
		{func(b *secret.URLBuilder) { b.AddQuery("t", ghToken) }, nilEngine, `keel/secret: query parameter "t" holds a secret; use AddSecretQuery`, ""},
		{func(b *secret.URLBuilder) { b.AddQuery("note", liveKey).AddQuery(liveKey, "x") }, e, "keel/secret: query key at position 2 holds a secret", ""},
		{func(b *secret.URLBuilder) { b.AddQuery(ghToken, "a").AddSecretQuery(ghToken, k) }, redact.Default(), "keel/secret: query key at position 1 holds a secret", ""},
		{func(b *secret.URLBuilder) { b.AddSecretQuery(ghToken, secret.Value{}) }, redact.Default(), "keel/secret: query key at position 1 holds a secret", ""},
	} {
		b := secret.NewURLBuilder("https://api.example.com/v1")
		tc.calls(b)
		u, err := b.Build(tc.c)
		if tc.want == "" {
			if err != nil || !u.IsSet() {
				t.Errorf("row %d: %v", i+1, err)
			} else if tc.rend != "" && fmt.Sprint(u) != tc.rend {
				t.Errorf("row %d: renders %q", i+1, fmt.Sprint(u))
			}
			continue
		}
		assertFlagged(t, fmt.Sprintf("row %d", i+1), u, err, tc.want)
	}

	u, err := secret.NewURLBuilder("https://api.example.com/v1?api_key=" + liveKey).Build(e)
	assertFlagged(t, "base pair", u, err, `keel/secret: base query parameter "api_key" holds a secret`)
	p, err := secret.ParseURL("https://api.example.com/v1?api_key=" + liveKey)
	if err == nil {
		p, err = p.WithSecretQueryKeys("api_key")
	}
	if err != nil || fmt.Sprint(p) != "https://api.example.com/v1?api_key=***" {
		t.Errorf("parse and declare: %q, %v", fmt.Sprint(p), err)
	}
	u, err = secret.NewURLBuilder("https://api.example.com/v1?&a=1&&b=2&").AddQuery(liveKey, "x").Build(e)
	assertFlagged(t, "empty pairs", u, err, "keel/secret: query key at position 3 holds a secret")

	plus := "k-live+abcdef0123456789"
	e2, err := redact.NewBuilder().AddSecret("api", redact.NewSecret(plus)).Build()
	if err != nil {
		t.Fatal(err)
	}
	u, err = secret.NewURLBuilder("https://api.example.com/v1?sig=" + plus).Build(e2)
	assertFlagged(t, "raw spelling", u, err, `keel/secret: base query parameter "sig" holds a secret`)

	errSentinel := errors.New("sentinel-text-k-live")
	u, err = secret.NewURLBuilder("https://api.example.com/v1").AddQuery("page", "2").Build(sentinelChecker{errSentinel})
	if u.IsSet() || !errors.Is(err, errSentinel) || strings.Contains(err.Error(), "sentinel-text-k-live") {
		t.Errorf("sentinel: %v", err)
	}

	built, err := secret.NewURLBuilder("https://api.example.com/v1").AddSecretQuery("sig", secret.New(liveKey)).Build(e)
	if err != nil {
		t.Fatal(err)
	}
	line := `Get "` + useString(t, built) + `": dial tcp: lookup api.example.com: no such host`
	if got := e.RedactString(line); !strings.Contains(got, "[REDACTED:api]") || strings.Contains(got, liveKey) {
		t.Errorf("registered engine: %q", got)
	}
	e0, err := redact.NewBuilder().Build()
	if err != nil {
		t.Fatal(err)
	}
	built0, err := secret.NewURLBuilder("https://api.example.com/v1").AddSecretQuery("sig", secret.New(liveKey)).Build(e0)
	if err != nil {
		t.Fatal(err)
	}
	line0 := `Get "` + useString(t, built0) + `": dial tcp: lookup api.example.com: no such host`
	if got := e0.RedactString(line0); got != line0 {
		t.Errorf("Build registered something: %q", got)
	}
}

func assertFlagged(t *testing.T, name string, u secret.URL, err error, want string) {
	t.Helper()
	if u.IsSet() || err == nil || err.Error() != want {
		t.Errorf("%s: got %v, %v; want %q", name, u.IsSet(), err, want)
		return
	}
	var sfe *redact.SecretFoundError
	if !errors.As(err, &sfe) {
		t.Errorf("%s: errors.As does not reach SecretFoundError", name)
	} else if strings.Contains(err.Error(), sfe.Error()) {
		t.Errorf("%s: error holds the checker text", name)
	}
	if strings.Contains(err.Error(), liveKey) || strings.Contains(err.Error(), ghToken) {
		t.Errorf("%s: error holds a value", name)
	}
}

// DHF-TEST: keel/requirement-230, keel/ac-954
func TestURLBuilderRendersNoContent(t *testing.T) {
	b := secret.NewURLBuilder("https://app:"+canary+"@api.example.com/v1").AddQuery("note", canary)
	out, _ := json.Marshal(b)
	for _, s := range []string{fmt.Sprint(b), fmt.Sprintf("%#v", b), string(out), slog.Any("b", b).Value.Resolve().String()} {
		if strings.Contains(s, canary) || strings.Contains(s, "api.example.com") || strings.Contains(s, "note") {
			t.Errorf("builder rendering holds content: %q", s)
		}
	}
	var zero secret.URLBuilder
	if u, err := zero.AddQuery("a", "1").Build(redact.Default()); err == nil || u.IsSet() {
		t.Error("zero builder built a URL")
	}
}
