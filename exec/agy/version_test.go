package agy_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/david-aggeler/keel/exec/agy"
)

// Version returns what `agy --version` prints, trimmed; a failing binary
// returns an error.
//
// DHF-TEST: keel/requirement-233
func TestVersion(t *testing.T) {
	s := writeStub(t, emit(resultSuccess))
	got, err := agy.Version(context.Background(), s.bin)
	if err != nil || got != "1.6.4" {
		t.Fatalf("Version = %q, %v; want 1.6.4", got, err)
	}
	if _, err := agy.Version(context.Background(), s.dir+"/missing"); err == nil || !strings.HasPrefix(err.Error(), "keel/exec/agy:") {
		t.Fatalf("missing binary: err = %v, want a keel/exec/agy: error", err)
	}
}

// TestRun_LiveSmoke drives a real agy. It always skips unless
// AGYCLI_LIVE_SMOKE is set, so CI never needs agy, a login or the network.
// Assertions are lenient on content: it proves the adapter drives a real agy
// and decodes its real stream-json output.
//
// DHF-TEST: keel/requirement-233
func TestRun_LiveSmoke(t *testing.T) {
	if os.Getenv("AGYCLI_LIVE_SMOKE") == "" {
		t.Skip("set AGYCLI_LIVE_SMOKE=1 to run the live agy smoke test")
	}
	version, err := agy.Version(context.Background(), "")
	if err != nil {
		t.Fatalf("live Version: %v", err)
	}
	t.Logf("agy version %s (verified %s)", version, agy.VerifiedVersion)
	var events int
	res, err := agy.Run(context.Background(), agy.Request{
		Prompt:  "Reply with exactly the word: PONG",
		Mode:    agy.ModeAcceptEdits,
		Timeout: 2 * time.Minute,
		OnEvent: func(agy.Event) { events++ },
	})
	if err != nil {
		t.Fatalf("Run against real agy: %v", err)
	}
	if events == 0 || res.Final == nil || res.Status != agy.StatusSuccess {
		t.Fatalf("events %d, Final %v, Status %s; want a SUCCESS terminal event", events, res.Final, res.Status)
	}
	if res.Preflight.Auth != "ok" || res.Preflight.CatalogSize == 0 {
		t.Fatalf("Preflight = %+v, want a valid login and a catalog", res.Preflight)
	}
	t.Logf("text %q, turns %d, tokens %d", res.Text, res.NumTurns, res.Usage.TotalTokens)
}
