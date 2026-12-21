package redact

import (
	"os"
	"strings"
	"testing"
)

// ObserveForTest installs a per-engine invocation observer for external tests.
// It is compiled only into test binaries and restores the previous observer.
func ObserveForTest(e *Engine, f func(string)) func() {
	old := e.state().observe.Swap(&f)
	return func() { e.state().observe.Store(old) }
}

// ObservePatternsForTest counts pattern dispatches on one engine only.
func ObservePatternsForTest(e *Engine, f func(string)) func() {
	old := e.state().observePatterns.Swap(&f)
	return func() { e.state().observePatterns.Store(old) }
}

// DHF-TEST: keel/requirement-206, keel/ac-944
func TestDefaultRuleTriggerCoverage(t *testing.T) {
	b, err := os.ReadFile("testdata/corpus.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range defaultRules {
		if r.trigger == "" {
			t.Fatalf("rule %s has no trigger", r.id)
		}
		for _, line := range strings.Split(string(b), "\n")[2:] {
			// Measure matching independently of the trigger check.
			changed := false
			switch {
			case r.find != nil:
				changed = len(r.find(line)) > 0
			case r.capture:
				changed = r.re.MatchString(line)
			default:
				changed = r.re.ReplaceAllStringFunc(line, r.replacement) != line
			}
			if changed && !containsFold(line, r.trigger, r.unicodeFold) {
				t.Errorf("rule %s skipped a corpus secret", r.id)
			}
		}
	}
	// A nil regexp panics if invoked: all default rules must be skipped on
	// clean input, rather than running and finding no matches.
	rules := append([]compiledRule(nil), defaultRules...)
	for i := range rules {
		rules[i].re = nil
	}
	e := newEngine(&engineState{rules: rules})
	const clean = "ordinary build completed successfully"
	if e.RedactString(clean) != clean {
		t.Fatal("clean string changed")
	}
	if string(e.Append(nil, []byte(clean))) != clean {
		t.Fatal("clean bytes changed")
	}
}

// DHF-TEST: keel/requirement-206, keel/ac-945
func TestWriterBoundAtEveryChunk(t *testing.T) {
	w := Default().NewWriter(&strings.Builder{})
	for range 2000 {
		if _, err := w.Write(make([]byte, 1023)); err != nil {
			t.Fatal(err)
		}
		if len(w.state().pending) > maxLineBytes || cap(w.state().pending) > maxLineBytes {
			t.Fatalf("buffer len/cap %d/%d", len(w.state().pending), cap(w.state().pending))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// DHF-TEST: keel/requirement-206
func TestBuildValidation(t *testing.T) {
	for _, r := range []Rule{
		{ID: "", Pattern: "ok", Trigger: "okay"},
		{ID: "bad label", Pattern: "ok", Trigger: "okay"},
		{ID: strings.Repeat("x", 65), Pattern: "ok", Trigger: "okay"},
		{ID: "bearer", Pattern: "ok", Trigger: "okay"},
		{ID: "custom", Pattern: "[", Trigger: "okay"},
		{ID: "custom", Pattern: "ok", Trigger: "ab"},
	} {
		if _, err := NewBuilder().AddRule(r).Build(); err == nil || !strings.HasPrefix(err.Error(), "keel/redact:") {
			t.Fatalf("invalid rule %+v: %v", r, err)
		}
	}
	r := Rule{ID: "custom", Pattern: "ok", Trigger: "okay"}
	if _, err := NewBuilder().AddRule(r).AddRule(r).Build(); err == nil {
		t.Fatal("duplicate rule accepted")
	}
}
