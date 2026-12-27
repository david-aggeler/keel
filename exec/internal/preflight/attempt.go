package preflight

import (
	"context"
	"errors"
	"fmt"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/logsink"
	logging "github.com/david-aggeler/keel/log"
)

// RunTimeout is the Timeout every native Run gives its Preflight. Tests
// shorten it through ShortenRunTimeout.
var RunTimeout = procexec.DefaultPreflightTimeout

// ShortenRunTimeout sets RunTimeout to d and returns the function that
// restores the previous value. It is a test hook.
func ShortenRunTimeout(d time.Duration) (restore func()) {
	old := RunTimeout
	RunTimeout = d
	return func() { RunTimeout = old }
}

// Fail is a non-verdict an adapter session reports: its closed reason and
// a redacted detail. Attempt.Fail turns it into a *procexec.PreflightError.
//
// DHF-REQ: keel/requirement-235
type Fail struct {
	// Reason is the closed reason of the non-verdict.
	Reason procexec.PreflightFailureReason
	// Detail is the redacted text that explains it.
	Detail string
}

// NewFail returns a Fail with reason and detail.
func NewFail(reason procexec.PreflightFailureReason, detail string) *Fail {
	return &Fail{Reason: reason, Detail: detail}
}

// Error renders the reason and the detail.
func (f *Fail) Error() string { return string(f.Reason) + ": " + f.Detail }

// Attempt is one Preflight of one adapter: the validated request, the
// Preflight deadline, the result and facts built so far, and the mapping
// of a session error onto the Preflight's error.
//
// DHF-REQ: keel/requirement-235
type Attempt struct {
	// Ctx is bounded by the request's Timeout. Every session step uses it.
	Ctx context.Context
	// Bin is the request's binary, or the adapter default.
	Bin string
	// Env is the request's env, or the adapter profile.
	Env *procexec.Env
	// Res is the result the adapter fills.
	Res procexec.PreflightResult
	// Facts are the refusal inputs the adapter fills.
	Facts Facts

	prefix string
	parent context.Context
	start  time.Time
	cancel context.CancelFunc
}

// Begin runs the shared prologue of a Preflight: it refuses a Timeout of 0
// or less before any process starts, applies the default binary and env,
// starts the Preflight deadline and reads `<bin> --version`. On an error
// the deadline is already released and the caller returns Res, Facts and
// the error; otherwise the caller defers Close.
//
// A --version that fails without a timeout leaves CLIVersion empty and logs
// one Warn with the cause; Gate.Decide then treats the version as
// unverified.
//
// DHF-REQ: keel/requirement-235
func Begin(parent context.Context, prefix, defaultBin string, newEnv func() *procexec.Env, req procexec.PreflightRequest) (*Attempt, error) {
	a := &Attempt{
		Ctx: parent, Bin: req.Bin, Env: req.Env, prefix: prefix, parent: parent, start: time.Now(), cancel: func() {},
		Res: procexec.PreflightResult{Auth: procexec.AuthStateUnknown, Model: req.Model},
	}
	if req.Timeout <= 0 {
		return a, fmt.Errorf("%s: PreflightRequest.Timeout is %s, want greater than 0", prefix, req.Timeout)
	}
	if a.Bin == "" {
		a.Bin = defaultBin
	}
	if a.Env == nil {
		a.Env = newEnv()
	}
	a.Ctx, a.cancel = context.WithTimeout(parent, req.Timeout)

	version, err := Version(a.Ctx, a.Bin, req.Dir, a.Env, req.Logger)
	a.Res.CLIVersion = version
	if err != nil {
		if a.Ctx.Err() != nil {
			failErr := a.Fail(NewFail(procexec.PreflightFailureReasonTimeout, "--version: "+err.Error()))
			a.cancel()
			return a, failErr
		}
		log := req.Logger
		if logsink.Absent(log) {
			// DHF-REQ: keel/requirement-122
			log = logging.Discard()
		}
		// The error is masked by keel/exec; the program path is not logged
		// here, because it can carry a registered secret.
		log.Warn("preflight --version failed; the CLI version is unverified",
			"error", ScrubEmail(err.Error()))
	}
	return a, nil
}

// Close releases the Preflight deadline.
func (a *Attempt) Close() { a.cancel() }

// Fail maps a session error onto the Preflight's error:
//
//   - the caller's context ended → an error that wraps the caller's
//     ctx.Err() and is not a *procexec.PreflightError, so no opt-out applies
//     and errors.Is sees the cancel;
//   - the Preflight deadline passed → reason timeout;
//   - a *Fail → its reason; any other error → unknown_shape.
//
// DHF-REQ: keel/requirement-235
func (a *Attempt) Fail(err error) error {
	if parentErr := a.parent.Err(); parentErr != nil {
		return fmt.Errorf("%s: preflight: %w", a.prefix, parentErr)
	}
	var f *Fail
	if !errors.As(err, &f) {
		f = NewFail(procexec.PreflightFailureReasonUnknownShape, err.Error())
	}
	reason := f.Reason
	if a.Ctx.Err() != nil {
		reason = procexec.PreflightFailureReasonTimeout
	}
	return a.NoVerdict(reason, f.Detail)
}

// NoVerdict returns the *procexec.PreflightError of reason with the CLI
// version read and the time spent so far.
func (a *Attempt) NoVerdict(reason procexec.PreflightFailureReason, detail string) error {
	return &procexec.PreflightError{Reason: reason, CLIVersion: a.Res.CLIVersion, Duration: time.Since(a.start), Detail: detail}
}

// MarkCatalogRead records the model names the CLI listed. An empty list is
// a read catalog: a non-empty Model then refuses as unlisted.
//
// DHF-REQ: keel/requirement-235
func (a *Attempt) MarkCatalogRead(names []string) {
	a.Facts.CatalogRead = true
	a.Facts.Catalog = names
	a.Res.CatalogSize = len(names)
}
