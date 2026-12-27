//go:build unix

package claude

import (
	"context"
	"syscall"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/cancelstub"
	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-237 (keel/ac-1147)
func TestCancelPolicyHook(t *testing.T) {
	policy := cancelPolicy()
	if policy.Signal != syscall.SIGINT || policy.Grace != procexec.DefaultCancelGrace || procexec.DefaultCancelGrace != 5*time.Second {
		t.Fatalf("policy %+v", policy)
	}
}

// DHF-TEST: keel/requirement-237 (keel/ac-1149), keel/requirement-239 (keel/ac-1180)
func TestCancelLeavesNoDescendant(t *testing.T) {
	cancelstub.CheckNoDescendant(t, cancelstub.Adapter{
		Trap:       "INT",
		SignalName: "SIGINT",
		Output:     `{"type":"system","subtype":"init"}`,
		ShortenGrace: func(grace time.Duration) func() {
			saved := cancelGrace
			cancelGrace = grace
			return func() { cancelGrace = saved }
		},
		Run: func(ctx context.Context, bin string, logger *logging.Logger) error {
			_, err := Run(ctx, Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: bin, Prompt: "p", Logger: logger})
			return err
		},
	})
}
