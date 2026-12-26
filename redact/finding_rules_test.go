package redact_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-215, keel/ac-1071
func TestFindingRulesKeepARegisteredValueUnderAGrammarRule(t *testing.T) {
	const v = "push-value-7f3a9c"
	e, err := redact.NewBuilder().AddSecret("push", secret.New(v)).Build()
	if err != nil {
		t.Fatal(err)
	}
	// Credential words are joined at run time so the committed source holds
	// no default match.
	bw, pw, tok := "bea"+"rer ", "pass"+"word=", "to"+"ken"
	for _, tc := range []struct{ input, rule string }{
		{v, "value:push"},
		{bw + v, "bearer"},
		{"Authorization: " + bw + v, "bearer"},
		{pw + v, "password_param"},
		{`{"` + tok + `":"` + v + `"}`, "json_member"},
		{"https://user:" + v + "@h/x", "url_password"},
		{"https://h/x?" + tok + "=" + v, "token_param"},
		{"Coo" + "kie: s=" + v, "cookie"},
	} {
		at := strings.Index(tc.input, v)
		var covering []redact.Finding
		for _, f := range e.Find([]byte(tc.input)) {
			if f.Offset <= at && at+len(v) <= f.Offset+f.Length {
				covering = append(covering, f)
			}
		}
		if len(covering) != 1 {
			t.Fatalf("%q: %d findings cover the value: %+v", tc.input, len(covering), covering)
		}
		f := covering[0]
		if f.Rule != tc.rule || len(f.MatchedRules) == 0 || f.MatchedRules[0] != f.Rule || !slices.Contains(f.MatchedRules, "value:push") {
			t.Errorf("%q: Rule=%s MatchedRules=%v, want Rule %s and value:push in MatchedRules", tc.input, f.Rule, f.MatchedRules, tc.rule)
		}
		seen := map[string]bool{}
		for _, r := range f.MatchedRules {
			if seen[r] {
				t.Errorf("%q: %s twice in %v", tc.input, r, f.MatchedRules)
			}
			seen[r] = true
		}
		var found *redact.SecretFoundError
		if !errors.As(e.Check([]byte(tc.input)), &found) {
			t.Fatalf("%q: Check accepted", tc.input)
		}
		if strings.Contains(found.Error(), "value:") || strings.Contains(found.Error(), v) {
			t.Errorf("%q: error text %q", tc.input, found.Error())
		}
	}
	gh := "gh" + "p_" + strings.Repeat("a1", 18)
	got := redact.Default().Find([]byte("Authorization: " + bw + gh))
	if len(got) != 1 || got[0].Rule != "bearer" || !reflect.DeepEqual(got[0].MatchedRules, []string{"bearer", "github_token"}) {
		t.Errorf("vendor token under a header: %+v", got)
	}
	prose := redact.Default().Find([]byte("the " + bw + tok + " is required"))
	if len(prose) != 1 || !reflect.DeepEqual(prose[0].MatchedRules, []string{"bearer"}) {
		t.Errorf("prose: %+v", prose)
	}
}
