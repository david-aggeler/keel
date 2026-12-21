package redact_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/david-aggeler/keel/redact"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// DHF-TEST: keel/requirement-215 keel/ac-979 keel/ac-980 keel/ac-981 keel/ac-1001 keel/ac-1032
func TestReports(t *testing.T) {
	e, err := redact.NewBuilder().AddSecret("c", redact.NewSecret("canary-7f3a9c")).AddAlias("alice", "u1").Build()
	if err != nil {
		t.Fatal(err)
	}
	want := []redact.Finding{{Rule: "value:c", Offset: 3, Length: 13}, {Rule: "alias", Offset: 17, Length: 5}}
	if got := e.Find([]byte("é canary-7f3a9c alice")); !reflect.DeepEqual(got, want) {
		t.Fatalf("find: %+v want %+v", got, want)
	}
	if e.Find([]byte("clean")) != nil || len(e.Stats()) != 0 {
		t.Fatal("clean or counters")
	}
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); e.RedactString("canary-7f3a9c canary-7f3a9c alice") }()
	}
	wg.Wait()
	w := e.NewWriter(io.Discard)
	if _, err := w.Write([]byte(strings.Repeat("x", 65537))); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got := e.Stats(); !reflect.DeepEqual(got, map[string]uint64{"value:c": 20, "alias": 10, "overlong": 1}) {
		t.Fatalf("stats %v", got)
	}
	stats := e.Stats()
	stats["alias"] = 999
	if e.Stats()["alias"] != 10 {
		t.Fatal("stats not copied")
	}
	e.RedactString("postgres://u:pw123456@h")
	e.RedactString("Authorization: Bearer abc123")
	if e.Stats()["url_password"] != 1 || e.Stats()["bearer"] != 1 {
		t.Fatal("default counts", e.Stats())
	}
	c, _ := redact.NewBuilder().AddSecret("internal_db", redact.NewSecret("canary-7f3a9c")).AddAlias("alice", "u1").Build()
	for _, s := range []string{"all fine", "by alice"} {
		if c.Check([]byte(s)) != nil {
			t.Fatal("nonsecret refused")
		}
	}
	err = c.Check([]byte("x canary-7f3a9c"))
	var found *redact.SecretFoundError
	if !errors.As(err, &found) {
		t.Fatalf("error type %T", err)
	}
	text := "keel/redact: found 1 secret (registered_value at offset 2)"
	if err.Error() != text {
		t.Fatal(err)
	}
	data, _ := json.Marshal(err)
	var decoded string
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != text {
		t.Fatal(string(data))
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		s := fmt.Sprintf(verb, err)
		if strings.Contains(s, "internal_db") || strings.Contains(s, "canary") {
			t.Fatal(s)
		}
	}
	findings := found.Findings()
	findings[0].Rule = "changed"
	if found.Findings()[0].Rule != "value:internal_db" {
		t.Fatal("findings not copied")
	}
	if len(c.Stats()) != 0 {
		t.Fatal("check counted")
	}
	r, _ := redact.NewBuilder().AddRule(redact.Rule{ID: "acme_key", Pattern: "acme_key=([A-Za-z0-9]{12})", Trigger: "acme_key="}).Build()
	if got := r.Find([]byte("k acme_key=AbC123dEf456 end")); !reflect.DeepEqual(got, []redact.Finding{{Rule: "acme_key", Offset: 11, Length: 12}}) {
		t.Fatal(got)
	}
	for _, b := range []*redact.Builder{redact.NewBuilder().AddAlias("ab", "x"), redact.NewBuilder().AddAlias("alice", "x").AddAlias("alice", "y"), redact.NewBuilder().AddRule(redact.Rule{ID: "bearer", Trigger: "abc", Pattern: "abc"}), redact.NewBuilder().AddRule(redact.Rule{ID: "valid", Trigger: "abc", Pattern: "[private-value"})} {
		engine, err := b.Build()
		if engine != nil || err == nil || !strings.HasPrefix(err.Error(), "keel/redact: ") || strings.Contains(err.Error(), "private-value") || strings.Contains(err.Error(), "alice") {
			t.Fatal("unsafe validation", err)
		}
	}
}

// DHF-TEST: keel/requirement-209 keel/ac-988 keel/ac-1028
func TestAliasExtensionAndOpacity(t *testing.T) {
	b := redact.NewBuilder().AddSecret("c", redact.NewSecret("canary-7f3a9c")).AddAlias("alice-example", "u1")
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	f, err := e.Extend().AddSecret("d", redact.NewSecret("second-1b2c3d")).AddAlias("bobby", "u2").Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := e.RedactString("canary-7f3a9c second-1b2c3d alice-example bobby"); got != "[REDACTED:c] second-1b2c3d u1 bobby" {
		t.Fatal(got)
	}
	if got := f.RedactString("canary-7f3a9c second-1b2c3d alice-example bobby"); got != "[REDACTED:c] [REDACTED:d] u1 u2" {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(e.Stats(), f.Stats()) || e.Stats()["value:c"] != 2 || e.Stats()["value:d"] != 1 {
		t.Fatal(e.Stats(), f.Stats())
	}
	w := e.NewWriter(io.Discard)
	if _, err := w.Write([]byte("pending canary-7f3a9c")); err != nil {
		t.Fatal(err)
	}
	for _, v := range []any{b, *b, e, *e, w, *w, struct {
		b *redact.Builder
		e *redact.Engine
		w *redact.Writer
	}{b, e, w}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			s := fmt.Sprintf(verb, v)
			if strings.Contains(s, "canary") || strings.Contains(s, "alice-example") || strings.Contains(s, "pending") {
				t.Fatal(s)
			}
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "canary") || strings.Contains(string(data), "alice-example") {
			t.Fatal(string(data))
		}
	}
}
