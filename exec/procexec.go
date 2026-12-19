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
	redaction "github.com/david-aggeler/keel/internal/redact"
	logging "github.com/david-aggeler/keel/log"
)

type processLogger interface {
	Debug(msg string, args ...any)
	Error(msg string, args ...any)
	Info(msg string, args ...any)
	InfoContext(ctx context.Context, msg string, args ...any)
}

// DefaultMaxOutputBytes is the fail-closed child-output ceiling used when a
// request supplies no positive MaxOutputBytes value. [Request.UnboundedTee]
// exempts tee-only streams; retained output always uses this ceiling.
//
// DHF-REQ: keel/requirement-81
const DefaultMaxOutputBytes = 64 * 1024 * 1024

// ErrOutputLimitExceeded identifies runs killed because their combined captured
// stdout and stderr exceeded the configured output ceiling.
//
// DHF-REQ: keel/requirement-81
var ErrOutputLimitExceeded = errors.New("keel/exec: output limit exceeded")

// Request describes a plain external command launch. Only Program is required;
// the zero value of every other field is a usable default.
type Request struct {
	// Program is the binary to run, resolved via PATH when not an absolute path.
	Program string
	// Args are the command arguments (argv without the program name).
	Args []string
	// Dir is the child's working directory. Empty means the current process
	// working directory.
	Dir string
	// Env is the child's full environment as "KEY=VALUE" entries. Nil inherits
	// the parent process environment unchanged.
	Env []string
	// Stdin, when non-nil, is connected to the child's standard input. For a
	// reader other than *os.File, os/exec copies in a goroutine and Wait waits
	// for that copy. A caller holding an io.Pipe writer must close it or call
	// Wait from another goroutine.
	Stdin io.Reader
	// Stdout, when non-nil, is the tee that receives a verbatim copy of the
	// child's stdout, and it then becomes the caller's only copy: [Result.Stdout]
	// is left empty so the same bytes cannot be read twice. Set CaptureWithTee to
	// have both carry the stream. Nil selects the capture instead, and the
	// line-wise child-output log is emitted either way. A writer that never
	// returns blocks Wait; the caller owns its writer's liveness.
	// Delivery to Stdout and Stderr is serialized when their values are equal
	// or either value cannot be compared. Use distinct comparable pointers for
	// writers that require independent delivery on the two streams.
	Stdout io.Writer
	// Stderr, when non-nil, is the tee that receives a verbatim copy of the
	// child's stderr, and it then becomes the caller's only copy: [Result.Stderr]
	// is left empty so the same bytes cannot be read twice. Set CaptureWithTee to
	// have both carry the stream. Nil selects the capture instead, and the
	// line-wise child-output log is emitted either way. A writer that never
	// returns blocks Wait; the caller owns its writer's liveness.
	// Delivery follows the serialization rules documented on Stdout.
	Stderr io.Writer
	// CaptureWithTee delivers a stream through both paths at once — the tee
	// writer and the Result capture — for every stream whose tee writer is
	// non-nil. It is the only way to get both, and it exists for the caller who
	// wants one path live and the other quotable (streaming progress plus a tail
	// in an error message). The zero value keeps delivery to exactly one path.
	//
	// DHF-REQ: keel/requirement-150
	CaptureWithTee bool
	// UnboundedTee exempts tee-only streams from MaxOutputBytes. It has no
	// effect on a stream retained for Result, including one selected by
	// CaptureWithTee. The zero value keeps tee-only streams bounded.
	//
	// DHF-REQ: keel/requirement-81
	UnboundedTee bool
	// MaxOutputBytes is the hard ceiling on combined retained and bounded-tee
	// stdout and stderr bytes for this run. A non-positive value uses
	// [DefaultMaxOutputBytes]. UnboundedTee is the only exemption, and only for
	// tee-only streams; no value disables the ceiling on retained output.
	MaxOutputBytes int
	// Logger receives the START/END lifecycle and per-line output records, each
	// carrying the child's process_id. Nil — including a typed nil such as a nil
	// *slog.Logger — produces no output at all: keel/exec never reaches for a
	// sink the caller did not supply. Inject a logger to get records, or
	// [keel/log.Discard] to state the silence deliberately.
	Logger processLogger
	// SensitiveArgs marks argv indices whose values must be masked as [REDACTED]
	// in the logged command line (e.g. a token passed positionally).
	SensitiveArgs map[int]bool
	// Configure, when non-nil, is called with the prepared [os/exec.Cmd] just
	// before it starts — the escape hatch for setting a process group, custom
	// Cancel, WaitDelay, or other fields keel/exec does not model directly.
	Configure func(*exec.Cmd)
	// Classify, when non-nil, is the per-process-type adapter (keel/requirement-2)
	// for a child whose output format the caller knows. keel/exec calls it once
	// per clean output line with the stream name ("stdout" or "stderr") and the
	// retained raw line prefix, and applies the returned [LineClass]. For a line
	// longer than the child-output log cap, the dropped suffix is not available
	// to the classifier. Core keel/exec never reads a level out of the text
	// itself; nil leaves every line unclassified.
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
	// Declared is the level the child itself declared on this line, carried in
	// the record's "declared_level" field. It never changes the record's own
	// severity. Nil means the child declared none, or the adapter could not
	// read one, and the field is then absent: an absent level is never
	// reported as an inferred one.
	Declared slog.Leveler
}

// FailureTailLines is the default number of most recent child output lines,
// across both streams, that [Process.Wait] replays when the child exits
// non-zero, at Error unless [Request.FailureLevel] says otherwise. A keel/log
// Logger can override it through Config.FailureTailLines.
//
// DHF-REQ: keel/requirement-24, keel/requirement-193
const FailureTailLines = 20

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
type Result struct {
	// ExitCode is the child's exit status (-1 if it never produced one).
	ExitCode int
	// Duration is the wall-clock time from start to reap.
	Duration time.Duration
	// Stdout is the full captured standard output, and it is empty when the run's
	// [Request.Stdout] tee writer was non-nil — that tee then holds the bytes
	// instead. Set [Request.CaptureWithTee] to have both carry the stream.
	Stdout string
	// Stderr is the full captured standard error, and it is empty when the run's
	// [Request.Stderr] tee writer was non-nil — that tee then holds the bytes
	// instead. Set [Request.CaptureWithTee] to have both carry the stream.
	Stderr string
}

// Process is a started subprocess supervised by ProcessStart.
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
	logger        processLogger
	tail          *outputTail
	failure       slog.Level
	waitErr       error
	result        Result
	waitCh        chan error
	once          sync.Once
	outputFailure *outputFailure
}

// ProcessStart launches the command described by req and returns a running
// [Process] without waiting for it to finish. It emits the "process start"
// lifecycle record (program, command_line, working_dir, process_id), wires
// stdout/stderr through the capturing, mirroring, redacting writers, and starts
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
func ProcessStart(ctx context.Context, req Request) (*Process, error) {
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
	if req.Env != nil {
		cmd.Env = req.Env
	}
	if req.Stdin != nil {
		cmd.Stdin = req.Stdin
	}
	if req.Configure != nil {
		req.Configure(cmd)
	}

	// DHF-REQ: keel/requirement-192
	logger := req.Logger
	if logsink.Absent(logger) {
		// A library handed no sink stays silent: reaching for slog.Default()
		// would emit outside the caller's formatter, file sinks, and redaction.
		// A typed nil counts as no sink, not as a panic on the first record.
		// DHF-REQ: keel/requirement-122
		logger = logging.Discard()
	}
	workingDir := req.Dir
	if workingDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workingDir = cwd
		}
	}
	processID := newProcessID()
	// The start attribute set is canonical: built once here, logged on process
	// start, and repeated on process end, so end is a superset by construction.
	// DHF-REQ: keel/requirement-183
	startAttrs := withProcessID([]any{
		"program", req.Program,
		"command_line", renderCommandLine(req.Program, req.Args, req.SensitiveArgs),
		"working_dir", workingDir,
	}, processID)
	if req.UnboundedTee {
		startAttrs = append(startAttrs, "unbounded_tee", true)
	}
	logger.InfoContext(ctx, "process start", append([]any{"event_type", "process_start"}, startAttrs...)...)

	// All termination paths share the configured cancellation operation,
	// including context cancellation and output failures.
	// DHF-REQ: keel/requirement-203
	failureState := &outputFailure{}
	cancel := cmd.Cancel
	var cancelOnce sync.Once
	var cancelErr error
	terminate := func() error {
		cancelOnce.Do(func() {
			failureState.setReason("context_cancel")
			if cancel != nil {
				cancelErr = cancel()
			} else if cmd.Process != nil {
				cancelErr = cmd.Process.Kill()
			}
		})
		return cancelErr
	}
	// A caller can disable context cancellation by setting Cancel to nil.
	// Preserve that choice; output failures still use the direct-kill fallback.
	if cancel != nil {
		cmd.Cancel = terminate
	}
	failureState.cancel = func() error {
		err := terminate()
		cancelCommand()
		return err
	}
	var outputLimit *outputLimit
	outputLimit = newOutputLimit(req.MaxOutputBytes, func() {
		failureState.fail(outputLimit.Err())
	})
	// A stream with a tee writer delivers through that tee alone unless the caller
	// asked for both paths, so the capture cannot silently hand back a second copy
	// of the same bytes. A tee-only stream retains no capture; it remains bounded
	// unless the caller explicitly selects UnboundedTee. Line logging has its own
	// bounded partial-line prefix and does not depend on the capture buffer.
	// DHF-REQ: keel/requirement-81, keel/requirement-150
	tail := &outputTail{capacity: resolveFailureTailLines(logger)}
	stdout := &captureWriter{stream: req.Stdout, logger: logger, program: req.Program, processID: processID, streamName: "stdout", limit: outputLimit,
		suppressCapture: req.Stdout != nil && !req.CaptureWithTee, exemptFromLimit: req.Stdout != nil && !req.CaptureWithTee && req.UnboundedTee,
		classify: req.Classify, tail: tail}
	stderr := &captureWriter{stream: req.Stderr, logger: logger, program: req.Program, processID: processID, streamName: "stderr", limit: outputLimit,
		suppressCapture: req.Stderr != nil && !req.CaptureWithTee, exemptFromLimit: req.Stderr != nil && !req.CaptureWithTee && req.UnboundedTee,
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
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	// A typed-nil Leveler counts as no override, the same rule as Logger above:
	// a plain "!= nil" check passes it and Level then panics after the start
	// record, leaving its process_id unclosed.
	// DHF-REQ: keel/requirement-24 (keel/ac-799)
	failure := slog.LevelError
	if !logsink.Absent(req.FailureLevel) {
		failure = req.FailureLevel.Level()
	}
	started := time.Now()
	if err := cmd.Start(); err != nil {
		cancelCommand()
		// The start record already holds a process_id; close it with one end
		// record. No exit_code: no process exists to have one.
		// DHF-REQ: keel/requirement-183
		logAt(logger, failure, "process end", endArgs(startAttrs, started, "error", err.Error())...)
		return nil, fmt.Errorf("keel/exec: start %s: %w", req.Program, err)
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
		waitCh:        make(chan error, 1),
		outputFailure: failureState,
	}
	go func() {
		err := cmd.Wait()
		cancelCommand()
		p.waitCh <- err
		close(p.waitCh)
	}()
	return p, nil
}

// Wait blocks until the process exits and returns its captured result. It may
// be called more than once; the process is reaped, captured result assembled,
// and "process end" lifecycle record emitted only on the first call.
//
// The first output-writer error takes precedence over exit and context errors.
// A zero exit with no error ends at Info. Any other outcome, including -1 for
// a child that never produced an exit status,
// first replays the last [FailureTailLines] output lines at Error and then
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
// output_tail_lines on a non-zero exit.
//
// DHF-REQ: keel/requirement-1, keel/requirement-24, keel/requirement-171, keel/requirement-183
func (p *Process) Wait() (Result, error) {
	if p == nil {
		return Result{ExitCode: -1}, errors.New("keel/exec: nil process")
	}

	p.once.Do(func() {
		p.waitErr = <-p.waitCh
		// cmd.Wait has returned, so all output has been copied to the capture
		// writers; emit any trailing unterminated line before building Result.
		p.stdout.flush()
		p.stderr.flush()

		exitCode := -1
		if p.cmd.ProcessState != nil {
			exitCode = p.cmd.ProcessState.ExitCode()
		}
		p.result = Result{
			ExitCode: exitCode,
			Duration: time.Since(p.started),
			Stdout:   p.stdout.capture(),
			Stderr:   p.stderr.capture(),
		}
		if outputErr := p.outputFailure.Err(); outputErr != nil {
			p.waitErr = outputErr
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
			args := []any{
				"event_type", "process_output_tail",
				"stream", line.stream,
				"data", line.data,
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

	return p.result, p.waitErr
}

// endArgs builds the process end record's args for a started process.
//
// DHF-REQ: keel/requirement-183
func (p *Process) endArgs(extra ...any) []any {
	if reason := p.outputFailure.Reason(); reason != "" {
		extra = append(extra, "kill_reason", reason)
	}
	return endArgs(p.startAttrs, p.started, extra...)
}

// endArgs builds a process end record's args: event_type, then every start
// attribute under its own key and value, then started_at (RFC 3339 nano, UTC),
// then the outcome attributes in extra. ProcessStart uses it directly on a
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
	mu             sync.Mutex
	buf            bytes.Buffer
	pending        bytes.Buffer
	pendingDropped uint64
	pendingVisible bool
	pendingUTF8    [utf8.UTFMax]byte
	pendingUTF8Len int
	stream         io.Writer
	streamMu       *sync.Mutex
	onError        func(error)
	logger         processLogger
	// program is the Request's Program; it tags output records at Warn or
	// higher so a line that reaches the default console names its command.
	program string
	// processID is the owning Process's correlation id, stamped on every
	// output record.
	processID  string
	streamName string
	limit      *outputLimit
	// suppressCapture withholds the buffered bytes from [Result], leaving the
	// caller's tee writer as the single delivery path for this stream.
	suppressCapture bool
	// exemptFromLimit is true only for an explicitly unbounded tee-only stream.
	exemptFromLimit bool
	// classify is the caller's per-process-type adapter; nil classifies nothing.
	classify func(stream, line string) LineClass
	// tail is shared by both streams of one process and keeps the most recent
	// lines for the failure replay. Nil keeps none.
	tail *outputTail
}

// DHF-REQ: openbrain/requirement-602, keel/requirement-24, keel/requirement-81, keel/requirement-150, keel/requirement-151
func (w *captureWriter) Write(p []byte) (int, error) {
	allowed := len(p)
	var limitErr error
	if !w.exemptFromLimit {
		allowed, limitErr = w.limit.Reserve(len(p))
	}
	if allowed == 0 {
		return 0, limitErr
	}
	p = p[:allowed]

	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.suppressCapture {
		_, _ = w.buf.Write(p)
	}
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
			// The capture buffer and the output-limit budget have both already
			// committed this chunk, and neither is reversible, so the honest
			// count is what was kept — not what the tee accepted. Reporting
			// zero here told os/exec's copy loop the bytes never landed while
			// Result and the remaining ceiling said they had.
			// DHF-REQ: keel/requirement-151
			return len(p), err
		}
	}
	return len(p), limitErr
}

// appendPending retains a bounded prefix of the current logical line and
// counts the remainder without allocating for it.
func (w *captureWriter) appendPending(p []byte) {
	w.updatePendingVisibility(p)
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
	w.pending.Reset()
	w.pendingDropped = 0
	w.pendingVisible = false
	w.pendingUTF8Len = 0
	w.logLine(line, truncated, visible)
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
// DHF-REQ: keel/requirement-24, keel/requirement-167, keel/requirement-171
func (w *captureWriter) logLine(line string, truncated uint64, visible bool) {
	lineBytes := saturatingAddUint64(uint64(len(line)), truncated)
	line = strings.TrimRight(line, "\r")
	if !visible {
		return
	}
	var class LineClass
	if w.classify != nil {
		class = w.classify(w.streamName, line)
	}
	data := redactedString(line, truncated > 0)
	if truncated > 0 {
		dataLimit := uint64(maxLogLineBytes)
		if lineBytes < dataLimit {
			dataLimit = lineBytes
		}
		if uint64(len(data)) > dataLimit {
			cut := int(dataLimit)
			for cut > 0 && !utf8.RuneStart(data[cut]) {
				cut--
			}
			data = data[:cut]
		}
		// ac-889 defines truncation against the emitted, already-redacted data,
		// so length-changing redaction is part of the exact byte delta. Capping
		// expanding redaction at the original logical-line length keeps that
		// delta non-negative as well as exact.
		truncated = lineBytes - uint64(len(data))
	}
	w.tail.add(w.streamName, data, class.Declared, truncated)

	args := []any{
		"event_type", "process_output",
		"stream", w.streamName,
		"data", data,
	}
	if class.Declared != nil {
		args = append(args, "declared_level", class.Declared.Level().String())
	}
	if truncated > 0 {
		args = append(args, "truncated_bytes", truncated)
	}
	// Resolve the level once: the tag decision and the emitted record must
	// agree even when the logger carries a configured child-output level.
	level := childOutputLevel(w.logger, class)
	args = appendProgramAtWarn(args, level, w.program)
	logAt(w.logger, level, "process output", withProcessID(args, w.processID)...)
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
func childOutputLevel(logger processLogger, class LineClass) slog.Level {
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
func resolveFailureTailLines(logger processLogger) int {
	if configured, ok := logger.(failureTailLogger); ok {
		if lines := configured.FailureTailLines(); lines >= 1 && lines <= 1000 {
			return lines
		}
	}
	return FailureTailLines
}

// levelLogger is the optional logger capability to emit at an arbitrary
// level. keel/log's Logger and *slog.Logger both provide it.
type levelLogger interface {
	Log(ctx context.Context, level slog.Level, msg string, args ...any)
}

// logAt emits at level. A logger without Log gets the nearest of its three
// methods at or below level.
func logAt(logger processLogger, level slog.Level, msg string, args ...any) {
	if ll, ok := logger.(levelLogger); ok {
		ll.Log(context.Background(), level, msg, args...)
		return
	}
	switch {
	case level >= slog.LevelError:
		logger.Error(msg, args...)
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
}

func (t *outputTail) add(stream, data string, declared slog.Leveler, truncated uint64) {
	if t == nil {
		return
	}
	line := tailLine{stream: stream, data: data, declared: declared, truncated: truncated}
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
		capacity = FailureTailLines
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

// capture returns the bytes this stream contributes to [Result], which is
// nothing when the caller's tee writer is the selected delivery path.
//
// DHF-REQ: keel/requirement-150
func (w *captureWriter) capture() string {
	if w.suppressCapture {
		return ""
	}
	return w.String()
}

func (w *captureWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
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
		max = DefaultMaxOutputBytes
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
		l.err = fmt.Errorf("%w: counted child output reached %d bytes", ErrOutputLimitExceeded, l.max)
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

func renderCommandLine(program string, args []string, sensitiveArgs map[int]bool) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, shellQuote(program))
	for i, arg := range args {
		if sensitiveArgs[i] {
			arg = "[REDACTED]"
		}
		parts = append(parts, shellQuote(arg))
	}
	return capCommandLine(parts)
}

const commandLineLimit = 2048

// capCommandLine redacts the complete rendering before deciding whether it
// needs a cap. When it does, it searches prefixes made only of complete
// rendered arguments, so redaction cannot erase quoting syntax and turn a
// real argument boundary into apparent quoted content.
//
// DHF-REQ: keel/requirement-191
func capCommandLine(parts []string) string {
	var rendered strings.Builder
	boundaries := make([]int, 0, len(parts)-1)
	for i, part := range parts {
		if i > 0 {
			boundaries = append(boundaries, rendered.Len())
			rendered.WriteByte(' ')
		}
		rendered.WriteString(part)
	}
	line, boundaries := redaction.StringWithOffsets(rendered.String(), boundaries)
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

func redactedString(s string, truncated bool) string {
	if !truncated {
		return logging.RedactErr(errors.New(s)).Error()
	}
	// Complete any credential syntax whose terminator fell beyond the retained
	// prefix. Redaction then sees the sensitive span without retaining the
	// dropped suffix. Removing the synthetic terminator restores the bounded
	// prefix shape; conservative masking is preferable to exposing a secret.
	return strings.TrimSuffix(redaction.String(s+"@"), "@")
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
