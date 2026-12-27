package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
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
)

// unauthorizedStatus matches the backend status 401 as a token of its own
// (`401 Unauthorized`, `status 401`, `{"status":401}`, `[401]`, `'401'`),
// never inside a longer number or id such as `4012ms` or `req-4011`.
var unauthorizedStatus = regexp.MustCompile(`(?:^|[\s:(=\[{"'])401(?:$|[\s;:,.)\]}"'])`)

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
// notification and every other response before it is skipped. An error
// response with a null id (a JSON-RPC parse error) answers no request the
// session can wait for: it ends the call as unknown_shape.
//
// DHF-REQ: keel/requirement-235 (keel/ac-1169)
func (a *appSession) call(method string, params any) (rpcResponse, error) {
	a.nextID++
	id := a.nextID
	if err := a.s.Send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return rpcResponse{}, a.s.Ended(fmt.Sprintf("send %s: %v", method, err))
	}
	for {
		line, err := a.s.Await(a.ctx, method)
		if err != nil {
			return rpcResponse{}, err
		}
		var resp rpcResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			return rpcResponse{}, preflight.NewFail(procexec.PreflightFailureReasonDecode, fmt.Sprintf("%s: app-server line is not JSON", method))
		}
		if resp.ID == nil && resp.Method == "" && resp.Error != nil {
			return rpcResponse{}, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, fmt.Sprintf("%s: error response with a null id: %s", method, a.s.Redact(resp.Error.Message)))
		}
		if resp.ID == nil || *resp.ID != id || resp.Method != "" {
			continue
		}
		if resp.Error == nil && resp.Result == nil {
			return rpcResponse{}, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, method+": response has neither result nor error")
		}
		return resp, nil
	}
}

// handshake sends initialize and the initialized notification.
func (a *appSession) handshake(clientName string) error {
	resp, err := a.call("initialize", map[string]any{"clientInfo": map[string]any{"name": clientName, "version": "0"}})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "initialize: "+a.s.Redact(resp.Error.Message))
	}
	if err := a.s.Send(map[string]any{"method": "initialized"}); err != nil {
		return a.s.Ended("send initialized: " + err.Error())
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
			resp.Error.Code == internalErrCode && unauthorizedStatus.MatchString(resp.Error.Message):
			return procexec.AuthStateFailed, msg, nil, nil
		}
		return procexec.AuthStateUnknown, msg, nil, nil
	}
	var body appRateLimits
	if err := json.Unmarshal(resp.Result, &body); err != nil {
		return procexec.AuthStateUnknown, "", nil, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "account/rateLimits/read: "+err.Error())
	}
	if body.RateLimits == nil {
		return procexec.AuthStateUnknown, "", nil, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "account/rateLimits/read: result has no rateLimits")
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
			return nil, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "model/list: "+a.s.Redact(resp.Error.Message))
		}
		var body appModelList
		if err := json.Unmarshal(resp.Result, &body); err != nil {
			return nil, preflight.NewFail(procexec.PreflightFailureReasonDecode, "model/list: "+err.Error())
		}
		if body.Data == nil {
			return nil, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "model/list: result has no data")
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
	return nil, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, fmt.Sprintf("model/list: more than %d pages", maxModelPages))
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
// A ctx the caller cancels returns an error that wraps ctx.Err() and is not
// a *[procexec.PreflightError].
//
// DHF-REQ: keel/requirement-235
func Preflight(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, error) {
	res, _, err := preflightRun(ctx, req)
	return res, err
}

func preflightRun(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, preflight.Facts, error) {
	a, err := preflight.Begin(ctx, "keel/exec/codex", "codex", NewEnv, req)
	if err != nil {
		return a.Res, a.Facts, err
	}
	defer a.Close()

	app, err := startAppServer(a.Ctx, a.Bin, req.Dir, a.Env, req.Logger)
	if err != nil {
		// A CLI that cannot start is the run's own start failure, not a
		// Preflight without a verdict: the opt-out never applies to it.
		return a.Res, a.Facts, fmt.Errorf("keel/exec/codex: preflight: start app-server: %w", err)
	}
	fail := func(err error) (procexec.PreflightResult, preflight.Facts, error) {
		_, _ = app.s.Wait()
		return a.Res, a.Facts, a.Fail(err)
	}
	if err := app.handshake(preflightClientName); err != nil {
		return fail(err)
	}
	auth, detail, windows, err := app.readRateLimits()
	if err != nil {
		return fail(err)
	}
	a.Res.Auth, a.Res.AuthDetail, a.Res.Windows = auth, detail, windows
	// Every codex window is account-wide, so every window applies.
	all := func(procexec.LimitWindow) bool { return true }
	a.Res.Limit = preflight.Limit(windows, all)
	a.Facts.Exhausted = preflight.Exhausted(windows, all)

	ids, err := app.listModels()
	if err != nil {
		// The auth verdict stands: a failed login still refuses the run
		// when the catalog gives no verdict (keel/ac-1164).
		return fail(err)
	}
	_, _ = app.s.Wait()
	a.MarkCatalogRead(ids)
	a.Res.ModelListed = req.Model == ""
	for _, id := range ids {
		if id == req.Model {
			a.Res.ModelListed = true
		}
	}
	if a.Res.Auth == procexec.AuthStateUnknown {
		return a.Res, a.Facts, a.NoVerdict(procexec.PreflightFailureReasonAuthUnknown, a.Res.AuthDetail)
	}
	return a.Res, a.Facts, nil
}

// postRunLimit reads the account limits once after a run, through the
// app-server, and returns the fullest window. Any failure returns an error
// and a zero state.
//
// DHF-REQ: keel/requirement-7 (keel/ac-1153, keel/ac-1154)
func postRunLimit(ctx context.Context, bin, dir string, env *procexec.Env, logger procexec.Logger) (procexec.LimitState, error) {
	ctx, cancel := context.WithTimeout(ctx, preflight.RunTimeout)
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
