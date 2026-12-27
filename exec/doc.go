// Package exec is keel's subprocess facility: one place to launch external
// commands so that every child process is logged uniformly and its output is
// scrubbed of secrets. It is imported under the alias "procexec" by convention
// (import procexec "github.com/david-aggeler/keel/exec") to avoid colliding with
// the standard library's os/exec.
//
// # START/END lifecycle
//
// Every launch through [Start] emits a "process start" record (program,
// redacted command line, working directory, process_id) before the child runs
// and a "process end" record when it is reaped by [Process.Wait]. The end
// record repeats every start attribute under the same key and value, adds
// started_at (RFC 3339 nano, UTC), exit code and elapsed ms, so it reads on its
// own. process_id is a 16-hex crypto/rand id, fresh per launch, stamped on
// every record of that child — start, output lines, failure tail, end — so the
// records of parallel children can be joined and told apart. Child stdout and stderr go once to the caller's
// writers (nil discards), and are additionally logged line-wise through keel/log, with
// every line passed through the same redaction path as the rest of keel's
// logging. This is what lets a consumer reconstruct exactly what ran and what it
// printed from the logs alone.
//
// # Child output severity
//
// Both streams log at one level: keel/log's Config.ChildOutputLevel, else
// Debug. The stream is a "stream" attribute, never a severity — which stream a
// child writes to is its transport choice. The exit status is the only source
// of a child's severity: a non-zero exit replays the last [DefaultFailureTailLines]
// lines at Error and ends at Error, so a failure reads in full at the default
// console floor. [Request.Classify] is the per-process-type adapter for a child
// whose format the caller knows: it can override a line's level and report the
// level the child declared itself, which travels in a "declared_level" field
// that is absent when nothing was declared. Core keel/exec never infers one.
// An output or tail record logged at Warn or higher also carries a "program"
// attribute naming the child, so a line that reaches the default console says
// which command wrote it; lower records stay untagged.
//
// # Usage
//
// [Start] starts the child and returns immediately; [Process.Wait] blocks
// until it exits and returns a [Result] carrying the exit code, duration,
// kill reason, and admitted stdout and stderr byte counts (never output bytes).
// To retain output, pass a caller-held [Capture] or another bounded writer.
// The caller owns output memory and writer liveness: a writer error ends the
// run, while a writer that never returns blocks Wait. A positive
// [Request.MaxOutputBytes] admits exactly that many combined stream bytes;
// the next byte cancels the run. Non-positive values apply no volume limit.
// Nil streams with no logger or positive limit use the null device without
// pipes or copy goroutines. With a logger, line records and the failure tail
// are independent of the caller's writer. Wait is idempotent: subsequent calls return the
// same result/error and do not emit another "process end" record. Cancelling
// the context passed to Start kills the child. [Request] carries the
// launch parameters; typed environment secrets are masked in the
// logged command line, and Configure is an escape hatch for adjusting the
// underlying [os/exec.Cmd] (process group, cancel behavior) before it starts.
//
// # CLI-adapter outcome contract
//
// [DecideCLIOutcome] is the one place keel decides whether a wrapped CLI run
// succeeded. An adapter supplies the per-CLI facts it can observe — the
// child's exit code, its wrapped CLI's terminal-event verdict, and the denied-
// action count — and gets back a [CLIOutcome]. Any fact alone fails the run and
// none masks another. The output ceiling outranks the decision entirely, so an
// adapter checks [ErrOutputLimitExceeded] and returns before calling. Keeping the rule
// here rather than in each adapter is what lets a consumer ask "did this run
// fail?" once, whichever CLI it is talking to.
//
// The keel/exec/claude, keel/exec/codex and keel/exec/agy adapters are all
// built on this facility, so headless claude, codex and agy invocations inherit
// the same lifecycle logging and redaction for free.
package exec
