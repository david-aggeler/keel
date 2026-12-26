package m

import (
	"testing"

	"github.com/david-aggeler/keel/secret"
	"github.com/david-aggeler/keel/secret/secretcheck"
)

func TestCheck(t *testing.T) {
	_ = secret.New("test").Use(none)
	secretcheck.NoCleartextAccess(t)
}
