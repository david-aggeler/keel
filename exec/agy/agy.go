package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/adapterenv"
	"github.com/david-aggeler/keel/exec/internal/logsink"
	"github.com/david-aggeler/keel/exec/internal/permgate"
	"github.com/david-aggeler/keel/exec/internal/preflight"
	"github.com/david-aggeler/keel/exec/internal/retention"
	logging "github.com/david-aggeler/keel/log"
)

// Mode is the agy execution mode of one run. The set is closed: [ModeAuto],
// [ModeAcceptEdits] and [ModeBypass]. Run refuses any other value, the empty
// value and agy's own plan mode included, before spawning.
//
// DHF-REQ: keel/requirement-233
type Mode string

const (
	// ModeAuto lets agy decide each action under its own rules. Run passes
	// --mode auto.
	//
	// DHF-REQ: keel/requirement-233
	ModeAuto Mode = "auto"
	// ModeAcceptEdits approves file edits and auto-denies every action that
	// headless mode cannot prompt for. Run passes --mode accept-edits.
	//
	// DHF-REQ: keel/requirement-233
	ModeAcceptEdits Mode = "accept-edits"
	// ModeBypass approves every action; user and admin deny rules still
	// apply. Run passes --mode auto --dangerously-skip-permissions. Run
	// refuses it with [ErrModeNotVerified] until a live probe with a tool call
	// verifies that mapping.
	//
	// DHF-REQ: keel/requirement-233, keel/requirement-232
	ModeBypass Mode = "bypass"
)

// ErrModeNotVerified is returned, before any process starts, for [ModeBypass]
// while its mapping is not enabled.
//
// DHF-REQ: keel/requirement-233, keel/requirement-232
var ErrModeNotVerified = errors.New("keel/exec/agy: mode bypass is not verified: no live probe with a tool call has verified its mapping")

// modeArgs returns the argv for mode, or an error when Run must refuse it
// before spawning. One field selects the mode, so a caller cannot ask for
// accept-edits and get a bypass through a second flag.
//
// DHF-REQ: keel/requirement-233, keel/requirement-232
func modeArgs(mode Mode) ([]string, error) {
	switch mode {
	case ModeAuto, ModeAcceptEdits:
		return []string{"--mode", string(mode)}, nil
	case ModeBypass:
		if !permgate.Enabled(permgate.AgyBypass) {
			return nil, ErrModeNotVerified
		}
		return []string{"--mode", string(ModeAuto), "--dangerously-skip-permissions"}, nil
	}
	return nil, fmt.Errorf("keel/exec/agy: Mode %q is not one of %q, %q, %q",
		string(mode), ModeAuto, ModeAcceptEdits, ModeBypass)
}

// Request describes one headless agy -p invocation. Prompt, Mode and Timeout
// are required; Run refuses a Request that lacks one before spawning. There is
// no field that resumes an earlier conversation.
//
// DHF-REQ: keel/requirement-233
type Request struct {
	// Prompt is the user prompt. Required.
	Prompt string
	// Mode is required and always passed as --mode. See [Mode] for the
	// closed set of values.
	Mode Mode
	// Model is passed as --model when non-empty; agy's own default
	// otherwise.
	Model string
	// Effort is passed as --effort when non-empty; agy's own default
	// otherwise.
	Effort string
	// JSONSchema is passed inline as --json-schema when non-empty. The
	// decoded answer is on [Result.StructuredOutput].
	JSONSchema string
	// AllowedTools is passed as --settings {"permissions":{"allow":[...]}}
	// when non-nil. An ask rule in user or admin settings still wins.
	AllowedTools []string
	// Dir is the working directory of the agy process. Empty means the
	// current process working directory.
	Dir string
	// Timeout bounds the whole invocation. It is required: Run refuses 0 or
	// less before spawning. There is no default.
	Timeout time.Duration
	// Bin is the agy binary to execute. Empty → "agy" (resolved via PATH).
	// Tests point this at a stub.
	Bin string
	// OutputBudgetBytes bounds output retained by this adapter: decoded
	// events and stderr share one budget. A non-positive value uses
	// [procexec.DefaultCaptureBytes]. Overflow kills the child and returns
	// ErrOutputLimitExceeded with no Result.
	//
	// DHF-REQ: keel/requirement-204
	OutputBudgetBytes int
	// Env is the complete child environment when non-nil. Nil gives the
	// adapter profile returned by [NewEnv].
	//
	// DHF-REQ: keel/requirement-156
	Env *procexec.Env
	// OnEvent, if non-nil, is called once per decoded event in arrival
	// order, before Run returns.
	OnEvent func(Event)
	// Logger receives the shared process lifecycle and curated agy progress
	// records. Nil produces no output at all.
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

// Status is the status of agy's terminal result event. A value outside the
// constants below is kept verbatim on [Result.Status] and counts as failure.
//
// DHF-REQ: keel/requirement-233
type Status string

// The result statuses agy 1.6.4 reports. Only [StatusSuccess] is a success.
//
// DHF-REQ: keel/requirement-233
const (
	// StatusSuccess is a run that ended normally.
	StatusSuccess Status = "SUCCESS"
	// StatusError is a run that failed; FinishedReason and the result error
	// say why.
	StatusError Status = "ERROR"
	// StatusCanceled is a run agy canceled.
	StatusCanceled Status = "CANCELED"
	// StatusInterrupted is a run that was interrupted.
	StatusInterrupted Status = "INTERRUPTED"
	// StatusInvalid is a run agy refused as invalid.
	StatusInvalid Status = "INVALID"
	// StatusWaiting is a run that stopped while waiting for input.
	StatusWaiting Status = "WAITING"
	// StatusRunning is a run that was still running when agy reported it.
	StatusRunning Status = "RUNNING"
)

// Usage is the token accounting of agy's terminal result event.
//
// DHF-REQ: keel/requirement-233
type Usage struct {
	// InputTokens is the count of prompt input tokens.
	InputTokens int `json:"input_tokens"`
	// OutputTokens is the count of generated output tokens.
	OutputTokens int `json:"output_tokens"`
	// ThinkingTokens is the count of reasoning tokens.
	ThinkingTokens int `json:"thinking_tokens"`
	// CacheReadTokens is the count of input tokens served from the cache.
	CacheReadTokens int `json:"cache_read_tokens"`
	// TotalTokens is the total agy reports.
	TotalTokens int `json:"total_tokens"`
}

// Denial is one tool call agy auto-denied because headless mode could not
// prompt for its permission (one entry of result.denied_actions).
//
// DHF-REQ: keel/requirement-233
type Denial struct {
	// Action is the permission the tool needed, for example "command".
	Action string `json:"action"`
	// DisplayName is the tool's display name, for example "Bash".
	DisplayName string `json:"display_name"`
}

// CLIError is the object agy prints on stderr after `AGY_ERROR: `. Status
// is always set; every other field is optional.
//
// DHF-REQ: keel/requirement-233
type CLIError struct {
	// Status is the error status, for example INVALID_ARGUMENT. Always set.
	Status string `json:"status"`
	// ShortError is agy's one-line error text, or empty.
	ShortError string `json:"short_error"`
	// Retryable is agy's own retry hint; false when absent.
	Retryable bool `json:"retryable"`
	// Reason is agy's error reason, or empty.
	Reason string `json:"reason"`
}

// Event is one decoded NDJSON line of agy's stream-json output.
//
// DHF-REQ: keel/requirement-233
type Event struct {
	// Type is the "event" field of the line ("" if absent).
	Type string
	// Raw is the verbatim line as emitted (no trailing newline).
	Raw json.RawMessage
}

// Result is a completed agy -p run.
//
// DHF-REQ: keel/requirement-233, keel/requirement-134
type Result struct {
	// Process reports the child run facts.
	Process procexec.Result
	// Text is result.response, the final answer text.
	Text string
	// Status is result.status, verbatim.
	Status Status
	// FinishedReason is result.finished_reason, for example print_timeout or
	// interrupted. Empty on a normal end.
	FinishedReason string
	// ConversationID is the first conversation_id any event carried. It is
	// output only: no Request field resumes a conversation.
	ConversationID string
	// NumTurns is result.num_turns.
	NumTurns int
	// Duration is result.duration_seconds.
	Duration time.Duration
	// Usage is result.usage.
	Usage Usage
	// StructuredOutput is result.structured_output verbatim, nil when absent.
	StructuredOutput json.RawMessage
	// Denials holds each result.denied_actions entry.
	Denials []Denial
	// CLIError is the decoded `AGY_ERROR:` stderr object, nil when the line
	// is absent or does not decode.
	CLIError *CLIError
	// Events is every decoded event, in arrival order.
	Events []Event
	// Final points at the last `result` event inside Events, nil when agy
	// emitted none.
	Final *Event
	// Preflight is the snapshot of the Preflight Run performed before it
	// spawned the run.
	//
	// DHF-REQ: keel/requirement-235
	Preflight procexec.PreflightResult
}

// resultBody is the wire shape of the object under a result event's
// "result" key.
type resultBody struct {
	ConversationID   string          `json:"conversation_id"`
	Status           string          `json:"status"`
	Response         string          `json:"response"`
	Error            string          `json:"error"`
	DurationSeconds  float64         `json:"duration_seconds"`
	NumTurns         int             `json:"num_turns"`
	Usage            Usage           `json:"usage"`
	FinishedReason   string          `json:"finished_reason"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	DeniedActions    []Denial        `json:"denied_actions"`
}

// Run executes one headless agy -p invocation and returns the parsed
// [Result].
//
// Run refuses, before any process starts and with a nil [Result], an empty
// req.Prompt, a req.Timeout of 0 or less and a req.Mode outside the closed
// set (each error names the field); [ModeBypass] while its mapping is not
// enabled matches [ErrModeNotVerified]. Every returned error carries the
// "keel/exec/agy:" prefix.
//
// Before it spawns the run, Run calls [Preflight] with req.Bin, req.Dir,
// req.Env, req.Model, req.Logger and [procexec.DefaultPreflightTimeout]. It
// refuses, with no run process started and a nil [Result], a failed login
// ([procexec.ErrAuthFailed]), an exhausted limit window of the model's group
// ([procexec.ErrLimitReached], naming the window), a model that is not in the
// catalog ([procexec.ErrModelNotListed], only when agy prints
// [VerifiedVersion]) and a Preflight with no verdict (a
// *[procexec.PreflightError]) unless req.AllowInconclusivePreflight is set.
// The START record carries catalog_size and model; [Result.Preflight] holds
// the snapshot.
//
// Run spawns `agy -p <prompt> --output-format stream-json
// --disable-slash-commands --mode <mode>` with stdin from /dev/null, in
// req.Dir with req.Env (or [NewEnv] when nil), and adds --model, --effort,
// --json-schema and --settings only for the optional fields the caller set.
// It never reads, ingests or forwards agy's own log file. Canceling ctx or
// exceeding req.Timeout sends SIGTERM to the child's process group, then
// SIGKILL after [procexec.DefaultCancelGrace]; the error of a canceled run
// wraps ctx.Err() and the [Result] carries the terminal event agy wrote in
// the grace period.
//
// Run passes the child exit code, whether the last result event's status is
// not SUCCESS (an unknown status counts as failure), and the number of
// denied_actions entries to [procexec.DecideCLIOutcome]. A missing result
// event leaves the verdict to the exit code. A failed run returns both the
// [Result] and the error. A result whose error reports an authentication
// failure returns an error that also wraps [procexec.ErrAuthFailed], and Run
// logs one Error record that names it. Output-budget overflow and stdout read
// errors return a nil [Result]. Once the child starts, any returned error
// attaches the child's [procexec.Result] for [procexec.ResultOf].
//
// DHF-REQ: keel/requirement-233, keel/requirement-134, keel/requirement-235, keel/requirement-237
func Run(ctx context.Context, req Request) (result *Result, runError error) {
	// Every refusal below happens before any process starts. There are no
	// defaults: a silent default is how a forgotten value changed what a run
	// was allowed to do.
	// DHF-REQ: keel/requirement-233
	if req.Prompt == "" {
		return nil, errors.New("keel/exec/agy: Prompt is empty (required)")
	}
	if req.Timeout <= 0 {
		return nil, fmt.Errorf("keel/exec/agy: Timeout is %s, want greater than 0 (required, no default)", req.Timeout)
	}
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
		// A library handed no sink stays silent.
		// DHF-REQ: keel/requirement-122
		logger = logging.Discard()
	}

	// The Preflight runs before the run's own timeout starts: a refusal
	// costs no run process.
	// DHF-REQ: keel/requirement-235
	pf, facts, pfErr := preflightRun(ctx, procexec.PreflightRequest{
		Bin: bin, Dir: req.Dir, Env: req.Env, Model: req.Model, Timeout: preflight.RunTimeout, Logger: req.Logger,
	})
	gate := preflight.Gate{Prefix: "keel/exec/agy", VerifiedVersion: VerifiedVersion, AllowInconclusive: req.AllowInconclusivePreflight, Logger: req.Logger}
	if err := gate.Decide(pf, facts, pfErr); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()

	args := append([]string{"-p", req.Prompt, "--output-format", "stream-json", "--disable-slash-commands"}, modeArgv...)
	optional, err := optionalArgs(req.Model, req.Effort, req.JSONSchema, req.AllowedTools)
	if err != nil {
		return nil, err
	}
	args = append(args, optional...)

	budget := retention.New(req.OutputBudgetBytes)
	stderr := procexec.NewCapture(req.OutputBudgetBytes)
	stdout := &streamWriter{logger: logger, onEvent: req.OnEvent, steps: map[int]*stepText{}}
	stdout.lineDecoder = lineDecoder{budget: budget, consume: stdout.consumeLine}
	ready := make(chan struct{})
	var running *procexec.Process
	stdout.redact = func(text string) string {
		<-ready
		if running != nil {
			return running.RedactString(text)
		}
		return text
	}

	proc, startErr := procexec.Start(ctx, procexec.Request{
		Program: bin,
		Args:    args,
		Dir:     req.Dir,
		Env:     req.Env,
		// Stdin stays nil: the child reads /dev/null.
		Stdout:         stdout,
		Stderr:         &retention.CaptureWriter{Budget: budget, Capture: stderr},
		MaxOutputBytes: budget.Limit(),
		Logger:         logger,
		// DHF-REQ: keel/requirement-235
		StartAttrs: append([]any{"catalog_size", pf.CatalogSize, "model", pf.Model}, req.StartAttrs...),
		// DHF-REQ: keel/requirement-237
		Cancel: cancelPolicy(),
	})
	running = proc
	close(ready)
	var procResult procexec.Result
	defer func() {
		if startErr == nil {
			runError = procexec.WithResult(adapterenv.RedactError(runError, proc.RedactString), procResult)
		}
	}()
	if startErr != nil {
		return nil, fmt.Errorf("keel/exec/agy: %w", startErr)
	}
	procResult, runErr := proc.Wait()
	stderrText := string(bytes.TrimSpace(stderr.Bytes()))

	// The output ceiling is an infrastructure verdict that outranks the
	// outcome contract. No Result is returned with it: the stream stopped
	// mid-flight.
	// DHF-REQ: keel/requirement-204
	scanErr := stdout.Err()
	runErr = budget.Verdict(runErr)
	if errors.Is(runErr, procexec.ErrOutputLimitExceeded) {
		return nil, fmt.Errorf("keel/exec/agy: %s: %w — stderr: %s", bin, runErr, stderrText)
	}
	if scanErr != nil {
		return nil, fmt.Errorf("keel/exec/agy: read stdout: %w — stderr: %s", scanErr, stderrText)
	}

	res := stdout.result()
	res.Process = procResult
	res.Preflight = pf
	res.CLIError = decodeCLIError(stderr.Bytes(), logger, proc.RedactString)

	// A canceled run returns the terminal event agy wrote in the grace
	// period, and the error is still the cancellation.
	// DHF-REQ: keel/requirement-237
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(runErr, ctxErr) {
		return res, fmt.Errorf("keel/exec/agy: %s: %w — stderr: %s", bin, ctxErr, stderrText)
	}

	if res.Final == nil {
		// A missing result leaves the verdict to the exit code.
		// DHF-REQ: keel/requirement-233
		logger.Warn("agy emitted no result event; the exit code decides the run", "exit_code", procResult.ExitCode)
	}
	// The success-or-failure decision belongs to keel/exec: this adapter
	// only supplies agy's facts.
	// DHF-REQ: keel/requirement-134, keel/requirement-233
	terminalFailed := res.Final != nil && res.Status != StatusSuccess
	if outcome := procexec.DecideCLIOutcome(procResult.ExitCode, terminalFailed, len(res.Denials)); outcome.Failed {
		err := fmt.Errorf("keel/exec/agy: %s %s%s — stderr: %s", bin, outcome.Reason, stdout.failureDetail(res), stderrText)
		if stdout.authFailed() {
			// A login failure the run itself reports: the error names it and
			// one Error record after the process END record does too.
			// DHF-REQ: keel/requirement-235 (keel/ac-1138)
			err = fmt.Errorf("%w — agy: %s: %w", err, agyAuthFailedText, procexec.ErrAuthFailed)
			logger.Error("agy authentication failed", "detail", agyAuthFailedText)
		}
		return res, err
	}
	if runErr != nil {
		return res, fmt.Errorf("keel/exec/agy: %s wait: %w — stderr: %s", bin, runErr, stderrText)
	}
	return res, nil
}

// optionalArgs returns --model, --effort, --json-schema and --settings for
// the optional fields that are set, in that order.
//
// DHF-REQ: keel/requirement-233, keel/requirement-234
func optionalArgs(model, effort, jsonSchema string, allowedTools []string) ([]string, error) {
	var args []string
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	if jsonSchema != "" {
		args = append(args, "--json-schema", jsonSchema)
	}
	if allowedTools != nil {
		settings, err := json.Marshal(map[string]any{"permissions": map[string]any{"allow": allowedTools}})
		if err != nil {
			return nil, fmt.Errorf("keel/exec/agy: encode AllowedTools: %w", err)
		}
		args = append(args, "--settings", string(settings))
	}
	return args, nil
}

// NewEnv returns the base profile: HOME, so agy finds its ~/.gemini tree,
// PATH and the other base variables. agy has no configuration-directory
// variable of its own.
//
// DHF-REQ: keel/requirement-156, keel/requirement-233
func NewEnv() *procexec.Env { return procexec.NewEnv().InheritProfiles() }

// Version returns agy's reported version by running `<bin> --version`. An
// empty bin resolves "agy" on PATH. Output is trimmed; a spawn failure or
// non-zero exit returns the error.
//
// DHF-REQ: keel/requirement-233
func Version(ctx context.Context, bin string) (string, error) {
	if bin == "" {
		bin = "agy"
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
		Env:     NewEnv(),
		Stdout:  &retention.CaptureWriter{Budget: budget, Capture: out},
		Stderr:  &retention.CaptureWriter{Budget: budget, Capture: stderr},
		Logger:  logging.Discard(),
	})
	if err != nil {
		return "", fmt.Errorf("keel/exec/agy: %s --version: %w", bin, err)
	}
	if _, err := proc.Wait(); err != nil {
		return "", fmt.Errorf("keel/exec/agy: %s --version: %w", bin, err)
	}
	return strings.TrimSpace(out.String()), nil
}
