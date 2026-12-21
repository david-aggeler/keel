package log

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/david-aggeler/keel/internal/credentialkey"
	redacted "github.com/david-aggeler/keel/internal/redact"
	"github.com/david-aggeler/keel/log/retention"
	redaction "github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/term"
)

// Console selects the process console rendering for [New].
type Console string

const (
	// ConsoleSparseAI emits sparse JSON events used by agent-oriented runs.
	ConsoleSparseAI Console = "sparse-ai"
	// ConsolePlain emits the human-readable console formatter.
	ConsolePlain Console = "plain"
	// ConsoleJSON emits verbose JSON records to the console writer.
	ConsoleJSON Console = "json"
	// ConsoleNone disables the console sink.
	ConsoleNone Console = "none"
)

// Config holds the parameters for constructing a production logger. The zero
// value is usable: Service is blank, console verbosity defaults to Info, file
// verbosity defaults to Debug, and output goes to os.Stderr with the sparse-AI
// console and no file sinks. All fields are optional.
//
// DHF-REQ: keel/requirement-30, keel/requirement-33, keel/requirement-56, keel/requirement-200
type Config struct {
	// Redactor selects the shared family engine; nil uses redact.Default().
	// DHF-REQ: keel/requirement-210
	Redactor *redaction.Engine
	// Service is the value stamped into the "service" field of every record.
	Service string
	// ConsoleVerbosity is the minimum severity emitted to the console sink.
	// Nil -> Info.
	ConsoleVerbosity slog.Leveler
	// FileVerbosity is the minimum severity emitted to text and JSONL file
	// sinks. Nil -> Debug.
	FileVerbosity slog.Leveler
	// Console selects the console rendering. Empty → ConsoleSparseAI.
	Console Console
	// Writer is the console sink destination. Nil → os.Stderr: diagnostics
	// never default onto the payload stream. Set it to a bytes.Buffer (or any
	// io.Writer) to capture console output in tests.
	Writer io.Writer
	// WarnWriter, when non-nil, splits the console sink by severity: records
	// at Warn and above go to WarnWriter, records at Info and below go to
	// Writer. Each record reaches exactly one of the two. Nil → no split;
	// every console record goes to Writer. [ServiceProfile] sets it to
	// os.Stderr so log aggregators can tag severity by stream.
	WarnWriter io.Writer
	// TextDir, when non-empty, opens a daily human-readable .log file sink.
	TextDir string
	// JSONLDir, when non-empty, opens a daily JSON Lines .jsonl file sink.
	JSONLDir string
	// FileRetention applies an age bound at logger construction to this
	// service's daily text, daily JSONL, and per-run JSONL files, including
	// gzip-compressed forms. A value less than or equal to zero performs no
	// retention pass. Consumers that schedule retention.Apply leave this zero.
	// On Linux, active logger files are writer-locked so an external pass skips
	// them. Writer locks are no-ops on other platforms, where external retention
	// does not guarantee protection of active file paths.
	FileRetention time.Duration
	// PerRun, when true, makes JSONLDir use a per-invocation JSON Lines file
	// whose path and line counter back RunLogPath and RunLogLine. When false,
	// JSONLDir uses the daily rolling JSONL file.
	PerRun bool
	// SourceInFiles keeps automatic caller source enabled for text file sinks.
	SourceInFiles bool
	// ForceColor forces ANSI color on the console sink even when the writer is
	// not a terminal and even when NO_COLOR is set: it is the explicit
	// policy, as a --color=always flag would be. Ignored when DisableColor is
	// true. With neither set, keel/term decides from detection and environment.
	ForceColor bool
	// DisableColor suppresses ANSI color on the console sink unconditionally.
	DisableColor bool

	// ConsoleOmitKeys suppresses selected attrs from the human console sink.
	// Machine JSON logging is intentionally unaffected.
	ConsoleOmitKeys []string

	// Handlers are additional slog handlers fanned out after the built-in sinks.
	// Optional packages such as log/otel use this hook so the core log package
	// keeps its dependency surface unchanged.
	Handlers []slog.Handler

	// ChildOutputLevel is the severity at which keel/exec records a child
	// process's output lines, on both of the child's streams. Nil → Debug on
	// both. Read it back with [Logger.ChildOutputLevel].
	ChildOutputLevel slog.Leveler
	// FailureTailLines is the number of recent child output lines keel/exec
	// replays when a child fails. Zero uses keel/exec's default of 20. Values
	// from 1 through 1000 are accepted; [New] rejects all other values.
	//
	// DHF-REQ: keel/requirement-193
	FailureTailLines int
}

// Logger is keel/log's public logger. It wraps slog while owning any file sinks
// opened by [New].
//
// DHF-REQ: keel/requirement-16, keel/requirement-33
type Logger struct {
	family        *loggerFamily
	base          *slog.Logger
	closers       []io.Closer
	textLogPath   string
	jsonlLogPath  string
	runLogPath    string
	runLog        *lineCountingWriteCloser
	sourceInFiles bool
	childLevel    slog.Leveler
	failureTail   int
}

// ctxKey is the context key for storing a *slog.Logger.
type ctxKey struct{}

// WithLogger returns a child context carrying l as the request-scoped logger.
//
// DHF-REQ: keel/requirement-68
func WithLogger(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, ctxKey{}, l)
}

// FromContext returns the request-scoped logger carried by ctx, or slog.Default
// when no non-nil logger has been stored.
//
// DHF-REQ: keel/requirement-68
func FromContext(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(ctxKey{}).(*slog.Logger); ok && l != nil {
		return l
	}
	return slog.Default()
}

// DHF-REQ: keel/requirement-5, keel/requirement-20, keel/requirement-170
// replaceForOpenBrain renames "time" -> "ts" (RFC3339Nano), keeps slog-native
// uppercase levels, drops "source", and redacts rendered string values before
// they reach either the JSON or console sink.
func replaceForOpenBrain(groups []string, a slog.Attr) slog.Attr {
	if _, ok := a.Value.Any().(redacted.Value); ok {
		if isSensitiveAttrKey(a.Key) {
			a.Value = slog.StringValue("[REDACTED]")
		}
		return a
	}
	if a.Key == slog.TimeKey {
		a.Key = "ts"
		if t, ok := a.Value.Any().(time.Time); ok {
			a.Value = slog.StringValue(formatEventTime(t))
		}
		return a
	}
	if a.Key == slog.LevelKey {
		return a
	}
	if a.Key == slog.SourceKey {
		// Drop source unless we decide to add it for debug.
		return slog.Attr{}
	}
	if a.Value.Kind() == slog.KindString && isSensitiveAttrKey(a.Key) {
		a.Value = slog.StringValue("[REDACTED]")
		return a
	}
	if a.Value.Kind() == slog.KindString {
		a.Value = slog.StringValue(a.Value.String())
	}
	return a
}

// formatEventTime renders a record's event time for the machine consoles
// (json and ai). One helper keeps both modes' ts byte-compatible, so one
// parser reads the time from either. A zero time is rendered, not omitted.
//
// DHF-REQ: keel/requirement-170, keel/requirement-17
func formatEventTime(t time.Time) string {
	return t.Format(time.RFC3339Nano)
}

// DHF-REQ: keel/requirement-20, keel/requirement-206, keel/ac-1031
func replaceForOpenBrainFile(groups []string, a slog.Attr) slog.Attr {
	if a.Key == slog.SourceKey {
		return a
	}
	// Drop the proof only at JSON rendering, so slog uses its ordinary string
	// encoder rather than the proof's HTML-escaping JSON marshaler.
	return unsealProofAttr(replaceForOpenBrain(groups, a))
}

// DHF-REQ: keel/requirement-206, keel/ac-1031
func replaceForConsole(groups []string, a slog.Attr) slog.Attr {
	a = replaceForOpenBrain(groups, a)
	if isContextKey(a.Key) {
		return slog.Attr{}
	}
	return unsealProofAttr(a)
}

func isContextKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	if i := strings.LastIndexByte(key, '.'); i >= 0 {
		key = key[i+1:]
	}
	return key == "module" || key == slog.SourceKey
}

func groupedKey(groups []string, key string) string {
	if len(groups) == 0 {
		return key
	}
	parts := make([]string, 0, len(groups)+1)
	parts = append(parts, groups...)
	parts = append(parts, key)
	return strings.Join(parts, ".")
}

// isSensitiveAttrKey reports whether an attr key names a credential. The key
// is classified by its final word, never by substring, so token_kind,
// tokens_total and password_policy survive while mcp_auth_token, apiToken and
// X-Auth-Token mask. A bare "key" word is a credential only when qualified
// (api_key, private_key, …); sort_key and cache_key survive.
//
// DHF-REQ: keel/requirement-177
func isSensitiveAttrKey(key string) bool { return credentialkey.Sensitive(key) }

// New creates a production logger from the four-sink Config model.
//
// DHF-REQ: keel/requirement-16, keel/requirement-22, keel/requirement-29, keel/requirement-33, keel/requirement-56, keel/requirement-200, openbrain/requirement-602
func New(cfg Config) (*Logger, error) {
	return newLogger(cfg, time.Now, retention.Apply)
}

type retentionApplyFunc func(context.Context, retention.Policy, []retention.FileSet) retention.Report

func newLogger(cfg Config, now func() time.Time, apply retentionApplyFunc) (*Logger, error) {
	if cfg.FailureTailLines < 0 || cfg.FailureTailLines > 1000 {
		return nil, fmt.Errorf("keel/log: FailureTailLines must be between 0 and 1000: %d", cfg.FailureTailLines)
	}
	consoleVerbosity := cfg.ConsoleVerbosity
	if consoleVerbosity == nil {
		consoleVerbosity = slog.LevelInfo
	}
	fileVerbosity := cfg.FileVerbosity
	if fileVerbosity == nil {
		fileVerbosity = slog.LevelDebug
	}
	w := cfg.Writer
	if w == nil {
		// Diagnostics default to stderr; stdout is reserved for payload a
		// consumer's verb declares.
		// DHF-REQ: keel/requirement-164
		w = os.Stderr
	}

	handlers := make([]slog.Handler, 0, 3+len(cfg.Handlers))
	console := cfg.Console
	if console == "" {
		console = ConsoleSparseAI
	}
	if low := newConsoleSink(console, w, consoleVerbosity, cfg); low != nil {
		if cfg.WarnWriter != nil {
			// The split is one console sink with two destinations. It sits in
			// the handler list, below the single redaction pass the fan-out
			// applies, so both branches see the same redacted record.
			// DHF-REQ: keel/requirement-167
			low = severitySplitHandler{low: low, high: newConsoleSink(console, cfg.WarnWriter, consoleVerbosity, cfg)}
		}
		handlers = append(handlers, low)
	}

	closers := make([]io.Closer, 0, 2)
	var textLogPath string
	if cfg.TextDir != "" {
		h, path, err := newTextFileHandler(cfg.TextDir, cfg.Service, cfg.SourceInFiles, fileVerbosity)
		if err != nil {
			return nil, fmt.Errorf("keel/log: open text sink: %w", err)
		}
		handlers = append(handlers, h)
		if c, ok := h.(io.Closer); ok {
			closers = append(closers, c)
		}
		textLogPath = path
	}
	var runLogPath string
	var runLog *lineCountingWriteCloser
	if cfg.JSONLDir != "" {
		h, path, counter, err := newJSONFileHandler(cfg.JSONLDir, cfg.Service, cfg.PerRun, cfg.SourceInFiles, fileVerbosity)
		if err != nil {
			closeAll(closers)
			return nil, fmt.Errorf("keel/log: open jsonl sink: %w", err)
		}
		handlers = append(handlers, h)
		if c, ok := h.(io.Closer); ok {
			closers = append(closers, c)
		}
		runLogPath = path
		runLog = counter
	}
	mandatoryHandlers := len(handlers)

	for _, h := range cfg.Handlers {
		if h == nil {
			continue
		}

		handlers = append(handlers, h)
		if c, ok := h.(io.Closer); ok {
			closers = append(closers, c)
		}
	}
	if len(handlers) == 0 {
		handlers = append(handlers, slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{
			Level:       consoleVerbosity,
			ReplaceAttr: replaceForOpenBrain,
		}))
	}

	engine := cfg.Redactor
	if engine == nil {
		engine = redaction.Default()
	}
	family := &loggerFamily{}
	family.engine.Store(engine)
	h := multiHandler{handlers: handlers, mandatoryHandlers: mandatoryHandlers, pass: &redactionPass{family: family}}

	logger := &Logger{family: family, base: slog.New(redacted.Handler{Handler: h}).With("service", cfg.Service), closers: closers, textLogPath: textLogPath, jsonlLogPath: runLogPath, runLogPath: runLogPath, runLog: runLog, sourceInFiles: cfg.SourceInFiles, childLevel: cfg.ChildOutputLevel, failureTail: cfg.FailureTailLines}
	family.owner = logger
	for _, skipped := range engine.Skipped() {
		if skipped.Reason != "public_default" {
			logger.warnAllHandlers("redaction value not registered", "label", skipped.Label, "reason", skipped.Reason)
		}
	}
	if cfg.FileRetention > 0 {
		report := applyFileRetention(cfg, textLogPath, runLogPath, now(), apply)
		failed := 0
		for _, set := range report.Sets {
			failed += set.Failed
		}
		if failed > 0 {
			logger.warnAllHandlers("log retention", "failed", failed)
		}
	}
	return logger, nil
}

// newConsoleSink builds the console handler for one destination, or nil for
// [ConsoleNone].
func newConsoleSink(console Console, w io.Writer, level slog.Leveler, cfg Config) slog.Handler {
	switch console {
	case ConsoleNone:
		return nil
	case ConsoleJSON:
		return slog.NewJSONHandler(w, &slog.HandlerOptions{
			Level:       level,
			ReplaceAttr: replaceForConsole,
		})
	case ConsoleSparseAI:
		return newSparseAIHandler(w, level)
	default:
		return newConsoleHandler(w, level, consoleColor(w, cfg.ForceColor, cfg.DisableColor), cfg.ConsoleOmitKeys)
	}
}

// severitySplitHandler routes each record to exactly one of two console
// handlers: Warn and above to high, everything below to low.
type severitySplitHandler struct {
	low  slog.Handler
	high slog.Handler
}

func (h severitySplitHandler) pick(level slog.Level) slog.Handler {
	if level >= slog.LevelWarn {
		return h.high
	}
	return h.low
}

func (h severitySplitHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.pick(level).Enabled(ctx, level)
}

// DHF-REQ: keel/requirement-167
func (h severitySplitHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.pick(r.Level).Handle(ctx, r)
}

func (h severitySplitHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return severitySplitHandler{low: h.low.WithAttrs(attrs), high: h.high.WithAttrs(attrs)}
}

func (h severitySplitHandler) WithGroup(name string) slog.Handler {
	return severitySplitHandler{low: h.low.WithGroup(name), high: h.high.WithGroup(name)}
}

func closeAll(closers []io.Closer) {
	for i := len(closers) - 1; i >= 0; i-- {
		_ = closers[i].Close()
	}
}

func (l *Logger) slog() *slog.Logger {
	if l == nil || l.base == nil {
		return slog.Default()
	}
	return l.base
}

// Slog returns the wrapped slog logger for APIs that have not migrated yet.
func (l *Logger) Slog() *slog.Logger { return l.slog() }

// TextLogPath returns the daily text log path opened by this logger, or an
// empty string when TextDir is not configured.
//
// DHF-REQ: keel/requirement-56
func (l *Logger) TextLogPath() string {
	if l == nil {
		return ""
	}
	return l.textLogPath
}

// JSONLLogPath returns the JSONL file path opened by this logger, or an empty
// string when JSONLDir is not configured.
//
// DHF-REQ: keel/requirement-56
func (l *Logger) JSONLLogPath() string {
	if l == nil {
		return ""
	}
	return l.jsonlLogPath
}

// RunLogPath returns the JSONL run-log path selected by Config.PerRun, or the
// JSONL file path for the current logger when JSONLDir is configured.
//
// DHF-REQ: keel/requirement-19
func (l *Logger) RunLogPath() string {
	if l == nil {
		return ""
	}
	return l.runLogPath
}

// RunLogLine returns the 1-based line number of the last JSONL record written
// by this logger. It returns zero when no JSONL sink is configured or no record
// has been written yet.
//
// DHF-REQ: keel/requirement-19
func (l *Logger) RunLogLine() int {
	if l == nil || l.runLog == nil {
		return 0
	}
	return l.runLog.Line()
}

// ChildOutputLevel returns Config.ChildOutputLevel as given to [New]: the
// severity keel/exec uses for a child's output lines. Nil means the field was
// not set and keel/exec records them at Debug.
//
// DHF-REQ: keel/requirement-167
func (l *Logger) ChildOutputLevel() slog.Leveler {
	if l == nil {
		return nil
	}
	return l.childLevel
}

// FailureTailLines returns Config.FailureTailLines as given to [New]. Zero
// means keel/exec uses its default of 20 lines.
//
// DHF-REQ: keel/requirement-193
func (l *Logger) FailureTailLines() int {
	if l == nil {
		return 0
	}
	return l.failureTail
}

// Log emits a record at level with ctx.
func (l *Logger) Log(ctx context.Context, level slog.Level, msg string, args ...any) {
	l.slog().Log(ctx, level, msg, l.argsWithAutoSource(args)...)
}

// Debug emits a DEBUG record.
func (l *Logger) Debug(msg string, args ...any) { l.slog().Debug(msg, l.argsWithAutoSource(args)...) }

// Info emits an INFO record.
func (l *Logger) Info(msg string, args ...any) { l.slog().Info(msg, l.argsWithAutoSource(args)...) }

// Warn emits a WARN record.
func (l *Logger) Warn(msg string, args ...any) { l.slog().Warn(msg, l.argsWithAutoSource(args)...) }

// warnAllHandlers records a mandatory construction warning even when a sink's
// configured verbosity is stricter than Warn.
func (l *Logger) warnAllHandlers(msg string, args ...any) {
	record := slog.NewRecord(time.Now(), slog.LevelWarn, msg, 0)
	record.Add(l.argsWithAutoSource(args)...)
	handler := l.slog().Handler()
	if trusted, ok := handler.(redacted.Handler); ok {
		handler = trusted.Handler
	}
	if fanout, ok := handler.(interface {
		handleAll(context.Context, slog.Record) error
	}); ok {
		_ = fanout.handleAll(context.Background(), record)
		return
	}
	_ = handler.Handle(context.Background(), record)
}

// Error emits an ERROR record.
func (l *Logger) Error(msg string, args ...any) { l.slog().Error(msg, l.argsWithAutoSource(args)...) }

// DebugContext emits a DEBUG record with ctx.
func (l *Logger) DebugContext(ctx context.Context, msg string, args ...any) {
	l.slog().DebugContext(ctx, msg, l.argsWithAutoSource(args)...)
}

// InfoContext emits an INFO record with ctx.
func (l *Logger) InfoContext(ctx context.Context, msg string, args ...any) {
	l.slog().InfoContext(ctx, msg, l.argsWithAutoSource(args)...)
}

// WarnContext emits a WARN record with ctx.
func (l *Logger) WarnContext(ctx context.Context, msg string, args ...any) {
	l.slog().WarnContext(ctx, msg, l.argsWithAutoSource(args)...)
}

// ErrorContext emits an ERROR record with ctx.
func (l *Logger) ErrorContext(ctx context.Context, msg string, args ...any) {
	l.slog().ErrorContext(ctx, msg, l.argsWithAutoSource(args)...)
}

// With returns a logger carrying the supplied attrs.
func (l *Logger) With(args ...any) *Logger {
	return &Logger{family: l.family, base: l.slog().With(args...), closers: l.closers, textLogPath: l.textLogPath, jsonlLogPath: l.jsonlLogPath, runLogPath: l.runLogPath, runLog: l.runLog, sourceInFiles: l.sourceInFiles, childLevel: l.childLevel, failureTail: l.failureTail}
}

// WithGroup returns a logger that groups subsequent attrs under name.
func (l *Logger) WithGroup(name string) *Logger {
	return &Logger{family: l.family, base: l.slog().WithGroup(name), closers: l.closers, textLogPath: l.textLogPath, jsonlLogPath: l.jsonlLogPath, runLogPath: l.runLogPath, runLog: l.runLog, sourceInFiles: l.sourceInFiles, childLevel: l.childLevel, failureTail: l.failureTail}
}

// Event emits an INFO record with event_type set to verb.
func (l *Logger) Event(verb, msg string, fields ...any) {
	args := append([]any{"event_type", verb}, fields...)
	l.slog().Info(msg, l.argsWithAutoSource(args)...)
}

// DHF-REQ: keel/requirement-20
func (l *Logger) argsWithAutoSource(args []any) []any {
	if l == nil || !l.sourceInFiles {
		return args
	}
	_, file, line, ok := runtime.Caller(2)
	if !ok || file == "" {
		return args
	}
	out := make([]any, 0, len(args)+2)
	out = append(out, args...)
	out = append(out, slog.SourceKey, filepath.Base(file)+":"+fmt.Sprintf("%d", line))
	return out
}

// Header emits a ruled banner only, rendered per console mode.
func (l *Logger) Header(title string, version string) { header(l.slog(), title, version) }

// BuildIdentity emits a startup banner and a structured build identity record.
//
// DHF-REQ: keel/requirement-32
func (l *Logger) BuildIdentity(title, version, gitCommit string) {
	buildIdentity(l.slog(), title, version, gitCommit)
}

// Section emits a ruled section banner, rendered per console mode.
func (l *Logger) Section(name string) { section(l.slog(), name) }

// Field emits one aligned label/value row.
func (l *Logger) Field(label string, value any) { l.Fields([]FieldRow{{Label: label, Value: value}}) }

// Fields emits aligned label/value rows.
func (l *Logger) Fields(rows []FieldRow) { fields(l.slog(), rows) }

// Emit logs a metrics event at Info level.
func (l *Logger) Emit(event string, attrs ...slog.Attr) { emit(l.slog(), event, attrs...) }

// LogBuildIdentity logs a single build identity record.
func (l *Logger) LogBuildIdentity(version, gitCommit string) {
	logBuildIdentity(l.slog(), version, gitCommit)
}

// StartDailyBuildIdentity starts the daily build-identity heartbeat for this
// logger. The goroutine exits when ctx is canceled.
//
// DHF-REQ: keel/requirement-56
func (l *Logger) StartDailyBuildIdentity(ctx context.Context, version, gitCommit string) {
	startDailyBuildIdentity(ctx, l.slog(), version, gitCommit)
}

// Close releases file sinks opened by New.
func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	var err error
	for _, c := range l.closers {
		err = errors.Join(err, c.Close())
	}
	l.closers = nil
	return err
}

type redactionPass struct {
	snapshot bool
	family   *loggerFamily
	engine   *redaction.Engine
	scans    atomic.Uint64
	after    func()
}

func (p *redactionPass) scan(s string) string {
	if p != nil && p.snapshot {
		return s
	}
	if p != nil {
		p.scans.Add(1)
	}
	if p != nil && p.engine != nil {
		return p.engine.RedactString(s)
	}
	if p != nil && p.family != nil {
		return p.family.engine.Load().RedactString(s)
	}
	return redactString(s)
}

type boundCache struct {
	mu     sync.Mutex
	engine *redaction.Engine
	attrs  []slog.Attr
}

type boundStep struct {
	cache *boundCache
	attrs []slog.Attr
	group string
}

type multiHandler struct {
	bound             []boundStep
	pass              *redactionPass
	handlers          []slog.Handler
	mandatoryHandlers int
}

func (h multiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for i, handler := range h.handlers {
		handler = h.derivedHandler(handler, i)
		if handler.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (h multiHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.handle(ctx, r, false)
}

func (h multiHandler) handleAll(ctx context.Context, r slog.Record) error {
	return h.handle(ctx, r, true)
}

func (h multiHandler) handle(ctx context.Context, r slog.Record, all bool) error {
	if !all && !h.Enabled(ctx, r.Level) {
		return nil
	}
	r = h.pass.record(r)
	if h.pass != nil && h.pass.after != nil {
		h.pass.after()
	}
	var err error
	for i, handler := range h.handlers {
		handler = h.derivedHandler(handler, i)
		if all && i < h.mandatoryHandlers || handler.Enabled(ctx, r.Level) {
			record := r
			if i >= h.mandatoryHandlers {
				record = unsealRecord(r)
				if ctx.Value(failureContextKey{}) == true {
					filtered := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
					record.Attrs(func(a slog.Attr) bool {
						if a.Key != "root_cause" {
							filtered.AddAttrs(a)
						}
						return true
					})
					record = filtered
				}
			}

			err = errors.Join(err, handler.Handle(ctx, record))
		}
	}
	return err
}

func (h multiHandler) derivedHandler(handler slog.Handler, i int) slog.Handler {
	for _, step := range h.bound {
		if step.group != "" {
			handler = handler.WithGroup(step.group)
		} else {
			step.cache.mu.Lock()
			engine := h.Redactor()
			if step.cache.engine != engine {
				step.cache.attrs = h.pass.attrs(step.attrs)
				step.cache.engine = engine
			}
			values := slicesClone(step.cache.attrs)
			step.cache.mu.Unlock()
			if i >= h.mandatoryHandlers {
				for j := range values {
					values[j] = unsealAttr(values[j])
				}
			}
			handler = handler.WithAttrs(values)
		}
	}
	return handler
}

func (h multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	attrs = snapshotBoundAttrs(attrs)
	h.bound = append(slicesClone(h.bound), boundStep{attrs: attrs, cache: &boundCache{engine: h.Redactor(), attrs: h.pass.attrs(attrs)}})
	return h
}

// snapshotBoundAttrs captures application renderings at binding time, including
// those nested in groups. Keep the unredacted snapshot so later registrations
// can mask it without evaluating the bound values again.
// DHF-REQ: keel/requirement-210
func snapshotBoundAttrs(attrs []slog.Attr) []slog.Attr {
	snapshot := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		attr.Value = attr.Value.Resolve()
		if attr.Value.Kind() == slog.KindGroup {
			attr.Value = slog.GroupValue(snapshotBoundAttrs(attr.Value.Group())...)
		} else if attr.Value.Kind() == slog.KindAny {
			attr = (&redactionPass{snapshot: true}).attr(attr)
		}
		snapshot[i] = attr
	}
	return snapshot
}

func (h multiHandler) WithGroup(name string) slog.Handler {
	if name != "" {
		h.bound = append(slicesClone(h.bound), boundStep{group: name})
	}
	return h
}
func (h multiHandler) Redactor() *redaction.Engine {
	if h.pass != nil && h.pass.family != nil {
		return h.pass.family.engine.Load()
	}
	return redaction.Default()
}
func (h multiHandler) FamilyLogger() *Logger {
	if h.pass != nil && h.pass.family != nil {
		return h.pass.family.owner
	}
	return nil
}

// Remove the internal proof at the external handler boundary without another
// engine invocation. Built-in sinks keep it until their rendering step.
// DHF-REQ: keel/requirement-206
func unsealRecord(r slog.Record) slog.Record {
	next := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		next.AddAttrs(unsealAttr(a))
		return true
	})
	return next
}

// unsealProofAttr removes string proofs while retaining checked sink renderings.
func unsealProofAttr(a slog.Attr) slog.Attr {
	if text, ok := a.Value.Any().(redacted.Value); ok {
		a.Value = slog.StringValue(text.String())
	} else if a.Value.Kind() == slog.KindGroup {
		attrs := a.Value.Group()
		values := make([]slog.Attr, len(attrs))
		for i, attr := range attrs {
			values[i] = unsealProofAttr(attr)
		}
		a.Value = slog.GroupValue(values...)
	}
	return a
}

func unsealAttr(a slog.Attr) slog.Attr {
	if checked, ok := a.Value.Any().(checkedValue); ok {
		a.Value = checked.original
		return a
	}
	if text, ok := a.Value.Any().(redacted.Value); ok {
		a.Value = slog.StringValue(text.String())
	} else if a.Value.Kind() == slog.KindGroup {
		attrs := a.Value.Group()
		values := make([]slog.Attr, len(attrs))
		for i, attr := range attrs {
			values[i] = unsealAttr(attr)
		}
		a.Value = slog.GroupValue(values...)
	}
	return a
}

// DHF-REQ: keel/requirement-16, keel/requirement-22
func (p *redactionPass) record(r slog.Record) slog.Record {
	r = r.Clone()
	r.Message = p.scan(r.Message)
	attrs := make([]slog.Attr, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, p.attr(a))
		return true
	})
	r = slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.AddAttrs(attrs...)
	return r
}

func (p *redactionPass) attrs(attrs []slog.Attr) []slog.Attr {
	if len(attrs) == 0 {
		return attrs
	}
	redacted := make([]slog.Attr, 0, len(attrs))
	for _, attr := range attrs {
		redacted = append(redacted, p.attr(attr))
	}
	return redacted
}

func (p *redactionPass) attr(a slog.Attr) (result slog.Attr) {
	result = a
	defer func() {
		if recover() != nil {
			result.Value = slog.StringValue("[REDACTED:render_error]")
		}
	}()
	v := a.Value
	for depth := 0; v.Kind() == slog.KindLogValuer; depth++ {
		if depth >= 100 {
			panic("LogValue recursion")
		}
		v = v.LogValuer().LogValue()
	}
	a.Value = p.value(a.Key, v)
	return a
}

func redactValue(key string, v slog.Value) slog.Value { return (*redactionPass)(nil).value(key, v) }
func (p *redactionPass) value(key string, v slog.Value) slog.Value {
	if _, ok := v.Any().(redacted.Value); ok {
		if isSensitiveAttrKey(key) {
			return slog.StringValue("[REDACTED]")
		}
		return v
	}
	if (v.Kind() == slog.KindString || v.Kind() == slog.KindAny) && isSensitiveAttrKey(key) {
		return slog.StringValue("[REDACTED]")
	}
	if v.Kind() == slog.KindString {
		return slog.StringValue(p.scan(v.String()))
	}
	if v.Kind() == slog.KindGroup {
		attrs := append([]slog.Attr(nil), v.Group()...)
		for i := range attrs {
			attrs[i] = p.attr(attrs[i])
		}
		return slog.GroupValue(attrs...)
	}
	if v.Kind() == slog.KindAny {
		return p.checkAny(v)
	}
	return v
}

type sparseAIHandler struct {
	mu     *sync.Mutex
	w      io.Writer
	level  slog.Leveler
	attrs  []slog.Attr
	groups []string
}

func newSparseAIHandler(w io.Writer, level slog.Leveler) slog.Handler {
	return &sparseAIHandler{mu: &sync.Mutex{}, w: w, level: level}
}

func (h *sparseAIHandler) Enabled(_ context.Context, level slog.Level) bool {
	min := slog.LevelInfo
	if h.level != nil {
		min = h.level.Level()
	}
	return level >= min
}

// Handle writes one {ts, level, event, message, fields} event per line. ts is
// the record's event time and comes first on every event, banners included.
//
// DHF-REQ: keel/requirement-17, keel/requirement-20, keel/requirement-170
func (h *sparseAIHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make([]slog.Attr, 0, len(h.attrs)+r.NumAttrs())
	attrs = append(attrs, h.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a)
		return true
	})

	event := "log"
	fields := make(map[string]any)
	for _, attr := range attrs {
		attr = replaceForOpenBrain(h.groups, attr)
		if attr.Equal(slog.Attr{}) || attr.Key == "" || attr.Key == "module" {
			continue
		}
		if attr.Key == "banner" && event == "log" {
			if attr.Value.Kind() == slog.KindString && strings.TrimSpace(attr.Value.String()) != "" {
				event = attr.Value.String()
			}
			continue
		}
		if attr.Key == "event_type" {
			if attr.Value.Kind() == slog.KindString && strings.TrimSpace(attr.Value.String()) != "" {
				event = attr.Value.String()
			}
			continue
		}
		fields[attr.Key] = sparseFieldValue(attr.Value)
	}

	payload := struct {
		TS      string         `json:"ts"`
		Level   string         `json:"level"`
		Event   string         `json:"event"`
		Message string         `json:"message"`
		Fields  map[string]any `json:"fields"`
	}{
		TS:      formatEventTime(r.Time),
		Level:   r.Level.String(),
		Event:   event,
		Message: r.Message,
		Fields:  fields,
	}

	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return err
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.w.Write(b.Bytes())
	return err
}

func (h *sparseAIHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := h.clone()
	next.attrs = slicesClone(h.attrs)
	for _, attr := range attrs {
		attr = replaceForOpenBrain(h.groups, attr)
		if attr.Equal(slog.Attr{}) || attr.Key == "" {
			continue
		}
		next.attrs = append(next.attrs, attr)
	}
	return next
}

func (h *sparseAIHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := h.clone()
	next.groups = append(slicesClone(h.groups), name)
	return next
}

func (h *sparseAIHandler) clone() *sparseAIHandler {
	return &sparseAIHandler{
		mu:     h.mu,
		w:      h.w,
		level:  h.level,
		attrs:  h.attrs,
		groups: h.groups,
	}
}

func sparseFieldValue(v slog.Value) any {
	if checked, ok := v.Any().(checkedValue); ok {
		return json.RawMessage(checked.json)
	}
	if text, ok := v.Any().(redacted.Value); ok {
		return text.String()
	}
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return v.String()
	case slog.KindBool:
		return v.Bool()
	case slog.KindDuration:
		return v.Duration().String()
	case slog.KindFloat64:
		return v.Float64()
	case slog.KindInt64:
		return v.Int64()
	case slog.KindTime:
		return v.Time().Format(time.RFC3339Nano)
	case slog.KindUint64:
		return v.Uint64()
	case slog.KindGroup:
		attrs := v.Group()
		out := make(map[string]any, len(attrs))
		for _, attr := range attrs {
			attr = replaceForOpenBrain(nil, attr)
			if attr.Equal(slog.Attr{}) || attr.Key == "" {
				continue
			}
			out[attr.Key] = sparseFieldValue(attr.Value)
		}
		return out
	default:
		return fmt.Sprint(v.Any())
	}
}

type consoleHandler struct {
	mu     *sync.Mutex
	w      io.Writer
	level  slog.Leveler
	color  bool
	omit   map[string]struct{}
	attrs  []slog.Attr
	groups []string
}

func newConsoleHandler(w io.Writer, level slog.Leveler, color bool, omitKeys []string) slog.Handler {
	return &consoleHandler{mu: &sync.Mutex{}, w: w, level: level, color: color, omit: omitKeySet(omitKeys)}
}

func (h *consoleHandler) Enabled(_ context.Context, level slog.Level) bool {
	min := slog.LevelInfo
	if h.level != nil {
		min = h.level.Level()
	}
	return level >= min
}

// DHF-REQ: openbrain/requirement-151, openbrain/requirement-152, keel/requirement-20, keel/requirement-103, keel/requirement-148
func (h *consoleHandler) Handle(_ context.Context, r slog.Record) error {
	boundAttrs := slicesClone(h.attrs)
	recordAttrs := make([]slog.Attr, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		recordAttrs = append(recordAttrs, a)
		return true
	})

	var b strings.Builder
	if h.writeBanner(&b, r, boundAttrs, recordAttrs) {
		h.mu.Lock()
		defer h.mu.Unlock()
		_, err := io.WriteString(h.w, b.String())
		return err
	}
	writeConsoleTimestamp(&b, r.Time, h.color)
	b.WriteByte(' ')
	writeConsoleLevel(&b, r.Level, h.color)
	b.WriteString("  ")
	message, skipKeys := h.consoleMessage(r.Message, boundAttrs, recordAttrs)
	rendered := message
	b.WriteString(rendered)
	// The two-space run above is the whole level-to-body separator. Each
	// attribute normally supplies its own leading space to separate it from
	// what precedes it, but on an attrs-only record nothing precedes the
	// first attribute, so that space would widen the separator to three.
	// keel/requirement-148: the first body element writes no leading space
	// when the message rendered empty.
	needSpace := rendered != ""
	for _, attr := range boundAttrs {
		attr = replaceForOpenBrain(h.groups, attr)
		key := attr.Key
		if attr.Equal(slog.Attr{}) || attr.Key == "" || isContextKey(key) || h.omits(key) || skipKeys[key] {
			continue
		}
		if needSpace {
			b.WriteByte(' ')
		}
		needSpace = true
		writeConsoleAttrKey(&b, key, h.color)
		b.WriteByte('=')
		b.WriteString(formatConsoleValueColor(attr.Value, h.color))
	}
	for _, attr := range recordAttrs {
		attr = replaceForOpenBrain(h.groups, attr)
		key := groupedKey(h.groups, attr.Key)
		if attr.Equal(slog.Attr{}) || attr.Key == "" || isContextKey(attr.Key) || h.omits(key) || skipKeys[key] {
			continue
		}
		if needSpace {
			b.WriteByte(' ')
		}
		needSpace = true
		writeConsoleAttrKey(&b, key, h.color)
		b.WriteByte('=')
		b.WriteString(formatConsoleValueColor(attr.Value, h.color))
	}
	b.WriteByte('\n')

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.w, b.String())
	return err
}

func (h *consoleHandler) writeBanner(b *strings.Builder, r slog.Record, boundAttrs []slog.Attr, recordAttrs []slog.Attr) bool {
	banner := bannerAttr(h.groups, boundAttrs, recordAttrs)
	switch banner {
	case "header":
		title := bannerText("title", h.groups, boundAttrs, recordAttrs)
		version := bannerText("version", h.groups, boundAttrs, recordAttrs)
		if version != "" {
			title = strings.TrimSpace(title + " " + version)
		}
		writeConsoleBannerLine(b, r.Time, r.Level, h.color, headerRule)
		writeConsoleBannerLine(b, r.Time, r.Level, h.color, title)
		writeConsoleBannerLine(b, r.Time, r.Level, h.color, headerRule)
		return true
	case "section":
		name := bannerText("name", h.groups, boundAttrs, recordAttrs)
		writeConsoleBannerLine(b, r.Time, r.Level, h.color, sectionRule)
		writeConsoleBannerLine(b, r.Time, r.Level, h.color, name)
		return true
	default:
		return false
	}
}

func writeConsoleBannerLine(b *strings.Builder, t time.Time, level slog.Level, color bool, msg string) {
	writeConsoleTimestamp(b, t, color)
	b.WriteByte(' ')
	writeConsoleLevel(b, level, color)
	b.WriteString("  ")
	b.WriteString(msg)
	b.WriteByte('\n')
}

func bannerAttr(groups []string, boundAttrs []slog.Attr, recordAttrs []slog.Attr) string {
	for _, attrs := range [][]slog.Attr{boundAttrs, recordAttrs} {
		for _, attr := range attrs {
			attr = replaceForOpenBrain(groups, attr)
			if attr.Key == "banner" && attr.Value.Kind() == slog.KindString {
				return attr.Value.String()
			}
		}
	}
	return ""
}

func bannerText(key string, groups []string, boundAttrs []slog.Attr, recordAttrs []slog.Attr) string {
	for _, attrs := range [][]slog.Attr{boundAttrs, recordAttrs} {
		for _, attr := range attrs {
			attr = replaceForOpenBrain(groups, attr)
			if attr.Key == key && attr.Value.Kind() == slog.KindString {
				return attr.Value.String()
			}
		}
	}
	return ""
}

func (h *consoleHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := h.clone()
	next.attrs = slicesClone(h.attrs)
	for _, attr := range attrs {
		attr = replaceForOpenBrain(nil, attr)
		attr.Key = groupedKey(h.groups, attr.Key)
		key := attr.Key
		if attr.Equal(slog.Attr{}) || attr.Key == "" || isContextKey(attr.Key) || next.omits(key) {
			continue
		}
		next.attrs = append(next.attrs, attr)
	}
	return next
}

func (h *consoleHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := h.clone()
	next.groups = append(slicesClone(h.groups), name)
	return next
}

func (h *consoleHandler) clone() *consoleHandler {
	return &consoleHandler{
		mu:     h.mu,
		w:      h.w,
		level:  h.level,
		color:  h.color,
		omit:   h.omit,
		attrs:  h.attrs,
		groups: h.groups,
	}
}

func (h *consoleHandler) omits(key string) bool {
	if h == nil || h.omit == nil {
		return false
	}
	_, ok := h.omit[key]
	return ok
}

func (h *consoleHandler) consoleMessage(msg string, boundAttrs []slog.Attr, recordAttrs []slog.Attr) (string, map[string]bool) {
	skip := map[string]bool{}
	progressName, ok := strings.CutSuffix(msg, " progress")
	if !ok || strings.TrimSpace(progressName) == "" {
		return msg, skip
	}
	detail := ""
	for _, attr := range boundAttrs {
		attr = replaceForOpenBrain(nil, attr)
		key := attr.Key
		switch attr.Key {
		case "detail":
			if attr.Value.Kind() == slog.KindString {
				detail = attr.Value.String()
			} else {
				detail = formatConsoleValue(attr.Value)
			}
			skip[key] = true
		case "event_type":
			skip[key] = true
		}
	}
	for _, attr := range recordAttrs {
		attr = replaceForOpenBrain(h.groups, attr)
		key := groupedKey(h.groups, attr.Key)
		switch attr.Key {
		case "detail":
			if attr.Value.Kind() == slog.KindString {
				detail = attr.Value.String()
			} else {
				detail = formatConsoleValue(attr.Value)
			}
			skip[key] = true
		case "event_type":
			skip[key] = true
		}
	}
	if strings.TrimSpace(detail) == "" {
		return msg, skip
	}
	return progressName + " detail: " + detail, skip
}

func omitKeySet(keys []string) map[string]struct{} {
	if len(keys) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key != "" {
			out[key] = struct{}{}
		}
	}
	return out
}

func slicesClone[S ~[]E, E any](in S) S {
	if in == nil {
		return nil
	}
	out := make(S, len(in))
	copy(out, in)
	return out
}

// DHF-REQ: keel/requirement-20
func consoleLevel(level slog.Level) string {
	switch {
	case level >= slog.LevelError:
		return "ERROR"
	case level >= slog.LevelWarn:
		return "WARN"
	case level <= slog.LevelDebug:
		return "DEBUG"
	default:
		return "INFO"
	}
}

// writeConsoleTimestamp opens every human console line, banners included,
// with the record's event time. No profile or color setting skips it.
//
// DHF-REQ: keel/requirement-170
func writeConsoleTimestamp(b *strings.Builder, t time.Time, color bool) {
	if color {
		b.WriteString("\x1b[90m")
	}
	b.WriteString(t.Format("15:04:05"))
	if color {
		b.WriteString("\x1b[0m")
	}
}

// writeConsoleLevel writes the record's level label directly after the event
// time on every human console line, at every verbosity.
//
// DHF-REQ: keel/requirement-171
func writeConsoleLevel(b *strings.Builder, level slog.Level, color bool) {
	tag := consoleLevel(level)
	if color {
		b.WriteString(levelColor(level))
	}
	b.WriteString(tag)
	if color {
		b.WriteString("\x1b[0m")
	}
}

// DHF-REQ: keel/requirement-103
func writeConsoleAttrKey(b *strings.Builder, key string, color bool) {
	if color {
		b.WriteString("\x1b[36m")
	}
	b.WriteString(key)
	if color {
		b.WriteString("\x1b[0m")
	}
}

func levelColor(level slog.Level) string {
	switch {
	case level >= slog.LevelError:
		return "\x1b[31m"
	case level >= slog.LevelWarn:
		return "\x1b[33m"
	case level <= slog.LevelDebug:
		return "\x1b[37m"
	default:
		return "\x1b[32m"
	}
}

// consoleColor asks keel/term whether the console writer may carry color. keel/log
// holds no color opinion of its own: DisableColor and ForceColor become the
// explicit [term.ColorPolicy], so ForceColor beats NO_COLOR and DisableColor
// beats both. A writer that is not an *os.File is never a terminal. The file
// sits in the probe's stdout slot only because a probe answers per stream;
// keel/term reads nothing else from that choice for Color.
func consoleColor(w io.Writer, force bool, disable bool) bool {
	policy := term.ColorAuto
	switch {
	case disable:
		policy = term.ColorNever
	case force:
		policy = term.ColorAlways
	}
	f, _ := w.(*os.File)
	return term.New(term.Config{
		Stream: term.Stdout,
		Color:  policy,
		Probe:  term.FileProbe(nil, f, nil),
	}).Color()
}

func formatConsoleValue(v slog.Value) string {
	if checked, ok := v.Any().(checkedValue); ok {
		return checked.text
	}
	if text, ok := v.Any().(redacted.Value); ok {
		return text.String()
	}
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return v.String()
	case slog.KindTime:
		return v.Time().Format(time.RFC3339Nano)
	case slog.KindDuration:
		return v.Duration().String()
	case slog.KindGroup:
		attrs := v.Group()
		parts := make([]string, 0, len(attrs))
		for _, attr := range attrs {
			if attr.Key == "" {
				continue
			}
			parts = append(parts, attr.Key+"="+formatConsoleValue(attr.Value))
		}
		return "{" + strings.Join(parts, " ") + "}"
	default:
		return fmt.Sprint(v.Any())
	}
}

// DHF-REQ: keel/requirement-103
func formatConsoleValueColor(v slog.Value, color bool) string {
	out := formatConsoleValue(v)
	if !color {
		return out
	}
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindInt64, slog.KindUint64, slog.KindFloat64:
		return "\x1b[33m" + out + "\x1b[0m"
	case slog.KindBool:
		return "\x1b[35m" + out + "\x1b[0m"
	case slog.KindDuration:
		return "\x1b[32m" + out + "\x1b[0m"
	default:
		return out
	}
}

type humanFileHandler struct {
	mu     *sync.Mutex
	w      io.Writer
	level  slog.Leveler
	attrs  []slog.Attr
	groups []string
	source bool
}

func newJSONFileHandler(dir string, service string, perRun bool, source bool, level slog.Leveler) (slog.Handler, string, *lineCountingWriteCloser, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, "", nil, err
	}
	path := jsonLogPath(dir, service)
	flag := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if perRun {
		path = perRunJSONLogPath(dir, service)
		flag = os.O_CREATE | os.O_WRONLY | os.O_EXCL
	}
	f, err := os.OpenFile(path, flag, 0o600)
	if err != nil {
		return nil, "", nil, err
	}
	if err := retention.LockWriter(f); err != nil {
		_ = f.Close()
		return nil, "", nil, fmt.Errorf("lock writer: %w", err)
	}
	w := &lineCountingWriteCloser{WriteCloser: f}
	return &jsonFileHandler{
		Handler: slog.NewJSONHandler(w, &slog.HandlerOptions{
			AddSource:   source,
			Level:       level,
			ReplaceAttr: replaceForOpenBrainFile,
		}),
		close: w.Close,
	}, path, w, nil
}

type lineCountingWriteCloser struct {
	io.WriteCloser
	mu    sync.Mutex
	lines int
}

// DHF-REQ: keel/requirement-19
func (w *lineCountingWriteCloser) Write(p []byte) (int, error) {
	n, err := w.WriteCloser.Write(p)
	w.mu.Lock()
	w.lines += bytes.Count(p[:n], []byte{'\n'})
	w.mu.Unlock()
	return n, err
}

func (w *lineCountingWriteCloser) Line() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lines
}

type jsonFileHandler struct {
	slog.Handler
	close func() error
}

func (h *jsonFileHandler) Close() error {
	if h.close == nil {
		return nil
	}
	return h.close()
}

func newTextFileHandler(dir string, service string, source bool, level slog.Leveler) (slog.Handler, string, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, "", err
	}
	path := textLogPath(dir, service)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, "", err
	}
	if err := retention.LockWriter(f); err != nil {
		_ = f.Close()
		return nil, "", fmt.Errorf("lock writer: %w", err)
	}
	return &humanFileHandler{mu: &sync.Mutex{}, w: f, level: level, source: source}, path, nil
}

func (h *humanFileHandler) Enabled(_ context.Context, level slog.Level) bool {
	min := slog.LevelDebug
	if h.level != nil {
		min = h.level.Level()
	}
	return level >= min
}

// DHF-REQ: openbrain/requirement-152, keel/requirement-20, keel/requirement-148
func (h *humanFileHandler) Handle(_ context.Context, r slog.Record) error {
	boundAttrs := slicesClone(h.attrs)
	recordAttrs := make([]slog.Attr, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		recordAttrs = append(recordAttrs, a)
		return true
	})
	source := sourceFromAttrs(nil, boundAttrs)
	if source == "" {
		source = sourceFromAttrs(h.groups, recordAttrs)
	}
	if source == "" && h.source {
		source = sourceFromPC(r.PC)
	}
	if source == "" {
		source = serviceFromAttrs(boundAttrs)
		if source == "" {
			source = serviceFromAttrs(recordAttrs)
		}
	}

	var b strings.Builder
	b.WriteString(r.Time.Format("2006-01-02 15:04:05.000"))
	b.WriteByte('\t')
	b.WriteString(consoleLevel(r.Level))
	b.WriteByte('\t')
	b.WriteString(fmt.Sprintf("%-26s", source))
	b.WriteByte('\t')
	rendered := r.Message
	b.WriteString(rendered)
	// The tab above is the whole source-to-body separator; see the matching
	// comment in consoleHandler.Handle. keel/requirement-148.
	needSpace := rendered != ""
	for _, attr := range boundAttrs {
		attr = replaceForOpenBrain(nil, attr)
		key := attr.Key
		if attr.Equal(slog.Attr{}) || attr.Key == "" || attr.Key == "service" {
			continue
		}
		if needSpace {
			b.WriteByte(' ')
		}
		needSpace = true
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(formatConsoleValue(attr.Value))
	}
	for _, attr := range recordAttrs {
		attr = replaceForOpenBrain(h.groups, attr)
		key := groupedKey(h.groups, attr.Key)
		if attr.Equal(slog.Attr{}) || attr.Key == "" || attr.Key == "service" {
			continue
		}
		if needSpace {
			b.WriteByte(' ')
		}
		needSpace = true
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(formatConsoleValue(attr.Value))
	}
	b.WriteByte('\n')

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.w, b.String())
	return err
}

func (h *humanFileHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := h.clone()
	next.attrs = slicesClone(h.attrs)
	for _, attr := range attrs {
		attr = replaceForOpenBrain(nil, attr)
		attr.Key = groupedKey(h.groups, attr.Key)
		next.attrs = append(next.attrs, attr)
	}
	return next
}

func (h *humanFileHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := h.clone()
	next.groups = append(slicesClone(h.groups), name)
	return next
}

// Close closes the underlying log file. Clones produced by WithAttrs/WithGroup
// share the same file, so a single Close on any of them releases the descriptor
// for all. Safe to call once at the end of an invocation; handlers must not be
// used afterward.
//
// DHF-REQ: openbrain/requirement-152, keel/requirement-20
func (h *humanFileHandler) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := h.w.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

func (h *humanFileHandler) clone() *humanFileHandler {
	return &humanFileHandler{
		mu:     h.mu,
		w:      h.w,
		level:  h.level,
		attrs:  h.attrs,
		groups: h.groups,
		source: h.source,
	}
}

// DHF-REQ: keel/requirement-20
func sourceFromAttrs(groups []string, attrs []slog.Attr) string {
	for _, attr := range attrs {
		attr.Value = attr.Value.Resolve()
		if isContextKey(attr.Key) && attr.Value.Kind() == slog.KindString {
			return attr.Value.String()
		}
		if attr.Value.Kind() == slog.KindGroup {
			if source := sourceFromAttrs(append(slicesClone(groups), attr.Key), attr.Value.Group()); source != "" {
				return source
			}
		}
	}
	return ""
}

func serviceFromAttrs(attrs []slog.Attr) string {
	for _, attr := range attrs {
		attr = replaceForOpenBrain(nil, attr)
		if attr.Key == "service" && attr.Value.Kind() == slog.KindString {
			return attr.Value.String()
		}
	}
	return ""
}

func sourceFromPC(pc uintptr) string {
	if pc == 0 {
		return ""
	}
	frames := runtime.CallersFrames([]uintptr{pc})
	frame, _ := frames.Next()
	if frame.File == "" {
		return ""
	}
	return filepath.Base(frame.File) + ":" + fmt.Sprintf("%d", frame.Line)
}

// DHF-REQ: openbrain/requirement-152, keel/requirement-20
func textLogPath(dir string, service string) string {
	return filepath.Join(dir, safeLogService(service)+"-"+time.Now().Format("2006-01-02")+".log")
}

// DHF-REQ: openbrain/change_request-441, keel/requirement-20
func jsonLogPath(dir string, service string) string {
	return filepath.Join(dir, safeLogService(service)+"-"+time.Now().Format("2006-01-02")+".jsonl")
}

// DHF-REQ: keel/requirement-19, keel/requirement-20, keel/requirement-200
func perRunJSONLogPath(dir string, service string) string {
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	return filepath.Join(dir, safeLogService(service)+"-"+stamp+"-"+strconv.Itoa(os.Getpid())+".jsonl")
}

// DHF-REQ: keel/requirement-175, keel/requirement-200
func applyFileRetention(cfg Config, activeTextPath, activeJSONLPath string, now time.Time, apply retentionApplyFunc) retention.Report {
	service := safeLogService(cfg.Service)
	sets := make([]retention.FileSet, 0, 3)
	if cfg.TextDir != "" {
		sets = append(sets, retention.FileSet{
			Name:  "daily-text",
			Dir:   cfg.TextDir,
			Match: excludingActiveLog(dailyLogMatch(service, ".log", now), activeTextPath),
		})
	}
	if cfg.JSONLDir != "" {
		dailyActivePath := activeJSONLPath
		perRunActivePath := ""
		if cfg.PerRun {
			dailyActivePath = ""
			perRunActivePath = activeJSONLPath
		}
		sets = append(sets,
			retention.FileSet{Name: "daily-jsonl", Dir: cfg.JSONLDir, Match: excludingActiveLog(dailyLogMatch(service, ".jsonl", now), dailyActivePath)},
			retention.FileSet{Name: "per-run-jsonl", Dir: cfg.JSONLDir, Match: excludingActiveLog(perRunLogMatch(service), perRunActivePath)},
		)
	}
	return apply(context.Background(), retention.Policy{
		MaxAge: cfg.FileRetention,
		Codecs: []retention.Codec{retention.Gzip()},
		Now:    func() time.Time { return now },
	}, sets)
}

func excludingActiveLog(match func(string) (time.Time, bool), activePath string) func(string) (time.Time, bool) {
	activeName := filepath.Base(activePath)
	return func(name string) (time.Time, bool) {
		if activePath != "" && name == activeName {
			return time.Time{}, false
		}
		return match(name)
	}
}

func dailyLogMatch(service, extension string, now time.Time) func(string) (time.Time, bool) {
	prefix := service + "-"
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	elapsedToday := now.Sub(today)
	return func(name string) (time.Time, bool) {
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, extension) {
			return time.Time{}, false
		}
		dateText := strings.TrimSuffix(strings.TrimPrefix(name, prefix), extension)
		if len(dateText) != len("2006-01-02") {
			return time.Time{}, false
		}
		stamp, err := time.ParseInLocation("2006-01-02", dateText, time.Local)
		return stamp.Add(elapsedToday), err == nil
	}
}

func perRunLogMatch(service string) func(string) (time.Time, bool) {
	prefix := service + "-"
	return func(name string) (time.Time, bool) {
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".jsonl") {
			return time.Time{}, false
		}
		body := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".jsonl")
		separator := strings.LastIndexByte(body, '-')
		if separator < 0 {
			return time.Time{}, false
		}
		if !decimalDigits(body[separator+1:]) {
			return time.Time{}, false
		}
		stamp, err := time.Parse("20060102T150405.000000000Z", body[:separator])
		return stamp, err == nil
	}
}

func decimalDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func safeLogService(service string) string {
	service = strings.TrimSpace(service)
	if service == "" {
		return "openbrain"
	}
	var b strings.Builder
	for _, r := range service {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// BannerWidth is the rule width of every banner keel/log draws: the console
// Header and Section banners and their plain-text help editions
// ([WriteHeaderBanner], [WriteSectionBanner]). It is the one width source, so
// the log and help surfaces cannot drift apart.
const BannerWidth = 70

// headerRule and sectionRule are the banner rule lines shared by the console
// handler and the help editions.
var (
	headerRule  = strings.Repeat("=", BannerWidth)
	sectionRule = strings.Repeat("-", BannerWidth)
)

// WriteHeaderBanner writes the plain-text help edition of the Header banner to
// w: a rule of '=', the title, a rule of '='. It carries no timestamp, level,
// or color, so a CLI can frame help text on stdout with the same banner the
// console log draws.
//
// DHF-REQ: keel/requirement-57
func WriteHeaderBanner(w io.Writer, title string) error {
	_, err := io.WriteString(w, headerRule+"\n"+title+"\n"+headerRule+"\n")
	return err
}

// WriteSectionBanner writes the plain-text help edition of the Section banner
// to w: a rule of '-', then the name. Like [WriteHeaderBanner] it carries no
// timestamp, level, or color.
//
// DHF-REQ: keel/requirement-57
func WriteSectionBanner(w io.Writer, name string) error {
	_, err := io.WriteString(w, sectionRule+"\n"+name+"\n")
	return err
}

// FieldRow is one aligned label/value row rendered by [Fields].
type FieldRow struct {
	// Label is the left-hand column text; the widest Label in a batch sets the
	// alignment width for all rows.
	Label string
	// Value is the right-hand value, rendered with fmt's default %v verb.
	Value any
}

// DHF-REQ: openbrain/requirement-151, keel/requirement-24
func header(logger *slog.Logger, title string, version string) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info(title, "banner", "header", "title", title, "version", version)
}

// DHF-REQ: keel/requirement-32
func buildIdentity(logger *slog.Logger, title, version, gitCommit string) {
	header(logger, title, version)
	logBuildIdentity(logger, version, gitCommit)
}

// DHF-REQ: openbrain/requirement-151, keel/requirement-24
func section(logger *slog.Logger, name string) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info(name, "banner", "section", "name", name)
}

// DHF-REQ: openbrain/requirement-151
func fields(logger *slog.Logger, rows []FieldRow) {
	if logger == nil {
		logger = slog.Default()
	}
	width := 0
	for _, row := range rows {
		if len(row.Label) > width {
			width = len(row.Label)
		}
	}
	for _, row := range rows {
		logger.Info(fmt.Sprintf("%-*s : %v", width, row.Label, row.Value))
	}
}

// recordCapture captures JSON log output for testing.
type recordCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends raw handler output to the capture buffer. It is the
// [io.Writer] the JSON handler emits into; it is safe for concurrent use.
func (rc *recordCapture) Write(p []byte) (int, error) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.buf.Write(p)
}

// LastJSON returns the last complete JSON line as a map, or nil.
func (rc *recordCapture) LastJSON() map[string]any {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(rc.buf.String()), "\n")
	if len(lines) == 0 || lines[len(lines)-1] == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &m); err != nil {
		return nil
	}
	return m
}

// AllJSON returns every captured log line as a slice of parsed maps, in
// emission order. Lines that fail JSON parsing are skipped. Returns a non-nil
// empty slice when the buffer is empty.
func (rc *recordCapture) AllJSON() []map[string]any {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	raw := strings.TrimSpace(rc.buf.String())
	out := make([]map[string]any, 0)
	if raw == "" {
		return out
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		out = append(out, m)
	}
	return out
}

// LastRaw returns the last complete JSON line as a raw string.
func (rc *recordCapture) LastRaw() string {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(rc.buf.String()), "\n")
	if len(lines) == 0 {
		return ""
	}
	return lines[len(lines)-1]
}

// Reset clears the capture buffer.
func (rc *recordCapture) Reset() {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.buf.Reset()
}

// newForTesting creates a logger that writes to a recordCapture buffer,
// using the same G1 JSON handler chain as production. The log level is
// set to LevelDebug so all levels are captured. Tests MUST NOT call
// slog.SetDefault with the returned logger.
func newForTesting(service string) (*slog.Logger, *recordCapture) {
	rc := &recordCapture{}
	h := slog.NewJSONHandler(rc, &slog.HandlerOptions{
		Level:       slog.LevelDebug,
		ReplaceAttr: replaceForOpenBrain,
	})
	return slog.New(multiHandler{handlers: []slog.Handler{h}, mandatoryHandlers: 1}).With("service", service), rc
}

// newConsoleForTesting creates a console logger that writes to a recordCapture
// buffer using the same human console handler chain as production.
//
// DHF-REQ: keel/requirement-5, openbrain/requirement-151, openbrain/requirement-152
func newConsoleForTesting(service string) (*slog.Logger, *recordCapture) {
	rc := &recordCapture{}
	h := newConsoleHandler(rc, slog.LevelDebug, false, nil)
	return slog.New(multiHandler{handlers: []slog.Handler{h}, mandatoryHandlers: 1}).With("service", service), rc
}

// --- Error redaction ---

// redactString strips DSN passwords and bearer tokens from a rendered string.
// The single shared implementation behind both RedactErr and RedactString. (KD7.)
func redactString(s string) string {
	return redaction.Default().RedactString(s)
}

// RedactString strips DSN passwords and bearer tokens from a rendered string.
//
// DHF-REQ: keel/requirement-56
func RedactString(s string) string {
	return redactString(s)
}

// RedactErr walks the error string and strips DSN passwords and bearer tokens.
// Returns nil for nil input. Delegates regex work to redactString; flatten-no-wrap
// contract is unchanged — errors.Is/As do NOT see through a redacted error.
func RedactErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s", redactString(err.Error()))
}

// LevelFromString converts keel's lowercase level vocabulary to a slog level.
// Empty input defaults to Info; unknown non-empty input is rejected.
//
// DHF-REQ: keel/requirement-56
func LevelFromString(s string) (slog.Level, error) {
	switch strings.TrimSpace(s) {
	case "":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("keel/log: unknown level %q", s)
	}
}

// LevelToString converts slog's standard levels to keel's lowercase
// vocabulary. Non-standard slog levels use slog's rendering in lowercase.
//
// DHF-REQ: keel/requirement-56
func LevelToString(level slog.Level) string {
	switch level {
	case slog.LevelDebug:
		return "debug"
	case slog.LevelInfo:
		return "info"
	case slog.LevelWarn:
		return "warn"
	case slog.LevelError:
		return "error"
	default:
		return strings.ToLower(level.String())
	}
}

func parseLevel(s string) slog.Level {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "warning" {
		return slog.LevelWarn
	}
	level, err := LevelFromString(s)
	if err != nil {
		return slog.LevelInfo
	}
	return level
}

// Ensure RedactErr returns a plain error without wrapping (so errors.Is
// does not leak through).
var _ error = RedactErr(errors.New("test"))
