package secret_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// ghUserToken has the default-rule shape of a GitHub token with letters and
// digits; it is joined at run time so the committed source holds none.
var ghUserToken = "gh" + "p_" + strings.Repeat("a1b2", 9)

// DHF-TEST: keel/requirement-240 keel/ac-1188
func TestBuildUserPasswordKeepsReservedBytes(t *testing.T) {
	b := secret.NewURLBuilder("postgres://db:5432/app")
	if b.WithUserPassword("us:er@x", secret.New("p@ss/w%rd:1")) != b {
		t.Fatal("WithUserPassword did not return the receiver")
	}
	u, err := b.Build(redact.Default())
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(useString(t, u))
	if err != nil {
		t.Fatal(err)
	}
	pw, ok := parsed.User.Password()
	if parsed.User.Username() != "us:er@x" || !ok || pw != "p@ss/w%rd:1" {
		t.Errorf("userinfo = %q, %q, %v", parsed.User.Username(), pw, ok)
	}
	again, err := b.Build(redact.Default())
	if err != nil || useString(t, again) != useString(t, u) {
		t.Errorf("second Build differs: %v", err)
	}
	oracle := mustParse(t, useString(t, u))
	if fmt.Sprint(u) != fmt.Sprint(oracle) {
		t.Errorf("renders %q, ParseURL renders %q", fmt.Sprint(u), fmt.Sprint(oracle))
	}
}

// DHF-TEST: keel/requirement-240 keel/ac-1189
// DHF-TEST: keel/requirement-230, keel/ac-954
func TestBuildUserPasswordRendersMasked(t *testing.T) {
	const pw = "s3cr3t-pw"
	b := secret.NewURLBuilder("postgres://db:5432/app").WithUserPassword("app", secret.New(pw))
	for path, got := range renderings(t, b) {
		if got != "secret.URLBuilder" {
			t.Errorf("builder %s = %q", path, got)
		}
	}
	u, err := b.Build(redact.Default())
	if err != nil {
		t.Fatal(err)
	}
	const want = "postgres://app:***@db:5432/app"
	assertRenders(t, "built", u, want)
	if got := fmt.Sprintf("%+v", u); got != want {
		t.Errorf("%%+v = %q", got)
	}
	js, _ := json.Marshal(u)
	if string(js) != `"`+want+`"` {
		t.Errorf("json = %s", js)
	}
	all := []string{fmt.Sprint(u), fmt.Sprintf("%+v", u), string(js), slog.Any("u", u).Value.Resolve().String()}
	if mt, err := u.MarshalText(); err == nil {
		all = append(all, string(mt))
	}
	for _, s := range all {
		if strings.Contains(s, pw) {
			t.Errorf("rendering holds the password: %q", s)
		}
	}
}

// DHF-TEST: keel/requirement-240 keel/ac-1190
func TestBuildUserPasswordRegistersLikeParseURL(t *testing.T) {
	const pw = "p@ss/w%rd:1-long"
	u, err := secret.NewURLBuilder("postgres://db/app").WithUserPassword("app", secret.New(pw)).Build(redact.Default())
	if err != nil {
		t.Fatal(err)
	}
	engine, err := redact.NewBuilder().AddSecretURL("db", u).Build()
	if err != nil {
		t.Fatal(err)
	}
	reference, err := redact.NewBuilder().AddSecretURL("db", mustParse(t, useString(t, u))).Build()
	if err != nil {
		t.Fatal(err)
	}
	const escaped = "p%40ss%2Fw%25rd%3A1-long"
	for _, spelling := range []string{pw, escaped} {
		in := "login failed for " + spelling
		got := engine.RedactString(in)
		if strings.Contains(got, pw) || strings.Contains(got, escaped) {
			t.Errorf("%q: result holds the password: %q", spelling, got)
		}
		if want := reference.RedactString(in); got != want {
			t.Errorf("%q: got %q, ParseURL engine gives %q", spelling, got, want)
		}
	}
}

// DHF-TEST: keel/requirement-240 keel/ac-1205
func TestBuildUserPasswordEmptyUser(t *testing.T) {
	u, err := secret.NewURLBuilder("redis://cache:6379/0").WithUserPassword("", secret.New("cache-pw-0123")).Build(redact.Default())
	if err != nil {
		t.Fatal(err)
	}
	if got := u.String(); got != "redis://:***@cache:6379/0" {
		t.Errorf("String = %q", got)
	}
	parsed, err := url.Parse(useString(t, u))
	if err != nil {
		t.Fatal(err)
	}
	pw, ok := parsed.User.Password()
	if parsed.User.Username() != "" || !ok || pw != "cache-pw-0123" {
		t.Errorf("userinfo = %q, %q, %v", parsed.User.Username(), pw, ok)
	}
}

// DHF-TEST: keel/requirement-240 keel/ac-1204
func TestBuildWithoutUserPasswordKeepsBaseUserinfo(t *testing.T) {
	u, err := secret.NewURLBuilder("postgres://u:pw123456@db/app").AddQuery("sslmode", "disable").Build(redact.Default())
	if err != nil {
		t.Fatal(err)
	}
	if got := u.String(); got != "postgres://u:***@db/app?sslmode=disable" {
		t.Errorf("String = %q", got)
	}
}

// DHF-TEST: keel/requirement-240 keel/ac-1191 keel/ac-1192 keel/ac-1193 keel/ac-1194 keel/ac-1206
func TestBuildUserPasswordRefusals(t *testing.T) {
	v := secret.New("pw-0123456789")
	for _, tc := range []struct {
		name   string
		b      *secret.URLBuilder
		want   string
		absent []string
	}{
		{"unset zero", secret.NewURLBuilder("postgres://db/app").WithUserPassword("app", secret.Value{}), "keel/secret: secret for URL password is not set", nil},
		{"unset empty", secret.NewURLBuilder("postgres://db/app").WithUserPassword("app", secret.New("")), "keel/secret: secret for URL password is not set", nil},
		{"base userinfo", secret.NewURLBuilder("postgres://old:oldpw@db/app").WithUserPassword("app", v), "keel/secret: base URL already has userinfo", []string{"old", "oldpw", "pw-0123456789"}},
		{"twice", secret.NewURLBuilder("postgres://db/app").WithUserPassword("a", v).WithUserPassword("b", secret.New("pw-other-0123")), "keel/secret: user and password set twice", nil},
		{"token user", secret.NewURLBuilder("https://github.com/org/repo.git").WithUserPassword(ghUserToken, v), "keel/secret: URL user holds a secret", []string{ghUserToken}},
		{"email user", secret.NewURLBuilder("postgres://db/app").WithUserPassword("first.last"+"@corp.io", v), "keel/secret: URL user holds a secret", []string{"first.last", "corp.io"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, err := tc.b.Build(redact.Default())
			if u.IsSet() || err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, %v; want %q", u.IsSet(), err, tc.want)
			}
			for _, s := range tc.absent {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error holds %q", s)
				}
			}
			if got, want := errors.Is(err, secret.ErrUnset), strings.HasSuffix(tc.want, "is not set"); got != want {
				t.Errorf("errors.Is(ErrUnset) = %v", got)
			}
			if tc.want == "keel/secret: URL user holds a secret" {
				var sfe *redact.SecretFoundError
				if !errors.As(err, &sfe) {
					t.Error("errors.As does not reach SecretFoundError")
				} else if strings.Contains(err.Error(), sfe.Error()) {
					t.Error("error holds the checker text")
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-240 keel/ac-1203
func TestBuildUserPasswordCheckOrder(t *testing.T) {
	const pw = "pw-0123456789"
	v := secret.New(pw)
	for i, tc := range []struct {
		b          *secret.URLBuilder
		users      []string
		pw, want   string
		errorsIsUn bool
	}{
		{secret.NewURLBuilder("postgres://db/app").WithUserPassword("u***x", v), []string{"u***x"}, pw, "keel/secret: input contains a redaction marker", false},
		{secret.NewURLBuilder("postgres://db/app").WithUserPassword("app", secret.New("pw[REDACTED]x")), []string{"app"}, "pw[REDACTED]x", "keel/secret: input contains a redaction marker", false},
		{secret.NewURLBuilder("postgres://a:b@db/app").WithUserPassword("app", v).WithUserPassword("b", v), []string{"app", "b"}, pw, "keel/secret: user and password set twice", false},
		{secret.NewURLBuilder("postgres://a:b@db/app").WithUserPassword("app", secret.Value{}), []string{"app"}, "", "keel/secret: base URL already has userinfo", false},
		{secret.NewURLBuilder("postgres://db/app").WithUserPassword(ghUserToken, secret.Value{}), []string{ghUserToken}, "", "keel/secret: URL user holds a secret", false},
		{secret.NewURLBuilder("postgres://db/app").WithUserPassword("app", secret.Value{}).AddSecretQuery("sig", secret.Value{}), []string{"app"}, "", "keel/secret: secret for URL password is not set", true},
	} {
		u, err := tc.b.Build(redact.Default())
		if u.IsSet() || err == nil || err.Error() != tc.want {
			t.Errorf("row %d: got %v, %v; want %q", i+1, u.IsSet(), err, tc.want)
			continue
		}
		if errors.Is(err, secret.ErrUnset) != tc.errorsIsUn {
			t.Errorf("row %d: errors.Is(ErrUnset) = %v", i+1, !tc.errorsIsUn)
		}
		for _, user := range tc.users {
			if strings.Contains(err.Error(), user) {
				t.Errorf("row %d: error holds the user %q", i+1, user)
			}
		}
		for n := 0; n+4 <= len(tc.pw); n++ {
			for m := n + 4; m <= len(tc.pw); m++ {
				if strings.Contains(err.Error(), tc.pw[n:m]) {
					t.Errorf("row %d: error holds password bytes %q", i+1, tc.pw[n:m])
				}
			}
		}
	}
}
