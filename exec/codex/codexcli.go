package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/david-aggeler/keel/exec/internal/adapterenv"
	"strings"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/logsink"
	"github.com/david-aggeler/keel/exec/internal/preflight"
	"github.com/david-aggeler/keel/exec/internal/retention"
	logging "github.com/david-aggeler/keel/log"
)

// Event is one decoded JSONL line from the codex event stream.
// DHF-REQ: keel/requirement-7
type Event struct {
	// Type is the semantic event type decoded from the JSONL line. For
	// item.started, item.completed, and item.updated envelopes, Type uses
	// item.type when non-empty. For event_msg, response_item, turn_context, and
	// session_meta envelopes, when top-level type is empty, or when an item
	// envelope has no item.type, Type falls back to payload.type, then
	// msg.type, then the top-level type. Other top-level types pass through
	// unchanged. An empty string means the line was not valid JSON or carried
	// no type in those fields.
	Type string
	// Raw is the verbatim line as emitted (no trailing newline).
	Raw json.RawMessage
}

// Result holds the captured output and process facts of a codex exec run.
// Process holds the child run facts returned by [procexec.Process.Wait].
// Events holds one [Event] for each non-blank line read from stdout, in
// arrival order, whether or not the line is valid JSON.
// ThreadID holds the thread_id from the first thread.started event that sets
// one, or an empty string when none appears.
// Run sets LastEvent after [procexec.Process.Wait] returns to point to the
// last element in Events at that moment. LastEvent is nil when Events is empty
// before the trailing-line flush, excludes any trailing line flushed afterward
// without a newline, and need not be a terminal result event.
// RawStdout holds every stdout line read, each followed by a newline,
// including blank lines.
// Limit holds the last usage-limit state decoded from the event stream, or the
// zero value when codex reported none.
//
// DHF-REQ: keel/requirement-134, keel/requirement-7
type Result struct {
	// Process reports the child run facts.
	Process procexec.Result
	// Events is every decoded event, in arrival order.
	Events []Event
	// ThreadID is the codex thread id from the thread.started event, when
	// present. It is the join key to codex's rollout transcript.
	ThreadID string
	// LastEvent points to the last non-blank, newline-terminated line read
	// before [procexec.Process.Wait] returns, regardless of JSON validity. It
	// is nil when no such line was read, and it may not be a terminal `result`
	// event.
	LastEvent *Event

	// RawStdout is the verbatim stdout (each line + "\n"). Blank lines are preserved
	// here but excluded from Events.
	RawStdout []byte
	// Limit is the last usage-limit state codex reported on this run's event
	// stream, last-wins because the value is a running measurement rather than
	// an accumulation. Its zero value means codex reported none, which
	// [procexec.LimitState.Reported] distinguishes from a reported empty
	// window.
	//
	// DHF-REQ: keel/requirement-161
	Limit procexec.LimitState
	// Denials holds, in arrival order, each command_execution item that
	// codex reported as failed because its sandbox denied the command. Their
	// count is the denied-action input of [procexec.DecideCLIOutcome], so one
	// denial fails the run.
	//
	// DHF-REQ: keel/requirement-7
	Denials []Denial
	// Preflight is the snapshot of the Preflight Run performed before it
	// spawned the run. Limit above is the post-run read; Preflight.Limit is
	// the pre-run read.
	//
	// DHF-REQ: keel/requirement-235
	Preflight procexec.PreflightResult
}

// Denial is one command codex's sandbox refused: a completed
// command_execution item with status "failed" whose aggregated output
// carries [SandboxDeniedText].
//
// DHF-REQ: keel/requirement-7
type Denial struct {
	// Command is the item's command as codex reported it.
	Command string
	// Output is the item's aggregated_output.
	Output string
	// Raw is the verbatim event line that carried the item.
	Raw json.RawMessage
}

// SandboxDeniedText is the aggregated_output text codex 0.179.0 writes on a
// command its sandbox refused. It is a fact of that codex version, not a
// documented contract; the CODEXCLI_LIVE_SMOKE denial smoke catches a change.
//
// DHF-REQ: keel/requirement-7
const SandboxDeniedText = "Command denied by sandbox"

// Request describes one headless `codex exec --json` invocation.
//
// DHF-REQ: keel/requirement-7
type Request struct {
	// Prompt is the user prompt. Run writes it to codex's stdin and then
	// closes stdin; it never appears in argv. Required.
	Prompt string
	// Dir is the working directory for the codex process. Empty means the
	// current process working directory.
	Dir string
	// Bin is the codex binary to execute. Empty → "codex" (resolved via PATH).
	// Tests point this at a stub.
	Bin string
	// Model optionally overrides the session model (--model).
	Model string
	// Timeout bounds the whole invocation. Required: Run refuses 0 or less
	// before spawning. There is no default.
	Timeout time.Duration
	// ExtraArgs are caller passthrough flags (sandbox/approvals), placed
	// before the trailing `-` that selects the stdin prompt.
	ExtraArgs []string
	// OutputBudgetBytes bounds output retained by this adapter: decoded events,
	// every raw copy (Result.RawStdout and Event.Raw), and stderr share one budget.
	// A non-positive value uses [procexec.DefaultCaptureBytes]. Overflow kills
	// the child and returns ErrOutputLimitExceeded with no Result.
	//
	// DHF-REQ: keel/requirement-81
	OutputBudgetBytes int
	// Env is the complete child environment when non-nil. Nil gives only
	// the adapter profile returned by NewEnv; InheritAll opts into the parent.
	// DHF-REQ: keel/requirement-156
	Env *procexec.Env
	// OnEvent, if non-nil, is called once per decoded event in arrival order,
	// before Run returns.
	OnEvent func(Event)
	// Logger receives the shared process lifecycle and raw output records. Nil
	// produces no output at all: a library handed no sink stays silent rather
	// than emitting outside the caller's formatter, file sinks, and redaction.
	//
	// DHF-REQ: keel/requirement-122
	Logger procexec.Logger
	// AllowInconclusivePreflight lets Run start after a Preflight that gave
	// no verdict (a *[procexec.PreflightError]); Run then logs one Warn with
	// the reason. It never lets Run start after a failed login, an exhausted
	// limit window or an unlisted model.
	//
	// DHF-REQ: keel/requirement-235
	AllowInconclusivePreflight bool
	// StartAttrs adds caller attributes to the START and END records of the
	// run process, after catalog_size and model: alternating string keys and
	// values, in the form [procexec.Request.StartAttrs] takes. Keys keel/exec
	// writes itself are refused when the process starts. The Preflight
	// processes do not carry them. exec/agent sets capabilities, permission
	// and permission_native here.
	//
	// DHF-REQ: keel/requirement-232 (keel/ac-1118)
	StartAttrs []any
}

// Run executes one headless `codex exec --json -` process, streaming stdout
// events to [Request.OnEvent] as they arrive. It blocks until the child exits
// and stdout finishes draining.
//
// Run spawns [Request.Bin] (or "codex" on PATH) with argv ending in `-`, writes
// [Request.Prompt] to the child's stdin and closes it, and uses the working
// directory [Request.Dir] and the environment [Request.Env] (or [NewEnv] when
// nil). It applies a timeout of [Request.Timeout], and configures
// the child in its own process group with a [procexec.CancelPolicy]: a
// cancellation or timeout sends SIGTERM to the group and SIGKILL after
// [procexec.DefaultCancelGrace], so it terminates the child process tree. When
// [Request.Logger] is non-nil, Run logs process lifecycle records, raw output
// records, and curated "codex progress" records for non-result events; a nil
// logger produces no log output. Run holds no shared mutable state and is safe
// to call concurrently.
//
// Outcome is decided by [procexec.DecideCLIOutcome] from three facts: the
// child's exit code ([Result.Process].ExitCode), whether [Result.LastEvent]
// reports failure (a "turn.failed" or "error" event, or an is_error flag on
// the event or its item), and the number of [Result.Denials]. A failure error
// carries the terminal event's failure message, and wraps
// [procexec.ErrAuthFailed] when that message or stderr names a login failure.
//
// Before it spawns the run, Run calls [Preflight] with [Request.Bin],
// [Request.Dir], [Request.Env], [Request.Model], [Request.Logger] and
// [procexec.DefaultPreflightTimeout]. It refuses, with no run process
// started and a nil [Result], a failed login ([procexec.ErrAuthFailed]), an
// exhausted limit window ([procexec.ErrLimitReached], naming the window), a
// model that is not in the catalog ([procexec.ErrModelNotListed], only when
// codex prints [VerifiedVersion]) and a Preflight with no verdict (a
// *[procexec.PreflightError]) unless [Request.AllowInconclusivePreflight] is
// set. The START record carries catalog_size and model, and
// [Result.Preflight] holds the snapshot. After the run, on success and on
// failure, Run reads the account limits once through the app-server and sets
// [Result.Limit] from that read; a failed read logs one Warn, a read with
// no window logs nothing, both keep the limit state the event stream
// reported, and neither changes the verdict. A caller that cancels the
// Preflight gets an error that wraps its context error, never a
// *[procexec.PreflightError]. The post-run read also runs after the run
// hit [Request.Timeout] while the caller's context is live; it is bounded
// by [procexec.DefaultPreflightTimeout].
//
// All errors use the "keel/exec/codex:" prefix. An empty [Request.Prompt], a
// [Request.Timeout] of 0 or less, or a failure to start the child returns a
// nil [Result] and the error; the first two are refused before any spawn. After the child starts, any returned error is redacted, includes
// trimmed stderr, and attaches [Result.Process] via [procexec.WithResult]
// (readable with [procexec.ResultOf]).
//
// Exceeding the output budget kills the child and returns a nil [Result] with
// an error matching [procexec.ErrOutputLimitExceeded], regardless of collected
// events. Context cancellation or timeout returns the partial [Result] with an
// error wrapping [context.Canceled] or [context.DeadlineExceeded]. A stdout
// read error, such as a line over 4 MiB wrapping [bufio.ErrTooLong], returns
// the partial [Result] with the error. An outcome failure or a wait error
// returns [Result] alongside the error when [Result.Events] is non-empty, and a
// nil [Result] when [Result.Events] is empty. When an outcome failure occurs
// and [Result.Limit].Reached is true, the error also wraps
// [procexec.ErrLimitReached].
//
// DHF-REQ: keel/requirement-134, keel/requirement-7, openbrain/requirement-181, keel/requirement-2, keel/requirement-81
func Run(ctx context.Context, req Request) (result *Result, runError error) {
	if req.Env == nil {
		req.Env = NewEnv()
	}
	if req.Prompt == "" {
		return nil, fmt.Errorf("keel/exec/codex: empty prompt")
	}
	// Timeout is required and has no default (keel/ac-1184).
	// DHF-REQ: keel/requirement-7
	if req.Timeout <= 0 {
		return nil, fmt.Errorf("keel/exec/codex: Timeout must be positive, got %s", req.Timeout)
	}
	bin := req.Bin
	if bin == "" {
		bin = "codex"
	}
	logger := req.Logger
	if logsink.Absent(logger) {
		// DHF-REQ: keel/requirement-122
		logger = logging.Discard()
	}

	// The Preflight runs before the run's own timeout starts: a refusal
	// costs no run process.
	// DHF-REQ: keel/requirement-235
	pf, facts, pfErr := preflightRun(ctx, procexec.PreflightRequest{
		Bin: bin, Dir: req.Dir, Env: req.Env, Model: req.Model, Timeout: preflight.RunTimeout, Logger: req.Logger,
	})
	gate := preflight.Gate{Prefix: "keel/exec/codex", VerifiedVersion: VerifiedVersion, AllowInconclusive: req.AllowInconclusivePreflight, Logger: req.Logger}
	if err := gate.Decide(pf, facts, pfErr); err != nil {
		return nil, err
	}

	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()

	// codex's streaming-JSON event log is selected by `exec --json`. The
	// trailing `-` makes codex read the prompt from stdin, so the prompt is
	// never on argv: no process-list exposure, no per-argument size cap, and
	// a prompt that starts with `-` is never read as a flag.
	// DHF-REQ: keel/requirement-7 (keel/ac-1151)
	args := []string{"exec", "--json"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, req.ExtraArgs...)
	args = append(args, "-")

	budget := retention.New(req.OutputBudgetBytes)
	stderr := procexec.NewCapture(req.OutputBudgetBytes)
	res := &Result{Preflight: pf}
	stdout := &eventStreamWriter{res: res, onEvent: req.OnEvent, logger: req.Logger, budget: budget}

	ready := make(chan struct{})
	var running *procexec.Process
	stdout.redact = func(text string) string {
		<-ready
		if running != nil {
			return running.RedactString(text)
		}
		return text
	}

	proc, err := procexec.Start(ctx, procexec.Request{
		Program: bin,
		Args:    args,
		Dir:     req.Dir,
		// Env is the complete child environment, resolved above to the
		// adapter profile when the caller supplies nil.
		Env: req.Env,
		// The prompt, then EOF: keel/exec copies the reader into the child
		// and closes its stdin, so codex never waits for more input.
		Stdin:  strings.NewReader(req.Prompt),
		Stdout: stdout,
		Stderr: &retention.CaptureWriter{Budget: budget, Capture: stderr},
		// DHF-REQ: keel/requirement-81 (keel/ac-494)
		MaxOutputBytes: budget.Limit(),
		Logger:         req.Logger,
		// DHF-REQ: keel/requirement-235 (keel/ac-1137)
		StartAttrs: append([]any{"catalog_size", pf.CatalogSize, "model", pf.Model}, req.StartAttrs...),
		// The child runs in its own process group; a cancel or timeout sends
		// SIGTERM to the group, then SIGKILL after the grace period, so the
		// signal reaches codex's whole subprocess tree.
		// DHF-REQ: keel/requirement-190, keel/requirement-237
		Cancel: cancelPolicy(),
	})
	running = proc
	close(ready)
	if err != nil {
		return nil, fmt.Errorf("keel/exec/codex: %w", err)
	}

	processResult, waitErr := proc.Wait()

	res.Process = processResult
	defer func() {
		runError = procexec.WithResult(adapterenv.RedactError(runError, proc.RedactString), processResult)
	}()
	if n := len(res.Events); n > 0 {
		res.LastEvent = &res.Events[n-1]
	}
	scanErr := stdout.Err()

	// The output ceiling is an infrastructure verdict about the run: keel/exec
	// killed the child for overrunning it, so it outranks every outcome policy
	// below — none of which can see it, because an overrunning child has by
	// definition already produced events. No Result is returned with it: the
	// stream stops mid-flight at the ceiling and nothing on Result records that
	// truncation, so handing back the fragment would invite the very
	// reads-as-success misuse this guard exists to stop (keel/issue-160).
	//
	// DHF-REQ: keel/requirement-81
	waitErr = budget.Verdict(waitErr)
	if errors.Is(waitErr, procexec.ErrOutputLimitExceeded) {
		return nil, fmt.Errorf("keel/exec/codex: %s: %w — stderr: %s",
			bin, waitErr, strings.TrimSpace(stderr.String()))
	}

	// codex 0.179 no longer reports its limits on the event stream; one
	// app-server read after the run restores the attribution. A failed read
	// is logged and changes nothing. A canceled caller gets no extra process.
	// DHF-REQ: keel/requirement-7 (keel/ac-1153, keel/ac-1154)
	if parent.Err() == nil {
		if state, err := postRunLimit(parent, bin, req.Dir, req.Env, req.Logger); err != nil {
			logger.Warn("codex post-run limit read failed", "error", proc.RedactString(err.Error()))
		} else if state.Reported {
			// A read with no window keeps what the stream reported.
			res.Limit = state
		}
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, fmt.Errorf("keel/exec/codex: %s: %w — stderr: %s",
			bin, ctxErr, strings.TrimSpace(stderr.String()))
	}
	if scanErr != nil {
		return res, fmt.Errorf("keel/exec/codex: read stdout: %w — stderr: %s",
			scanErr, strings.TrimSpace(stderr.String()))
	}
	// The success-or-failure decision belongs to keel/exec, not here: this
	// adapter only supplies codex's per-CLI facts and reports the verdict.
	// A decodable stream is handed back with the error so a failed run stays
	// inspectable; with no events there is nothing to hand back.
	//
	// DHF-REQ: keel/requirement-134
	// DHF-REQ: keel/requirement-7
	if outcome := procexec.DecideCLIOutcome(res.Process.ExitCode, terminalEventFailed(res.LastEvent), len(res.Denials)); outcome.Failed {
		stderrText := strings.TrimSpace(stderr.String())
		message := terminalFailureMessage(res.LastEvent)
		var err error
		if message != "" {
			err = fmt.Errorf("keel/exec/codex: %s %s — codex: %s — stderr: %s", bin, outcome.Reason, message, stderrText)
		} else {
			err = fmt.Errorf("keel/exec/codex: %s %s — stderr: %s", bin, outcome.Reason, stderrText)
		}
		if text := authFailureText(message, stderrText); text != "" {
			err = fmt.Errorf("%w — %w", err, procexec.ErrAuthFailed)
			// One Error record after the process END record names the
			// login failure, so an operator does not have to read stderr.
			// DHF-REQ: keel/requirement-235 (keel/ac-1138)
			logger.Error("codex authentication failed", "detail", text)
		}
		err = attributeQuota(err, res.Limit)
		if len(res.Events) == 0 {
			return nil, err
		}
		return res, err
	}

	// A wait error the exit code did not express (an I/O failure while reaping,
	// say) is an infrastructure fault like the ceiling above, not the outcome
	// contract. Reporting it keeps it from passing silently.
	if waitErr != nil {
		err := fmt.Errorf("keel/exec/codex: %s wait: %w — stderr: %s",
			bin, waitErr, strings.TrimSpace(stderr.String()))
		if len(res.Events) == 0 {
			return nil, err
		}
		return res, err
	}

	return res, nil
}

// attributeQuota wraps err with the shared quota sentinel when — and only when
// — the last limit state codex reported says the limit was reached. The
// original message is kept whole, so the child's exit code and stderr stay in
// the error for forensics; the sentinel is added alongside, never substituted.
//
// DHF-REQ: keel/requirement-161
func attributeQuota(err error, limit procexec.LimitState) error {
	if err == nil || !limit.Reached() {
		return err
	}
	return fmt.Errorf("%w — %w", err, procexec.ErrLimitReached)
}

// authFailureTexts are the codex 0.179.0 texts that name a login state a
// retry cannot fix: a signed-out home ("Not logged in", on stderr) and a
// stored credential whose refresh the backend refuses (the turn.failed
// message).
var authFailureTexts = []string{"Not logged in", "access token could not be refreshed"}

// authFailureText returns the login-failure text that message or stderr
// carries, or "".
//
// DHF-REQ: keel/requirement-7
func authFailureText(message, stderr string) string {
	for _, text := range authFailureTexts {
		if strings.Contains(message, text) || strings.Contains(stderr, text) {
			return text
		}
	}
	return ""
}

// terminalFailureMessage returns codex's own failure text from the terminal
// event: error.message of a turn.failed event, or message of an error event.
// Any other event, or one without the text, yields "".
//
// DHF-REQ: keel/requirement-7
func terminalFailureMessage(final *Event) string {
	if final == nil {
		return ""
	}
	var hdr struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(final.Raw, &hdr); err != nil {
		return ""
	}
	switch final.Type {
	case "turn.failed":
		return strings.TrimSpace(hdr.Error.Message)
	case "error":
		return strings.TrimSpace(hdr.Message)
	}
	return ""
}

// decodeDenial reports the sandbox denial an item.completed line carries: a
// command_execution item with status "failed" whose aggregated_output holds
// [SandboxDeniedText]. A failed command without that text is not a denial.
//
// DHF-REQ: keel/requirement-7
func decodeDenial(line []byte) (Denial, bool) {
	var hdr struct {
		Type string `json:"type"`
		Item struct {
			Type             string `json:"type"`
			Command          string `json:"command"`
			AggregatedOutput string `json:"aggregated_output"`
			Status           string `json:"status"`
		} `json:"item"`
	}
	if err := json.Unmarshal(line, &hdr); err != nil {
		return Denial{}, false
	}
	item := hdr.Item
	if hdr.Type != "item.completed" || item.Type != "command_execution" || item.Status != "failed" ||
		!strings.Contains(item.AggregatedOutput, SandboxDeniedText) {
		return Denial{}, false
	}
	return Denial{Command: item.Command, Output: item.AggregatedOutput}, true
}

// codexRateLimitWindow is one window of codex's rate_limits object. Every field
// is a pointer so an absent key stays absent instead of decoding to a zero that
// reads as "no usage".
type codexRateLimitWindow struct {
	UsedPercent   *float64 `json:"used_percent"`
	WindowMinutes *int     `json:"window_minutes"`
	ResetsAt      *int64   `json:"resets_at"`
}

// codexRateLimits is the subset of codex's rate_limits object keel reports. The
// sibling keys it omits (limit_id, credits, plan_type, …) are codex accounting
// detail no caller of this adapter acts on.
type codexRateLimits struct {
	Primary   *codexRateLimitWindow `json:"primary"`
	Secondary *codexRateLimitWindow `json:"secondary"`
	// ReachedType is codex's own statement that a limit is reached; it names
	// which limit, and is null while the executor is still serving requests.
	ReachedType *string `json:"rate_limit_reached_type"`
}

// decodeLimitState reads codex's rate_limits object off one JSONL line and
// reports whether the line carried one at all. codex publishes it on
// token_count events, but the framing differs between the exec --json stdout
// stream and the rollout transcript, so the object is looked for at the top
// level and under each envelope decodeEventType already unwraps.
//
// A line that will not decode leaves the state absent: a malformed telemetry
// field must never fail a run that otherwise succeeded, and must never
// fabricate a reading a caller would act on.
//
// DHF-REQ: keel/requirement-161
func decodeLimitState(line []byte) (procexec.LimitState, bool) {
	var hdr struct {
		RateLimits *codexRateLimits `json:"rate_limits"`
		Payload    struct {
			RateLimits *codexRateLimits `json:"rate_limits"`
		} `json:"payload"`
		Msg struct {
			RateLimits *codexRateLimits `json:"rate_limits"`
		} `json:"msg"`
		Item struct {
			RateLimits *codexRateLimits `json:"rate_limits"`
		} `json:"item"`
	}
	if err := json.Unmarshal(line, &hdr); err != nil {
		return procexec.LimitState{}, false
	}
	limits := hdr.RateLimits
	for _, candidate := range []*codexRateLimits{hdr.Payload.RateLimits, hdr.Msg.RateLimits, hdr.Item.RateLimits} {
		if limits == nil {
			limits = candidate
		}
	}
	if limits == nil {
		return procexec.LimitState{}, false
	}

	state := procexec.LimitState{Reported: true}
	state.ReportedReached = limits.ReachedType != nil && *limits.ReachedType != ""
	// primary is codex's headline window; secondary stands in when codex
	// reports only the narrower one.
	window := limits.Primary
	if window == nil {
		window = limits.Secondary
	}
	if window != nil {
		if window.UsedPercent != nil {
			state.UsedFraction = *window.UsedPercent / 100
		}
		if window.WindowMinutes != nil {
			state.Window = time.Duration(*window.WindowMinutes) * time.Minute
		}
		if window.ResetsAt != nil {
			state.ResetsAt = time.Unix(*window.ResetsAt, 0).UTC()
		}
	}
	return state, true
}

// terminalEventFailed reads codex's own failure verdict off the run's terminal
// event — the per-CLI input the shared outcome contract consumes. codex signals
// a failed turn by a `turn.failed` or an `error` event as the last event, or by
// setting an is_error flag on it; a nil terminal event (an empty stream) is no
// verdict at all, and the exit code alone then decides.
//
// DHF-REQ: keel/requirement-7
func terminalEventFailed(final *Event) bool {
	if final == nil {
		return false
	}
	if final.Type == "error" || final.Type == "turn.failed" {
		return true
	}
	var hdr struct {
		Failed *bool `json:"is_error"`
		Item   struct {
			Failed *bool `json:"is_error"`
		} `json:"item"`
	}
	if err := json.Unmarshal(final.Raw, &hdr); err != nil {
		return false
	}
	if hdr.Failed != nil {
		return *hdr.Failed
	}
	return hdr.Item.Failed != nil && *hdr.Item.Failed
}

type eventStreamWriter struct {
	redact  func(string) string
	res     *Result
	onEvent func(Event)
	logger  procexec.Logger
	lines   retention.Lines
	budget  *retention.Budget
	err     error
}

func (w *eventStreamWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.budget == nil {
		w.budget = retention.New(0)
	}
	n, err := w.lines.Write(w.budget, p, bufio.ErrTooLong, w.consumeLine)
	w.err = err
	return n, err
}

func (w *eventStreamWriter) Err() error {
	if w.err == nil && w.budget != nil {
		w.err = w.lines.Flush(w.budget, w.consumeLine)
	}
	return w.err
}

// DHF-REQ: keel/requirement-204
func (w *eventStreamWriter) consumeLine(line []byte) error {
	var err error
	w.res.RawStdout, err = retention.Append(w.budget, w.res.RawStdout, line...)
	if err != nil {
		return err
	}
	w.res.RawStdout, err = retention.Append(w.budget, w.res.RawStdout, '\n')
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}

	eventType := decodeEventType(line)
	if err := w.budget.Reserve(len(line) + len(eventType)); err != nil {
		return err
	}
	raw := make([]byte, len(line))
	copy(raw, line)
	ev := Event{Type: eventType, Raw: raw}
	if ev.Type == "thread.started" && w.res.ThreadID == "" {
		id := decodeThreadID(line)
		if err := w.budget.Reserve(len(id)); err != nil {
			return err
		}
		w.res.ThreadID = id
	}
	// Last-wins: the limit state is a running measurement, so the newest
	// reading is the one a caller acts on.
	// DHF-REQ: keel/requirement-161
	if state, ok := decodeLimitState(line); ok {
		w.res.Limit = state
	}
	// DHF-REQ: keel/requirement-7
	if denial, ok := decodeDenial(line); ok {
		// Raw aliases the event copy charged above; only the decoded
		// strings and the slice element are new retention.
		if err := w.budget.Reserve(len(denial.Command) + len(denial.Output)); err != nil {
			return err
		}
		denial.Raw = raw
		w.res.Denials, err = retention.Append(w.budget, w.res.Denials, denial)
		if err != nil {
			return err
		}
		w.logDenial(denial)
	}
	if ev.Type != "result" {
		w.logProgress(ev, line)
	}
	w.res.Events, err = retention.Append(w.budget, w.res.Events, ev)
	if err != nil {
		return err
	}
	if w.onEvent != nil {
		w.onEvent(ev)
	}
	return nil
}

// logDenial records one sandbox denial at Warn: the run will fail on it, and
// the command it refused is the first thing an operator needs.
func (w *eventStreamWriter) logDenial(d Denial) {
	log := w.logger
	if logsink.Absent(log) {
		// DHF-REQ: keel/requirement-122
		log = logging.Discard()
	}
	command := d.Command
	if w.redact != nil {
		command = w.redact(command)
	}
	log.Warn("codex sandbox denied a command", "command", command)
}

func (w *eventStreamWriter) logProgress(ev Event, line []byte) {
	if detail := codexProgressDetailRedacted(line, w.redact); detail != "" {
		log := w.logger
		if logsink.Absent(log) {
			// A library handed no sink stays silent: reaching for slog.Default()
			// would emit outside the caller's formatter, file sinks, and redaction.
			// DHF-REQ: keel/requirement-122
			log = logging.Discard()
		}
		log.Info("codex progress",
			"event_type", ev.Type,
			"detail", detail,
		)
	}
}

// DHF-REQ: keel/requirement-2
func codexProgressDetail(line []byte) string { return codexProgressDetailRedacted(line, nil) }
func codexProgressDetailRedacted(line []byte, redact func(string) string) string {
	if redact == nil {
		redact = func(s string) string { return s }
	}
	var ev map[string]any
	if err := json.Unmarshal(line, &ev); err != nil {
		return ""
	}
	for _, src := range []map[string]any{progressObj(ev["item"]), progressObj(ev["payload"]), progressObj(ev["msg"]), ev} {
		if src == nil {
			continue
		}
		for _, key := range []string{"text", "summary", "result"} {
			if s := trimProgressDetail(redact(stringValue(src[key]))); s != "" {
				return s
			}
		}
	}
	return ""
}

func progressObj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

func trimProgressDetail(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

// itemEnvelopeTypes are the codex `exec --json` thread/item wrappers whose
// top-level "type" names the wrapper and nests the semantic event under "item"
// (item.type). This is the documented stdout stream format (codex CLI manual,
// `codex exec --json`): thread.started / turn.started / item.started /
// item.completed / item.updated / turn.completed, with the item carrying
// type ∈ {agent_message, reasoning, command_execution, file_change,
// mcp_tool_call, web_search, …} and its text under item.text.
var itemEnvelopeTypes = map[string]bool{
	"item.started":   true,
	"item.completed": true,
	"item.updated":   true,
}

// payloadEnvelopeTypes are codex's persistence/older-protocol discriminators:
// the top-level "type" names the wrapper and the semantic type is nested under
// "payload" (rollout files, codex >= 0.140) or "msg" (older builds). These do
// NOT appear on the exec --json stdout stream codexcli reads, but decoding them
// keeps codexcli robust to codex version/format drift.
var payloadEnvelopeTypes = map[string]bool{
	"event_msg":     true,
	"response_item": true,
	"turn_context":  true,
	"session_meta":  true,
}

// decodeEventType extracts the semantic event type from one JSONL line so
// Event.Type is the value every consumer expects (agent_message, reasoning,
// command_execution, …) regardless of codex's stream framing. The real
// `codex exec --json` stdout wraps each event as
// {"type":"item.completed","item":{"type":"agent_message",…}} — so for an
// item.* wrapper it returns item.type. A semantic top-level type (the flat
// scripted-stub shape, or thread.*/turn.*/error) is returned as-is. Other
// wrappers (event_msg/payload, msg) are unwrapped as a robustness fallback.
//
// DHF-REQ: openbrain/requirement-32, keel/requirement-7
func decodeEventType(line []byte) string {
	var hdr struct {
		Type string `json:"type"`
		Item struct {
			Type string `json:"type"`
		} `json:"item"`
		Payload struct {
			Type string `json:"type"`
		} `json:"payload"`
		Msg struct {
			Type string `json:"type"`
		} `json:"msg"`
	}
	_ = json.Unmarshal(line, &hdr)
	// codex exec --json stdout: thread/item events — the semantic type is under
	// "item".
	if itemEnvelopeTypes[hdr.Type] && hdr.Item.Type != "" {
		return hdr.Item.Type
	}
	// A semantic top-level type: the flat stub shape, or thread.*/turn.*/error.
	if hdr.Type != "" && !payloadEnvelopeTypes[hdr.Type] && !itemEnvelopeTypes[hdr.Type] {
		return hdr.Type
	}
	// Persistence/older envelopes nest under payload then msg.
	if hdr.Payload.Type != "" {
		return hdr.Payload.Type
	}
	if hdr.Msg.Type != "" {
		return hdr.Msg.Type
	}
	return hdr.Type
}

// decodeThreadID extracts the stdout stream's thread_id from thread.started.
//
// DHF-REQ: openbrain/requirement-591, keel/requirement-7
func decodeThreadID(line []byte) string {
	var hdr struct {
		ThreadID string `json:"thread_id"`
	}
	_ = json.Unmarshal(line, &hdr)
	return hdr.ThreadID
}

// Version returns codex's reported version by running `<bin> --version`. An
// empty bin resolves "codex" on PATH. Output is trimmed; a spawn failure or
// non-zero exit returns the error. A caller logs this at startup so the codex
// build driving a run is recorded — no feedback loop without logs.
// DHF-REQ: keel/requirement-7
func Version(ctx context.Context, bin string) (string, error) {
	if bin == "" {
		bin = "codex"
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Version output shares a 64 KiB budget across stdout and stderr.
	// DHF-REQ: keel/requirement-204
	const versionLimit = 64 * 1024
	budget := retention.New(versionLimit)
	out, stderr := procexec.NewCapture(versionLimit), procexec.NewCapture(versionLimit)
	proc, err := procexec.Start(ctx, procexec.Request{
		Program: bin,
		Args:    []string{"--version"},
		Env:     versionEnv(),
		Stdout:  &retention.CaptureWriter{Budget: budget, Capture: out},
		Stderr:  &retention.CaptureWriter{Budget: budget, Capture: stderr},
		Logger:  logging.Discard(),
	})
	if err != nil {
		return "", fmt.Errorf("keel/exec/codex: %s --version: %w", bin, err)
	}
	if _, err := proc.Wait(); err != nil {
		return "", fmt.Errorf("keel/exec/codex: %s --version: %w", bin, err)
	}
	return strings.TrimSpace(out.String()), nil
}

// NewEnv returns the base profile and the adapter configuration directory.
// DHF-REQ: keel/requirement-156
func NewEnv() *procexec.Env { return adapterenv.New("CODEX_HOME", true) }

func versionEnv() *procexec.Env { return adapterenv.New("CODEX_HOME", false) }
