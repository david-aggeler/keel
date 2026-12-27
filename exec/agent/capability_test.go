package agent_test

import (
	"slices"
	"testing"

	"github.com/david-aggeler/keel/exec/agent"
	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
)

// matrixCells is the capability matrix of keel/requirement-232, cell by
// cell: capability, then the claude, codex and agy cell.
var matrixCells = []struct {
	c                  agent.Capability
	name               string
	claude, codex, agy bool
}{
	{agent.CapabilityTurnLimit, "turn_limit", true, false, false},
	{agent.CapabilityCostReport, "cost_report", true, false, false},
	{agent.CapabilityLimitTelemetry, "limit_telemetry", true, false, false},
	{agent.CapabilityQuotaPreflight, "quota_preflight", true, true, true},
	{agent.CapabilityAuthPreflight, "auth_preflight", true, true, false},
	{agent.CapabilityDenialReport, "denial_report", true, true, true},
	{agent.CapabilityToolAllowList, "tool_allow_list", true, false, true},
	{agent.CapabilityResume, "resume", false, false, false},
	{agent.CapabilityStructuredOutput, "structured_output", false, false, true},
	{agent.CapabilityGracefulCancel, "graceful_cancel", true, true, true},
	{agent.CapabilityMultiTurn, "multi_turn", false, false, true},
	{agent.CapabilityInferenceProbe, "inference_probe", false, false, false},
}

// TestCapabilities_EqualMatrix: Capabilities() of each agent equals the
// matrix of keel/requirement-232 cell by cell, holds nothing outside the
// closed set of twelve, and the matrix version row equals the native
// VerifiedVersion constants.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1117)
func TestCapabilities_EqualMatrix(t *testing.T) {
	if len(matrixCells) != 12 {
		t.Fatalf("matrix rows = %d, want 12", len(matrixCells))
	}
	closed := map[agent.Capability]bool{}
	for _, row := range matrixCells {
		if string(row.c) != row.name {
			t.Errorf("constant value %q, want %q", row.c, row.name)
		}
		closed[row.c] = true
	}
	for _, cli := range agentNames {
		caps := newAgent(cli, agent.Config{}).Capabilities()
		var want []agent.Capability
		for _, row := range matrixCells {
			cell := map[string]bool{"claude": row.claude, "codex": row.codex, "agy": row.agy}[cli]
			if caps.Has(row.c) != cell {
				t.Errorf("%s: Has(%s) = %v, want %v", cli, row.c, caps.Has(row.c), cell)
			}
			if cell {
				want = append(want, row.c)
			}
		}
		slices.Sort(want)
		got := caps.List()
		if !slices.Equal(got, want) {
			t.Errorf("%s: List() = %v, want %v", cli, got, want)
		}
		for _, c := range got {
			if !closed[c] {
				t.Errorf("%s: capability %q outside the closed set", cli, c)
			}
		}
		// List is a copy: changing it does not change the declared set.
		if len(got) > 0 {
			got[0] = "x"
			if !slices.Equal(caps.List(), want) {
				t.Errorf("%s: List() aliases the declared set", cli)
			}
		}
	}
	versions := map[string][2]string{
		"claude": {claude.VerifiedVersion, "2.1.352"},
		"codex":  {codex.VerifiedVersion, "0.179.0"},
		"agy":    {agy.VerifiedVersion, "1.6.4"},
	}
	for cli, v := range versions {
		if v[0] != v[1] {
			t.Errorf("%s VerifiedVersion = %s, want the matrix row %s", cli, v[0], v[1])
		}
	}
}
