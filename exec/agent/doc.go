// Package agent offers one Agent interface over the claude, codex and agy
// CLI adapters of keel/exec (keel/requirement-232). [NewClaude], [NewCodex]
// and [NewAgy] return an Agent that delegates to exec/claude, exec/codex and
// exec/agy.
//
// Each agent declares a static [Capabilities] set: the committed capability
// matrix for the CLI version a probe verified. A [Request] field gated by a
// capability the agent does not declare is a refusal, never a silent no-op.
// [Agent.Run] refuses before any process starts, in this order: a set field
// whose capability is not declared ([ErrUnsupported] naming the capability),
// a missing or invalid required field (Prompt, Permission, Timeout, and
// MaxTurns on an agent that declares [CapabilityTurnLimit]), and a
// [Permission] whose mapping is not enabled ([ErrUnsupported] naming
// `permission` and the value).
//
// [Permission] models permission levels, not sandboxes: [PermissionAuto] and
// [PermissionBypass] map to one fixed native value per agent. keel selects no
// sandbox and no network policy. The START record of every run carries
// `capabilities`, `permission` and `permission_native`.
//
// The native adapter decides the outcome through exec.DecideCLIOutcome. The
// [Result] carries the Preflight snapshot, a normalized [Usage] and the
// native result in Result.Native.
//
// [InferenceProber] is the one model call that proves the inference path
// answers; it spends model tokens. Agent does not embed it: a consumer asks
// for it by type assertion or takes it as a parameter. ProbeInference refuses
// with [ErrUnsupported] unless the agent declares [CapabilityInferenceProbe],
// lets Preflight refuse with no model call, and runs a fixed recipe and model
// per CLI in a new empty temporary directory, bounded by
// [InferenceProbeTimeout] (keel/requirement-236). No keel code calls it; the
// keel-dev lint no-probe-inference-call enforces that.
package agent
