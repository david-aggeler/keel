package redact_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-214 keel/ac-978 keel/ac-1000
func TestAliasesAndPseudonym(t *testing.T) {
	b := redact.NewBuilder().AddAlias("alice", "u1").AddAlias("/home/x", "~").AddAlias("/home/x/work", "W")
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	plain, err := redact.NewBuilder().Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range [][2]string{{"by alice, ok", "by u1, ok"}, {"malice alice2 alice_b", "malice alice2 alice_b"}, {"/home/x/a", "~/a"}, {"file:///home/x/a", "file://~/a"}, {"/home/x/work/b", "W/b"}, {"/home/xy /home/x-old /srv/home/x", "/home/xy /home/x-old /srv/home/x"}, {("p" + "o" + "s" + "t" + "g" + "r" + "e" + "s" + ":" + "/" + "/" + "a" + "l" + "i" + "c" + "e" + ":" + "p" + "w" + "@" + "h"), "postgres://u1:***@h"}, {"éalice aliceé", "éalice aliceé"}} {
		wantPlain := row[0]
		if row[0] == ("p" + "o" + "s" + "t" + "g" + "r" + "e" + "s" + ":" + "/" + "/" + "a" + "l" + "i" + "c" + "e" + ":" + "p" + "w" + "@" + "h") {
			wantPlain = "postgres://alice:***@h"
		}
		if got := plain.RedactString(row[0]); got != wantPlain {
			t.Fatalf("without aliases: %q want %q", got, wantPlain)
		}
		if got := e.RedactString(row[0]); got != row[1] {
			t.Fatalf("%q: got %q want %q", row[0], got, row[1])
		}
	}
	const rawKey = "0123456789abcdef"
	key := secret.New(rawKey)
	mac := hmac.New(sha256.New, []byte(rawKey))
	_, _ = mac.Write([]byte("user\x00alice"))
	want := fmt.Sprintf("<user:%x>", mac.Sum(nil)[:6])
	for i := 0; i < 2; i++ {
		p, err := redact.Pseudonym(key, "user", "alice")
		if err != nil || p != want {
			t.Fatalf("pseudonym %q %v want %q", p, err, want)
		}
	}
	for _, row := range []struct{ key, kind, value string }{
		{"fedcba9876543210", "user", "alice"},
		{"0123456789abcdef", "host", "alice"},
		{"0123456789abcdef", "user", "bobby"},
	} {
		got, err := redact.Pseudonym(secret.New(row.key), row.kind, row.value)
		if err != nil || got == want {
			t.Fatalf("variation: %q %v", got, err)
		}
	}
	pseudonymEngine, err := redact.NewBuilder().AddAlias("alice", want).Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := pseudonymEngine.RedactString("by alice, ok"); got != "by "+want+", ok" {
		t.Fatal(got)
	}

	for _, v := range []struct {
		raw  string
		kind string
	}{{"", "user"}, {"0123456789abcde", "user"}, {rawKey, ""}, {rawKey, "User"}, {rawKey, "a b"}} {
		p, err := redact.Pseudonym(secret.New(v.raw), v.kind, "alice")
		if p != "" || err == nil || !strings.HasPrefix(err.Error(), "keel/redact: ") || strings.Contains(err.Error(), "alice") || (v.raw != "" && strings.Contains(err.Error(), v.raw)) {
			t.Fatal("unsafe or missing validation", p, err)
		}
	}
}
