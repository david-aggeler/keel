package claude

import (
	"context"
	"encoding/json"
	"fmt"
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
		return nil, c.s.Ended(fmt.Sprintf("send %s: %v", subtype, err))
	}
	for {
		line, err := c.s.Await(c.ctx, subtype)
		if err != nil {
			return nil, err
		}
		var resp controlResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			return nil, preflight.NewFail(procexec.PreflightFailureReasonDecode, subtype+": claude line is not JSON")
		}
		if resp.Type != "control_response" || resp.Response == nil || resp.Response.RequestID != id {
			continue
		}
		if resp.Response.Subtype != "success" || len(resp.Response.Response) == 0 {
			return nil, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, fmt.Sprintf("%s: control_response subtype %q: %s", subtype, resp.Response.Subtype, c.s.Redact(resp.Response.Error)))
		}
		return resp.Response.Response, nil
	}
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
// A ctx the caller cancels returns an error that wraps ctx.Err() and is not
// a *[procexec.PreflightError].
//
// DHF-REQ: keel/requirement-235
func Preflight(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, error) {
	res, _, err := preflightRun(ctx, req)
	return res, err
}

func preflightRun(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, preflight.Facts, error) {
	a, err := preflight.Begin(ctx, "keel/exec/claude", "claude", NewEnv, req)
	if err != nil {
		return a.Res, a.Facts, err
	}
	defer a.Close()

	s, err := preflight.StartSession(a.Ctx, procexec.Request{
		Program: a.Bin,
		Args:    []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence"},
		Dir:     req.Dir, Env: a.Env, Logger: req.Logger,
		Cancel: cancelPolicy(),
	})
	if err != nil {
		// A CLI that cannot start is the run's own start failure, not a
		// Preflight without a verdict: the opt-out never applies to it.
		return a.Res, a.Facts, fmt.Errorf("keel/exec/claude: preflight: start: %w", err)
	}
	c := &controlSession{s: s, ctx: a.Ctx}
	fail := func(err error) (procexec.PreflightResult, preflight.Facts, error) {
		_, _ = s.Wait()
		return a.Res, a.Facts, a.Fail(err)
	}

	raw, err := c.request("initialize")
	if err != nil {
		return fail(err)
	}
	var init initializeBody
	if err := json.Unmarshal(raw, &init); err != nil {
		return fail(preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "initialize: "+err.Error()))
	}
	if init.Models == nil {
		return fail(preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "initialize: response has no models"))
	}
	provider := ""
	if init.Account != nil {
		provider = init.Account.APIProvider
	}
	catalog := *init.Models

	// The catalog and the model match (value or resolvedModel). A decoded
	// catalog is a known refusal input, so it is recorded before get_usage:
	// a get_usage without a verdict must not drop it (keel/ac-1164).
	// DHF-REQ: keel/requirement-235
	names := make([]string, 0, len(catalog))
	for _, m := range catalog {
		names = append(names, m.Value)
	}
	a.MarkCatalogRead(names)
	listed, displayNames := modelDisplayNames(catalog, req.Model)
	a.Res.ModelListed = req.Model == "" || listed

	raw, err = c.request("get_usage")
	if err != nil {
		return fail(err)
	}
	var usage usageBody
	if err := json.Unmarshal(raw, &usage); err != nil {
		return fail(preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "get_usage: "+err.Error()))
	}
	if usage.RateLimitsAvailable == nil {
		return fail(preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "get_usage: response has no rate_limits_available"))
	}
	_, _ = s.Wait()

	// The auth table (keel/requirement-235).
	switch {
	case *usage.RateLimitsAvailable:
		a.Res.Auth = procexec.AuthStateOK
	case provider == firstPartyProvider:
		a.Res.Auth = procexec.AuthStateFailed
		a.Res.AuthDetail = "rate limits not available for the firstParty login"
	default:
		a.Res.AuthDetail = fmt.Sprintf("rate limits not available for apiProvider %q", s.Redact(provider))
		return a.Res, a.Facts, a.NoVerdict(procexec.PreflightFailureReasonAuthUnknown, a.Res.AuthDetail)
	}

	a.Res.Windows = usageWindows(usage)
	applies := func(w procexec.LimitWindow) bool { return windowApplies(w, req.Model, displayNames) }
	a.Res.Limit = preflight.Limit(a.Res.Windows, applies)
	// Overage keeps a run going past a full window: Limit still reports
	// the window, but it does not refuse.
	// DHF-REQ: keel/requirement-235 (keel/ac-1168)
	if usage.RateLimits == nil || usage.RateLimits.ExtraUsage == nil || !usage.RateLimits.ExtraUsage.IsEnabled {
		a.Facts.Exhausted = preflight.Exhausted(a.Res.Windows, applies)
	}
	return a.Res, a.Facts, nil
}

// modelDisplayNames returns the display names under which a scoped window
// can name model: the display name of every catalog entry whose
// resolvedModel equals the resolvedModel of an entry model matches (by
// value or resolvedModel). An alias such as `default` thus carries the
// display name of the model it resolves to. listed reports whether any
// entry matches model.
//
// DHF-REQ: keel/requirement-235
func modelDisplayNames(catalog []catalogEntry, model string) (listed bool, names []string) {
	if model == "" {
		return false, nil
	}
	resolved := map[string]bool{}
	matched := false
	for _, m := range catalog {
		if m.Value == model || m.ResolvedModel == model {
			matched = true
			resolved[m.ResolvedModel] = true
		}
	}
	if !matched {
		return false, nil
	}
	for _, m := range catalog {
		if m.DisplayName == "" {
			continue
		}
		if (m.ResolvedModel != "" && resolved[m.ResolvedModel]) || m.Value == model || m.ResolvedModel == model {
			names = append(names, m.DisplayName)
		}
	}
	return true, names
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
// the model or one of the model's catalog display names. With no model the
// scope is undecided and the window never refuses.
func windowApplies(w procexec.LimitWindow, model string, displayNames []string) bool {
	if w.Scope == "" {
		return true
	}
	if model == "" {
		return false
	}
	if strings.EqualFold(w.Scope, model) {
		return true
	}
	for _, name := range displayNames {
		if strings.EqualFold(w.Scope, name) {
			return true
		}
	}
	return false
}

func parseTime(text string) time.Time {
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}
