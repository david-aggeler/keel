package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/david-aggeler/keel/exec/internal/adapterenv"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/logsink"
	"github.com/david-aggeler/keel/exec/internal/nativeargs"
	"github.com/david-aggeler/keel/exec/internal/permgate"
	"github.com/david-aggeler/keel/exec/internal/preflight"
	"github.com/david-aggeler/keel/exec/internal/retention"
	logging "github.com/david-aggeler/keel/log"
)

// PermissionMode is the claude permission mode of one run. The set is closed:
// [PermissionModeDontAsk], [PermissionModeBypassPermissions] and
// [PermissionModeAuto]. Run refuses any other value, the empty value included,
// before spawning.
//
// DHF-REQ: keel/requirement-135
type PermissionMode string

const (
	// PermissionModeDontAsk refuses every action that is not allowed up front.
	// Run passes --permission-mode dontAsk --permission-prompts none.
	//
	// DHF-REQ: keel/requirement-135
	PermissionModeDontAsk PermissionMode = "dontAsk"
	// PermissionModeBypassPermissions is claude's native bypass mode. Deny
	// rules that claude enforces still apply. Run passes
	// --permission-mode bypassPermissions.
	//
	// DHF-REQ: keel/requirement-135
	PermissionModeBypassPermissions PermissionMode = "bypassPermissions"
	// PermissionModeAuto lets claude's automatic review decide each action.
	// Run refuses it with [ErrPermissionModeNotVerified] until a headless probe
	// shows how a rejection by that review is reported, so the adapter can
	// count it as a denial. When enabled, Run passes --permission-mode auto.
	//
	// DHF-REQ: keel/requirement-135
	PermissionModeAuto PermissionMode = "auto"
)

// ErrPermissionModeNotVerified is returned, before any process starts, for
// [PermissionModeAuto] while its mapping is not enabled.
//
// DHF-REQ: keel/requirement-135, keel/requirement-232
var ErrPermissionModeNotVerified = errors.New("keel/exec/claude: permission mode auto is not verified: no probe has shown how claude reports a rejection by its automatic review")

// permissionArgs returns the argv for mode, or an error when Run must refuse
// it before spawning.
//
// DHF-REQ: keel/requirement-135, keel/requirement-232
func permissionArgs(mode PermissionMode) ([]string, error) {
	switch mode {
	case PermissionModeDontAsk:
		return []string{"--permission-mode", string(mode), "--permission-prompts", "none"}, nil
	case PermissionModeBypassPermissions:
		return []string{"--permission-mode", string(mode)}, nil
	case PermissionModeAuto:
		if !permgate.Enabled(permgate.ClaudeAuto) {
			return nil, ErrPermissionModeNotVerified
		}
		return []string{"--permission-mode", string(mode)}, nil
	}
	return nil, fmt.Errorf("keel/exec/claude: PermissionMode %q is not one of %q, %q, %q",
		string(mode), PermissionModeDontAsk, PermissionModeAuto, PermissionModeBypassPermissions)
}

// Request describes one headless claude -p invocation. Prompt, MaxTurns,
// Timeout and PermissionMode are required; Run refuses a Request that lacks
// one before spawning.
//
// DHF-REQ: keel/requirement-135
type Request struct {
	// Prompt is the user prompt (may be a slash invocation like "/hello-world").
	Prompt string
	// Dir is the working directory for the claude process; its .claude/
	// tree (skills, agents, settings) is what the session discovers.
	// Empty means the current process working directory.
	Dir string
	// Model optionally overrides the session model (--model).
	Model string
	// MaxTurns bounds the agentic loop and is passed as --max-turns. It is
	// required: Run refuses 0 or less before spawning. There is no default.
	MaxTurns int
	// Timeout bounds the whole invocation. It is required: Run refuses 0 or
	// less before spawning. There is no default.
	Timeout time.Duration
	// PermissionMode is required and always passed as --permission-mode, so a
	// host or user claude setting can never turn a denial into an approval.
	// See [PermissionMode] for the closed set of values.
	//
	// DHF-REQ: keel/requirement-135
	PermissionMode PermissionMode
	// AllowedTools entries are passed via --allowedTools (one flag per entry).
	AllowedTools []string
	// OnEvent, if non-nil, is called once per decoded event in arrival
	// order, on the goroutine that decodes stdout, before Run returns.
	//
	// DHF-REQ: keel/requirement-232
	OnEvent func(Event)
	// Bin is the claude binary to execute. Empty → "claude" (resolved via PATH).
	// Tests point this at a stub.
	Bin string
	// OutputBudgetBytes bounds output retained by this adapter: decoded events,
	// raw bytes, and stderr share one budget. A non-positive value uses
	// [procexec.DefaultCaptureBytes]. Overflow kills the child and returns
	// ErrOutputLimitExceeded with no Result.
	//
	// DHF-REQ: keel/requirement-81
	OutputBudgetBytes int
	// Env is the complete child environment when non-nil. Nil gives only
	// the adapter profile returned by NewEnv; InheritAll opts into the parent.
	// DHF-REQ: keel/requirement-156
	Env *procexec.Env
	// Logger receives the shared process lifecycle and curated claude progress
	// records. Nil produces no output at all: a library handed no sink stays
	// silent rather than emitting outside the caller's formatter, file sinks,
	// and redaction.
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

// Usage mirrors the usage block of the claude -p result event. See
// [Usage.TotalInput] for the combined prompt volume across the token classes.
// DHF-REQ: keel/requirement-135
type Usage struct {
	// InputTokens is the count of fresh (uncached) prompt input tokens.
	InputTokens int `json:"input_tokens"`
	// OutputTokens is the count of generated output tokens.
	OutputTokens int `json:"output_tokens"`
	// CacheCreationInputTokens is input tokens written to the prompt cache.
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	// CacheReadInputTokens is input tokens served from the prompt cache.
	CacheReadInputTokens int `json:"cache_read_input_tokens"`
}

// TotalInput returns fresh + cache-created + cache-read input tokens — the
// full prompt volume the model saw, regardless of cache accounting.
func (u Usage) TotalInput() int {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
}

// Event is one decoded JSON line from the claude stream-json output.
//
// DHF-REQ: keel/requirement-135
type Event struct {
	// Type is the "type" field of the event line ("" if absent).
	Type string
	// Raw is the verbatim line as emitted (no trailing newline).
	Raw json.RawMessage
}

// Denial is one action claude reports it could not get permission to execute.
// ToolInput preserves the wire JSON so callers can inspect CLI-specific input
// without this adapter guessing its schema.
//
// DHF-REQ: keel/requirement-135
type Denial struct {
	// ToolName is the claude tool whose invocation was denied.
	ToolName string `json:"tool_name"`
	// ToolUseID correlates the denial with the tool-use event in the stream.
	ToolUseID string `json:"tool_use_id"`
	// ToolInput is the verbatim JSON value claude supplied for the tool input.
	ToolInput json.RawMessage `json:"tool_input"`
}

// Result is a completed claude -p run: the terminal result event's fields and
// permission denials, the child's exit code, and the full decoded event stream.
//
// DHF-REQ: keel/requirement-135, keel/requirement-134
type Result struct {
	// Process reports the child run facts.
	Process          procexec.Result
	Text             string        // final result text
	IsError          bool          // result event is_error flag
	Turns            int           // agentic turns consumed
	ReportedDuration time.Duration // wall-clock duration reported by the CLI
	// CostUSD is the total run cost in US dollars from the terminal result
	// event's total_cost_usd field. It is zero when claude omits the field or
	// reports zero cost.
	CostUSD float64
	Usage   Usage // token accounting

	Denials []Denial // actions claude could not get permission to execute

	// Events is every decoded event, in arrival order.
	Events []Event
	// Final points at the terminal `result` event inside Events.
	Final *Event
	// Limit is the last usage-limit state claude reported on this run's event
	// stream, last-wins because the value is a running measurement rather than
	// an accumulation. It is the same type keel/exec/codex reports, so a caller
	// reads one shape for either executor. Its zero value means claude reported
	// none, which [procexec.LimitState.Reported] distinguishes from a reported
	// empty window.
	//
	// DHF-REQ: keel/requirement-161
	Limit procexec.LimitState
	// Preflight is the snapshot of the Preflight Run performed before it
	// spawned the run.
	//
	// DHF-REQ: keel/requirement-235
	Preflight procexec.PreflightResult
}

// resultEvent is the wire shape of the final JSON object emitted by
// `claude -p --output-format stream-json --verbose`.
type resultEvent struct {
	Type              string   `json:"type"`
	IsError           bool     `json:"is_error"`
	Result            string   `json:"result"`
	NumTurns          int      `json:"num_turns"`
	DurationMS        int64    `json:"duration_ms"`
	CostUSD           float64  `json:"total_cost_usd"`
	Usage             Usage    `json:"usage"`
	PermissionDenials []Denial `json:"permission_denials"`
}

// Run executes one headless claude -p invocation and returns the parsed
// [Result]. Call it to run a prompt against claude and collect final text,
// metrics, permission denials, usage-limit state, and the decoded event stream.
//
// Run blocks until the child exits and its output drains. It bounds the run
// with a child context derived from ctx using req.Timeout. Canceling ctx or exceeding the timeout sends SIGINT to the
// child's process group, then SIGKILL after [procexec.DefaultCancelGrace]
// (see [procexec.CancelPolicy]).
//
// Run spawns a child process in req.Dir with req.Env (or [NewEnv] when nil)
// and never modifies the caller environment. It writes process lifecycle and
// curated claude progress records to req.Logger and stays silent when
// req.Logger is nil. Run redacts registered secrets from progress records and
// returned errors. Concurrent calls are safe when each call uses a
// concurrency-safe req.Logger and an unmodified req.Env.
//
// Every returned error carries the "keel/exec/claude:" prefix. Run returns an
// error before spawning a child for an empty req.Prompt, a req.MaxTurns or
// req.Timeout of 0 or less (the error names the field), and a req.PermissionMode
// outside the closed set (the error names the mode). For [PermissionModeAuto]
// while its mapping is not enabled, the error matches
// [ErrPermissionModeNotVerified]. Once the child starts,
// any returned error attaches the child's [procexec.Result] for
// [procexec.ResultOf].
//
// Before it spawns the run, Run calls [Preflight] with req.Bin, req.Dir,
// req.Env, req.Model, req.Logger and [procexec.DefaultPreflightTimeout]. It
// refuses, with no run process started and a nil [Result], a failed login
// ([procexec.ErrAuthFailed]), an applicable exhausted limit window
// ([procexec.ErrLimitReached], naming the window), a model that is not in
// the catalog ([procexec.ErrModelNotListed], only when claude prints
// [VerifiedVersion]) and a Preflight with no verdict (a
// *[procexec.PreflightError]) unless req.AllowInconclusivePreflight is set.
// A caller that cancels ctx during the Preflight gets an error that wraps
// ctx.Err(), never a *[procexec.PreflightError]. The START record carries catalog_size and model, and [Result.Preflight]
// holds the snapshot. A run whose stream reports the assistant error
// authentication_failed returns an error that also wraps
// [procexec.ErrAuthFailed], and Run logs one Error record that names it.
//
// Run passes the child exit code, the terminal result event's is_error flag,
// and its denied-action count to [procexec.DecideCLIOutcome]. Any failing fact
// fails the run and none masks another. Output-budget overflow and stdout read
// errors return a nil [Result] and an error carrying captured stderr. Overflow
// kills the child and matches [procexec.ErrOutputLimitExceeded], regardless of
// any result event.
//
// Otherwise, when stdout carries a decodable terminal result event, a failed
// run returns both the [Result] and the error. When stdout has no terminal
// result event, Run returns a nil [Result] and an error. That error includes
// captured stderr on wait failures and reports empty stdout when the child
// exited zero. When a wait failure without a result event or a
// [procexec.DecideCLIOutcome] failure occurs at a reached usage limit, the
// error also wraps [procexec.ErrLimitReached].
//
// DHF-REQ: keel/requirement-135, keel/requirement-134, keel/requirement-2, openbrain/requirement-615, keel/requirement-81
// DHF-REQ: keel/requirement-156
func Run(ctx context.Context, req Request) (result *Result, runError error) {
	// Every refusal below happens before any process starts. There are no
	// defaults: an optional field with a silent default is how a host setting
	// or a forgotten value changed what a run was allowed to do.
	// DHF-REQ: keel/requirement-135
	if req.Prompt == "" {
		return nil, fmt.Errorf("keel/exec/claude: empty prompt")
	}
	if req.MaxTurns <= 0 {
		return nil, fmt.Errorf("keel/exec/claude: MaxTurns is %d, want greater than 0 (required, no default)", req.MaxTurns)
	}
	if req.Timeout <= 0 {
		return nil, fmt.Errorf("keel/exec/claude: Timeout is %s, want greater than 0 (required, no default)", req.Timeout)
	}
	permArgs, permErr := permissionArgs(req.PermissionMode)
	if permErr != nil {
		return nil, permErr
	}
	if req.Env == nil {
		req.Env = NewEnv()
	}
	bin := req.Bin
	if bin == "" {
		bin = "claude"
	}

	// The Preflight runs before the run's own timeout starts: a refusal
	// costs no run process.
	// DHF-REQ: keel/requirement-235
	pf, facts, pfErr := preflightRun(ctx, procexec.PreflightRequest{
		Bin: bin, Dir: req.Dir, Env: req.Env, Model: req.Model, Timeout: preflight.RunTimeout, Logger: req.Logger,
	})
	gate := preflight.Gate{Prefix: "keel/exec/claude", VerifiedVersion: VerifiedVersion, AllowInconclusive: req.AllowInconclusivePreflight, Logger: req.Logger}
	if err := gate.Decide(pf, facts, pfErr); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()

	args := []string{"-p", req.Prompt, "--output-format", "stream-json", "--verbose", "--max-turns", strconv.Itoa(req.MaxTurns)}
	args = append(args, permArgs...)
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	for _, t := range req.AllowedTools {
		args = append(args, "--allowedTools", t)
	}
	// Flags no Request field models, set only by exec/agent's inference
	// probe recipe. The prompt follows -p above, so a flag with an empty
	// value (--tools "") cannot consume it.
	// DHF-REQ: keel/requirement-236 (keel/ac-1143)
	args = append(args, nativeargs.From(ctx)...)

	budget := retention.New(req.OutputBudgetBytes)
	stderr := procexec.NewCapture(req.OutputBudgetBytes)
	stdout := &claudeStreamWriter{logger: req.Logger, budget: budget, onEvent: req.OnEvent}
	logger := req.Logger
	if logsink.Absent(logger) {
		// A library handed no sink stays silent: reaching for slog.Default()
		// would emit outside the caller's formatter, file sinks, and redaction.
		// DHF-REQ: keel/requirement-122
		logger = logging.Discard()
	}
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
		Stdout:  stdout,
		Stderr:  &retention.CaptureWriter{Budget: budget, Capture: stderr},
		// DHF-REQ: keel/requirement-81 (keel/ac-494)
		MaxOutputBytes: budget.Limit(),
		Logger:         logger,
		// DHF-REQ: keel/requirement-235 (keel/ac-1137)
		StartAttrs: append([]any{"catalog_size", pf.CatalogSize, "model", pf.Model}, req.StartAttrs...),
		// SIGINT first: claude then reaps its Bash tool child, which runs in
		// its own session where a group SIGKILL cannot reach it.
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
		return nil, fmt.Errorf("keel/exec/claude: %w", startErr)
	}
	procResult, runErr := proc.Wait()
	exitCode := procResult.ExitCode

	// The output ceiling is an infrastructure verdict about the run: keel/exec
	// killed the child for overrunning it, so it outranks the outcome policy
	// below, which discards the wait error whenever the terminal result event
	// carried is_error — the very event an overrunning child has usually already
	// emitted. No Result is returned with it: the stream stops mid-flight at the
	// ceiling and nothing on Result records that truncation (keel/issue-160).
	//
	// DHF-REQ: keel/requirement-81
	scanErr := stdout.Err()
	runErr = budget.Verdict(runErr)
	if errors.Is(runErr, procexec.ErrOutputLimitExceeded) {
		return nil, fmt.Errorf("keel/exec/claude: %s: %w — stderr: %s",
			bin, runErr, string(bytes.TrimSpace(stderr.Bytes())))
	}

	if err := scanErr; err != nil {
		return nil, fmt.Errorf("keel/exec/claude: read stdout: %w — stderr: %s", err, string(bytes.TrimSpace(stderr.Bytes())))
	}

	limit := stdout.Limit()

	out := bytes.TrimSpace(stdout.ResultRaw())
	if len(out) == 0 {
		if runErr != nil {
			// A child that died before emitting its terminal result event is
			// exactly the shape a quota-exhausted executor takes, so the
			// attribution has to reach this branch too — not only the outcome
			// contract below.
			return nil, attributeQuota(fmt.Errorf("keel/exec/claude: %s: %w — stderr: %s", bin, runErr, string(bytes.TrimSpace(stderr.Bytes()))), limit)
		}
		return nil, fmt.Errorf("keel/exec/claude: empty stdout from %s", bin)
	}

	ev := stdout.result

	res := &Result{
		Text:             ev.Result,
		IsError:          ev.IsError,
		Turns:            ev.NumTurns,
		ReportedDuration: time.Duration(ev.DurationMS) * time.Millisecond,
		CostUSD:          ev.CostUSD,
		Usage:            ev.Usage,

		Denials: ev.PermissionDenials,

		Process: procResult,
		Events:  stdout.Events(),
		Limit:   limit,

		Preflight: pf,
	}
	res.Final = terminalEvent(res.Events)

	// A canceled run returns the terminal event claude wrote in the grace
	// period, and the error is still the cancellation. keel/exec decides that
	// the run was canceled; a cancel that came after the child already exited
	// does not turn a finished run into a canceled one.
	// DHF-REQ: keel/requirement-237
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(runErr, ctxErr) {
		return res, fmt.Errorf("keel/exec/claude: %s: %w — stderr: %s",
			bin, ctxErr, string(bytes.TrimSpace(stderr.Bytes())))
	}

	// The success-or-failure decision belongs to keel/exec, not here: this
	// adapter only supplies claude's per-CLI facts and reports the verdict.
	// The Result travels with the error so a failed run stays inspectable.
	//
	// DHF-REQ: keel/requirement-134
	if outcome := procexec.DecideCLIOutcome(exitCode, ev.IsError, len(ev.PermissionDenials)); outcome.Failed {
		err := fmt.Errorf("keel/exec/claude: %s %s — stderr: %s",
			bin, outcome.Reason, string(bytes.TrimSpace(stderr.Bytes())))
		if stdout.authFailed {
			// A login failure the run itself reports: the error names it
			// and one Error record after the process END record does too.
			// DHF-REQ: keel/requirement-235 (keel/ac-1138)
			err = fmt.Errorf("%w — claude: %s: %s — %w", err, claudeAuthFailedError, preflight.ScrubEmail(proc.RedactString(trimProgressDetail(ev.Result))), procexec.ErrAuthFailed)
			logger.Error("claude authentication failed", "detail", claudeAuthFailedError)
		}
		return res, attributeQuota(err, res.Limit)
	}

	// A wait error the exit code did not express (an I/O failure while reaping,
	// say) is an infrastructure fault like the ceiling above, not the outcome
	// contract. Reporting it keeps it from passing silently.
	if runErr != nil {
		return res, fmt.Errorf("keel/exec/claude: %s wait: %w — stderr: %s",
			bin, runErr, string(bytes.TrimSpace(stderr.Bytes())))
	}
	return res, nil
}

// attributeQuota wraps err with the shared quota sentinel when — and only when
// — the last limit state claude reported says the limit was reached. The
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

// claudeLimitAllowed is the rate_limit_info status claude reports while it is
// still serving requests. Any other status is claude saying the request did not
// clear its limit.
const claudeLimitAllowed = "allowed"

// claudeLimitWindows maps the window names claude reports under unifiedWindows
// to the durations they stand for. A name absent here leaves the window length
// unreported rather than guessed.
var claudeLimitWindows = map[string]time.Duration{
	"five_hour": 5 * time.Hour,
	"seven_day": 7 * 24 * time.Hour,
}

// claudeRateLimitWindow is one entry of claude's unifiedWindows map. Both
// fields are pointers so an absent key stays absent instead of decoding to a
// zero that reads as "no usage".
type claudeRateLimitWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *int64   `json:"resetsAt"`
}

// claudeRateLimitInfo is the subset of claude's rate_limit_info object keel
// reports, as emitted on `-p --output-format stream-json` rate_limit_event
// lines (verified against claude 2.1.245). The overage keys it omits are
// billing detail no caller of this adapter acts on.
type claudeRateLimitInfo struct {
	Status         string                           `json:"status"`
	ResetsAt       *int64                           `json:"resetsAt"`
	UnifiedWindows map[string]claudeRateLimitWindow `json:"unifiedWindows"`
}

// decodeLimitState reads claude's rate_limit_info object off one stream-json
// line and reports whether the line carried one at all.
//
// claude reports several windows at once; the one surfaced is the fullest,
// because that is the constraint that stops the next dispatch. A line that will
// not decode leaves the state absent: a malformed telemetry field must never
// fail a run that otherwise succeeded, and must never fabricate a reading a
// caller would act on.
//
// DHF-REQ: keel/requirement-161
func decodeLimitState(line []byte) (procexec.LimitState, bool) {
	var hdr struct {
		Info *claudeRateLimitInfo `json:"rate_limit_info"`
	}
	if err := json.Unmarshal(line, &hdr); err != nil || hdr.Info == nil {
		return procexec.LimitState{}, false
	}
	info := hdr.Info

	state := procexec.LimitState{Reported: true}
	state.ReportedReached = info.Status != "" && info.Status != claudeLimitAllowed
	if info.ResetsAt != nil {
		state.ResetsAt = time.Unix(*info.ResetsAt, 0).UTC()
	}

	// Sorted key order keeps the pick deterministic when two windows report the
	// same utilization; map iteration order alone would not.
	names := make([]string, 0, len(info.UnifiedWindows))
	for name := range info.UnifiedWindows {
		names = append(names, name)
	}
	sort.Strings(names)
	fullest := ""
	for _, name := range names {
		window := info.UnifiedWindows[name]
		if window.Utilization == nil {
			continue
		}
		if fullest == "" || *window.Utilization > *info.UnifiedWindows[fullest].Utilization {
			fullest = name
		}
	}
	if fullest != "" {
		window := info.UnifiedWindows[fullest]
		state.UsedFraction = *window.Utilization
		state.Window = claudeLimitWindows[fullest]
		if window.ResetsAt != nil {
			state.ResetsAt = time.Unix(*window.ResetsAt, 0).UTC()
		}
	}
	return state, true
}

// terminalEvent returns a pointer to the run's terminal `result` event inside
// events, so a caller reaches the same value the Result's typed fields were
// decoded from rather than a copy.
//
// DHF-REQ: keel/requirement-135
func terminalEvent(events []Event) *Event {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == "result" {
			return &events[i]
		}
	}
	return nil
}

// Version returns claude's reported version by running `<bin> --version`. An
// empty bin resolves "claude" on PATH. Output is trimmed; a spawn failure or
// non-zero exit returns the error.
//
// DHF-REQ: keel/requirement-56
func Version(ctx context.Context, bin string) (string, error) {
	if bin == "" {
		bin = "claude"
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
		return "", fmt.Errorf("keel/exec/claude: %s --version: %w", bin, err)
	}
	if _, err := proc.Wait(); err != nil {
		return "", fmt.Errorf("keel/exec/claude: %s --version: %w", bin, err)
	}
	return strings.TrimSpace(out.String()), nil
}

func truncateBytes(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "…"
}

type claudeStreamWriter struct {
	redact      func(string) string
	logger      procexec.Logger
	onEvent     func(Event)
	lines       retention.Lines
	budget      *retention.Budget
	result      resultEvent
	resultBytes int
	resultRaw   []byte
	events      []Event
	limit       procexec.LimitState
	authFailed  bool
	err         error
}

// claudeAuthFailedError is the assistant event error claude 2.1.352 reports
// for a login it cannot use.
const claudeAuthFailedError = "authentication_failed"

func (w *claudeStreamWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.budget == nil {
		w.budget = retention.New(0)
	}
	n, err := w.lines.Write(w.budget, p, fmt.Errorf("line too long"), w.consumeLine)
	w.err = err
	return n, err
}

func (w *claudeStreamWriter) Err() error {
	if w.err == nil && w.budget != nil {
		w.err = w.lines.Flush(w.budget, w.consumeLine)
	}
	return w.err
}

// Limit returns the last usage-limit state the stream reported, or the zero
// state when it reported none.
//
// DHF-REQ: keel/requirement-161
func (w *claudeStreamWriter) Limit() procexec.LimitState {
	return w.limit
}

func (w *claudeStreamWriter) ResultRaw() []byte {
	return w.resultRaw
}

// Events returns every decoded event in arrival order. The whole stream is
// retained, not the terminal event alone, so a caller can inspect what happened
// without re-parsing stdout (keel/requirement-134).
func (w *claudeStreamWriter) Events() []Event {
	return w.events
}

// DHF-REQ: keel/requirement-204
func (w *claudeStreamWriter) consumeLine(line []byte) error {
	if w.budget == nil {
		w.budget = retention.New(0)
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil
	}
	var ev map[string]any
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil
	}
	eventType := stringValue(ev["type"])
	if err := w.budget.Reserve(len(line) + len(eventType)); err != nil {
		return err
	}
	raw := make([]byte, len(line))
	copy(raw, line)
	var err error
	w.events, err = retention.Append(w.budget, w.events, Event{Type: eventType, Raw: raw})
	if err != nil {
		return err
	}
	if w.onEvent != nil {
		w.onEvent(Event{Type: eventType, Raw: raw})
	}
	// Last-wins: the limit state is a running measurement, so the newest
	// reading is the one a caller acts on.
	// DHF-REQ: keel/requirement-161
	if state, ok := decodeLimitState(line); ok {
		w.limit = state
	}
	// DHF-REQ: keel/requirement-235 (keel/ac-1138)
	if eventType == "assistant" && stringValue(ev["error"]) == claudeAuthFailedError {
		w.authFailed = true
	}
	if eventType == "result" {
		var result resultEvent
		if err := json.Unmarshal(line, &result); err != nil {
			return err
		}
		// Strings and denial raw inputs are separate decoded allocations. The
		// public Raw and Final alias the already-accounted event bytes.
		size := len(result.Type) + len(result.Result)
		for _, d := range result.PermissionDenials {
			size += len(d.ToolName) + len(d.ToolUseID) + cap(d.ToolInput)
		}
		size += cap(result.PermissionDenials) * int(unsafe.Sizeof(Denial{}))
		if err := w.budget.Reserve(size); err != nil {
			return err
		}
		w.budget.Release(w.resultBytes)
		w.resultBytes, w.result, w.resultRaw = size, result, raw
		return nil
	}
	if detail := claudeProgressDetailRedacted(ev, w.redact); detail != "" {
		log := w.logger
		if logsink.Absent(log) {
			// Same silence rule as the Run entry point: this per-line path
			// carries every "claude progress" record and would otherwise leak
			// them to the process-wide default sink.
			// DHF-REQ: keel/requirement-122
			log = logging.Discard()
		}
		log.Info("claude progress",
			"event_type", stringValue(ev["type"]),
			"detail", detail,
		)
	}
	return nil
}

// claudeProgressDetail curates one log-ready progress line out of a claude
// event. Which fields it reads, and the 160-character trim below, are
// claude-specific presentation choices no other adapter inherits.
//
// DHF-REQ: keel/requirement-135, keel/requirement-2
func claudeProgressDetail(ev map[string]any) string { return claudeProgressDetailRedacted(ev, nil) }
func claudeProgressDetailRedacted(ev map[string]any, redact func(string) string) string {
	if redact == nil {
		redact = func(s string) string { return s }
	}
	for _, src := range []map[string]any{progressObj(ev["message"]), ev} {
		if src == nil {
			continue
		}
		for _, key := range []string{"text", "summary", "result"} {
			if s := stringValue(src[key]); s != "" {
				return trimProgressDetail(redact(s))
			}
		}
		if s := firstClaudeContentText(src["content"]); s != "" {
			return trimProgressDetail(redact(s))
		}
	}
	return ""
}

func progressObj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func firstClaudeContentText(v any) string {
	items, _ := v.([]any)
	for _, item := range items {
		obj, _ := item.(map[string]any)
		if obj == nil {
			continue
		}
		if stringValue(obj["type"]) == "text" {
			if text := stringValue(obj["text"]); text != "" {
				return text
			}
		}
	}
	return ""
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

// progressDetailLimit is the length at which curated claude progress detail is
// trimmed for the log. The value is owned by keel/requirement-135 (keel/ac-532),
// not by this file.
const progressDetailLimit = 160

// DHF-REQ: keel/requirement-135
func trimProgressDetail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= progressDetailLimit {
		return s
	}
	return s[:progressDetailLimit] + "..."
}

// NewEnv returns the base profile and the adapter configuration directory.
// DHF-REQ: keel/requirement-156
func NewEnv() *procexec.Env { return adapterenv.New("CLAUDE_CONFIG_DIR", true) }

func versionEnv() *procexec.Env { return adapterenv.New("CLAUDE_CONFIG_DIR", false) }
