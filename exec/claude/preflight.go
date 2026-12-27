package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/preflight"
)

// VerifiedVersion is the claude version whose control-protocol shapes and
// model-catalog match rule (`value` or `resolvedModel`) a probe verified.
// Run applies the model-catalog refusal only when the installed claude
// prints this version; the capability matrix of keel/requirement-232
// repeats it.
//
// DHF-REQ: keel/requirement-235
const VerifiedVersion = "2.1.352"

// preflightTimeout is the Timeout every Run gives its Preflight. Internal
// tests shorten it.
var preflightTimeout = procexec.DefaultPreflightTimeout

// firstPartyProvider is the account.apiProvider of a claude.ai subscription
// login, the only provider with subscription windows.
const firstPartyProvider = "firstParty"

// claudeWindowLengths are the lengths of the account-wide windows get_usage
// reports by name.
var claudeWindowLengths = []struct {
	name   string
	length time.Duration
}{{"five_hour", 5 * time.Hour}, {"seven_day", 7 * 24 * time.Hour}}

type controlResponse struct {
	Type     string `json:"type"`
	Response *struct {
		Subtype   string          `json:"subtype"`
		RequestID string          `json:"request_id"`
		Response  json.RawMessage `json:"response"`
		Error     string          `json:"error"`
	} `json:"response"`
}

type catalogEntry struct {
	Value         string `json:"value"`
	ResolvedModel string `json:"resolvedModel"`
	DisplayName   string `json:"displayName"`
}

type initializeBody struct {
	Models  *[]catalogEntry `json:"models"`
	Account *struct {
		APIProvider string `json:"apiProvider"`
	} `json:"account"`
}

type usageWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    string   `json:"resets_at"`
}

type usageBody struct {
	RateLimitsAvailable *bool `json:"rate_limits_available"`
	RateLimits          *struct {
		FiveHour   *usageWindow `json:"five_hour"`
		SevenDay   *usageWindow `json:"seven_day"`
		ExtraUsage *struct {
			IsEnabled bool `json:"is_enabled"`
		} `json:"extra_usage"`
		Limits []struct {
			Kind     string   `json:"kind"`
			Group    string   `json:"group"`
			Percent  *float64 `json:"percent"`
			ResetsAt string   `json:"resets_at"`
			Scope    *struct {
				Model *struct {
					DisplayName string `json:"display_name"`
				} `json:"model"`
			} `json:"scope"`
		} `json:"limits"`
	} `json:"rate_limits"`
}

type pfFail struct {
	reason procexec.PreflightFailureReason
	detail string
}

func (f *pfFail) Error() string { return string(f.reason) + ": " + f.detail }

// controlSession is one `claude -p` control-protocol exchange over stdio.
type controlSession struct {
	s   *preflight.Session
	ctx context.Context
	seq int
}

// request sends one control_request and returns the body of its
// control_response, matched by request_id. Other lines are skipped.
func (c *controlSession) request(subtype string) (json.RawMessage, error) {
	id := fmt.Sprintf("r%d", c.seq)
	c.seq++
	msg := map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": subtype}}
	if err := c.s.Send(msg); err != nil {
		return nil, c.ended(fmt.Sprintf("send %s: %v", subtype, err))
	}
	for {
		line, err := c.s.Next(c.ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, c.ended("claude closed stdout before answering " + subtype)
			}
			return nil, &pfFail{procexec.PreflightFailureReasonTimeout, fmt.Sprintf("waiting for %s: %v", subtype, err)}
		}
		var resp controlResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			return nil, &pfFail{procexec.PreflightFailureReasonDecode, subtype + ": claude line is not JSON"}
		}
		if resp.Type != "control_response" || resp.Response == nil || resp.Response.RequestID != id {
			continue
		}
		if resp.Response.Subtype != "success" || len(resp.Response.Response) == 0 {
			return nil, &pfFail{procexec.PreflightFailureReasonUnknownShape, fmt.Sprintf("%s: control_response subtype %q: %s", subtype, resp.Response.Subtype, c.s.Redact(resp.Response.Error))}
		}
		return resp.Response.Response, nil
	}
}

func (c *controlSession) ended(detail string) error {
	res, err := c.s.Wait()
	if c.ctx.Err() != nil {
		return &pfFail{procexec.PreflightFailureReasonTimeout, detail}
	}
	if res.ExitCode != 0 || err != nil {
		if stderr := c.s.Stderr(); stderr != "" {
			detail += " — stderr: " + stderr
		}
		return &pfFail{procexec.PreflightFailureReasonExit, fmt.Sprintf("%s (exit %d)", detail, res.ExitCode)}
	}
	return &pfFail{procexec.PreflightFailureReasonUnknownShape, detail}
}

// Preflight reads claude's login state, usage windows and model catalog
// without a model call: `<bin> --version`, then `claude -p` in stream-json
// mode with the control requests initialize and get_usage and no user
// message. Stdin is closed after the last answer. It never returns or logs
// the account email.
//
// A firstParty login whose get_usage reports rate_limits_available false is
// a verdict: Auth is [procexec.AuthStateFailed] and the error is nil. Any
// other login with no rate limits is [procexec.AuthStateUnknown], returned
// with a *[procexec.PreflightError] of reason auth_unknown. A window at the
// limit does not refuse while extra usage is enabled. A Timeout of 0 or less
// is refused before any process starts.
//
// DHF-REQ: keel/requirement-235
func Preflight(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, error) {
	res, _, err := preflightRun(ctx, req)
	return res, err
}

func preflightRun(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, preflight.Facts, error) {
	res := procexec.PreflightResult{Auth: procexec.AuthStateUnknown, Model: req.Model}
	var facts preflight.Facts
	if req.Timeout <= 0 {
		return res, facts, fmt.Errorf("keel/exec/claude: PreflightRequest.Timeout is %s, want greater than 0", req.Timeout)
	}
	bin := req.Bin
	if bin == "" {
		bin = "claude"
	}
	env := req.Env
	if env == nil {
		env = NewEnv()
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	fail := func(f *pfFail) (procexec.PreflightResult, preflight.Facts, error) {
		reason := f.reason
		if ctx.Err() != nil {
			reason = procexec.PreflightFailureReasonTimeout
		}
		return res, facts, &procexec.PreflightError{Reason: reason, CLIVersion: res.CLIVersion, Duration: time.Since(start), Detail: f.detail}
	}

	version, versionErr := preflight.Version(ctx, bin, req.Dir, env, req.Logger)
	res.CLIVersion = version
	if versionErr != nil && ctx.Err() != nil {
		return fail(&pfFail{procexec.PreflightFailureReasonTimeout, "--version: " + versionErr.Error()})
	}

	s, err := preflight.StartSession(ctx, procexec.Request{
		Program: bin,
		Args:    []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence"},
		Dir:     req.Dir, Env: env, Logger: req.Logger,
		Cancel: cancelPolicy(),
	})
	if err != nil {
		// A CLI that cannot start is the run's own start failure, not a
		// Preflight without a verdict: the opt-out never applies to it.
		return res, facts, fmt.Errorf("keel/exec/claude: preflight: start: %w", err)
	}
	c := &controlSession{s: s, ctx: ctx}
	asFail := func(err error) (procexec.PreflightResult, preflight.Facts, error) {
		var f *pfFail
		if !errors.As(err, &f) {
			f = &pfFail{procexec.PreflightFailureReasonUnknownShape, err.Error()}
		}
		_, _ = s.Wait()
		return fail(f)
	}

	raw, err := c.request("initialize")
	if err != nil {
		return asFail(err)
	}
	var init initializeBody
	if err := json.Unmarshal(raw, &init); err != nil {
		return asFail(&pfFail{procexec.PreflightFailureReasonUnknownShape, "initialize: " + err.Error()})
	}
	if init.Models == nil {
		return asFail(&pfFail{procexec.PreflightFailureReasonUnknownShape, "initialize: response has no models"})
	}
	provider := ""
	if init.Account != nil {
		provider = init.Account.APIProvider
	}
	catalog := *init.Models

	raw, err = c.request("get_usage")
	if err != nil {
		return asFail(err)
	}
	var usage usageBody
	if err := json.Unmarshal(raw, &usage); err != nil {
		return asFail(&pfFail{procexec.PreflightFailureReasonUnknownShape, "get_usage: " + err.Error()})
	}
	if usage.RateLimitsAvailable == nil {
		return asFail(&pfFail{procexec.PreflightFailureReasonUnknownShape, "get_usage: response has no rate_limits_available"})
	}
	_, _ = s.Wait()

	// The catalog and the model match (value or resolvedModel).
	// DHF-REQ: keel/requirement-235
	res.CatalogSize = len(catalog)
	res.ModelListed = req.Model == ""
	displayName := ""
	for _, m := range catalog {
		facts.Catalog = append(facts.Catalog, m.Value)
		if req.Model != "" && (m.Value == req.Model || m.ResolvedModel == req.Model) {
			res.ModelListed = true
			displayName = m.DisplayName
		}
	}

	// The auth table (keel/requirement-235).
	switch {
	case *usage.RateLimitsAvailable:
		res.Auth = procexec.AuthStateOK
	case provider == firstPartyProvider:
		res.Auth = procexec.AuthStateFailed
		res.AuthDetail = "rate limits not available for the firstParty login"
	default:
		res.AuthDetail = fmt.Sprintf("rate limits not available for apiProvider %q", s.Redact(provider))
		return res, facts, &procexec.PreflightError{Reason: procexec.PreflightFailureReasonAuthUnknown, CLIVersion: res.CLIVersion, Duration: time.Since(start), Detail: res.AuthDetail}
	}

	res.Windows = usageWindows(usage)
	applies := func(w procexec.LimitWindow) bool { return windowApplies(w, req.Model, displayName) }
	res.Limit = preflight.Limit(res.Windows, applies)
	// Overage keeps a run going past a full window: Limit still reports
	// the window, but it does not refuse.
	// DHF-REQ: keel/requirement-235 (keel/ac-1168)
	if usage.RateLimits == nil || usage.RateLimits.ExtraUsage == nil || !usage.RateLimits.ExtraUsage.IsEnabled {
		facts.Exhausted = preflight.Exhausted(res.Windows, applies)
	}
	return res, facts, nil
}

// usageWindows decodes every window of a get_usage answer: each limits[]
// entry (percent / 100, scoped by scope.model.display_name) and the
// account-wide five_hour and seven_day windows (utilization / 100).
//
// DHF-REQ: keel/requirement-235
func usageWindows(usage usageBody) []procexec.LimitWindow {
	rl := usage.RateLimits
	if rl == nil {
		return nil
	}
	var windows []procexec.LimitWindow
	for i, l := range rl.Limits {
		if l.Percent == nil {
			continue
		}
		name := l.Kind
		if name == "" {
			name = fmt.Sprintf("limits[%d]", i)
		}
		w := procexec.LimitWindow{Name: name, UsedFraction: *l.Percent / 100, ResetsAt: parseTime(l.ResetsAt)}
		if l.Scope != nil && l.Scope.Model != nil {
			w.Scope = l.Scope.Model.DisplayName
		}
		windows = append(windows, w)
	}
	for _, named := range claudeWindowLengths {
		uw := rl.FiveHour
		if named.name == "seven_day" {
			uw = rl.SevenDay
		}
		if uw == nil || uw.Utilization == nil {
			continue
		}
		windows = append(windows, procexec.LimitWindow{Name: named.name, UsedFraction: *uw.Utilization / 100, Window: named.length, ResetsAt: parseTime(uw.ResetsAt)})
	}
	return windows
}

// windowApplies reports whether w applies to the run's model: an
// account-wide window always does; a scoped window does when its scope names
// the model or the model's catalog display name. With no model the scope is
// undecided and the window never refuses.
func windowApplies(w procexec.LimitWindow, model, displayName string) bool {
	if w.Scope == "" {
		return true
	}
	if model == "" {
		return false
	}
	return strings.EqualFold(w.Scope, model) || (displayName != "" && strings.EqualFold(w.Scope, displayName))
}

func parseTime(text string) time.Time {
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}
