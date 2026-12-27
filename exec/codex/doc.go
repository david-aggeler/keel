// Package codex wraps headless `codex exec --json -` invocations: a prompt goes
// in on stdin, and a streaming JSONL event log comes out. It is the codex adapter half
// of keel's exec facility and runs on top of keel/exec, so [Run] inherits
// shared secret redaction and, when [Request.Logger] is non-nil, process
// lifecycle logging.
//
// Codex writes a multi-line JSONL event stream on stdout. [Run] reads stdout
// line by line as the process runs, turns each non-blank newline-terminated
// line into an [Event], and delivers it to [Request.OnEvent] before the
// process exits. Any trailing non-blank line without a newline is flushed
// after the process exits. Decoding unwraps codex's event envelopes so
// [Event.Type] holds the semantic event type when present. [Result] collects
// the events, raw stdout, captured thread ID, usage-limit state, and process
// facts.
//
// [Run] does not decide success on its own. It passes the child's exit code,
// the terminal event's failure verdict, and the number of sandbox-denied
// commands ([Result.Denials]) to [github.com/david-aggeler/keel/exec.DecideCLIOutcome].
// Any failing fact fails the run, and none masks another. Exceeding the output
// budget outranks those outcome checks.
//
// [Run] is the primary entry point. [Version] runs `<bin> --version` to report
// the codex binary's version. The zero value of [Request] is not usable
// because [Request.Prompt] and [Request.Timeout] are required. [Request.Dir] selects the working
// directory. [Request.Bin] selects the codex binary; an empty value resolves
// "codex" on PATH. [Request.Env] sets the complete child environment when
// non-nil; a nil value uses [NewEnv], which inherits the base profile and
// CODEX_HOME.
package codex
