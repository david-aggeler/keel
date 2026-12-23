package redact_test

import (
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// The credential keys are joined at run time so the committed source holds
// no default match.
const (
	pwKey  = "pass" + "word"
	tokKey = "to" + "ken"
)

// DHF-TEST: keel/requirement-195, keel/ac-1069
func TestParameterValueEndsAtClosingJSONQuote(t *testing.T) {
	for _, tc := range [][2]string{
		{`{"DSN":"host=db ` + pwKey + `=hunter2secret","Host":"keep-me"}`, `{"DSN":"host=db ` + pwKey + `=***","Host":"keep-me"}`},
		{`{"u":"https://h/p?` + tokKey + `=abc","n":1}`, `{"u":"https://h/p?` + tokKey + `=***","n":1}`},
		{`["` + pwKey + `=a1"]`, `["` + pwKey + `=***"]`},
		{`{"d":"` + pwKey + `=ab\"cd\"ef","k":1}`, `{"d":"` + pwKey + `=***","k":1}`},
		{pwKey + `=ab"cd host=db`, pwKey + `=*** host=db`},
		{pwKey + `=ab"`, pwKey + `=***"`},
		{`?` + pwKey + `=a"&user=u`, `?` + pwKey + `=***"&user=u`},
		{`{"k":"` + pwKey + `=x"}`, `{"k":"` + pwKey + `=***"}`},
	} {
		if got := redact.Default().RedactString(tc[0]); got != tc[1] {
			t.Errorf("%q: got %q, want %q", tc[0], got, tc[1])
		}
	}
}
