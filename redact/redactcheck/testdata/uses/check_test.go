package m

import (
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/redact/redactcheck"
	"os"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	_ = redact.Secret{}.Expose()
	var allowed []string
	if s := os.Getenv("ALLOWED"); s != "" {
		allowed = strings.Split(s, ",")
	}
	redactcheck.RawAccess(t, allowed...)
}
