// Package codex wraps headless `codex exec --json` invocations: prompt in, a
// streaming JSONL event log out. It is the codex adapter half of keel's exec
// facility and runs on top of keel/exec, so every call inherits the shared
// START/END process lifecycle logging and secret redaction.
//
// Codex streams a multi-line JSONL event sequence on stdout. The wrapper reads
// stdout line-by-line as the process runs, decoding each line into an [Event]
// and delivering it via Request.OnEvent before the process exits — true
// streaming, not buffered replay — while normalizing codex's several event
// framings so [Event.Type] is always the semantic type a consumer expects. The
// full stream, the captured thread id, and the exit code are collected in
// [Result].
//
// Whether a run succeeded is not decided here. This adapter supplies the
// child's exit code, its terminal event's own verdict, and zero denied actions
// because codex has no verified denial signal to the shared contract in
// [keel/exec.DecideCLIOutcome]. Any fact alone fails the run and none masks
// another; the output ceiling outranks them.
//
// [Run] is the primary entry point. [Version] reports the codex binary's
// version. The zero value of [Request] is not usable because Prompt is
// required. Dir selects the working directory. Bin selects the codex binary;
// an empty Bin resolves "codex" on PATH. Env sets the complete child
// environment when non-nil. A nil Env uses [NewEnv], which inherits the base
// profile and CODEX_HOME.
package codex
