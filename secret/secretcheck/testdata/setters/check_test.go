package setters

import (
	"testing"

	"github.com/david-aggeler/keel/secret/secretcheck"
)

func TestCheck(t *testing.T) { secretcheck.NoCleartextAccess(t) }
