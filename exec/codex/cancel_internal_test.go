//go:build unix

package codex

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
	if policy.Signal != syscall.SIGTERM || policy.Grace != procexec.DefaultCancelGrace || procexec.DefaultCancelGrace != 5*time.Second {
		t.Fatalf("policy %+v", policy)
	}
}

// DHF-TEST: keel/requirement-237 (keel/ac-1149), keel/requirement-239 (keel/ac-1180)
func TestCancelLeavesNoDescendant(t *testing.T) {
	cancelstub.CheckNoDescendant(t, cancelstub.Adapter{
		Trap:       "TERM",
		SignalName: "SIGTERM",
		Output:     `{"type":"thread.started"}`,
		ShortenGrace: func(grace time.Duration) func() {
			saved := cancelGrace
			cancelGrace = grace
			return func() { cancelGrace = saved }
		},
		Run: func(ctx context.Context, bin string, logger *logging.Logger) error {
			_, err := Run(ctx, Request{Timeout: time.Minute, Bin: bin, Prompt: "p", Logger: logger})
			return err
		},
	})
}

// DHF-TEST: keel/requirement-237 (keel/ac-1150)
func TestCancelSignalAndProcessGroup(t *testing.T) {
	cancelstub.CheckSignalAndGroup(t, cancelstub.Adapter{
		SignalName: "SIGTERM",
		Output:     `{"type":"thread.started"}`,
		Run: func(ctx context.Context, bin string, logger *logging.Logger) error {
			_, err := Run(ctx, Request{Timeout: time.Minute, Bin: bin, Prompt: "p", Logger: logger})
			return err
		},
	})
}
