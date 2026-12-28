package secret_test

import (
	"strings"
	"testing"

	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-241, keel/ac-1195, keel/ac-1196, keel/ac-1197, keel/ac-1198, keel/ac-1207, keel/ac-1208
func TestURLAddress(t *testing.T) {
	address := func(u secret.URL) (string, error) {
		t.Helper()
		accessor, ok := any(u).(interface{ Address() (string, error) })
		if !ok {
			t.Fatal("URL.Address is absent")
		}
		return accessor.Address()
	}
	token := strings.Join([]string{"sample", "credential"}, "-")
	for _, tc := range []struct {
		raw, want string
		masked    bool
	}{
		{"https://x-access-token:" + token + "@github.com:443/org/repo.git?ref=a%2Fb", "https://github.com:443/org/repo.git?ref=a%2Fb", false},
		{"https://github.com/org/repo.git", "https://github.com/org/repo.git", false},
		{"https://u:" + token + "@h/p?q=1#frag", "https://h/p?q=1#frag", false},
		{"https://u:" + token + "@h/p?", "https://h/p?", false},
		{"HTTPS://u:" + token + "@h/p", "HTTPS://h/p", false},
		{"https://" + token + "@github.com/o/r.git", "https://github.com/o/r.git", false},
		{"https://@h/p", "https://h/p", false},
		{"https://us%40er:p@ss-1234@h/p", "https://h/p", false},
		{"https://u:" + token + "@h/p?token=", "https://h/p?token=", false},
		{"https://u:" + token + "@h/p", "https://h/p", true},
		{"https://u:" + token + "@h/p?", "https://h/p?", true},
		{"https://h/p?token", "https://h/p?token", false},
		{"https://h/p@x?q=@y#@z", "https://h/p@x?q=@y#@z", false},
	} {
		u := mustParse(t, tc.raw)
		if tc.masked {
			u = u.WithMaskedQuery()
		}
		got, err := address(u)
		if err != nil || got != tc.want {
			t.Errorf("Address = %q, %v; want %q", got, err, tc.want)
		}
		rendered := u.String()
		start := strings.Index(rendered, "://") + 3
		end := len(rendered)
		if i := strings.IndexAny(rendered[start:], "/?#"); i >= 0 {
			end = start + i
		}
		if i := strings.LastIndexByte(rendered[start:end], '@'); i >= 0 {
			rendered = rendered[:start] + rendered[start+i+1:]
		}
		if got != rendered {
			t.Errorf("Address differs from rendering without userinfo")
		}
	}
	for _, tc := range []struct {
		name, raw, want            string
		declared, query, authority bool
	}{
		{name: "unset", want: secret.ErrUnset.Error()},
		{name: "declared", raw: "https://h/p?sig=" + token, declared: true, want: "keel/secret: URL query holds a secret"},
		{name: "builtin", raw: "https://h/p?token=" + token, want: "keel/secret: URL query holds a secret"},
		{name: "encoded builtin", raw: "https://h/p?%74oken=" + token, want: "keel/secret: URL query holds a secret"},
		{name: "query", raw: "https://h/p?q=1", query: true, want: "keel/secret: URL query is masked"},
		{name: "authority", raw: "https://h/p", authority: true, want: "keel/secret: URL authority is masked"},
		{name: "query first", raw: "https://u:" + token + "@h/p?sig=" + token, declared: true, query: true, want: "keel/secret: URL query is masked"},
		{name: "authority first", raw: "https://u:" + token + "@h/p?sig=" + token, declared: true, query: true, authority: true, want: "keel/secret: URL authority is masked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := mustParse(t, tc.raw)
			var err error
			if tc.declared {
				u, err = u.WithSecretQueryKeys("sig")
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.query {
				u = u.WithMaskedQuery()
			}
			if tc.authority {
				u, err = u.WithMaskedAuthority("a", secret.New(strings.Repeat("k", 16)))
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := address(u)
			if got != "" || err == nil || err.Error() != tc.want {
				t.Fatalf("Address = %q, %v; want empty and %s", got, err, tc.want)
			}
			if tc.name == "unset" && err != secret.ErrUnset {
				t.Fatal("unset error identity lost")
			}
		})
	}
}
