// Package permgate holds the enable state of each permission mapping that a
// live probe has not yet verified (keel/requirement-232, Permission section).
//
// A mapping is enabled only after a headless probe shows how the CLI reports a
// denial under it, so the adapter can count that denial. Until then the adapter
// that reads the gate refuses the mapping before any process starts. The
// committed state of every gate lives here and nowhere else; no exported keel
// API reads or sets a gate.
//
// [Set] is the test hook: the tests of exec/claude, exec/agy and exec/agent use
// it to run the enabled and the not-enabled case in every commit. A test that
// calls Set must not run in parallel with a test that reads the same gate.
//
// DHF-REQ: keel/requirement-232, keel/requirement-135
package permgate

import (
	"fmt"
	"sync"
)

// Gate names one permission mapping whose enable state is held here.
type Gate string

// The three gated mappings of keel/requirement-232.
const (
	// ClaudeAuto gates claude PermissionMode auto (read by exec/claude).
	ClaudeAuto Gate = "claude_auto"
	// AgyBypass gates agy Mode bypass (read by exec/agy).
	AgyBypass Gate = "agy_bypass"
	// CodexAuto gates the codex --approve-for-me mapping (read by exec/agent).
	CodexAuto Gate = "codex_auto"
)

// String returns the gate name.
func (g Gate) String() string { return string(g) }

// committed is the enable state of each gate as released. It equals the
// "enabled" cells of the Permission table of keel/requirement-232; a change
// here is a change of that record and needs the live probe the record names.
var committed = map[Gate]bool{
	ClaudeAuto: false,
	AgyBypass:  false,
	CodexAuto:  false,
}

var (
	mu        sync.RWMutex
	overrides = map[Gate]bool{}
)

// Committed returns the released enable state of g. An unknown gate is never
// enabled.
func Committed(g Gate) bool { return committed[g] }

// Enabled returns the current enable state of g: the test override when one is
// set, else the committed state. An unknown gate is never enabled.
func Enabled(g Gate) bool {
	if _, known := committed[g]; !known {
		return false
	}
	mu.RLock()
	defer mu.RUnlock()
	if v, ok := overrides[g]; ok {
		return v
	}
	return committed[g]
}

// Set forces the enable state of g and returns a function that restores the
// state that was in effect before the call. It is the test hook; production
// code never calls it. Set panics on an unknown gate, because forcing a gate
// that no adapter reads would make a test pass without testing anything.
func Set(g Gate, enabled bool) (restore func()) {
	if _, known := committed[g]; !known {
		panic(fmt.Sprintf("permgate: unknown gate %q", string(g)))
	}
	mu.Lock()
	prev, had := overrides[g]
	overrides[g] = enabled
	mu.Unlock()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		if had {
			overrides[g] = prev
		} else {
			delete(overrides, g)
		}
	}
}
