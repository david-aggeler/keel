package exec

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/david-aggeler/keel/exec/internal/logsink"
	"github.com/david-aggeler/keel/internal/pemstate"
	redacted "github.com/david-aggeler/keel/internal/redact"
	logging "github.com/david-aggeler/keel/log"
	redaction "github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// Logger is the logging interface used by child processes and adapters.
// DHF-REQ: keel/requirement-33
type Logger interface {
	Warn(msg string, args ...any)
	Debug(msg string, args ...any)
	Error(msg string, args ...any)
	Info(msg string, args ...any)
	InfoContext(ctx context.Context, msg string, args ...any)
}

// DefaultCaptureBytes is the default budget for [Capture] and the CLI
// adapters. The core runner applies no default volume limit.
const DefaultCaptureBytes = 64 * 1024 * 1024

// ErrOutputLimitExceeded identifies runs stopped because a caller's capture
// budget or the configured combined output volume limit was exceeded.
//
// DHF-REQ: keel/requirement-81
var ErrOutputLimitExceeded = errors.New("keel/exec: output limit exceeded")

// Request describes a plain external command launch. Only Program is required;
// the zero value of every other field is a usable default.
type Request struct {
	// StartAttrs adds caller attributes to the START record and repeats them
	// on END: alternating string keys and values, in the form slog takes.
	// keel/exec redacts each value with the run's engine. [Start] refuses an
	// odd length, a non-string key, or a key keel/exec writes itself.
	// DHF-REQ: keel/requirement-239
	StartAttrs []any
	// Cancel, when non-nil, replaces the context-cancel kill with a graceful
	// cancel: Signal to the child's process group, up to Grace for the child
	// to exit, then SIGKILL to the group. The child starts in its own process
	// group. END then carries cancel_signal and cancel_force_killed. Nil
	// keeps the default cancel. See [CancelPolicy].
	// DHF-REQ: keel/requirement-237
	Cancel *CancelPolicy
	// Program is the binary to run. When Program contains no path separators,
	// os/exec resolves it through PATH; otherwise os/exec runs it directly.
	// An empty Program causes [Start] to fail with an error prefixed with
	// "keel/exec:".
	Program string
	// Args are the command arguments (argv without the program name).
	Args []string
	// Dir is the child's working directory. Empty means the current process
	// working directory.
	Dir string
	// Env is the child's complete environment. Nil inherits
	// the parent process environment unchanged.
	Env *Env
	// Stdin, when non-nil, is connected to the child's standard input. For a
	// reader other than *os.File, os/exec copies in a goroutine and Wait waits
	// for that copy. A caller holding an io.Pipe writer must close it or call
	// Wait from another goroutine.
	Stdin io.Reader
	// SecretStdin, when non-nil, delivers a typed secret on the child's
	// standard input: keel/exec reads the value through Use, writes it to the
	// stdin pipe and closes the pipe. The run masks the value as
	// [REDACTED:stdin]. It is exclusive with Stdin and with a Configure
	// callback that sets cmd.Stdin. A pointer to an unset value fails the start
	// with an error that errors.Is matches to secret.ErrUnset.
	//
	// DHF-REQ: keel/requirement-211
	SecretStdin *secret.Value
	// Stdout receives the child's stdout exactly once, verbatim. A nil writer
	// discards the stream. The caller owns the writer's memory and liveness:
	// a writer error ends the run; a writer that never returns blocks Wait.
	// Line records and the failure tail are produced whenever Logger is present.
	// Delivery to Stdout and Stderr is serialized when their values are equal
	// or either value cannot be compared. Use distinct comparable pointers for
	// writers that require independent delivery on the two streams.
	Stdout io.Writer
	// Stderr receives the child's stderr exactly once, verbatim. A nil writer
	// discards the stream. The caller owns the writer's memory and liveness:
	// a writer error ends the run; a writer that never returns blocks Wait.
	// Line records and the failure tail are produced whenever Logger is present.
	// Delivery follows the serialization rules documented on Stdout.
	Stderr io.Writer
	// MaxOutputBytes is an opt-in volume limit on combined bytes read from
	// stdout and stderr, including discarded bytes. A positive N admits exactly
	// N bytes; byte N+1 cancels the child and fails Wait with ErrOutputLimitExceeded.
	// A non-positive value applies no limit; observed streams are still counted.
	MaxOutputBytes int
	// Logger receives the START/END lifecycle and per-line output records, each
	// carrying the child's process_id. Nil — including a typed nil such as a nil
	// *slog.Logger — produces no output at all: keel/exec never reaches for a
	// sink the caller did not supply. Inject a logger to get records, or
	// [keel/log.Discard] to state the silence deliberately.
	Logger Logger
	// Configure, when non-nil, is called with the prepared [os/exec.Cmd] just
	// before it starts — the escape hatch for setting a process group, custom
	// Cancel, WaitDelay, or other fields keel/exec does not model directly.
	Configure func(*exec.Cmd)
	// Classify is an optional per-process-type adapter (keel/requirement-2)
	// for a child whose output format the caller knows. When Logger is non-nil,
	// keel/exec calls Classify once per non-blank output line up to 65536 bytes
	// with the stream name ("stdout" or "stderr") and the raw line (trailing
	// carriage return removed), and applies the returned [LineClass]. Lines
	// longer than 65536 bytes are logged as [REDACTED:overlong] without calling
	// Classify. Core keel/exec never reads a level out of the text itself; nil
	// leaves every line unclassified.
	Classify func(stream, line string) LineClass
	// FailureLevel is the severity of the END record and the replayed output
	// tail when the child exits non-zero. Nil means Error. Set it for a child
	// whose non-zero exit is an answer rather than a failure — a probe such as
	// "git rev-parse --verify" — or whose findings are advisory, so the exit
	// status still decides and no false Error is recorded.
	//
	// DHF-REQ: keel/requirement-24
	FailureLevel slog.Leveler
}

// LineClass is what a [Request.Classify] adapter reports about one child
// output line. The zero value says nothing and changes nothing.
//
// DHF-REQ: keel/requirement-24
type LineClass struct {
	// Level overrides the child-output level for this line's record. Nil keeps
	// the level configured on the logger (Config.ChildOutputLevel), else Debug.
	Level slog.Leveler
	// DeclaredLevel is the level the child itself declared on this line, carried in
	// the record's "declared_level" field. It never changes the record's own
	// severity. Nil means the child declared none, or the adapter could not
	// read one, and the field is then absent: an absent level is never
	// reported as an inferred one.
	DeclaredLevel slog.Leveler
}

// DefaultFailureTailLines is the default number of most recent child output lines,
// across both streams, that [Process.Wait] replays when the child exits
// non-zero, at Error unless [Request.FailureLevel] says otherwise. A keel/log
// Logger can override it through Config.FailureTailLines.
//
// DHF-REQ: keel/requirement-24, keel/requirement-193
const DefaultFailureTailLines = 20

// maxLogLineBytes caps the prefix retained while one child-output line is in
// flight. Bytes beyond it are counted and reported when the line is emitted.
const maxLogLineBytes = 64 * 1024

// failureTailLineBytes caps one replayed tail line; the full line stays in the
// per-line record.
const failureTailLineBytes = 4096

// defaultChildOutputLevel is the level of a child output line when neither the
// adapter nor the logger configures one. It is the same on both streams: the
// stream a child writes to is its transport choice, not a severity.
const defaultChildOutputLevel = slog.LevelDebug

// Result reports the observed outcome of a launched process, filled in by
// [Process.Wait] once the child has exited.
// DHF-REQ: keel/requirement-218
type Result struct {
	// ExitCode is the child's exit status (-1 if it never produced one).
	ExitCode int
	// Duration is the wall-clock time from start to reap.
	Duration time.Duration
	// KillReason is writer_error, output_limit, context_cancel, or empty for a natural exit.
	KillReason KillReason
	// StdoutBytes counts admitted stdout bytes; -1 means the stream was not read.
	StdoutBytes int64
	// StderrBytes counts admitted stderr bytes; -1 means the stream was not read.
	StderrBytes int64
}

// Process is a started subprocess supervised by Start.
type Process struct {
	cmd     *exec.Cmd
	program string
	// processID correlates every record this process writes (keel/requirement-182).
	processID string
	// startAttrs is the process start record's attribute set minus event_type.
	// The process end record repeats it verbatim (keel/requirement-183).
	startAttrs    []any
	started       time.Time
	stdout        *captureWriter
	stderr        *captureWriter
	logger        Logger
	tail          *outputTail
	failure       slog.Level
	ctx           context.Context
	cancelRun     *cancelRun
	cancel        cancelOutcome
	waitErr       error
	result        Result
	waitCh        chan error
	once          sync.Once
	outputFailure *outputFailure
}

// Start launches the command described by req and returns a running
// [Process] without waiting for it to finish. It emits the "process start"
// lifecycle record (program, command_line, working_dir, process_id), wires
// stdout/stderr to the caller's writers and redacted line records, and starts
// the child; cancelling ctx kills the process. Call [Process.Wait] to block for
// completion and obtain the [Result].
//
// process_id is 16 lowercase hex characters from 8 bytes of crypto/rand, fresh
// per call. Every record of the child — start, each output line, each failure
// tail line, end — carries it, so a reader can join one child's records and
// separate parallel children.
//
// It returns an error ("keel/exec: …") when Program is empty or the child fails
// to start; a non-zero exit is not an error here — it is reported by Wait. A
// child that fails to start is closed by one "process end" record at the
// failure level (Error unless [Request.FailureLevel] says otherwise): every
// start attribute, started_at, and error, but no exit_code.
//
// DHF-REQ: openbrain/requirement-565, keel/requirement-1, keel/requirement-81, keel/requirement-171, keel/requirement-182, keel/requirement-183
func Start(ctx context.Context, req Request) (*Process, error) {
	if err := validateStartAttrs(req.StartAttrs); err != nil {
		return nil, err
	}
	if err := validateCancelPolicy(req.Cancel); err != nil {
		return nil, err
	}
	if req.Program == "" {
		return nil, errors.New("keel/exec: program is required")
	}

	// Output failures cancel the command context too, so os/exec starts the
	// configured WaitDelay even when a graceful Cancel leaves the child alive.
	// The caller's context remains owned by the caller.
	// DHF-REQ: keel/requirement-203
	commandCtx, cancelCommand := context.WithCancel(ctx)
	cmd := exec.CommandContext(commandCtx, req.Program, req.Args...)
	cmd.Dir = req.Dir
	var stdinSecret *secretStdin
	// The run reads the SecretStdin value once, here. The run engine masks
	// this copy, so a later write to the caller's value changes nothing.
	var stdinValue *secret.Value
	if req.SecretStdin != nil {
		v := *req.SecretStdin
		stdinValue = &v
		var err error
		if stdinSecret, err = newSecretStdin(v); err == nil && req.Stdin != nil {
			err = errors.New("keel/exec: SecretStdin and Stdin are exclusive")
		}
		if err != nil {
			cancelCommand()
			return nil, err
		}
	}
	if req.Stdin != nil {
		cmd.Stdin = req.Stdin
	}
	if req.Configure != nil {
		req.Configure(cmd)
	}
	// The policy is applied after Configure, so Configure cannot replace it.
	// DHF-REQ: keel/requirement-237
	policy := newCancelRun(req.Cancel)
	if policy != nil {
		policy.configure(cmd)
	}
	if stdinSecret != nil {
		if cmd.Stdin != nil {
			cancelCommand()
			stdinSecret.clear()
			return nil, errors.New("keel/exec: Configure set cmd.Stdin while SecretStdin is set")
		}
		cmd.Stdin = stdinSecret
	}
	if req.Env != nil {
		if cmd.Env != nil {
			cancelCommand()
			return nil, errors.New("keel/exec: Configure set cmd.Env while Request.Env is set")
		}
		values, err := req.Env.resolve(3 + len(cmd.ExtraFiles))
		if err != nil {
			cancelCommand()
			return nil, err
		}
		cmd.Env = values
	}

	// DHF-REQ: keel/requirement-192
	logger := req.Logger
	hasLogger := !logsink.Absent(logger)
	if !hasLogger {
		// A library handed no sink stays silent: reaching for slog.Default()
		// would emit outside the caller's formatter, file sinks, and redaction.
		// A typed nil counts as no sink, not as a panic on the first record.
		// DHF-REQ: keel/requirement-122
		logger = logging.Discard()
	}
	if req.Env != nil || stdinValue != nil {
		logger = environmentLogger(logger, req.Env, cmd.Env, stdinValue)
	}
	workingDir := req.Dir
	if workingDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workingDir = cwd
		}
	}
	processID := newProcessID()
	if hasLogger {
		if req.Env != nil {
			names := make([]string, 0, len(cmd.Env))
			for _, v := range cmd.Env {
				n, _, _ := strings.Cut(v, "=")
				names = append(names, n)
			}
			logger.Debug("process environment", "names", names, "process_id", processID)
		}
		engine := loggerRedactor(logger)
		base := loggerRedactor(req.Logger)
		skipped := engine.Skipped()
		for _, skip := range skipped[len(base.Skipped()):] {
			logAt(logger, slog.LevelWarn, "process secret not masked", "label", skip.Label, "reason", skip.Reason, "process_id", processID)
		}
	}

	// The start attribute set is canonical: built once here, logged on process
	// start, and repeated on process end, so end is a superset by construction.
	// DHF-REQ: keel/requirement-183
	startAttrs := withProcessID([]any{
		"program", req.Program,
		"command_line", renderCommandLine(req.Program, req.Args, nil, loggerRedactor(logger)),
		"working_dir", workingDir,
	}, processID)
	if req.MaxOutputBytes > 0 {
		startAttrs = append(startAttrs, "max_output_bytes", req.MaxOutputBytes)
	}
	for i := 0; i < len(req.StartAttrs); i += 2 {
		startAttrs = append(startAttrs, req.StartAttrs[i], loggerRedactor(logger).RedactString(fmt.Sprint(req.StartAttrs[i+1])))
	}
	logger.InfoContext(ctx, "process start", append([]any{"event_type", "process_start"}, startAttrs...)...)

	// All termination paths share the configured cancellation operation,
	// including context cancellation and output failures.
	// DHF-REQ: keel/requirement-203
	failureState := &outputFailure{}
	cancel := cmd.Cancel
	var cancelOnce sync.Once
	var cancelErr error
	terminate := func(graceful bool) error {
		failureState.setReason(KillReasonContextCancel)
		// The policy owns its own ordering: an output stop (graceful false)
		// kills the group at once, also while a cancel grace is running.
		// DHF-REQ: keel/requirement-237
		if policy != nil {
			if graceful {
				return policy.graceful(cmd)
			}
			return policy.immediate(cmd)
		}
		cancelOnce.Do(func() {
			switch {
			case cancel != nil:
				cancelErr = cancel()
			case cmd.Process != nil:
				cancelErr = cmd.Process.Kill()
			}
		})
		return cancelErr
	}
	// A caller can disable context cancellation by setting Cancel to nil.
	// Preserve that choice; output failures still use the direct-kill fallback.
	// A Request.Cancel policy always owns the context cancel.
	if cancel != nil || policy != nil {
		cmd.Cancel = func() error { return terminate(true) }
	}
	failureState.cancel = func() error {
		err := terminate(false)
		cancelCommand()
		return err
	}
	var outputLimit *outputLimit
	outputLimit = newOutputLimit(req.MaxOutputBytes, func() {
		failureState.fail(outputLimit.Err())
	})
	// Only observed streams need pipes. A nil os/exec writer uses the null
	// device, with no copy goroutine. Logging retains only a bounded line prefix
	// and failure tail; the caller alone owns any output capture.
	// DHF-REQ: keel/requirement-81, keel/requirement-150
	var streamLogger Logger
	var tail *outputTail
	if hasLogger {
		streamLogger = logger
		tail = &outputTail{capacity: resolveFailureTailLines(logger)}
	}
	stdout := &captureWriter{stream: req.Stdout, logger: streamLogger, program: req.Program, processID: processID, streamName: "stdout", limit: outputLimit,
		classify: req.Classify, tail: tail}
	stderr := &captureWriter{stream: req.Stderr, logger: streamLogger, program: req.Program, processID: processID, streamName: "stderr", limit: outputLimit,
		classify: req.Classify, tail: tail}
	stdout.onError = failureState.fail
	stderr.onError = failureState.fail
	// Check values, including dynamic values in nested interface fields,
	// before comparing writers; a comparable type alone can still panic.
	// Values that cannot be compared may share a sink; serialize conservatively.
	if req.Stdout != nil && req.Stderr != nil &&
		(!reflect.ValueOf(req.Stdout).Comparable() || !reflect.ValueOf(req.Stderr).Comparable() || req.Stdout == req.Stderr) {
		streamMu := &sync.Mutex{}
		stdout.streamMu = streamMu
		stderr.streamMu = streamMu
	}
	// Request owns output routing even when Configure supplied command writers.
	// Unobserved streams must remain on the null device.
	cmd.Stdout, cmd.Stderr = nil, nil
	if req.Stdout != nil || hasLogger || outputLimit != nil {
		cmd.Stdout = stdout
		stdout.observed = true
	}
	if req.Stderr != nil || hasLogger || outputLimit != nil {
		cmd.Stderr = stderr
		stderr.observed = true
	}

	// A typed-nil Leveler counts as no override, the same rule as Logger above:
	// a plain "!= nil" check passes it and Level then panics after the start
	// record, leaving its process_id unclosed.
	// DHF-REQ: keel/requirement-24 (keel/ac-799)
	failure := slog.LevelError
	if !logsink.Absent(req.FailureLevel) {
		failure = req.FailureLevel.Level()
	}
	// The git credential pipes are opened last, so no early return leaks
	// them; the parent closes its read ends right after the start.
	// DHF-REQ: keel/requirement-211
	gitPipes, err := req.Env.gitPipes()
	cmd.ExtraFiles = append(cmd.ExtraFiles, gitPipes...)
	started := time.Now()
	if err == nil {
		err = cmd.Start()
	}
	closeFiles(gitPipes)
	if err != nil {
		cancelCommand()
		// The start record already holds a process_id; close it with one end
		// record. No exit_code: no process exists to have one.
		// DHF-REQ: keel/requirement-183
		logAt(logger, failure, "process end", endArgs(startAttrs, started, "error", err.Error())...)
		// DHF-REQ: keel/requirement-211
		cause := fmt.Errorf("keel/exec: start %s: %w", req.Program, err)
		return nil, loggerRedactor(logger).RedactError(cause)
	}

	p := &Process{
		cmd:           cmd,
		program:       req.Program,
		processID:     processID,
		startAttrs:    startAttrs,
		started:       started,
		stdout:        stdout,
		stderr:        stderr,
		logger:        logger,
		tail:          tail,
		failure:       failure,
		ctx:           ctx,
		cancelRun:     policy,
		waitCh:        make(chan error, 1),
		outputFailure: failureState,
	}
	go func() {
		err := cmd.Wait()
		if policy != nil {
			close(policy.exited)
		}
		cancelCommand()
		p.waitCh <- err
		close(p.waitCh)
	}()
	return p, nil
}

// Wait blocks until the process exits and returns its result. It may
// be called more than once; the process is reaped, result assembled,
// and "process end" lifecycle record emitted only on the first call.
// On a nil Process or one that was not started, Wait returns ExitCode, StdoutBytes, and
// StderrBytes set to -1 and an error with the "keel/exec:" prefix. Any error
// returned for a started process carries the [Result] via [WithResult].
//
// The first output failure (a caller writer error or [ErrOutputLimitExceeded]
// from [Request.MaxOutputBytes]) takes precedence over exit and context errors.
// A zero exit with no error ends at Info. Any other outcome, including -1 for
// a child that never produced an exit status,
// first replays the last [DefaultFailureTailLines] output lines (or the
// logger's configured FailureTailLines) at Error and then
// ends at Error, so the reason for a failure is visible at the default console
// floor without re-running at Debug. [Request.FailureLevel] replaces Error for
// a child whose non-zero exit is not a failure. A tail record at Warn or higher
// names the child in its program attribute, because under --quiet the Info
// "process start" record that names it is hidden.
//
// The "process end" record describes the whole run on its own: it repeats
// every "process start" attribute except event_type under the same key with the
// same value (program, command_line, working_dir, process_id), adds started_at
// (RFC 3339 with nanoseconds, UTC), and then exit_code and elapsed_ms, plus
// kill_reason when keel ended the child and output_tail_lines on any failed
// outcome.
//
// DHF-REQ: keel/requirement-1, keel/requirement-24, keel/requirement-171, keel/requirement-183
// DHF-REQ: keel/requirement-218
func (p *Process) Wait() (Result, error) {
	if p == nil || p.waitCh == nil {
		return Result{ExitCode: -1, StdoutBytes: -1, StderrBytes: -1}, errors.New("keel/exec: process not started")
	}

	p.once.Do(func() {
		p.waitErr = <-p.waitCh
		// cmd.Wait has returned, so all output has been copied to the stream
		// writers; emit any trailing unterminated line before building Result.
		p.stdout.flush()
		p.stderr.flush()

		exitCode := -1
		if p.cmd.ProcessState != nil {
			exitCode = p.cmd.ProcessState.ExitCode()
		}
		p.result = Result{
			ExitCode:    exitCode,
			Duration:    time.Since(p.started),
			KillReason:  p.outputFailure.Reason(),
			StdoutBytes: p.stdout.byteCount(),
			StderrBytes: p.stderr.byteCount(),
		}
		if outputErr := p.outputFailure.Err(); outputErr != nil {
			p.waitErr = outputErr
		}
		// A canceled run ends with the cancellation, also when the child
		// exits 0 on the policy signal or dies by the fallback SIGKILL. An
		// output stop inside the grace is joined to it, so both stay visible
		// to errors.Is.
		// DHF-REQ: keel/requirement-237
		p.cancel = p.cancelRun.outcome()
		if ctxErr := p.ctx.Err(); p.cancel.used && ctxErr != nil && !errors.Is(p.waitErr, ctxErr) {
			if outputErr := p.outputFailure.Err(); outputErr != nil {
				p.waitErr = errors.Join(ctxErr, outputErr)
			} else {
				p.waitErr = ctxErr
			}
		}
		if p.cancel.forceKilled {
			// Only keel/exec knows the SIGKILL fired; a descendant that left
			// the process group can survive it.
			// DHF-REQ: keel/requirement-237
			logAt(p.logger, slog.LevelWarn, "process possible orphan", withProcessID([]any{
				"event_type", "process_possible_orphan",
				"program", p.program,
				"reason", p.cancel.reason,
			}, p.processID)...)
		}
		if p.result.ExitCode == 0 && p.waitErr == nil {
			p.logger.Info("process end", p.endArgs(
				"exit_code", p.result.ExitCode,
				"elapsed_ms", p.result.Duration.Milliseconds(),
			)...)
			return
		}
		tail := p.tail.lines()
		for _, line := range tail {
			engine := loggerRedactor(p.logger)
			// A changed engine cannot recognize a new secret split by an earlier cut.
			// Retain bounded storage and hide the whole prefix when its safety is unknown.
			if line.truncated > 0 && line.engine != engine && line.data != "[REDACTED:overlong]" {
				line.data = "[REDACTED:truncated]"
			}
			args := []any{
				"event_type", "process_output_tail",
				"stream", line.stream,
				"data", lineRecordValue(p.logger, engine.RedactString(line.data)),
			}
			if line.declared != nil {
				args = append(args, "declared_level", line.declared.Level().String())
			}
			if line.truncated > 0 {
				args = append(args, "truncated_bytes", line.truncated)
			}
			args = appendProgramAtWarn(args, p.failure, p.program)
			logAt(p.logger, p.failure, "process output tail", withProcessID(args, p.processID)...)
		}
		logAt(p.logger, p.failure, "process end", p.endArgs(
			"exit_code", p.result.ExitCode,
			"elapsed_ms", p.result.Duration.Milliseconds(),
			"output_tail_lines", len(tail),
		)...)
	})

	return p.result, WithResult(p.waitErr, p.result)
}

// endArgs builds the process end record's args for a started process.
//
// DHF-REQ: keel/requirement-183
func (p *Process) endArgs(extra ...any) []any {
	if reason := p.result.KillReason; reason != "" {
		extra = append(extra, "kill_reason", string(reason))
	}
	// DHF-REQ: keel/requirement-237
	if p.cancel.used {
		extra = append(extra, "cancel_signal", p.cancel.signal, "cancel_force_killed", p.cancel.forceKilled)
	}
	return endArgs(p.startAttrs, p.started, extra...)
}

// endArgs builds a process end record's args: event_type, then every start
// attribute under its own key and value, then started_at (RFC 3339 nano, UTC),
// then the outcome attributes in extra. Start uses it directly on a
// start failure, before a [Process] exists.
//
// DHF-REQ: keel/requirement-183
func endArgs(startAttrs []any, started time.Time, extra ...any) []any {
	args := make([]any, 0, 2+len(startAttrs)+2+len(extra))
	args = append(args, "event_type", "process_end")
	args = append(args, startAttrs...)
	args = append(args, "started_at", started.UTC().Format(time.RFC3339Nano))
	return append(args, extra...)
}

type captureWriter struct {
	count          int64
	observed       bool
	pendingLast    byte
	privateKey     pemstate.State
	discardedKey   pemstate.DiscardedLine
	mu             sync.Mutex
	pending        bytes.Buffer
	pendingDropped uint64
	pendingVisible bool
	pendingUTF8    [utf8.UTFMax]byte
	pendingUTF8Len int
	stream         io.Writer
	streamMu       *sync.Mutex
	onError        func(error)
	logger         Logger
	// program is the Request's Program; it tags output records at Warn or
	// higher so a line that reaches the default console names its command.
	program string
	// processID is the owning Process's correlation id, stamped on every
	// output record.
	processID  string
	streamName string
	limit      *outputLimit
	// classify is the caller's per-process-type adapter; nil classifies nothing.
	classify func(stream, line string) LineClass
	// tail is shared by both streams of one process and keeps the most recent
	// lines for the failure replay. Nil keeps none.
	tail *outputTail
}

// DHF-REQ: openbrain/requirement-602, keel/requirement-24, keel/requirement-81, keel/requirement-150
func (w *captureWriter) Write(p []byte) (int, error) {
	allowed, limitErr := w.limit.Reserve(len(p))
	if allowed == 0 {
		return 0, limitErr
	}
	p = p[:allowed]

	w.mu.Lock()
	defer w.mu.Unlock()
	w.count += int64(allowed)

	if w.logger != nil {
		// os/exec does not guarantee a logical child line arrives in one Write,
		// so carry any unterminated fragment across calls and only emit complete
		// newline-delimited lines; the trailing partial is flushed at completion.
		logBytes := p
		for len(logBytes) > 0 {
			idx := bytes.IndexByte(logBytes, '\n')
			if idx < 0 {
				w.appendPending(logBytes)
				break
			}
			w.appendPending(logBytes[:idx])
			w.emitPendingLine()
			logBytes = logBytes[idx+1:]
		}
	}
	if w.stream != nil {
		if w.streamMu != nil {
			w.streamMu.Lock()
			defer w.streamMu.Unlock()
		}
		n, err := w.stream.Write(p)
		if err == nil && n != len(p) {
			err = io.ErrShortWrite
		}
		if err != nil {
			if w.onError != nil {
				w.onError(err)
			}
			return n, err
		}
	}
	return len(p), limitErr
}

// appendPending retains a bounded prefix of the current logical line and
// counts the remainder without allocating for it.
func (w *captureWriter) appendPending(p []byte) {
	if len(p) > 0 {
		w.pendingLast = p[len(p)-1]
	}
	w.updatePendingVisibility(p)
	// Classify all physical-line bytes once the retained prefix fills up.
	// DHF-REQ: keel/requirement-213
	if w.pendingDropped > 0 {
		w.discardedKey.Write(p)
	} else if len(p) > maxLogLineBytes-w.pending.Len() {
		w.discardedKey = w.privateKey.DiscardLine()
		w.discardedKey.Write(w.pending.Bytes())
		w.discardedKey.Write(p)
	}
	remaining := maxLogLineBytes - w.pending.Len()
	if remaining < 0 {
		remaining = 0
	}
	kept := len(p)
	if kept > remaining {
		kept = remaining
	}
	if kept > 0 {
		_, _ = w.pending.Write(p[:kept])
	}
	w.pendingDropped = saturatingAddUint64(w.pendingDropped, uint64(len(p)-kept))
}

// updatePendingVisibility classifies whitespace incrementally so a multi-byte
// whitespace rune split across Write calls is decoded as one rune rather than
// two visible RuneError fragments. Invalid UTF-8 remains visible, matching
// strings.TrimSpace's treatment of invalid bytes.
func (w *captureWriter) updatePendingVisibility(p []byte) {
	if w.pendingVisible {
		return
	}
	if w.pendingUTF8Len > 0 {
		oldLen := w.pendingUTF8Len
		take := min(len(p), utf8.UTFMax-oldLen)
		copy(w.pendingUTF8[oldLen:], p[:take])
		w.pendingUTF8Len += take
		if !utf8.FullRune(w.pendingUTF8[:w.pendingUTF8Len]) {
			return
		}
		r, size := utf8.DecodeRune(w.pendingUTF8[:w.pendingUTF8Len])
		w.pendingUTF8Len = 0
		if !unicode.IsSpace(r) {
			w.pendingVisible = true
			return
		}
		consumedFromP := size - oldLen
		if consumedFromP < 0 {
			// DecodeRune reports invalid encodings as a one-byte RuneError. That
			// rune is visible and returns above; keep the slice boundary safe if
			// visibility classification ever changes independently.
			w.pendingVisible = true
			return
		}
		p = p[consumedFromP:]
	}
	for len(p) > 0 {
		if !utf8.FullRune(p) {
			w.pendingUTF8Len = copy(w.pendingUTF8[:], p)
			return
		}
		r, size := utf8.DecodeRune(p)
		if !unicode.IsSpace(r) {
			w.pendingVisible = true
			return
		}
		p = p[size:]
	}
}

// emitPendingLine emits and clears the current logical line. If the cap split
// a UTF-8 encoding, the incomplete suffix is counted as truncated too.
func (w *captureWriter) emitPendingLine() {
	if w.pendingUTF8Len > 0 {
		// A logical line ending with an incomplete encoding contains invalid
		// UTF-8, which is visible rather than whitespace.
		w.pendingVisible = true
	}
	data := w.pending.Bytes()
	total := saturatingAddUint64(uint64(len(data)), w.pendingDropped)
	if w.pendingLast == '\r' {
		total--
		if w.pendingDropped > 0 {
			w.pendingDropped--
		} else {
			data = data[:len(data)-1]
		}
	}
	cut := len(data)
	if cut > 0 {
		start := cut - 1
		for start > 0 && !utf8.RuneStart(data[start]) {
			start--
		}
		if !utf8.FullRune(data[start:cut]) {
			cut = start
		}
	}
	line := string(data[:cut])
	truncated := saturatingAddUint64(w.pendingDropped, uint64(len(data)-cut))
	visible := w.pendingVisible
	// Framing sees every byte, including discarded bytes and disabled levels.
	// DHF-REQ: keel/requirement-213
	var maskedLine string
	if w.pendingDropped > 0 {
		maskedLine = strings.TrimRight(line, "\r")
		if w.discardedKey.Finish() {
			maskedLine = pemstate.Marker
		}
	} else {
		maskedLine = w.privateKey.RedactLine(strings.TrimRight(line, "\r"))
		if strings.Contains(line, "-----BEGIN ") {
			maskedLine = strings.TrimRight(line, "\r")
		}
	}
	w.pending.Reset()
	w.pendingDropped = 0
	w.pendingLast = 0
	w.pendingVisible = false
	w.pendingUTF8Len = 0
	if total > maxLogLineBytes {
		line = ""
		maskedLine = "[REDACTED:overlong]"
		truncated = total
		visible = true
	}
	w.logLine(line, maskedLine, truncated, visible)
}

// flush emits any final unterminated line still buffered after the process has
// stopped writing. Callers must invoke it once the child's output is complete.
// DHF-REQ: keel/requirement-24
func (w *captureWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.logger == nil || (w.pending.Len() == 0 && w.pendingDropped == 0) {
		return
	}
	w.emitPendingLine()
}

// logLine records one child-output line: trailing CR trimmed, blank lines
// dropped. Both streams share one level — the adapter's override, else the
// logger's configured child-output level, else Debug — and the stream travels
// as an attribute. A level the adapter read from the child travels in its own
// declared_level field. A record whose resolved level is Warn or higher also
// carries the program attribute; lower records stay untagged. The caller holds
// w.mu.
//
// DHF-REQ: keel/requirement-24, keel/requirement-167, keel/requirement-171, keel/requirement-210
func (w *captureWriter) logLine(line, maskedLine string, truncated uint64, visible bool) {
	lineBytes := saturatingAddUint64(uint64(len(line)), truncated)
	line = strings.TrimRight(line, "\r")
	if !visible {
		return
	}
	var class LineClass
	if w.classify != nil && lineBytes <= maxLogLineBytes {
		class = w.classify(w.streamName, line)
	}
	engine := loggerRedactor(w.logger)
	data := engine.RedactString(maskedLine)
	if lineBytes > maxLogLineBytes {
		data = "[REDACTED:overlong]"
		truncated = lineBytes
	} else if truncated > 0 {
		limit := min(uint64(maxLogLineBytes), lineBytes)
		if uint64(len(data)) > limit {
			for limit > 0 && !utf8.RuneStart(data[limit]) {
				limit--
			}
			data = data[:limit]
		}
		truncated = lineBytes - uint64(len(data))
	}

	w.tail.add(w.streamName, data, class.DeclaredLevel, truncated, engine)

	// The failure tail requires the redacted line even when the handler would
	// reject it. Decide before allocating record attributes.
	// DHF-REQ: keel/requirement-206
	level := childOutputLevel(w.logger, class)
	if !lineRecordEnabled(w.logger, level) {
		return
	}

	args := []any{
		"event_type", "process_output",
		"stream", w.streamName,
		"data", lineRecordValue(w.logger, data),
	}
	if class.DeclaredLevel != nil {
		args = append(args, "declared_level", class.DeclaredLevel.Level().String())
	}
	if truncated > 0 {
		args = append(args, "truncated_bytes", truncated)
	}
	// Resolve the level once: the tag decision and the emitted record must
	// agree even when the logger carries a configured child-output level.
	args = appendProgramAtWarn(args, level, w.program)
	logAt(w.logger, level, "process output", withProcessID(args, w.processID)...)
}

// lineRecordValue preserves the internal proof that a child line has already
// passed through the engine. Other logger implementations retain their string
// attribute contract. Consumers cannot construct this internal value.
// DHF-REQ: keel/requirement-206
func lineRecordValue(logger Logger, data string) any {
	var handler slog.Handler
	switch l := logger.(type) {
	case *logging.Logger:
		handler = l.Slog().Handler()
	case *slog.Logger:
		handler = l.Handler()
	}
	if _, ok := handler.(redacted.Handler); ok {
		return redacted.Seal(data)
	}
	return data
}

func lineRecordEnabled(logger Logger, level slog.Level) bool {
	ctx := context.Background()
	if l, ok := logger.(interface {
		Enabled(context.Context, slog.Level) bool
	}); ok {
		return l.Enabled(ctx, level)
	}
	if l, ok := logger.(interface{ Slog() *slog.Logger }); ok {
		return l.Slog().Enabled(ctx, level)
	}
	return true
}

// newProcessID returns a fresh correlation id: 8 bytes of crypto/rand,
// hex-encoded to 16 lowercase characters. It cannot fail: since Go 1.24
// crypto/rand.Read never returns an error and aborts the program when the OS
// randomness source fails.
//
// DHF-REQ: keel/requirement-182
func newProcessID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// withProcessID appends the process_id correlation attribute to one record's
// args. Every record keel/exec writes for a child — start, output line, output
// tail, end — goes through it, so no call site can drop the id.
//
// DHF-REQ: keel/requirement-182
func withProcessID(args []any, processID string) []any {
	return append(args, "process_id", processID)
}

// appendProgramAtWarn appends the program attribute to a child output record
// logged at level when that level is Warn or higher, and returns args unchanged
// below Warn.
//
// DHF-REQ: keel/requirement-171
func appendProgramAtWarn(args []any, level slog.Level, program string) []any {
	if level < slog.LevelWarn {
		return args
	}
	return append(args, "program", program)
}

// childOutputLevel resolves the level of one child output line. Nothing about
// the stream enters the decision.
//
// DHF-REQ: keel/requirement-24, keel/requirement-171
func childOutputLevel(logger Logger, class LineClass) slog.Level {
	if class.Level != nil {
		return class.Level.Level()
	}
	if cl, ok := logger.(childLevelLogger); ok {
		if level := cl.ChildOutputLevel(); level != nil {
			return level.Level()
		}
	}
	return defaultChildOutputLevel
}

// childLevelLogger is the optional logger capability that carries
// keel/log's Config.ChildOutputLevel.
type childLevelLogger interface {
	ChildOutputLevel() slog.Leveler
}

// failureTailLogger is the optional logger capability that carries
// keel/log's Config.FailureTailLines.
type failureTailLogger interface {
	FailureTailLines() int
}

// DHF-REQ: keel/requirement-193
func resolveFailureTailLines(logger Logger) int {
	if configured, ok := logger.(failureTailLogger); ok {
		if lines := configured.FailureTailLines(); lines >= 1 && lines <= 1000 {
			return lines
		}
	}
	return DefaultFailureTailLines
}

// levelLogger is the optional logger capability to emit at an arbitrary
// level. keel/log's Logger and *slog.Logger both provide it.
type levelLogger interface {
	Log(ctx context.Context, level slog.Level, msg string, args ...any)
}

// logAt emits at level. A logger without Log gets the nearest of its three
// methods at or below level.
func logAt(logger Logger, level slog.Level, msg string, args ...any) {
	if ll, ok := logger.(levelLogger); ok {
		ll.Log(context.Background(), level, msg, args...)
		return
	}
	switch {
	case level >= slog.LevelError:
		logger.Error(msg, args...)
	case level >= slog.LevelWarn:
		logger.Warn(msg, args...)
	case level >= slog.LevelInfo:
		logger.Info(msg, args...)
	default:
		logger.Debug(msg, args...)
	}
}

// outputTail is a bounded ring of the most recent child output lines across
// both streams, in arrival order.
type outputTail struct {
	mu       sync.Mutex
	buf      []tailLine
	next     int
	full     bool
	capacity int
}

type tailLine struct {
	stream    string
	data      string
	declared  slog.Leveler
	truncated uint64
	engine    *redaction.Engine
}

func (t *outputTail) add(stream, data string, declared slog.Leveler, truncated uint64, engines ...*redaction.Engine) {
	if t == nil {
		return
	}
	line := tailLine{stream: stream, data: data, declared: declared, truncated: truncated}
	if len(engines) > 0 {
		line.engine = engines[0]
	}
	if len(data) > failureTailLineBytes {
		cut := failureTailLineBytes
		for cut > 0 && !utf8.RuneStart(data[cut]) {
			cut--
		}
		line.data = strings.Clone(data[:cut])
		line.truncated = saturatingAddUint64(line.truncated, uint64(len(data)-cut))
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	capacity := t.capacity
	if capacity <= 0 {
		capacity = DefaultFailureTailLines
	}
	if t.buf == nil {
		t.buf = make([]tailLine, capacity)
	}
	t.buf[t.next] = line
	t.next = (t.next + 1) % capacity
	if t.next == 0 {
		t.full = true
	}
}

// saturatingAddUint64 prevents byte-accounting wrap. A physical stream cannot
// exceed uint64 bytes on supported platforms, but saturation keeps corrupted or
// synthetic state from turning a large truncation count into a small one.
func saturatingAddUint64(a, b uint64) uint64 {
	const maxUint64 = ^uint64(0)
	if maxUint64-a < b {
		return maxUint64
	}
	return a + b
}

// lines returns the retained lines, oldest first.
func (t *outputTail) lines() []tailLine {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.full {
		return append([]tailLine(nil), t.buf[:t.next]...)
	}
	return append(append([]tailLine(nil), t.buf[t.next:]...), t.buf[:t.next]...)
}

type outputLimit struct {
	mu     sync.Mutex
	max    int
	used   int
	err    error
	kill   func()
	killed sync.Once
}

func newOutputLimit(max int, kill func()) *outputLimit {
	if max <= 0 {
		return nil
	}
	return &outputLimit{max: max, kill: kill}
}

func (l *outputLimit) Reserve(n int) (int, error) {
	if l == nil {
		return n, nil
	}
	l.mu.Lock()
	if l.err != nil {
		l.mu.Unlock()
		return 0, l.err
	}
	remaining := l.max - l.used
	allowed := n
	reached := n > remaining
	if reached {
		allowed = remaining
		l.err = fmt.Errorf("%w: child output exceeded Request.MaxOutputBytes limit of %d bytes", ErrOutputLimitExceeded, l.max)
	}
	l.used += allowed
	err := l.err
	l.mu.Unlock()

	if reached {
		l.killed.Do(func() {
			if l.kill != nil {
				l.kill()
			}
		})
	}
	return allowed, err
}

func (l *outputLimit) Err() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

func renderCommandLine(program string, args []string, sensitiveArgs map[int]bool, engines ...*redaction.Engine) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, shellQuote(program))
	for i, arg := range args {
		if sensitiveArgs[i] {
			arg = "[REDACTED]"
		}
		parts = append(parts, shellQuote(arg))
	}
	return capCommandLine(parts, engines...)
}

const commandLineLimit = 2048

// capCommandLine redacts the complete rendering before deciding whether it
// needs a cap. When it does, it searches prefixes made only of complete
// rendered arguments, so redaction cannot erase quoting syntax and turn a
// real argument boundary into apparent quoted content.
//
// DHF-REQ: keel/requirement-191
func capCommandLine(parts []string, engines ...*redaction.Engine) string {
	engine := redaction.Default()
	if len(engines) > 0 {
		engine = engines[0]
	}
	var rendered strings.Builder
	boundaries := make([]int, 0, len(parts)-1)
	for i, part := range parts {
		if i > 0 {
			boundaries = append(boundaries, rendered.Len())
			rendered.WriteByte(' ')
		}
		rendered.WriteString(part)
	}
	line, boundaries := engine.RedactStringWithOffsets(rendered.String(), boundaries)
	if len(line) <= commandLineLimit {
		return line
	}

	const suffix = "..."
	prefixLimit := commandLineLimit - len(suffix)
	lastBoundary := -1
	for _, boundary := range boundaries {
		if boundary >= 0 && boundary <= prefixLimit {
			lastBoundary = boundary
		}
	}
	if lastBoundary >= 0 {
		return line[:lastBoundary] + suffix
	}

	cut := prefixLimit
	for cut > 0 && !utf8.RuneStart(line[cut]) {
		cut--
	}
	return line[:cut] + suffix
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.IndexFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || r == '/' || r == ':' ||
			r == '=' || r == '@' || r == '+' ||
			(r >= '0' && r <= '9') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= 'a' && r <= 'z'))
	}) == -1 {
		return s
	}
	return strconv.Quote(s)
}

// DHF-REQ: keel/requirement-210
func loggerRedactor(logger Logger) *redaction.Engine {
	if r, ok := logger.(interface{ Redactor() *redaction.Engine }); ok {
		return r.Redactor()
	}
	if l, ok := logger.(*slog.Logger); ok {
		if r, ok := l.Handler().(interface{ Redactor() *redaction.Engine }); ok {
			return r.Redactor()
		}
	}
	return redaction.Default()
}

func (w *captureWriter) byteCount() int64 {
	if !w.observed {
		return -1
	}
	return w.count
}

// RedactString protects adapter records and error text with this run's current engine.
// DHF-REQ: keel/requirement-211
func (p *Process) RedactString(s string) string { return loggerRedactor(p.logger).RedactString(s) }

// RedactError masks error text with this run's current engine while preserving
// its cause for errors.Is and errors.As. Nil and clean errors are unchanged.
// Unwrapping the result exposes the original text.
//
// DHF-REQ: keel/requirement-242
func (p *Process) RedactError(err error) error { return loggerRedactor(p.logger).RedactError(err) }

// KillReason describes why keel ended a child.
// DHF-REQ: keel/requirement-33
type KillReason string

// DHF-REQ: keel/requirement-203, keel/requirement-218
const (
	// KillReasonWriterError means the caller's output writer failed.
	KillReasonWriterError KillReason = "writer_error"
	// KillReasonOutputLimit means the output byte budget was exceeded.
	KillReasonOutputLimit KillReason = "output_limit"
	// KillReasonContextCancel means the context was canceled or its deadline passed.
	KillReasonContextCancel KillReason = "context_cancel"
)
