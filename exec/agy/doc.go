// Package agy wraps headless `agy -p` invocations of the Antigravity CLI:
// prompt in, final text plus status, usage, denials and the decoded event
// stream out. It is the agy adapter of keel's exec facility and runs on top
// of keel/exec, so every call inherits the shared START/END process lifecycle
// logging, secret redaction and graceful cancel.
//
// [Run] runs `agy -p <prompt> --output-format stream-json
// --disable-slash-commands --mode <mode>` with stdin from /dev/null and
// decodes the NDJSON events incrementally, keyed on their `event` field. The
// zero value of [Request] is not usable: Prompt, Mode and Timeout are
// required and have no default, and Run refuses a Request that lacks one
// before spawning. Mode is closed to [ModeAuto], [ModeAcceptEdits] and
// [ModeBypass]; agy's plan mode is refused, and [ModeBypass] is refused with
// [ErrModeNotVerified] until a live probe verifies its mapping. No field
// resumes an earlier conversation.
//
// Whether a run succeeded is not decided here. This adapter supplies the
// child's exit code, whether the last `result` event's status is not SUCCESS
// (an unknown status counts as failure) and the number of denied_actions
// entries to [keel/exec.DecideCLIOutcome]. The `AGY_ERROR:` stderr line is
// decoded into [Result.CLIError]; a line that does not decode is logged and
// ignored. The adapter never reads, ingests or forwards agy's own log file.
//
// Before every run, Run calls the token-free [Preflight] (`agy --version`,
// `agy usage --json`, `agy models`) and refuses a signed-out agy, an
// exhausted quota window of the model's group and an unlisted model before
// the run process starts. A canceled run gets SIGTERM, on which agy writes
// its terminal result event, then SIGKILL after the grace period.
//
// [StartSession] runs one long-lived `agy --input-format stream-json
// --output-format stream-json --disable-slash-commands --mode <mode>` with no
// -p and stdin as a pipe the [Session] owns. [Session.Send] writes one user
// line per turn and returns the [TurnResult] of the result event that closes
// it; one turn is outstanding at a time. A turn fails on a status other than
// SUCCESS, on new denied actions or on a finished_reason. agy reports usage,
// turns, duration and denials cumulatively; a TurnResult carries the deltas.
// An ERROR result, stdout EOF before a result, [Session.Cancel] or the end of
// a Send's ctx ends the session, and later Sends return [ErrSessionClosed].
// [Session.Close] closes stdin and returns the process exit code in
// [SessionResult]; the exit code decides only the session outcome, never a
// turn's.
//
// Tests point [Request.Bin] at a stub agy, so the package stays hermetic. The
// live smoke runs only under AGYCLI_LIVE_SMOKE=1.
package agy
