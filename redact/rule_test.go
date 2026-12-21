package redact_test

import (
	"sync/atomic"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-206, keel/ac-1027
func TestConsumerRuleCaptureFallback(t *testing.T) {
	e, err := redact.NewBuilder().
		AddRule(redact.Rule{ID: "acme_key", Pattern: `acme_key=([A-Za-z0-9]{12})`, Trigger: "acme_key="}).
		AddRule(redact.Rule{ID: "acme_id", Pattern: `ACME-[0-9]{8}`, Trigger: "acme-"}).
		AddRule(redact.Rule{ID: "acme_alt", Pattern: `zeta=([0-9]{4})|ACME-X-[0-9]{8}`, Trigger: "acme-x"}).Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{
		{`k acme_key=AbC123dEf456 end`, `k acme_key=[REDACTED:acme_key] end`},
		{`id ACME-12345678 end`, `id [REDACTED:acme_id] end`},
		{`alt ACME-X-99887766 end`, `alt [REDACTED:acme_alt] end`},
		{`id acme-12345678 end`, `id acme-12345678 end`},
		{`ACME_KEY=AbC123dEf456`, `ACME_KEY=AbC123dEf456`},
		{`acme key AbC123dEf456`, `acme key AbC123dEf456`},
	} {
		if got := e.RedactString(tc[0]); got != tc[1] {
			t.Errorf("%q: got %q, want %q", tc[0], got, tc[1])
		}
	}
	var runs atomic.Int64
	restore := redact.ObservePatternsForTest(e, func(string) { runs.Add(1) })
	defer restore()
	e.RedactString("acme key AbC123dEf456")
	if runs.Load() != 0 {
		t.Fatalf("patterns run without a trigger: %d", runs.Load())
	}
}
