package redact_test

import (
	"github.com/david-aggeler/keel/redact"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-213, keel/ac-1157, keel/ac-1166
func TestDefaultEmail(t *testing.T) {
	e := redact.Default()
	address := func(local, domain string) string { return strings.Join([]string{local, domain}, "@") }
	before := e.Stats()["email"]
	for _, tc := range [][2]string{
		{"Author: Jane Doe <" + address("jane.doe+ci", "mail.example.org") + ">", "Author: Jane Doe <[REDACTED:email]>"},
		{`{"account":"` + address("a_b", "x-y.co") + `"}`, `{"account":"[REDACTED:email]"}`},
	} {
		if got := e.RedactString(tc[0]); got != tc[1] {
			t.Errorf("got %q want %q", got, tc[1])
		}
	}
	if got := e.Stats()["email"] - before; got != 2 {
		t.Errorf("count %d want 2", got)
	}
	for _, input := range []string{"root@localhost", "npm i pkg@1.2.3", "@types/node", "go get golang.org/x/tools@v0.1.0", "golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64", "pkg@1.2.3-beta.rc1"} {
		if got := e.RedactString(input); got != input {
			t.Errorf("look-alike %q became %q", input, got)
		}
		for _, f := range e.Find([]byte(input)) {
			if f.Rule == "email" {
				t.Error("email finding for look-alike")
			}
		}
	}
	if got := e.RedactString(address("getty", "tty1.service")); got != "[REDACTED:email]" {
		t.Errorf("machine identity: %q", got)
	}
	for _, tc := range [][2]string{
		{"https://user:" + address("pw", "db.example.com") + "/p", "https://user:***@db.example.com/p"},
		{"https://" + address("tok", "git.example") + "/r", "https://***@git.example/r"},
		{"postgres://app:" + address("pw", "db.internal") + ":5432/orders", "postgres://app:***@db.internal:5432/orders"},
	} {
		if got := e.RedactString(tc[0]); got != tc[1] {
			t.Errorf("authority: %q want %q", got, tc[1])
		}
		for _, f := range e.Find([]byte(tc[0])) {
			if f.Rule == "email" {
				t.Error("email finding in authority")
			}
		}
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-1157
func TestDefaultEmailShorterCandidate(t *testing.T) {
	e := redact.Default()
	input := strings.Join([]string{"a", "b.co.next_"}, "@")
	if got := e.RedactString(input); got != "[REDACTED:email].next_" {
		t.Fatalf("got %q want shorter address masked", got)
	}
}
