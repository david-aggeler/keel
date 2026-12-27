package permgate_test

import (
	"testing"

	"github.com/david-aggeler/keel/exec/internal/permgate"
)

// TestCommittedDefaultsMatchRequirement232 pins each committed gate state to
// the "enabled" cells of the Permission table of keel/requirement-232: claude
// auto no, agy bypass no, codex auto no. The literals come from the record, not
// from the code.
//
// DHF-TEST: keel/requirement-135 (keel/ac-1155)
func TestCommittedDefaultsMatchRequirement232(t *testing.T) {
	want := map[permgate.Gate]bool{
		permgate.ClaudeAuto: false,
		permgate.AgyBypass:  false,
		permgate.CodexAuto:  false,
	}
	for gate, enabled := range want {
		if got := permgate.Committed(gate); got != enabled {
			t.Errorf("Committed(%s) = %v, want %v", gate, got, enabled)
		}
		if got := permgate.Enabled(gate); got != enabled {
			t.Errorf("Enabled(%s) without override = %v, want %v", gate, got, enabled)
		}
	}
}

// TestSetOverridesAndRestores proves the test hook forces a gate both ways and
// that the returned restore puts the committed state back.
//
// DHF-TEST: keel/requirement-135 (keel/ac-1155)
func TestSetOverridesAndRestores(t *testing.T) {
	for _, gate := range []permgate.Gate{permgate.ClaudeAuto, permgate.AgyBypass, permgate.CodexAuto} {
		for _, forced := range []bool{true, false} {
			restore := permgate.Set(gate, forced)
			if got := permgate.Enabled(gate); got != forced {
				t.Errorf("Enabled(%s) after Set(%v) = %v", gate, forced, got)
			}
			restore()
			if got, want := permgate.Enabled(gate), permgate.Committed(gate); got != want {
				t.Errorf("Enabled(%s) after restore = %v, want committed %v", gate, got, want)
			}
		}
	}
}

// TestUnknownGateIsNeverEnabled keeps an unnamed gate value closed.
func TestUnknownGateIsNeverEnabled(t *testing.T) {
	unknown := permgate.Gate("nope")
	if permgate.Committed(unknown) || permgate.Enabled(unknown) {
		t.Fatal("unknown gate reported enabled")
	}
	if unknown.String() != "nope" {
		t.Fatalf("String() = %q", unknown.String())
	}
}

// TestSetUnknownGatePanics keeps the test hook from forcing a gate no adapter
// reads.
func TestSetUnknownGatePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Set on an unknown gate did not panic")
		}
	}()
	permgate.Set(permgate.Gate("nope"), true)
}

// TestSetNestedRestore proves restore returns to the state that was in effect
// before the call, including an earlier override.
func TestSetNestedRestore(t *testing.T) {
	outer := permgate.Set(permgate.ClaudeAuto, true)
	defer outer()
	inner := permgate.Set(permgate.ClaudeAuto, false)
	inner()
	if !permgate.Enabled(permgate.ClaudeAuto) {
		t.Fatal("inner restore dropped the outer override")
	}
}
