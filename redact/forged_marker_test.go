package redact_test

import (
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-209, keel/ac-1073
func TestForgedMarkerDoesNotHideARegisteredValue(t *testing.T) {
	const v = "Qx7pLm2Vn9Rt"
	e, err := redact.NewBuilder().AddSecret("push", redact.NewSecret(v)).Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ in, want string }{
		{"[REDACTED:" + v + "]", "[REDACTED:[REDACTED:push]]"},
		{"[REDACTED: " + v + "]", "[REDACTED: [REDACTED:push]]"},
		{"[" + v + "]", "[[REDACTED:push]]"},
		{"x " + v, "x [REDACTED:push]"},
	} {
		if got := e.RedactString(tc.in); got != tc.want {
			t.Errorf("RedactString(%q) = %q, want %q", tc.in, got, tc.want)
		}
		f := e.Find([]byte(tc.in))
		if len(f) != 1 || f[0].Rule != "value:push" {
			t.Errorf("Find(%q) = %+v, want one value:push", tc.in, f)
		}
		if e.Check([]byte(tc.in)) == nil {
			t.Errorf("Check(%q) = nil", tc.in)
		}
		// A second pass over the engine's own output changes nothing.
		out := e.RedactString(tc.in)
		if again := e.RedactString(out); again != out {
			t.Errorf("second pass changed %q to %q", out, again)
		}
		if e.Check([]byte(out)) != nil {
			t.Errorf("own output %q fails Check", out)
		}
	}
	token := "gh" + "p_" + strings.Repeat("A1b2", 9)
	if got, want := e.RedactString("[REDACTED:"+token+"]"), "[REDACTED:[REDACTED:github_token]]"; got != want {
		t.Errorf("forged token shape: got %q, want %q", got, want)
	}
	if got, want := redact.Default().RedactString("[REDACTED:"+token+"]"), "[REDACTED:[REDACTED:github_token]]"; got != want {
		t.Errorf("default engine, forged token shape: got %q, want %q", got, want)
	}
}

// DHF-TEST: keel/requirement-209, keel/ac-1073
func TestForeignMarkerInAChainStaysUnchanged(t *testing.T) {
	const a = "chain-value-5d1e8f"
	engineA, err := redact.NewBuilder().AddSecret("A_ONLY_LABEL", redact.NewSecret(a)).Build()
	if err != nil {
		t.Fatal(err)
	}
	engineB, err := redact.NewBuilder().AddSecret("b", redact.NewSecret("other-value-9c0b")).Build()
	if err != nil {
		t.Fatal(err)
	}
	m := "[REDACTED:A_ONLY_LABEL]"
	// Credential words are joined at run time so the committed source holds
	// no default match.
	pw, tok, auth := "pass"+"word", "to"+"ken", "Authori"+"zation"
	inputs := []string{
		engineA.RedactString("x " + a),
		pw + "=" + m + " ?" + tok + "=" + m + " {\"sec" + "ret\": \"" + m + "\"} [REDACTED]\n" + auth + ": " + m + "\n",
	}
	for _, in := range inputs {
		if got := engineB.RedactString(in); got != in {
			t.Errorf("engine B changed %q to %q", in, got)
		}
		if f := engineB.Find([]byte(in)); f != nil {
			t.Errorf("engine B finds %+v in %q", f, in)
		}
		if err := engineB.Check([]byte(in)); err != nil {
			t.Errorf("engine B Check(%q) = %v", in, err)
		}
	}
}

// DHF-TEST: keel/requirement-215, keel/ac-1074
func TestBuildRefusesALabelThatHoldsARegisteredValue(t *testing.T) {
	const v = "Label9Value7x"
	held, err := redact.NewBuilder().AddSecret("held", redact.NewSecret(v)).Build()
	if err != nil {
		t.Fatal(err)
	}
	prefixed, err := redact.NewBuilder().AddSecret("pre"+v, redact.NewSecret("third-value-3")).Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		b    *redact.Builder
		want string
	}{
		{"label equals value", redact.NewBuilder().AddSecret("x", redact.NewSecret("first-value-1")).AddSecret(v, redact.NewSecret(v)), "keel/redact: label of registration 2 contains a registered value"},
		{"label contains value", redact.NewBuilder().AddSecret("pre"+v+"post", redact.NewSecret(v)), "keel/redact: label of registration 1 contains a registered value"},
		{"rule id contains value", redact.NewBuilder().AddSecret("ok", redact.NewSecret(v)).AddRule(redact.Rule{ID: "r_" + v, Pattern: "zzz[0-9]+", Trigger: "zzz"}), "keel/redact: id of rule 1 contains a registered value"},
		{"extended engine", held.Extend().AddSecret(v, redact.NewSecret("second-value-2")), "keel/redact: label of registration 1 contains a registered value"},
		{"inherited label", prefixed.Extend().AddSecret("y", redact.NewSecret(v)), "keel/redact: label of an inherited registration contains a registered value"},
	} {
		e, err := tc.b.Build()
		if e != nil || err == nil || err.Error() != tc.want {
			t.Errorf("%s: Build = %v, %v; want error %q", tc.name, e, err, tc.want)
			continue
		}
		if strings.Contains(err.Error(), v) {
			t.Errorf("%s: error holds the value", tc.name)
		}
	}
	// A skipped value does not count.
	if _, err := redact.NewBuilder().AddSecret("abc", redact.NewSecret("ab")).Build(); err != nil {
		t.Errorf("skipped value: %v", err)
	}
}
