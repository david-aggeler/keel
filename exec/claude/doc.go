// Package claude wraps headless `claude -p` invocations: prompt in, final text
// plus token/cost/turn metrics out. It is the Claude Code adapter half of keel's
// exec facility and runs on top of keel/exec, so every call inherits the shared
// START/END process lifecycle logging and secret redaction.
//
// It exists for skill-optimization harnesses (keel CR-0249 and successors):
// measuring how a materialized skill triggers and what it costs requires many
// structured `claude -p` calls, and shelling out ad hoc loses the usage metrics
// the JSON output format carries. The wrapper pins stream-json output, curates
// progress events into "claude progress" log records, parses the final result
// event, and surfaces tokens, cost, turns, duration, and permission denials as
// typed fields of [Result], with the whole decoded stream and a pointer to the
// terminal event alongside them.
//
// Whether a run succeeded is not decided here. This adapter supplies the
// child's exit code, the terminal result event's is_error flag, and its
// permission_denials count to the shared contract in
// [keel/exec.DecideCLIOutcome]. Any fact alone fails the run and none masks
// another; the output ceiling outranks them.
//
// [Run] is the primary entry point; [Version] reports the claude binary's
// version. The zero value of [Request] is not usable — Prompt, MaxTurns,
// Timeout and PermissionMode are required and have no default, and Run refuses
// a Request that lacks one before spawning. PermissionMode is always passed as
// --permission-mode, so a host or user claude setting cannot turn a denial into
// an approval; [PermissionModeAuto] is refused with
// [ErrPermissionModeNotVerified] until its denial signal is verified. Dir
// selects which project's .claude/ tree the headless session discovers, and Bin
// points at the claude binary (empty resolves "claude" on PATH, and tests point
// it at a stub so the package stays hermetic).
package claude
