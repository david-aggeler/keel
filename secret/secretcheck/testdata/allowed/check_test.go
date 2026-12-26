package m

import (
	"github.com/david-aggeler/keel/secret"
	"github.com/david-aggeler/keel/secret/secretcheck"
	"os"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	_ = secret.Value{}.Cleartext()
	var allowed []string
	if s := os.Getenv("ALLOWED"); s != "" {
		allowed = strings.Split(s, ",")
	}
	secretcheck.NoCleartextAccess(t, allowed...)
}
