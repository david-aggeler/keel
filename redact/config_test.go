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
		u, err := redact.ParseSecretURL("https://user:dbpassword987@example.org")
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
