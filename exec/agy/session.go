package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/adapterenv"
	"github.com/david-aggeler/keel/exec/internal/logsink"
	"github.com/david-aggeler/keel/exec/internal/preflight"
	"github.com/david-aggeler/keel/exec/internal/retention"
	logging "github.com/david-aggeler/keel/log"
)

// ErrSessionClosed is returned by [Session.Send] after the session ended:
// by an ERROR result (also one that arrives with no turn outstanding), by stdout EOF before a turn's result, by
// [Session.Cancel], by the end of a Send's ctx, or by [Session.Close]. Such a
// Send writes nothing to agy's stdin.
//
// DHF-REQ: keel/requirement-234
var ErrSessionClosed = errors.New("keel/exec/agy: session closed")

// SessionRequest describes one multi-turn agy session over stdin. Mode is
// required. There is no Prompt: every prompt goes through [Session.Send].
// There is no field that resumes an earlier conversation: every session
// starts a new conversation.
//
// DHF-REQ: keel/requirement-234
type SessionRequest struct {
	// Mode is required and always passed as --mode. See [Mode]; [ModeBypass]
	// is gated as in [Run].
	Mode Mode
	// Model is passed as --model when non-empty.
	Model string
	// Effort is passed as --effort when non-empty.
	Effort string
	// JSONSchema is passed inline as --json-schema when non-empty. agy
	// applies it to every turn.
	JSONSchema string
	// AllowedTools is passed as --settings {"permissions":{"allow":[...]}}
	// when non-nil.
	AllowedTools []string
	// Bin is the agy binary to execute. Empty → "agy" (resolved via PATH).
	Bin string
	// Dir is the working directory of the agy process.
	Dir string
	// Env is the complete child environment when non-nil. Nil gives
	// [NewEnv].
	Env *procexec.Env
	// OutputBudgetBytes bounds the output of the whole session: the volume
	// limit keel/exec enforces on stdout and stderr together, and the
	// retained stderr and pending stdout line. A non-positive value uses
	// [procexec.DefaultCaptureBytes]. Overflow kills agy and ends the
	// session.
	//
	// DHF-REQ: keel/requirement-204
	OutputBudgetBytes int
	// Logger receives the process lifecycle, one `agy turn` record per
	// turn and the curated agy progress records. Nil produces no output.
	Logger procexec.Logger
	// OnEvent, if non-nil, is called once per decoded event in arrival
	// order, on the goroutine that reads agy's stdout; a trailing line with
	// no newline is decoded on the goroutine that reaps agy. For a result
	// event it runs after the turn the result closes was handed to its Send.
	// OnEvent must not call [Session.Send] or [Session.Close]: Send waits
	// for a result only that reader goroutine decodes, and Close waits for
	// that reap.
	OnEvent func(Event)
	// AllowInconclusivePreflight lets StartSession start after a Preflight
	// that gave no verdict, as [Request.AllowInconclusivePreflight] does.
	AllowInconclusivePreflight bool
}

// TurnResult is the outcome of one [Session.Send]: the fields of the
// `result` event that closed the turn, and the deltas of agy's cumulative
// counters against the previous turn. It never carries the process exit
// code: that decides only the session outcome ([SessionResult.Process]).
//
// DHF-REQ: keel/requirement-234
type TurnResult struct {
	// Status is the closing result's status.
	Status Status
	// FinishedReason is the closing result's finished_reason; empty on a
	// normal end.
	FinishedReason string
	// Text is the closing result's response; empty when Status is ERROR,
	// because agy repeats the previous response there.
	Text string
	// StructuredOutput is the closing result's structured_output; nil when
	// Status is ERROR or the field is absent.
	StructuredOutput json.RawMessage
	// Usage is the cumulative usage after the turn, as agy reports it.
	Usage Usage
	// UsageDelta is Usage minus the previous turn's Usage; zero when Status
	// is ERROR.
	UsageDelta Usage
	// TurnsDelta is num_turns minus the previous turn's num_turns.
	TurnsDelta int
	// DurationDelta is duration_seconds minus the previous turn's.
	DurationDelta time.Duration
	// NewDenials holds the denied_actions entries beyond the previous turn's
	// count.
	NewDenials []Denial
	// SessionEnded is true when Status is ERROR or the session ended during
	// the turn.
	SessionEnded bool
}

// SessionResult is the outcome of a whole session, returned by
// [Session.Close].
//
// DHF-REQ: keel/requirement-234
type SessionResult struct {
	// Process is the agy process result: exit code, duration, kill reason.
	Process procexec.Result
	// UnexpectedResult is the first result event that arrived with no turn
	// outstanding, or nil.
	UnexpectedResult *Event
}

// turnOutcome is what the stdout reader or an ending path hands the waiting
// Send.
type turnOutcome struct {
	turn TurnResult
	err  error
}

// Session is one long-lived agy process driven over stdin. At most one turn
// is outstanding at a time. Its methods are safe for concurrent use.
//
// DHF-REQ: keel/requirement-234
type Session struct {
	bin    string
	logger procexec.Logger
	proc   *procexec.Process
	stderr *procexec.Capture
	budget *retention.Budget
	// reader decodes agy's stdout; wait flushes its trailing line.
	reader *sessionWriter
	// stop cancels the process context: keel/exec then runs the graceful
	// cancel policy (SIGTERM, grace, SIGKILL).
	stop context.CancelFunc
	// exited is closed after the process was reaped and the state below
	// holds its result.
	exited chan struct{}

	mu sync.Mutex
	// stdin is the write end of agy's stdin pipe; nil once closed.
	stdin       *os.File
	outstanding chan turnOutcome
	ended       error
	convID      string
	prev        resultBody
	unexpected  *Event
	procResult  procexec.Result
	waitErr     error
	closeOnce   sync.Once
	closeErr    error
}

// closeWait is the time Close waits for agy to exit after stdin EOF before
// it ends the process through the graceful-cancel contract. It reads the
// package-internal grace hook, so it is exec.DefaultCancelGrace.
//
// DHF-REQ: keel/requirement-234
func closeWait() time.Duration { return cancelGrace }

// sendCtxEndHook runs after a Send observed its ctx end and before it takes
// the lock to decide between the delivered result and a cancel. Tests set it
// to place a result delivery in that window; it is a no-op otherwise.
var sendCtxEndHook = func() {}

// StartSession starts one multi-turn agy session.
//
// It refuses, before any process starts, a req.Mode outside the closed set
// (an empty Mode included; the error names Mode) and [ModeBypass] while its
// mapping is not enabled ([ErrModeNotVerified]). It then runs [Preflight]
// with req.Bin, req.Dir, req.Env, req.Model and req.Logger and refuses as
// [Run] does: a failed login ([procexec.ErrAuthFailed]), an exhausted limit
// window, an unlisted model, or a Preflight with no verdict unless
// req.AllowInconclusivePreflight is set.
//
// It starts `agy --input-format stream-json --output-format stream-json
// --disable-slash-commands --mode <mode>` with no -p argument, plus
// --model, --effort, --json-schema and --settings for the optional fields
// set. agy's stdin is a pipe the Session owns. ctx bounds the Preflight and
// the start only; the running session is ended by [Session.Close] or
// [Session.Cancel].
//
// DHF-REQ: keel/requirement-234, keel/requirement-235, keel/requirement-237
func StartSession(ctx context.Context, req SessionRequest) (*Session, error) {
	modeArgv, err := modeArgs(req.Mode)
	if err != nil {
		return nil, err
	}
	if req.Env == nil {
		req.Env = NewEnv()
	}
	bin := req.Bin
	if bin == "" {
		bin = "agy"
	}
	logger := req.Logger
	if logsink.Absent(logger) {
		logger = logging.Discard()
	}
	// DHF-REQ: keel/requirement-235
	pf, facts, pfErr := preflightRun(ctx, procexec.PreflightRequest{
		Bin: bin, Dir: req.Dir, Env: req.Env, Model: req.Model, Timeout: preflight.RunTimeout, Logger: req.Logger,
	})
	gate := preflight.Gate{Prefix: "keel/exec/agy", VerifiedVersion: VerifiedVersion, AllowInconclusive: req.AllowInconclusivePreflight, Logger: req.Logger}
	if err := gate.Decide(pf, facts, pfErr); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("keel/exec/agy: start session: %w", err)
	}

	args := append([]string{"--input-format", "stream-json", "--output-format", "stream-json", "--disable-slash-commands"}, modeArgv...)
	optional, err := optionalArgs(req.Model, req.Effort, req.JSONSchema, req.AllowedTools)
	if err != nil {
		return nil, err
	}
	args = append(args, optional...)

	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("keel/exec/agy: stdin pipe: %w", err)
	}
	// The process outlives ctx: only Close and Cancel end it.
	procCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	s := &Session{
		bin:    bin,
		logger: logger,
		stop:   stop,
		exited: make(chan struct{}),
		stdin:  stdinWrite,
		budget: retention.New(req.OutputBudgetBytes),
	}
	s.stderr = procexec.NewCapture(req.OutputBudgetBytes)
	ready := make(chan struct{})
	reader := &sessionWriter{s: s, onEvent: req.OnEvent}
	reader.lineDecoder = lineDecoder{budget: s.budget, consume: reader.consumeLine}
	s.reader = reader
	reader.progress = &streamWriter{logger: logger, steps: map[int]*stepText{}}
	reader.progress.redact = func(text string) string {
		<-ready
		if s.proc != nil {
			return s.proc.RedactString(text)
		}
		return text
	}
	reader.redact = reader.progress.redact
	proc, err := procexec.Start(procCtx, procexec.Request{
		Program:        bin,
		Args:           args,
		Dir:            req.Dir,
		Env:            req.Env,
		Stdin:          stdinRead,
		Stdout:         reader,
		Stderr:         &retention.CaptureWriter{Budget: s.budget, Capture: s.stderr},
		MaxOutputBytes: s.budget.Limit(),
		Logger:         logger,
		StartAttrs:     []any{"catalog_size", pf.CatalogSize, "model", pf.Model},
		// DHF-REQ: keel/requirement-237
		Cancel: cancelPolicy(),
	})
	s.proc = proc
	close(ready)
	// The child holds its own copy of the read end.
	_ = stdinRead.Close()
	if err != nil {
		stop()
		_ = stdinWrite.Close()
		return nil, fmt.Errorf("keel/exec/agy: %w", err)
	}
	go s.wait()
	return s, nil
}

// wait reaps agy and ends the session. A turn still outstanding fails: its
// result never arrived before stdout ended.
//
// DHF-REQ: keel/requirement-234
func (s *Session) wait() {
	res, err := s.proc.Wait()
	// All output has been copied: decode a trailing line with no newline
	// before the outstanding turn is failed. It may close that turn.
	decodeErr := s.reader.Err()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.procResult, s.waitErr = res, s.budget.Verdict(err)
	s.closeStdinLocked()
	reason := fmt.Errorf("%w: agy exited (exit code %d)", ErrSessionClosed, res.ExitCode)
	if s.outstanding != nil {
		err := fmt.Errorf("keel/exec/agy: %s stdout ended with no result event for the outstanding turn (exit code %d): %w — stderr: %s",
			s.bin, res.ExitCode, ErrSessionClosed, s.stderrText())
		if decodeErr != nil {
			err = fmt.Errorf("%w (stdout decode: %w)", err, decodeErr)
		}
		s.deliverLocked(turnOutcome{
			turn: TurnResult{SessionEnded: true},
			// Redacted as Run and Close redact: stderr may carry a secret.
			err: adapterenv.RedactError(err, s.proc.RedactString),
		})
		s.logger.Warn("agy session ended before the turn's result", "exit_code", res.ExitCode)
	} else if decodeErr != nil {
		// No turn to carry it: record the stream's first decode failure.
		s.logger.Warn("agy session stdout decode failed", "error", s.proc.RedactString(decodeErr.Error()))
	}
	s.endLocked(reason)
	close(s.exited)
}

// Send runs one turn: it writes exactly one line
// `{"event":"user","message":{"content":<prompt>}}` to agy's stdin and
// returns the [TurnResult] of the `result` event that closes the turn.
//
// Send refuses, without writing and in this order, a call after the
// session ended ([ErrSessionClosed], whatever the prompt or ctx), a call
// while another turn is outstanding, an empty prompt, and a ctx that has
// already ended (the error matches ctx.Err() and the session stays open).
// The turn fails (non-nil error, TurnResult still returned) when its Status
// is not SUCCESS, when NewDenials is non-empty, or when FinishedReason is
// non-empty; only a Status of ERROR also ends the session. Stdout EOF before
// the result, or [Session.Cancel] during the turn, ends the session and
// returns an error that matches [ErrSessionClosed]. When ctx ends while the
// turn is outstanding, Send cancels the session as Cancel does and returns
// an error that matches ctx.Err(): agy cannot drop one turn and keep the
// session. A result that closed the turn before that decision wins: Send
// returns it and the session stays open.
//
// DHF-REQ: keel/requirement-234
func (s *Session) Send(ctx context.Context, prompt string) (TurnResult, error) {
	line, err := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"content": prompt}})
	if err != nil {
		return TurnResult{}, fmt.Errorf("keel/exec/agy: Send: encode prompt: %w", err)
	}
	line = append(line, '\n')

	// Refusals, in order, all before the turn exists: an ended session wins
	// over every other refusal, so a caller always sees ErrSessionClosed
	// once the session is gone.
	s.mu.Lock()
	if s.ended != nil {
		err := s.ended
		s.mu.Unlock()
		return TurnResult{}, fmt.Errorf("keel/exec/agy: Send: %w", err)
	}
	if s.outstanding != nil {
		s.mu.Unlock()
		return TurnResult{}, errors.New("keel/exec/agy: Send: a turn is outstanding; one turn at a time")
	}
	if prompt == "" {
		s.mu.Unlock()
		return TurnResult{}, errors.New("keel/exec/agy: Send: prompt is empty (required)")
	}
	// A ctx that has already ended can do no work: agy is handed no prompt
	// and the session stays open.
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return TurnResult{}, fmt.Errorf("keel/exec/agy: Send: context ended before the write: %w", err)
	}
	ch := make(chan turnOutcome, 1)
	s.outstanding = ch
	stdin := s.stdin
	s.mu.Unlock()

	// The write happens outside the lock: a full pipe must not block Cancel.
	if _, err := stdin.Write(line); err != nil {
		s.mu.Lock()
		if s.outstanding != ch {
			// Cancel or the reaper already closed this turn.
			s.mu.Unlock()
			out := <-ch
			return out.turn, out.err
		}
		s.outstanding = nil
		if s.ended != nil {
			// Close or the reaper ended the session and closed stdin: the
			// write lost that race. No cancel, so a graceful Close stays one.
			ended := s.ended
			s.mu.Unlock()
			return TurnResult{SessionEnded: true}, fmt.Errorf("keel/exec/agy: Send: write stdin: %w (%w)", err, ended)
		}
		s.endLocked(fmt.Errorf("%w: stdin write failed: %v", ErrSessionClosed, err))
		s.mu.Unlock()
		s.stop()
		return TurnResult{SessionEnded: true}, fmt.Errorf("keel/exec/agy: Send: write stdin: %w (%w)", err, ErrSessionClosed)
	}

	select {
	case out := <-ch:
		return out.turn, out.err
	case <-ctx.Done():
	}
	sendCtxEndHook()
	// Decide under the lock: a turn the reader, Cancel or the reaper already
	// closed is no longer outstanding, and its outcome is in ch.
	s.mu.Lock()
	if s.outstanding != ch {
		s.mu.Unlock()
		out := <-ch
		return out.turn, out.err
	}
	ctxErr := ctx.Err()
	s.outstanding = nil
	s.endLocked(fmt.Errorf("%w: a Send's context ended while its turn was outstanding: %v", ErrSessionClosed, ctxErr))
	s.mu.Unlock()
	s.stop()
	return TurnResult{SessionEnded: true}, fmt.Errorf("keel/exec/agy: Send: turn canceled, session ended: %w", ctxErr)
}

// Cancel ends the session through the graceful-cancel contract: SIGTERM to
// agy's process group, then SIGKILL after exec.DefaultCancelGrace. A Send
// that is waiting returns an error that matches [ErrSessionClosed]. Cancel
// does not wait for the exit; [Session.Close] does.
//
// DHF-REQ: keel/requirement-234, keel/requirement-237
func (s *Session) Cancel() {
	s.cancel(fmt.Errorf("%w: canceled", ErrSessionClosed))
}

func (s *Session) cancel(reason error) {
	s.mu.Lock()
	if s.outstanding != nil {
		s.deliverLocked(turnOutcome{
			turn: TurnResult{SessionEnded: true},
			err:  fmt.Errorf("keel/exec/agy: Send: %w", reason),
		})
	}
	s.endLocked(reason)
	s.mu.Unlock()
	s.stop()
}

// Close closes agy's stdin and waits up to exec.DefaultCancelGrace for agy
// to exit; queued turns finish first. If agy has not exited by then, Close
// ends it through the graceful-cancel contract (SIGTERM, then SIGKILL), and
// SessionResult.Process records the kill. Close returns the
// [SessionResult]; the error is non-nil when agy did not exit 0 on its own.
// A later Close returns the stored result.
//
// DHF-REQ: keel/requirement-234, keel/requirement-237
func (s *Session) Close() (SessionResult, error) {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.endLocked(fmt.Errorf("%w: closed", ErrSessionClosed))
		s.closeStdinLocked()
		s.mu.Unlock()
		timer := time.NewTimer(closeWait())
		select {
		case <-s.exited:
			timer.Stop()
		case <-timer.C:
			s.logger.Warn("agy did not exit after stdin EOF; ending it through the graceful cancel",
				"wait_ms", closeWait().Milliseconds())
			s.stop()
			<-s.exited
		}
		s.stop()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.waitErr != nil {
			s.closeErr = procexec.WithResult(adapterenv.RedactError(
				fmt.Errorf("keel/exec/agy: %s session: %w — stderr: %s", s.bin, s.waitErr, s.stderrText()),
				s.proc.RedactString), s.procResult)
		}
	})
	<-s.exited
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionResult{Process: s.procResult, UnexpectedResult: s.unexpected}, s.closeErr
}

// ConversationID returns the conversation_id of the first event that
// carried one, empty before it.
//
// DHF-REQ: keel/requirement-234
func (s *Session) ConversationID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.convID
}

// endLocked marks the session ended; the first reason wins.
func (s *Session) endLocked(reason error) {
	if s.ended == nil {
		s.ended = reason
	}
}

// deliverLocked hands out to the outstanding Send.
func (s *Session) deliverLocked(out turnOutcome) {
	s.outstanding <- out
	s.outstanding = nil
}

// closeStdinLocked closes agy's stdin once.
func (s *Session) closeStdinLocked() {
	if s.stdin != nil {
		_ = s.stdin.Close()
		s.stdin = nil
	}
}

func (s *Session) stderrText() string {
	return string(bytes.TrimSpace(s.stderr.Bytes()))
}

// sessionWriter decodes agy's stdout during a session and closes turns.
//
// DHF-REQ: keel/requirement-234, keel/requirement-204
type sessionWriter struct {
	lineDecoder
	s        *Session
	onEvent  func(Event)
	redact   func(string) string
	progress *streamWriter
}

// DHF-REQ: keel/requirement-234
func (w *sessionWriter) consumeLine(line []byte) error {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil
	}
	var head struct {
		Event          string          `json:"event"`
		ConversationID string          `json:"conversation_id"`
		Result         json.RawMessage `json:"result"`
		StepUpdate     json.RawMessage `json:"step_update"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return nil
	}
	raw := make([]byte, len(line))
	copy(raw, line)
	ev := Event{Type: head.Event, Raw: raw}
	switch head.Event {
	case "result":
		var body resultBody
		if err := json.Unmarshal(head.Result, &body); err != nil {
			return fmt.Errorf("keel/exec/agy: decode result event: %w", err)
		}
		w.result(ev, head.ConversationID, body)
	case "step_update":
		w.progress.progress(head.StepUpdate)
		w.noteConversation(head.ConversationID)
	default:
		w.noteConversation(head.ConversationID)
	}
	if w.onEvent != nil {
		w.onEvent(ev)
	}
	return nil
}

func (w *sessionWriter) noteConversation(id string) {
	if id == "" {
		return
	}
	w.s.mu.Lock()
	if w.s.convID == "" {
		w.s.convID = id
	}
	w.s.mu.Unlock()
}

// result closes the outstanding turn, or records an unsolicited result.
//
// DHF-REQ: keel/requirement-234
func (w *sessionWriter) result(ev Event, headID string, body resultBody) {
	s := w.s
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range []string{headID, body.ConversationID} {
		if s.convID == "" {
			s.convID = id
		}
	}
	if s.outstanding == nil {
		if s.unexpected == nil {
			s.unexpected = &ev
		}
		attrs := []any{"status", body.Status, "finished_reason", body.FinishedReason}
		if Status(body.Status) == StatusError {
			// An ERROR result ends the session whether or not a turn is
			// outstanding: later Sends are refused without a write.
			s.endLocked(fmt.Errorf("%w: agy reported a result with status ERROR and no turn outstanding", ErrSessionClosed))
			s.closeStdinLocked()
			attrs = append(attrs, "session_ended", true)
		}
		s.logger.Warn("agy result with no turn outstanding", attrs...)
		return
	}
	turn := TurnResult{
		Status:         Status(body.Status),
		FinishedReason: body.FinishedReason,
		Usage:          body.Usage,
		TurnsDelta:     body.NumTurns - s.prev.NumTurns,
		DurationDelta:  time.Duration((body.DurationSeconds - s.prev.DurationSeconds) * float64(time.Second)),
	}
	if n := len(s.prev.DeniedActions); len(body.DeniedActions) > n {
		turn.NewDenials = append([]Denial(nil), body.DeniedActions[n:]...)
	}
	if turn.Status == StatusError {
		// agy repeats the previous response and usage on an ERROR result.
		turn.SessionEnded = true
	} else {
		turn.Text = body.Response
		if len(body.StructuredOutput) > 0 && string(body.StructuredOutput) != "null" {
			turn.StructuredOutput = body.StructuredOutput
		}
		turn.UsageDelta = subtractUsage(body.Usage, s.prev.Usage)
		s.prev = body
	}
	var err error
	if reasons := turnFailure(turn); len(reasons) > 0 {
		err = fmt.Errorf("keel/exec/agy: turn failed: %s", strings.Join(reasons, ", "))
		if body.Error != "" {
			err = fmt.Errorf("%w: %s", err, trimDetail(w.redact(body.Error)))
		}
		if turn.Status != StatusSuccess && strings.Contains(body.Error, agyAuthFailedText) {
			err = fmt.Errorf("%w — agy: %s: %w", err, agyAuthFailedText, procexec.ErrAuthFailed)
		}
	}
	attrs := []any{"status", string(turn.Status), "turns_delta", turn.TurnsDelta, "input_tokens_delta", turn.UsageDelta.InputTokens,
		"output_tokens_delta", turn.UsageDelta.OutputTokens, "duration_delta_ms", turn.DurationDelta.Milliseconds(), "new_denials", len(turn.NewDenials)}
	if turn.FinishedReason != "" {
		attrs = append(attrs, "finished_reason", turn.FinishedReason)
	}
	if turn.SessionEnded {
		err = fmt.Errorf("%w (%w)", err, ErrSessionClosed)
		s.endLocked(fmt.Errorf("%w: agy reported a result with status ERROR", ErrSessionClosed))
		// agy exits after an ERROR result; EOF lets it.
		s.closeStdinLocked()
		attrs = append(attrs, "session_ended", true)
	} else if s.ended != nil {
		// Close ended the session while this turn was queued: the turn
		// finishes with its own outcome, and the caller learns that no
		// later Send is accepted.
		turn.SessionEnded = true
		attrs = append(attrs, "session_ended", true, "end_reason", s.ended.Error())
	}
	if err != nil {
		s.logger.Warn("agy turn", attrs...)
	} else {
		s.logger.Info("agy turn", attrs...)
	}
	s.deliverLocked(turnOutcome{turn: turn, err: err})
}

// turnFailure lists why a turn failed: a status other than SUCCESS, new
// denied actions, or a finished_reason.
//
// DHF-REQ: keel/requirement-234
func turnFailure(t TurnResult) []string {
	var reasons []string
	if t.Status != StatusSuccess {
		reasons = append(reasons, "status "+string(t.Status))
	}
	if len(t.NewDenials) > 0 {
		reasons = append(reasons, fmt.Sprintf("%d new denied action(s)", len(t.NewDenials)))
	}
	if t.FinishedReason != "" {
		reasons = append(reasons, "finished_reason "+t.FinishedReason)
	}
	return reasons
}

func subtractUsage(a, b Usage) Usage {
	return Usage{
		InputTokens:     a.InputTokens - b.InputTokens,
		OutputTokens:    a.OutputTokens - b.OutputTokens,
		ThinkingTokens:  a.ThinkingTokens - b.ThinkingTokens,
		CacheReadTokens: a.CacheReadTokens - b.CacheReadTokens,
		TotalTokens:     a.TotalTokens - b.TotalTokens,
	}
}
