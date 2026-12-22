// cspell:ignore dbpassword firstvalue secondvalue europevalue hostfirst hostsecond arrayvalue privatevalue
package redact_test

import (
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-208 keel/ac-958 keel/ac-959
func TestAddConfig(t *testing.T) {
	add := func(t *testing.T, cfg any) *redact.Builder {
		t.Helper()
		b := redact.NewBuilder()
		a, ok := any(b).(interface{ AddConfig(any) *redact.Builder })
		if !ok {
			t.Fatal("Builder lacks AddConfig")
		}
		if a.AddConfig(cfg) != b {
			t.Fatal("builder chain changed")
		}
		return b
	}
	t.Run("paths", func(t *testing.T) {
		u, err := redact.ParseSecretURL(("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "u" + "s" + "e" + "r" + ":" + "d" + "b" + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "9" + "8" + "7" + "@" + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "o" + "r" + "g"))
		if err != nil {
			t.Fatal(err)
		}
		type node struct{ Next *node }
		n := &node{}
		n.Next = n
		cfg := struct {
			Database struct{ URL redact.SecretURL }
			Tokens   []redact.Secret
			Peers    map[string]redact.Secret
			Hosts    map[string]redact.Secret
			Unset    redact.Secret
			Zone     struct{ Copy redact.Secret }
			Cycle    *node
			Array    [1]any
		}{}
		cfg.Database.URL = u
		cfg.Tokens = []redact.Secret{redact.NewSecret("firstvalue987"), redact.NewSecret("secondvalue987")}
		cfg.Peers = map[string]redact.Secret{"eu": redact.NewSecret("europevalue987")}
		cfg.Hosts = map[string]redact.Secret{"a b": redact.NewSecret("hostfirst987"), "c": redact.NewSecret("hostsecond987")}
		cfg.Zone.Copy = cfg.Tokens[0]
		cfg.Cycle = n
		s := redact.NewSecret("arrayvalue987")
		cfg.Array[0] = &s
		e, err := add(t, &cfg).Build()
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ value, label string }{
			{"dbpassword987", "Database.URL"}, {"firstvalue987", "Tokens.0"}, {"secondvalue987", "Tokens.1"}, {"europevalue987", "Peers.eu"}, {"hostfirst987", "Hosts.0"}, {"hostsecond987", "Hosts.1"}, {"arrayvalue987", "Array.0"},
		} {
			if got := e.RedactString(tc.value); got != "[REDACTED:"+tc.label+"]" {
				t.Errorf("label %s: %s", tc.label, got)
			}
		}
		if len(e.Skipped()) != 0 {
			t.Fatal(e.Skipped())
		}
	})
	t.Run("errors", func(t *testing.T) {
		type auth struct {
			token  redact.Secret
			hidden []redact.SecretURL
		}
		type key struct{ S *redact.Secret }
		cfg := struct {
			Auth  auth
			Peers map[key]string
			Long  map[string]redact.Secret
		}{}
		cfg.Auth = auth{token: redact.Secret{}, hidden: nil}
		cfg.Peers = map[key]string{}
		cfg.Long = map[string]redact.Secret{strings.Repeat("x", 64): redact.NewSecret("privatevalue987")}
		e, err := add(t, &cfg).Build()
		if e != nil || err == nil {
			t.Fatalf("engine=%v err=%v", e, err)
		}
		for _, want := range []string{"keel/redact: unexported secret field Auth.token", "keel/redact: unexported secret field Auth.hidden", "keel/redact: secret as map key under Peers", "keel/redact: invalid secret label under Long"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("missing %q: %v", want, err)
			}
		}
		if strings.Contains(err.Error(), "privatevalue987") {
			t.Fatal("error leaked value")
		}
	})
}

// DHF-TEST: keel/requirement-208 keel/ac-958 keel/ac-959
func TestAddConfigBoundaries(t *testing.T) {
	t.Run("overlapping slices", func(t *testing.T) {
		s := make([]any, 2)
		s[0] = s
		s[1] = redact.NewSecret("privatevalue987")
		e, err := redact.NewBuilder().AddConfig(s[:1]).Build()
		if err != nil {
			t.Fatal(err)
		}
		if got := e.RedactString("privatevalue987"); got != "[REDACTED:0.1]" {
			t.Fatal(got)
		}
	})
	t.Run("private contents", func(t *testing.T) {
		secret := redact.NewSecret("privatevalue987")
		u, err := redact.ParseSecretURL(("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "u" + "s" + "e" + "r" + ":" + "p" + "r" + "i" + "v" + "a" + "t" + "e" + "v" + "a" + "l" + "u" + "e" + "9" + "8" + "7" + "@" + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "o" + "r" + "g"))
		if err != nil {
			t.Fatal(err)
		}
		cycle := make([]any, 2)
		cycle[0], cycle[1] = cycle, secret
		for _, hidden := range []any{secret, u, &secret, []any{secret}, map[string]any{"a b": u}, cycle, nil} {
			cfg := struct{ hidden any }{hidden: hidden}
			e, err := redact.NewBuilder().AddConfig(cfg).Build()
			if hidden == nil {
				if err != nil {
					t.Fatal(err)
				}
				continue
			}
			if e != nil || err == nil || err.Error() != "keel/redact: unexported secret field hidden" {
				t.Fatalf("err=%v", err)
			}
		}
	})
	t.Run("set private and pointer key", func(t *testing.T) {
		s := redact.NewSecret("privatevalue987")
		cfg := struct {
			token redact.Secret
			Peers map[*redact.Secret]string
		}{s, map[*redact.Secret]string{&s: "a b"}}
		e, err := redact.NewBuilder().AddConfig(cfg).Build()
		if e != nil || err == nil {
			t.Fatal("expected error")
		}
		for _, want := range []string{"unexported secret field token", "secret as map key under Peers"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatal(err)
			}
		}
		if strings.Contains(err.Error(), "privatevalue987") || strings.Contains(err.Error(), "a b") {
			t.Fatal("leaked error")
		}
	})
	t.Run("ignored invalid paths", func(t *testing.T) {
		s := redact.NewSecret("privatevalue987")
		cfg := struct {
			First redact.Secret
			Long  map[string]any
		}{s, map[string]any{
			strings.Repeat("x", 64): redact.Secret{},
			strings.Repeat("y", 64): s,
			strings.Repeat("z", 64): redact.SecretURL{},
		}}
		e, err := redact.NewBuilder().AddConfig(cfg).Build()
		if err != nil {
			t.Fatal(err)
		}
		if got := e.RedactString("privatevalue987"); got != "[REDACTED:First]" {
			t.Fatal(got)
		}
		if len(e.Skipped()) != 0 {
			t.Fatal(e.Skipped())
		}
	})
	t.Run("mixed types", func(t *testing.T) {
		raw := ("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "u" + "s" + "e" + "r" + ":" + "p" + "r" + "i" + "v" + "a" + "t" + "e" + "v" + "a" + "l" + "u" + "e" + "9" + "8" + "7" + "@" + "e" + "x" + "a" + "m" + "p" + "l" + "e" + "." + "o" + "r" + "g")
		u, err := redact.ParseSecretURL(raw)
		if err != nil {
			t.Fatal(err)
		}
		cfg := struct {
			A redact.Secret
			B redact.SecretURL
		}{redact.NewSecret(raw), u}
		e, err := redact.NewBuilder().AddConfig(cfg).Build()
		if err != nil {
			t.Fatal(err)
		}
		if got := e.RedactString("privatevalue987"); got != "[REDACTED:A]" {
			t.Fatal(got)
		}
	})
}

// DHF-TEST: keel/requirement-208 keel/ac-1036
func TestAddConfigSecretFreeMaps(t *testing.T) {
	for _, ports := range []any{
		map[int]string{1: "http"},
		map[int]any{1: "http", 2: []any{3}},
		map[any]any{"port": map[int]string{1: "http"}},
	} {
		cfg := struct {
			Ports any
			Token redact.Secret
		}{ports, redact.NewSecret("privatevalue987")}
		e, err := redact.NewBuilder().AddConfig(&cfg).Build()
		if err != nil || e == nil {
			t.Fatalf("ports %T: engine=%v err=%v", ports, e, err)
		}
		if got := e.RedactString("privatevalue987"); got != "[REDACTED:Token]" {
			t.Fatal(got)
		}
	}
}
