package c

import (
	"os"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/secret/secretcheck"
)

// TestCheck runs from package c, a subdirectory of the module root, so the
// patterns in PACKAGES only resolve when NoCleartextAccessIn lists them from the root.
func TestCheck(t *testing.T) {
	var packages []string
	if s := os.Getenv("PACKAGES"); s != "" {
		packages = strings.Split(s, ",")
	}
	secretcheck.NoCleartextAccessIn(t, packages)
}
