package agent

import (
	"slices"
	"strings"

	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
)

// Capability names one thing an agent can do. The set is closed: the twelve
// constants below. The value is the name the START record carries.
//
// DHF-REQ: keel/requirement-232
type Capability string

// The closed set of capabilities of keel/requirement-232.
const (
	// CapabilityTurnLimit: Request.MaxTurns is passed to the CLI and the CLI
	// stops at that count.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityTurnLimit Capability = "turn_limit"
	// CapabilityCostReport: Result.CostUSD carries the cost the CLI reports.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityCostReport Capability = "cost_report"
	// CapabilityLimitTelemetry: the CLI reports its usage-limit state during
	// the run, and Result.Limit carries the last observed state.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityLimitTelemetry Capability = "limit_telemetry"
	// CapabilityQuotaPreflight: Preflight reads the account quota with no
	// model call.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityQuotaPreflight Capability = "quota_preflight"
	// CapabilityAuthPreflight: Preflight tells a working login from a missing
	// one and from a login the backend refuses, with no model call.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityAuthPreflight Capability = "auth_preflight"
	// CapabilityDenialReport: Result.Denials carries each action the CLI
	// refused for lack of permission, and their count fails the run.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityDenialReport Capability = "denial_report"
	// CapabilityToolAllowList: Request.AllowedTools is passed to the CLI as
	// its allow list.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityToolAllowList Capability = "tool_allow_list"
	// CapabilityResume: Request.Resume continues an existing session. No
	// agent declares it; Run always refuses Request.Resume.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityResume Capability = "resume"
	// CapabilityStructuredOutput: Request.JSONSchema is passed to the CLI and
	// Result.StructuredOutput carries the parsed output.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityStructuredOutput Capability = "structured_output"
	// CapabilityGracefulCancel: a context cancel first sends the adapter's
	// cancel signal.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityGracefulCancel Capability = "graceful_cancel"
	// CapabilityMultiTurn: the native adapter offers a multi-turn session.
	// The facade itself has no session method.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityMultiTurn Capability = "multi_turn"
	// CapabilityInferenceProbe: ProbeInference runs a recipe a live smoke
	// verified. No agent declares it yet.
	//
	// DHF-REQ: keel/requirement-232
	CapabilityInferenceProbe Capability = "inference_probe"
)

// Capabilities is the static, declared capability set of one agent. It does
// not depend on the installed CLI.
//
// DHF-REQ: keel/requirement-232
type Capabilities struct {
	sorted []Capability
}

func newCapabilities(cs ...Capability) Capabilities {
	s := slices.Clone(cs)
	slices.Sort(s)
	return Capabilities{sorted: slices.Compact(s)}
}

// Has reports whether c is in the set.
func (c Capabilities) Has(x Capability) bool {
	_, found := slices.BinarySearch(c.sorted, x)
	return found
}

// List returns the members in sorted order. The slice is a copy.
func (c Capabilities) List() []Capability { return slices.Clone(c.sorted) }

// startValue is the `capabilities` value of the START record: List, joined
// by commas.
func (c Capabilities) startValue() string {
	names := make([]string, len(c.sorted))
	for i, x := range c.sorted {
		names[i] = string(x)
	}
	return strings.Join(names, ",")
}

// matrixRow is one column of the capability matrix of keel/requirement-232:
// the CLI version a probe verified and the capabilities declared for it.
type matrixRow struct {
	verifiedVersion string
	caps            Capabilities
}

// matrix is the committed capability matrix, keyed by agent name. It is the
// code-side copy of the matrix in keel/requirement-232; a cell changes only
// together with that record and the probe it names.
//
// DHF-REQ: keel/requirement-232 (keel/ac-1117)
var matrix = map[string]matrixRow{
	nameClaude: {claude.VerifiedVersion, newCapabilities(
		CapabilityTurnLimit, CapabilityCostReport, CapabilityLimitTelemetry,
		CapabilityQuotaPreflight, CapabilityAuthPreflight, CapabilityDenialReport,
		CapabilityToolAllowList, CapabilityGracefulCancel,
	)},
	nameCodex: {codex.VerifiedVersion, newCapabilities(
		CapabilityQuotaPreflight, CapabilityAuthPreflight, CapabilityDenialReport,
		CapabilityGracefulCancel,
	)},
	nameAgy: {agy.VerifiedVersion, newCapabilities(
		CapabilityQuotaPreflight, CapabilityDenialReport, CapabilityToolAllowList,
		CapabilityStructuredOutput, CapabilityGracefulCancel, CapabilityMultiTurn,
	)},
}
