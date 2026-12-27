package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
	"github.com/david-aggeler/keel/exec/internal/permgate"
	"github.com/david-aggeler/keel/exec/internal/preflight"
)

// Name returns claude, codex or agy.
func (a *cliAgent) Name() string { return a.name }

// Capabilities returns the committed matrix row of the agent. The
// package-internal test hook may force the inference_probe member.
//
// DHF-REQ: keel/requirement-232 (keel/ac-1117), keel/requirement-236
func (a *cliAgent) Capabilities() Capabilities {
	caps := matrix[a.name].caps
	declared, set := probeOverride(a.name)
	if !set || caps.Has(CapabilityInferenceProbe) == declared {
		return caps
	}
	var members []Capability
	for _, c := range caps.sorted {
		if c != CapabilityInferenceProbe {
			members = append(members, c)
		}
	}
	if declared {
		members = append(members, CapabilityInferenceProbe)
	}
	return newCapabilities(members...)
}

// Version runs `<Config.Bin> --version` through keel/exec with
// Config.Logger and returns the first dotted version number it prints.
//
// DHF-REQ: keel/requirement-232 (keel/ac-1173)
func (a *cliAgent) Version(ctx context.Context) (string, error) {
	v, err := preflight.Version(ctx, a.bin(), "", a.newEnv(), a.cfg.Logger)
	if err != nil {
		return "", fmt.Errorf("keel/exec/agent: %s version: %w", a.name, err)
	}
	return v, nil
}

// Preflight runs the native Preflight with Config.Bin, the Request's Dir,
// Env, Model and Logger, and exec.DefaultPreflightTimeout.
//
// DHF-REQ: keel/requirement-232, keel/requirement-235
func (a *cliAgent) Preflight(ctx context.Context, req Request) (procexec.PreflightResult, error) {
	pr := procexec.PreflightRequest{Bin: a.cfg.Bin, Dir: req.Dir, Env: req.Env, Model: req.Model, Timeout: procexec.DefaultPreflightTimeout, Logger: req.Logger}
	var (
		res procexec.PreflightResult
		err error
	)
	switch a.name {
	case nameClaude:
		res, err = claude.Preflight(ctx, pr)
	case nameCodex:
		res, err = codex.Preflight(ctx, pr)
	default:
		res, err = agy.Preflight(ctx, pr)
	}
	if err != nil {
		return res, fmt.Errorf("keel/exec/agent: %w", err)
	}
	return res, nil
}

func (a *cliAgent) bin() string {
	if a.cfg.Bin != "" {
		return a.cfg.Bin
	}
	return a.name
}

func (a *cliAgent) newEnv() *procexec.Env {
	switch a.name {
	case nameClaude:
		return claude.NewEnv()
	case nameCodex:
		return codex.NewEnv()
	default:
		return agy.NewEnv()
	}
}

// Run refuses before any process starts, in this order: a set field whose
// capability the agent does not declare (ErrUnsupported naming it), a missing
// or invalid required field (Prompt, Permission, Timeout, MaxTurns on a
// turn_limit agent), a Permission mapping that is not enabled
// (ErrUnsupported naming permission and the value). It then runs the native
// adapter with the START attributes capabilities, permission and
// permission_native, and maps its Result. The native adapter decides the
// outcome through exec.DecideCLIOutcome; a failed run returns the Result
// with the error when the native adapter returns one.
//
// DHF-REQ: keel/requirement-232
func (a *cliAgent) Run(ctx context.Context, req Request) (*Result, error) {
	caps := a.Capabilities()
	if err := refuseUndeclared(a.name, caps, req); err != nil {
		return nil, err
	}
	if err := refuseRequired(caps, req); err != nil {
		return nil, err
	}
	native, err := a.permissionNative(req.Permission)
	if err != nil {
		return nil, err
	}
	attrs := []any{"capabilities", caps.startValue(), "permission", string(req.Permission), "permission_native", native}
	var (
		res    *Result
		runErr error
	)
	switch a.name {
	case nameClaude:
		res, runErr = a.runClaude(ctx, req, attrs)
	case nameCodex:
		res, runErr = a.runCodex(ctx, req, native, attrs)
	default:
		res, runErr = a.runAgy(ctx, req, attrs)
	}
	if runErr != nil {
		return res, a.wrapRunError(req.Permission, runErr)
	}
	return res, nil
}

// refuseUndeclared refuses a gated field set on an agent that lacks its
// capability.
//
// DHF-REQ: keel/requirement-232 (keel/ac-1116)
func refuseUndeclared(name string, caps Capabilities, req Request) error {
	gated := []struct {
		set   bool
		c     Capability
		field string
	}{
		{req.MaxTurns != 0, CapabilityTurnLimit, "MaxTurns"},
		{req.AllowedTools != nil, CapabilityToolAllowList, "AllowedTools"},
		{req.Resume != "", CapabilityResume, "Resume"},
		{req.JSONSchema != "", CapabilityStructuredOutput, "JSONSchema"},
	}
	for _, g := range gated {
		if g.set && !caps.Has(g.c) {
			return fmt.Errorf("%w: %s does not declare capability %s, and Request.%s is set", ErrUnsupported, name, g.c, g.field)
		}
	}
	return nil
}

// refuseRequired refuses a missing or invalid required field. None has a
// default.
//
// DHF-REQ: keel/requirement-232 (keel/ac-1186, keel/ac-1165, keel/ac-1173)
func refuseRequired(caps Capabilities, req Request) error {
	if req.Prompt == "" {
		return errors.New("keel/exec/agent: Request.Prompt is empty (required)")
	}
	if req.Permission != PermissionAuto && req.Permission != PermissionBypass {
		return fmt.Errorf("keel/exec/agent: Request.Permission is %q, want %q or %q (required, no default)", req.Permission, PermissionAuto, PermissionBypass)
	}
	if req.Timeout <= 0 {
		return fmt.Errorf("keel/exec/agent: Request.Timeout is %s, want greater than 0 (required, no default)", req.Timeout)
	}
	if caps.Has(CapabilityTurnLimit) && req.MaxTurns <= 0 {
		return fmt.Errorf("keel/exec/agent: Request.MaxTurns is %d, want greater than 0 (required on an agent with turn_limit, no default)", req.MaxTurns)
	}
	return nil
}

// permissionNative returns the one native value of p for the agent. The
// facade owns the codex auto gate; exec/claude and exec/agy own theirs and
// refuse in the native Run before any process starts.
//
// DHF-REQ: keel/requirement-232 (keel/ac-1165)
func (a *cliAgent) permissionNative(p Permission) (string, error) {
	switch a.name {
	case nameClaude:
		if p == PermissionAuto {
			return string(claude.PermissionModeAuto), nil
		}
		return string(claude.PermissionModeBypassPermissions), nil
	case nameCodex:
		if p == PermissionAuto {
			if !permgate.Enabled(permgate.CodexAuto) {
				return "", fmt.Errorf("%w: permission %s is not enabled for codex: no probe has shown how codex reports a rejection by its automatic review", ErrUnsupported, p)
			}
			return codexApproveForMe, nil
		}
		return codexBypass, nil
	default:
		if p == PermissionAuto {
			return string(agy.ModeAuto), nil
		}
		return string(agy.ModeBypass), nil
	}
}

// The codex native values, passed through codex.Request.ExtraArgs.
const (
	codexApproveForMe = "--approve-for-me"
	codexBypass       = "--dangerously-bypass-approvals-and-sandbox"
)

// wrapRunError prefixes a native error and marks a native gate refusal as
// ErrUnsupported naming permission and the value.
func (a *cliAgent) wrapRunError(p Permission, err error) error {
	if errors.Is(err, claude.ErrPermissionModeNotVerified) || errors.Is(err, agy.ErrModeNotVerified) {
		return fmt.Errorf("%w: permission %s is not enabled for %s: %w", ErrUnsupported, p, a.name, err)
	}
	return fmt.Errorf("keel/exec/agent: %w", err)
}

func (a *cliAgent) runClaude(ctx context.Context, req Request, attrs []any) (*Result, error) {
	mode := claude.PermissionModeBypassPermissions
	if req.Permission == PermissionAuto {
		mode = claude.PermissionModeAuto
	}
	nr := claude.Request{
		Prompt: req.Prompt, Dir: req.Dir, Model: req.Model, MaxTurns: req.MaxTurns, Timeout: req.Timeout,
		PermissionMode: mode, AllowedTools: req.AllowedTools, Bin: a.cfg.Bin, OutputBudgetBytes: req.OutputBudgetBytes,
		Env: req.Env, Logger: req.Logger, AllowInconclusivePreflight: req.AllowInconclusivePreflight, StartAttrs: attrs,
	}
	nr.OnEvent = forwardEvents(req.OnEvent, claudeEvent)
	res, err := claude.Run(ctx, nr)
	if res == nil {
		return nil, err
	}
	return fromClaude(res), err
}

func (a *cliAgent) runCodex(ctx context.Context, req Request, native string, attrs []any) (*Result, error) {
	nr := codex.Request{
		Prompt: req.Prompt, Dir: req.Dir, Bin: a.cfg.Bin, Model: req.Model, Timeout: req.Timeout,
		ExtraArgs: []string{native}, OutputBudgetBytes: req.OutputBudgetBytes, Env: req.Env, Logger: req.Logger,
		AllowInconclusivePreflight: req.AllowInconclusivePreflight, StartAttrs: attrs,
	}
	nr.OnEvent = forwardEvents(req.OnEvent, codexEvent)
	res, err := codex.Run(ctx, nr)
	if res == nil {
		return nil, err
	}
	return fromCodex(res), err
}

func (a *cliAgent) runAgy(ctx context.Context, req Request, attrs []any) (*Result, error) {
	mode := agy.ModeAuto
	if req.Permission == PermissionBypass {
		mode = agy.ModeBypass
	}
	nr := agy.Request{
		Prompt: req.Prompt, Mode: mode, Model: req.Model, JSONSchema: req.JSONSchema, AllowedTools: req.AllowedTools,
		Dir: req.Dir, Timeout: req.Timeout, Bin: a.cfg.Bin, OutputBudgetBytes: req.OutputBudgetBytes, Env: req.Env,
		Logger: req.Logger, AllowInconclusivePreflight: req.AllowInconclusivePreflight, StartAttrs: attrs,
	}
	nr.OnEvent = forwardEvents(req.OnEvent, agyEvent)
	res, err := agy.Run(ctx, nr)
	if res == nil {
		return nil, err
	}
	return fromAgy(res), err
}

func claudeEvent(e claude.Event) Event { return Event{Type: e.Type, Raw: e.Raw} }
func codexEvent(e codex.Event) Event   { return Event{Type: e.Type, Raw: e.Raw} }
func agyEvent(e agy.Event) Event       { return Event{Type: e.Type, Raw: e.Raw} }

// toEvents converts the retained native events; nil stays nil.
func toEvents[E any](es []E, conv func(E) Event) []Event {
	var out []Event
	for _, e := range es {
		out = append(out, conv(e))
	}
	return out
}

// forwardEvents adapts the caller's OnEvent to a native callback; a nil
// callback stays nil, so the native adapter sees no callback.
func forwardEvents[E any](cb func(Event), conv func(E) Event) func(E) {
	if cb == nil {
		return nil
	}
	return func(e E) { cb(conv(e)) }
}

// limitOr returns the in-run or post-run state when the CLI reported one,
// else the Preflight's.
func limitOr(reported procexec.LimitState, pf procexec.PreflightResult) procexec.LimitState {
	if reported.Reported {
		return reported
	}
	return pf.Limit
}

// fromClaude maps a claude Result. Reasoning, the session id and the
// verbatim denial entries are read off the terminal result event.
//
// DHF-REQ: keel/requirement-232 (keel/ac-1172)
func fromClaude(r *claude.Result) *Result {
	cost := r.CostUSD
	out := &Result{
		Text: r.Text, Process: r.Process, Preflight: r.Preflight, Native: r, CostUSD: &cost,
		Limit: limitOr(r.Limit, r.Preflight),
		Usage: Usage{Input: r.Usage.InputTokens, Output: r.Usage.OutputTokens, CacheRead: r.Usage.CacheReadInputTokens, CacheCreation: r.Usage.CacheCreationInputTokens},
	}
	out.Events = toEvents(r.Events, claudeEvent)
	if r.Final == nil {
		return out
	}
	var final struct {
		SessionID string `json:"session_id"`
		Usage     struct {
			Details struct {
				Thinking int `json:"thinking_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
		Denials []json.RawMessage `json:"permission_denials"`
	}
	if json.Unmarshal(r.Final.Raw, &final) != nil {
		return out
	}
	out.SessionID, out.Usage.Reasoning = final.SessionID, final.Usage.Details.Thinking
	for _, raw := range final.Denials {
		var d struct {
			Tool string `json:"tool_name"`
		}
		_ = json.Unmarshal(raw, &d)
		out.Denials = append(out.Denials, Denial{Tool: d.Tool, Raw: raw})
	}
	return out
}

// fromCodex maps a codex Result. Text is the last completed agent_message,
// and Usage is the last turn.completed usage, with input_tokens (the whole
// prompt) reduced by the cached and the cache-written tokens.
//
// DHF-REQ: keel/requirement-232 (keel/ac-1172)
func fromCodex(r *codex.Result) *Result {
	out := &Result{SessionID: r.ThreadID, Process: r.Process, Preflight: r.Preflight, Native: r, Limit: limitOr(r.Limit, r.Preflight)}
	out.Events = toEvents(r.Events, codexEvent)
	for _, e := range r.Events {
		var line struct {
			Type string `json:"type"`
			Item struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
			Usage struct {
				Input      int `json:"input_tokens"`
				Cached     int `json:"cached_input_tokens"`
				CacheWrite int `json:"cache_write_input_tokens"`
				Output     int `json:"output_tokens"`
				Reasoning  int `json:"reasoning_output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(e.Raw, &line) != nil {
			continue
		}
		switch {
		case line.Type == "item.completed" && line.Item.Type == "agent_message":
			out.Text = line.Item.Text
		case line.Type == "turn.completed":
			u := line.Usage
			out.Usage = Usage{Input: u.Input - u.Cached - u.CacheWrite, CacheRead: u.Cached, CacheCreation: u.CacheWrite, Output: u.Output, Reasoning: u.Reasoning}
		}
	}
	for _, d := range r.Denials {
		var line struct {
			Item struct {
				Type string `json:"type"`
			} `json:"item"`
		}
		_ = json.Unmarshal(d.Raw, &line)
		out.Denials = append(out.Denials, Denial{Tool: line.Item.Type, Raw: d.Raw})
	}
	return out
}

// fromAgy maps an agy Result. agy reports no in-run limit state, so Limit is
// the Preflight's. The verbatim denial entries are read off the terminal
// result event.
//
// DHF-REQ: keel/requirement-232 (keel/ac-1172)
func fromAgy(r *agy.Result) *Result {
	out := &Result{
		Text: r.Text, SessionID: r.ConversationID, Process: r.Process, Preflight: r.Preflight, Native: r,
		Limit: r.Preflight.Limit, StructuredOutput: r.StructuredOutput,
		Usage: Usage{Input: r.Usage.InputTokens, Output: r.Usage.OutputTokens, CacheRead: r.Usage.CacheReadTokens, Reasoning: r.Usage.ThinkingTokens},
	}
	out.Events = toEvents(r.Events, agyEvent)
	if r.Final == nil {
		return out
	}
	var final struct {
		Result struct {
			Denials []json.RawMessage `json:"denied_actions"`
		} `json:"result"`
	}
	if json.Unmarshal(r.Final.Raw, &final) != nil {
		return out
	}
	for _, raw := range final.Result.Denials {
		var d struct {
			Tool string `json:"display_name"`
		}
		_ = json.Unmarshal(raw, &d)
		out.Denials = append(out.Denials, Denial{Tool: d.Tool, Raw: raw})
	}
	return out
}
