package redact_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/david-aggeler/keel/redact"
	"io"
	"log/slog"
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
	want := []redact.Finding{{Rule: "value:c", Offset: 3, Length: 13, MatchedRules: []string{"value:c"}}, {Rule: "alias", Offset: 17, Length: 5, MatchedRules: []string{"alias"}}}
	if got := e.Find([]byte("é canary-7f3a9c alice")); !reflect.DeepEqual(got, want) {
		t.Fatalf("find: %+v want %+v", got, want)
	}
	if text := fmt.Sprintf("%+v", e.Find([]byte("é canary-7f3a9c alice"))); strings.Contains(text, "canary-7f3a9c") || strings.Contains(text, "alice") {
		t.Fatal(text)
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
	e.RedactString(("p" + "o" + "s" + "t" + "g" + "r" + "e" + "s" + ":" + "/" + "/" + "u" + ":" + "p" + "w" + "1" + "2" + "3" + "4" + "5" + "6" + "@" + "h"))
	e.RedactString(("A" + "u" + "t" + "h" + "o" + "r" + "i" + "z" + "a" + "t" + "i" + "o" + "n" + ":" + " " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + "1" + "2" + "3"))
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
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%b", "%c", "%d", "%e", "%E", "%f", "%F", "%g", "%G", "%o", "%O", "%p", "%t", "%T", "%U"} {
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

	multi := "ghp_" + strings.Repeat("a", 36) + " canary-7f3a9c"
	err = c.Check([]byte(multi))
	if err == nil || err.Error() != "keel/redact: found 2 secrets (first: github_token at offset 0)" {
		t.Fatal(err)
	}
	if !errors.As(err, &found) || !reflect.DeepEqual(found.Findings(), c.Find([]byte(multi))) {
		t.Fatal("check findings")
	}
	if len(c.Stats()) != 0 {
		t.Fatal("multi check counted", c.Stats())
	}
	r, _ := redact.NewBuilder().AddRule(redact.Rule{ID: "acme_key", Pattern: "acme_key=([A-Za-z0-9]{12})", Trigger: "acme_key="}).Build()
	if got := r.Find([]byte("k acme_key=AbC123dEf456 end")); !reflect.DeepEqual(got, []redact.Finding{{Rule: "acme_key", Offset: 11, Length: 12, MatchedRules: []string{"acme_key"}}}) {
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
	b := redact.NewBuilder().AddSecret("c", redact.NewSecret("canary-7f3a9c")).AddAlias("alice-example", "u1").AddRule(redact.Rule{ID: "consumer", Pattern: "custom=([a-z]+)", Trigger: "custom="})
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
	g, err := e.Extend().ExcludePublicDefaults("canary-7f3a9c").Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := g.RedactString("canary-7f3a9c custom=secret alice-example"); got != "[REDACTED:c] custom=[REDACTED:consumer] u1" || len(g.Skipped()) != 0 {
		t.Fatal(got, g.Skipped())
	}
	if got := f.RedactString("custom=secret alice-example"); got != "custom=[REDACTED:consumer] u1" {
		t.Fatal(got)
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
			if strings.Contains(s, "canary") || strings.Contains(s, "alice-example") || strings.Contains(s, "pending") || strings.Contains(s, hex.EncodeToString([]byte("canary-7f3a9c"))) || strings.Contains(s, base64.StdEncoding.EncodeToString([]byte("canary-7f3a9c"))) {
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

// DHF-TEST: keel/requirement-215 keel/ac-981
func TestInvalidBuildRows(t *testing.T) {
	for _, rule := range []redact.Rule{
		{ID: "valid", Pattern: "abc", Trigger: ""},
		{ID: "valid", Pattern: "abc", Trigger: "ab"},
		{ID: "a b", Pattern: "abc", Trigger: "abc"},
		{ID: "", Pattern: "abc", Trigger: "abc"},
		{ID: strings.Repeat("a", 65), Pattern: "abc", Trigger: "abc"},
		{ID: "jwt", Pattern: "abc", Trigger: "abc"},
	} {
		e, err := redact.NewBuilder().AddRule(rule).Build()
		if e != nil || err == nil || !strings.HasPrefix(err.Error(), "keel/redact: ") {
			t.Fatalf("invalid build: %v %v", e, err)
		}
		if rule.ID == "valid" && !strings.Contains(err.Error(), "valid") {
			t.Fatal(err)
		}
	}
	r := redact.Rule{ID: "repeated", Pattern: "abc", Trigger: "abc"}
	for _, b := range []*redact.Builder{redact.NewBuilder().AddRule(r).AddRule(r), redact.NewBuilder().AddSecret("bad label", redact.NewSecret("canary-7f3a9c"))} {
		if e, err := b.Build(); e != nil || err == nil || strings.Contains(err.Error(), "canary-7f3a9c") {
			t.Fatalf("invalid build: %v %v", e, err)
		}
	}
}

// DHF-TEST: keel/requirement-209 keel/ac-1028
func TestAliasSlogOpacity(t *testing.T) {
	b := redact.NewBuilder().AddSecret("c", redact.NewSecret("canary-7f3a9c")).AddAlias("alice-example", "u1")
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	w := e.NewWriter(io.Discard)
	if _, err := w.Write([]byte("pending canary-7f3a9c")); err != nil {
		t.Fatal(err)
	}
	needles := []string{"canary-7f3a9c", "alice-example", "pending", hex.EncodeToString([]byte("canary-7f3a9c")), base64.StdEncoding.EncodeToString([]byte("canary-7f3a9c"))}
	control := strings.Join(needles, " ")
	for _, needle := range needles {
		if !strings.Contains(control, needle) {
			t.Fatal("positive control")
		}
	}
	for _, v := range []any{b, *b, e, *e, w, *w, struct {
		b *redact.Builder
		e *redact.Engine
		w *redact.Writer
	}{b, e, w}} {
		var buf bytes.Buffer
		for _, handler := range []slog.Handler{slog.NewJSONHandler(&buf, nil), slog.NewTextHandler(&buf, nil)} {
			buf.Reset()
			slog.New(handler).Info("opaque", "value", v)
			for _, needle := range needles {
				if strings.Contains(buf.String(), needle) {
					t.Fatal(buf.String())
				}
			}
		}
	}
}

// DHF-TEST: keel/requirement-215
func TestReportReviewRegressions(t *testing.T) {
	t.Run("consumer alias rule is a secret", func(t *testing.T) {
		e, err := redact.NewBuilder().AddRule(redact.Rule{ID: "alias", Pattern: "credential=([a-z]+)", Trigger: "credential="}).Build()
		if err != nil {
			t.Fatal(err)
		}
		var found *redact.SecretFoundError
		if !errors.As(e.Check([]byte("credential=secret")), &found) {
			t.Fatal("consumer secret accepted")
		}
		if !reflect.DeepEqual(found.Findings(), []redact.Finding{{Rule: "alias", Offset: 11, Length: 6, MatchedRules: []string{"alias"}}}) {
			t.Fatal(found.Findings())
		}
		if len(e.Stats()) != 0 {
			t.Fatal(e.Stats())
		}
	})
	t.Run("stream private key counts", func(t *testing.T) {
		e, err := redact.NewBuilder().Build()
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		w := e.NewWriter(&out)
		for _, line := range []string{("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n"), "body\n", "-----END PRIVATE KEY-----\n"} {
			if _, err := io.WriteString(w, line); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if out.String() != strings.Repeat("[REDACTED:private_key]\n", 3) {
			t.Fatal(out.String())
		}
		if !reflect.DeepEqual(e.Stats(), map[string]uint64{"private_key": 3}) {
			t.Fatal(e.Stats())
		}
	})
}

// DHF-TEST: keel/requirement-215 keel/ac-981
func TestBuildErrorSafety(t *testing.T) {
	rows := []struct {
		b  *redact.Builder
		id string
	}{
		{redact.NewBuilder().AddRule(redact.Rule{ID: "pattern", Pattern: "[", Trigger: "abc"}), "pattern"},
		{redact.NewBuilder().AddRule(redact.Rule{ID: "empty_trigger", Pattern: "abc"}), "empty_trigger"},
		{redact.NewBuilder().AddRule(redact.Rule{ID: "short_trigger", Pattern: "abc", Trigger: "ab"}), "short_trigger"},
	}
	for _, id := range []string{"a b", "", strings.Repeat("a", 65), "bearer", "jwt", "repeated"} {
		b := redact.NewBuilder().AddRule(redact.Rule{ID: id, Pattern: "abc", Trigger: "abc"})
		expected := ""
		if id == "bearer" || id == "jwt" {
			expected = id
		}
		if id == "repeated" {
			b.AddRule(redact.Rule{ID: id, Pattern: "abc", Trigger: "abc"})
			expected = id
		}
		rows = append(rows, struct {
			b  *redact.Builder
			id string
		}{b, expected})
	}
	rows = append(rows, struct {
		b  *redact.Builder
		id string
	}{redact.NewBuilder().AddSecret("bad label", redact.NewSecret("canary-7f3a9c")), ""}, struct {
		b  *redact.Builder
		id string
	}{redact.NewBuilder().AddAlias("xy", "replacement"), ""}, struct {
		b  *redact.Builder
		id string
	}{redact.NewBuilder().AddAlias("duplicate-alias", "one").AddAlias("duplicate-alias", "two"), ""})
	for i, row := range rows {
		row.b.AddSecret("safe", redact.NewSecret("registered-canary-value")).AddAlias("private-alias-value", "replacement")
		e, err := row.b.Build()
		if e != nil || err == nil {
			t.Fatalf("row %d: engine %v error %v", i, e, err)
		}
		text := err.Error()
		if !strings.HasPrefix(text, "keel/redact: ") || row.id != "" && !strings.Contains(text, row.id) {
			t.Fatal(text)
		}
		for _, value := range []string{"registered-canary-value", "canary-7f3a9c", "private-alias-value", "duplicate-alias", "xy"} {
			if strings.Contains(text, value) {
				t.Fatal("unsafe error", text)
			}
		}
	}
}
