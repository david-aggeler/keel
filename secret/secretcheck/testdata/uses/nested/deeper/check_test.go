package deeper

import (
	"github.com/david-aggeler/keel/secret/secretcheck"
	"testing"
)

func TestCheck(t *testing.T) { secretcheck.NoCleartextAccess(t) }
