// Package log is keel's structured-logging foundation: a thin layer over the
// standard library's [log/slog] that every keel consumer shares. It is imported
// under the alias "logging" by convention (import logging
// "github.com/david-aggeler/keel/log") to avoid colliding with the stdlib "log"
// package.
//
// # Start from a profile
//
// Two profiles configure the whole console shape in one call:
//
//   - [CLIProfile] — human-readable diagnostics on stderr. stdout stays free for
//     the payload a command's verbs declare.
//   - [ServiceProfile] — JSON records split by severity: Info and below on
//     stdout, Warn and above on stderr, the split log aggregators tag by.
//
// A profile returns an ordinary [Config]. Read or amend any field, then pass it
// to [New]; there is no second construction path.
//
//	cfg := log.CLIProfile("gateway")
//	cfg.TextDir = ".logs"
//	logger, err := log.New(cfg)
//	if err != nil {
//		return err
//	}
//	defer logger.Close()
//
//	logger.StartupBanner("gateway", version, gitCommit) // ruled startup banner + build identity
//	logger.Debug("config loaded", "path", cfgPath)
//	logger.Info("listening", "addr", addr)
//	logger.Warn("retrying", "attempt", n)
//	logger.Error("request failed", "err", err)
//	logger.Section("shutdown")
//
// # The fields are the escape hatch
//
// Every [Config] field stays public for the consumer a profile does not fit,
// and the zero value is usable. A nil Config.ConsoleWriter resolves to os.Stderr —
// diagnostics never default onto stdout. Config.ConsoleWarnWriter splits the console
// by severity; Config.Color is the explicit color
// policy, which keel/term applies, and beat NO_COLOR; Config.ChildOutputLevel
// sets the severity keel/exec gives a child process's output lines.
// Config.FileRetention is an opt-in construction-time age bound for this
// service's daily text, daily JSONL, and
// <service>-<UTC stamp>-<pid>.jsonl per-run files, including gzip-compressed
// forms. A consumer that schedules its own retention.Apply leaves
// FileRetention zero. On Linux, keel/log writer-locks every active file so that
// external retention passes skip it while the logger remains open. Writer locks
// are no-ops on other platforms, where external retention does not guarantee
// protection of active file paths.
//
// # Three sinks
//
// A production logger fans each log record out to up to three built-in sinks
// selected by [Config]:
//
//   - the console: sparse-AI, human-readable text, machine JSON, or none;
//   - a daily text .log file under Config.TextDir; and
//   - a daily .jsonl file under Config.JSONLDir, or a per-run .jsonl file when
//     Config.PerRunJSONL is true.
//
// Callers can also attach extra slog handlers through Config.Handlers.
//
// [New] is the single public logger constructor. File sinks opened by [New] are
// owned by the returned [Logger] and released by [Logger.Close]. All sinks share
// one field schema — ts (RFC3339Nano), level (uppercase), msg, service — so the
// JSON and human renderings of a record always agree.
//
// The leveled methods — [Logger.Debug], [Logger.Info], [Logger.Warn],
// [Logger.Error] and their *Context variants — take a message and alternating
// key/value args, exactly like [log/slog]. The minimum level emitted is set by
// Config.ConsoleLevel (nil defaults to Info), so Debug is dropped unless
// ConsoleLevel is lowered to slog.LevelDebug. File sinks use
// Config.FileLevel (nil defaults to Debug).
//
// # Request-scoped loggers
//
// [WithLogger] carries a request-scoped [log/slog.Logger] through a
// [context.Context], and [FromContext] reads it back at downstream call sites,
// falling back to slog.Default when the context has no logger. Callers enrich
// the logger with slog's own With method before storing or emitting; keel does
// not interpret context values or inject attributes itself.
//
// # Redaction at the boundary
//
// Every rendered string — messages, attr values, and error text — passes through
// the same secret-scrubbing path before it reaches any sink: DSN passwords,
// bearer tokens, and PATs in URLs or query params are masked, and attrs whose
// key looks sensitive (token/password/secret/pat) are dropped wholesale.
// Logger.Redactor().RedactString applies the family engine to rendered errors. Redaction is applied once,
// at the log boundary, so callers never have to pre-scrub values they log.
//
// # Beyond the sinks
//
// [OperationalError] is an error type that bundles an operation name, a
// human-facing message, the underlying cause, task/log-file/line/exit-code/hint
// diagnostics, and arbitrary structured metadata into one value. It implements
// [log/slog.LogValuer], so its string content is redacted at the log boundary
// like any other logged value; reach for it only where the same multi-field
// failure context is logged repeatedly.
//
// The remaining surface hangs off [Logger]. [Logger.Header] emits a banner-only
// rule, [Logger.StartupBanner] emits a startup banner plus the structured build
// identity event, and [Logger.Section] emits section banners. [Logger.Field] and
// [Logger.Fields] emit aligned label/value rows ([FieldRow]) — these render in
// every console mode, not just plain text. [Logger.Metric] logs a metrics event,
// and [Logger.BuildIdentity] logs only the one-line build-identity record.
package log
