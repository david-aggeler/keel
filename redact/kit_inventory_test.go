package redact

import (
	"github.com/david-aggeler/keel/internal/redactdata"
	"github.com/david-aggeler/keel/redact/redacttest"
	"testing"
)

// DHF-TEST: keel/requirement-216 keel/ac-1003 keel/ac-1007
func TestKitCoversLiveRules(t *testing.T) {
	data, err := redactdata.Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	planted := map[string]bool{}
	for _, line := range data.ChildLines {
		planted[line.Rule] = true
	}
	for _, rule := range defaultRules {
		if !planted[rule.id] {
			t.Errorf("live rule %s has no planted case", rule.id)
		}
		if !rule.boundary {
			continue
		}
		found := false
		for _, line := range redacttest.CleanLines() {
			if rule.re.MatchString(line) {
				continue
			}
			for _, suffix := range []string{"a", "A"} {
				if rule.re.MatchString(line + suffix) {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("live token rule %s has no one-character-short clean case", rule.id)
		}
	}
}
