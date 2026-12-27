package codex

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

// VerifiedVersion is the codex version whose app-server wire shapes and
// model-catalog match rule (the model id) a probe verified. Run applies the
// model-catalog refusal only when the installed codex prints this version;
// the capability matrix of keel/requirement-232 repeats it.
//
// DHF-REQ: keel/requirement-235
const VerifiedVersion = "0.179.0"

// maxModelPages bounds the model/list pages Preflight reads. More pages is a
// shape the verified version does not produce.
const maxModelPages = 20

// preflightTimeout is the Timeout every Run gives its Preflight. Internal
// tests shorten it.
var preflightTimeout = procexec.DefaultPreflightTimeout

// Client names that tell the Preflight session and the post-run read apart
// in the app-server's own logs.
const (
	preflightClientName = "keel-preflight"
	postRunClientName   = "keel-postrun"
)

// Auth table texts of codex 0.179.0 (keel/requirement-235).
const (
	authRequiredCode = -32600
	authRequiredText = "authentication required"
	internalErrCode  = -32603
	unauthorizedText = "401"
)

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	ID     *int64          `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type appWindow struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins *int64   `json:"windowDurationMins"`
	ResetsAt           *int64   `json:"resetsAt"`
}

type appRateLimits struct {
	RateLimits *struct {
		Primary   *appWindow `json:"primary"`
		Secondary *appWindow `json:"secondary"`
	} `json:"rateLimits"`
}

type appModelList struct {
	Data *[]struct {
		ID    string `json:"id"`
		Model string `json:"model"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

// appSession is one `codex app-server` exchange over stdio.
type appSession struct {
	s      *preflight.Session
	ctx    context.Context
	nextID int64
}

// pfFail is a non-verdict with its reason and detail.
type pfFail struct {
	reason procexec.PreflightFailureReason
	detail string
}

func (f *pfFail) Error() string { return string(f.reason) + ": " + f.detail }

func startAppServer(ctx context.Context, bin, dir string, env *procexec.Env, logger procexec.Logger) (*appSession, error) {
	s, err := preflight.StartSession(ctx, procexec.Request{
		Program: bin, Args: []string{"app-server"}, Dir: dir, Env: env, Logger: logger,
		// A cancel or timeout signals the whole app-server process group.
		Cancel: cancelPolicy(),
	})
	if err != nil {
		return nil, err
	}
	return &appSession{s: s, ctx: ctx}, nil
}

// call sends one request and returns its response, matched by id. Every
// notification and every other response before it is skipped.
//
// DHF-REQ: keel/requirement-235 (keel/ac-1169)
func (a *appSession) call(method string, params any) (rpcResponse, error) {
	a.nextID++
	id := a.nextID
	if err := a.s.Send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return rpcResponse{}, a.ended(fmt.Sprintf("send %s: %v", method, err))
	}
	for {
		line, err := a.s.Next(a.ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return rpcResponse{}, a.ended("app-server closed stdout before answering " + method)
			}
			return rpcResponse{}, &pfFail{procexec.PreflightFailureReasonTimeout, fmt.Sprintf("waiting for %s: %v", method, err)}
		}
		var resp rpcResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			return rpcResponse{}, &pfFail{procexec.PreflightFailureReasonDecode, fmt.Sprintf("%s: app-server line is not JSON", method)}
		}
		if resp.ID == nil || *resp.ID != id || resp.Method != "" {
			continue
		}
		if resp.Error == nil && resp.Result == nil {
			return rpcResponse{}, &pfFail{procexec.PreflightFailureReasonUnknownShape, method + ": response has neither result nor error"}
		}
		return resp, nil
	}
}

// ended classifies a session whose child stopped answering: a non-zero exit
// is the reason exit, a timeout is timeout, anything else unknown_shape.
func (a *appSession) ended(detail string) error {
	res, err := a.s.Wait()
	if a.ctx.Err() != nil {
		return &pfFail{procexec.PreflightFailureReasonTimeout, detail}
	}
	if res.ExitCode != 0 || err != nil {
		if stderr := a.s.Stderr(); stderr != "" {
			detail += " — stderr: " + stderr
		}
		return &pfFail{procexec.PreflightFailureReasonExit, fmt.Sprintf("%s (exit %d)", detail, res.ExitCode)}
	}
	return &pfFail{procexec.PreflightFailureReasonUnknownShape, detail}
}

// handshake sends initialize and the initialized notification.
func (a *appSession) handshake(clientName string) error {
	resp, err := a.call("initialize", map[string]any{"clientInfo": map[string]any{"name": clientName, "version": "0"}})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return &pfFail{procexec.PreflightFailureReasonUnknownShape, "initialize: " + a.s.Redact(resp.Error.Message)}
	}
	if err := a.s.Send(map[string]any{"method": "initialized"}); err != nil {
		return a.ended("send initialized: " + err.Error())
	}
	return nil
}

// readRateLimits reads account/rateLimits/read and applies the auth table.
// A JSON-RPC error that matches a row returns AuthStateFailed with no error.
//
// DHF-REQ: keel/requirement-235, keel/requirement-7
func (a *appSession) readRateLimits() (procexec.AuthState, string, []procexec.LimitWindow, error) {
	resp, err := a.call("account/rateLimits/read", map[string]any{})
	if err != nil {
		return procexec.AuthStateUnknown, "", nil, err
	}
	if resp.Error != nil {
		msg := a.s.Redact(strings.Join(strings.Fields(resp.Error.Message), " "))
		switch {
		case resp.Error.Code == authRequiredCode && strings.Contains(resp.Error.Message, authRequiredText),
			resp.Error.Code == internalErrCode && strings.Contains(resp.Error.Message, unauthorizedText):
			return procexec.AuthStateFailed, msg, nil, nil
		}
		return procexec.AuthStateUnknown, msg, nil, nil
	}
	var body appRateLimits
	if err := json.Unmarshal(resp.Result, &body); err != nil {
		return procexec.AuthStateUnknown, "", nil, &pfFail{procexec.PreflightFailureReasonUnknownShape, "account/rateLimits/read: " + err.Error()}
	}
	if body.RateLimits == nil {
		return procexec.AuthStateUnknown, "", nil, &pfFail{procexec.PreflightFailureReasonUnknownShape, "account/rateLimits/read: result has no rateLimits"}
	}
	var windows []procexec.LimitWindow
	for _, w := range []struct {
		name string
		win  *appWindow
	}{{"primary", body.RateLimits.Primary}, {"secondary", body.RateLimits.Secondary}} {
		if w.win == nil || w.win.UsedPercent == nil {
			continue
		}
		lw := procexec.LimitWindow{Name: w.name, UsedFraction: *w.win.UsedPercent / 100}
		if w.win.WindowDurationMins != nil {
			lw.Window = time.Duration(*w.win.WindowDurationMins) * time.Minute
		}
		if w.win.ResetsAt != nil {
			lw.ResetsAt = time.Unix(*w.win.ResetsAt, 0).UTC()
		}
		windows = append(windows, lw)
	}
	return procexec.AuthStateOK, "", windows, nil
}

// listModels reads model/list page by page until nextCursor is null, at
// most maxModelPages pages.
//
// DHF-REQ: keel/requirement-235 (keel/ac-1169)
func (a *appSession) listModels() ([]string, error) {
	var ids []string
	params := map[string]any{}
	for page := 1; page <= maxModelPages; page++ {
		resp, err := a.call("model/list", params)
		if err != nil {
			return nil, err
		}
		if resp.Error != nil {
			return nil, &pfFail{procexec.PreflightFailureReasonUnknownShape, "model/list: " + a.s.Redact(resp.Error.Message)}
		}
		var body appModelList
		if err := json.Unmarshal(resp.Result, &body); err != nil {
			return nil, &pfFail{procexec.PreflightFailureReasonDecode, "model/list: " + err.Error()}
		}
		if body.Data == nil {
			return nil, &pfFail{procexec.PreflightFailureReasonUnknownShape, "model/list: result has no data"}
		}
		for _, m := range *body.Data {
			id := m.ID
			if id == "" {
				id = m.Model
			}
			ids = append(ids, id)
		}
		if body.NextCursor == nil {
			return ids, nil
		}
		params = map[string]any{"cursor": *body.NextCursor}
	}
	return nil, &pfFail{procexec.PreflightFailureReasonUnknownShape, fmt.Sprintf("model/list: more than %d pages", maxModelPages)}
}

// Preflight reads codex's login state, account limit windows and model
// catalog without a model call: `<bin> --version`, then one `codex
// app-server` session with initialize, the initialized notification,
// account/rateLimits/read and model/list. It never starts a thread or a
// turn, and it never returns or logs the account email.
//
// A failed login (JSON-RPC -32600 `authentication required`, or -32603 with
// the backend status 401) is a verdict: Auth is [procexec.AuthStateFailed]
// and the error is nil. A Preflight with no verdict returns the partial
// result and a *[procexec.PreflightError]. A Timeout of 0 or less is refused
// before any process starts.
//
// DHF-REQ: keel/requirement-235
func Preflight(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, error) {
	res, _, err := preflightRun(ctx, req)
	return res, err
}

func preflightRun(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, preflight.Facts, error) {
	res := procexec.PreflightResult{Auth: procexec.AuthStateUnknown, Model: req.Model}
	if req.Timeout <= 0 {
		return res, preflight.Facts{}, fmt.Errorf("keel/exec/codex: PreflightRequest.Timeout is %s, want greater than 0", req.Timeout)
	}
	bin := req.Bin
	if bin == "" {
		bin = "codex"
	}
	env := req.Env
	if env == nil {
		env = NewEnv()
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	var facts preflight.Facts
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

	app, err := startAppServer(ctx, bin, req.Dir, env, req.Logger)
	if err != nil {
		// A CLI that cannot start is the run's own start failure, not a
		// Preflight without a verdict: the opt-out never applies to it.
		return res, facts, fmt.Errorf("keel/exec/codex: preflight: start app-server: %w", err)
	}
	asFail := func(err error) (procexec.PreflightResult, preflight.Facts, error) {
		var f *pfFail
		if !errors.As(err, &f) {
			f = &pfFail{procexec.PreflightFailureReasonUnknownShape, err.Error()}
		}
		_, _ = app.s.Wait()
		return fail(f)
	}
	if err := app.handshake(preflightClientName); err != nil {
		return asFail(err)
	}
	auth, detail, windows, err := app.readRateLimits()
	if err != nil {
		return asFail(err)
	}
	res.Auth, res.AuthDetail, res.Windows = auth, detail, windows
	// Every codex window is account-wide, so every window applies.
	all := func(procexec.LimitWindow) bool { return true }
	res.Limit = preflight.Limit(windows, all)
	facts.Exhausted = preflight.Exhausted(windows, all)

	ids, err := app.listModels()
	if err != nil {
		// The auth verdict stands: a failed login still refuses the run
		// when the catalog gives no verdict (keel/ac-1164).
		return asFail(err)
	}
	_, _ = app.s.Wait()
	facts.Catalog = ids
	res.CatalogSize = len(ids)
	res.ModelListed = req.Model == ""
	for _, id := range ids {
		if id == req.Model {
			res.ModelListed = true
		}
	}
	if res.Auth == procexec.AuthStateUnknown {
		return res, facts, &procexec.PreflightError{Reason: procexec.PreflightFailureReasonAuthUnknown, CLIVersion: res.CLIVersion, Duration: time.Since(start), Detail: res.AuthDetail}
	}
	return res, facts, nil
}

// postRunLimit reads the account limits once after a run, through the
// app-server, and returns the fullest window. Any failure returns an error
// and a zero state.
//
// DHF-REQ: keel/requirement-7 (keel/ac-1153, keel/ac-1154)
func postRunLimit(ctx context.Context, bin, dir string, env *procexec.Env, logger procexec.Logger) (procexec.LimitState, error) {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()
	app, err := startAppServer(ctx, bin, dir, env, logger)
	if err != nil {
		return procexec.LimitState{}, err
	}
	defer func() { _, _ = app.s.Wait() }()
	if err := app.handshake(postRunClientName); err != nil {
		return procexec.LimitState{}, err
	}
	auth, detail, windows, err := app.readRateLimits()
	if err != nil {
		return procexec.LimitState{}, err
	}
	if auth != procexec.AuthStateOK {
		return procexec.LimitState{}, fmt.Errorf("account/rateLimits/read: %s", detail)
	}
	return preflight.Limit(windows, func(procexec.LimitWindow) bool { return true }), nil
}
