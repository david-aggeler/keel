package log_test

import (
	"encoding/json"
	"fmt"
	logging "github.com/david-aggeler/keel/log"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1009
func TestPublicErrorRendering(t *testing.T) {
	e := &logging.OperationalError{Op: "canary-7f3a9c", Message: "canary-7f3a9c"}
	if e.Error() != "operational error" {
		t.Errorf("Error() = %q", e.Error())
	}
	for _, value := range []any{e, *e, struct{ E any }{e}, struct{ E any }{*e}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			if s := fmt.Sprintf(verb, value); strings.Contains(s, "canary-7f3a9c") {
				t.Errorf("%s leaks: %s", verb, s)
			}
		}
	}
	b, err := json.Marshal(e)
	if err != nil || string(b) != `{"code":""}` {
		t.Errorf("JSON = %s, %v", b, err)
	}
}

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1011
func TestPublicErrorCause(t *testing.T) {
	cause := fmt.Errorf("canary-7f3a9c")
	e := logging.NewOperationalError("db.down", cause)
	if e.Unwrap() != cause {
		t.Fatal("cause not reachable")
	}
	if strings.Contains(e.LogValue().String(), "canary-7f3a9c") {
		t.Fatal("cause in ordinary log value")
	}
}

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1013
func TestFailureReturnsPublicError(t *testing.T) {
	var l *logging.Logger
	e := logging.NewOperationalError("db.down", fmt.Errorf("private cause"))
	e.CorrelationID = "req-1"
	if got := l.Failure("failed", e); got != e {
		t.Fatalf("got %v, want same pointer", got)
	}
	e.CorrelationID = "a b"
	got := l.Failure("failed", e)
	if got == nil || got == e || e.CorrelationID != "a b" {
		t.Fatal("id replacement must use a copy")
	}
	if l.Failure("failed", nil) != nil {
		t.Fatal("nil failure")
	}
}
