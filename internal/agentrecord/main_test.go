package agentrecord

import (
	"os"
	"testing"
)

// Fixed host identity of the package tests. A box whose user or host name
// occurs in fake CLI output (agent, claude) must not change their result.
const (
	testHost = "keel-test-host"
	testUser = "keel-test-user"
)

func TestMain(m *testing.M) {
	hostIdentity = func() []Literal {
		return append(gateLiterals(),
			Literal{Value: testHost, Placeholder: "<host>", Word: true},
			Literal{Value: testUser, Placeholder: "<user>", Word: true})
	}
	os.Exit(m.Run())
}
