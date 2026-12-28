package exec

import (
	"errors"
	"fmt"
	"time"
)

// DefaultPreflightTimeout bounds the Preflight that every native adapter Run
// performs before it spawns the run. The measured cost of the slowest CLI is
// about 6 s, so 30 s leaves room for a cold start and still fails a hung CLI
// fast.
//
// DHF-REQ: keel/requirement-235
const DefaultPreflightTimeout = 30 * time.Second

// ErrModelNotListed refuses a run whose requested model is not in the model
// catalog the CLI listed during Preflight. The error that wraps it names the
// model and the listed models.
//
// DHF-REQ: keel/requirement-235
var ErrModelNotListed = errors.New("keel/exec: model not listed")

// ErrPreflightFailed identifies a Preflight that gave no verdict: the login
// state is unknown, or the Preflight timed out, exited with no recognized
// auth signal, or returned output that does not decode. Every
// [*PreflightError] wraps it.
//
// DHF-REQ: keel/requirement-235
var ErrPreflightFailed = errors.New("keel/exec: preflight failed")

// PreflightRequest describes one token-free Preflight of a CLI adapter. Each
// native Run builds it from its own Request with Timeout set to
// [DefaultPreflightTimeout].
//
// DHF-REQ: keel/requirement-235
type PreflightRequest struct {
	// Bin is the CLI binary. Empty means the CLI's name on PATH.
	Bin string
	// Dir is the working directory of the Preflight processes. Empty means
	// the current process working directory.
	Dir string
	// Env is the complete child environment. Nil gives the adapter profile.
	Env *Env
	// Model is the model the run will use. Empty means the CLI's default.
	Model string
	// Timeout bounds the whole Preflight. Required: Preflight refuses 0 or
	// less before any process starts.
	Timeout time.Duration
	// Logger receives the lifecycle records of the Preflight processes. Nil
	// produces no output.
	Logger Logger
}

// AuthState is the login state a Preflight read. The set is closed.
//
// DHF-REQ: keel/requirement-235
type AuthState string

const (
	// AuthStateOK is a login the CLI's backend accepted.
	AuthStateOK AuthState = "ok"
	// AuthStateFailed is a login the CLI's backend refused, or no login.
	AuthStateFailed AuthState = "failed"
	// AuthStateUnknown is an answer that decoded but matched no row of the
	// adapter's auth table.
	AuthStateUnknown AuthState = "unknown"
)

// LimitWindow is one usage-limit window a CLI reported during Preflight.
//
// DHF-REQ: keel/requirement-235
type LimitWindow struct {
	// Name is the CLI's own name for the window.
	Name string
	// Scope is the model or model group the window applies to. Empty means
	// an account-wide window.
	Scope string
	// UsedFraction is the share of the window already consumed: 0 to 1.
	UsedFraction float64
	// Window is the length of the window. It is 0 when the CLI did not
	// report one.
	Window time.Duration
	// ResetsAt is when the window refills. It is the zero Time when the CLI
	// did not report one.
	ResetsAt time.Time
}

// PreflightResult is the snapshot one Preflight read. It never holds the
// account email.
//
// DHF-REQ: keel/requirement-235
type PreflightResult struct {
	// Auth is the login state by the adapter's auth table.
	Auth AuthState
	// AuthDetail is the CLI's own reason text, with any email removed.
	AuthDetail string
	// Windows is every limit window the CLI reported.
	Windows []LimitWindow
	// Limit is the fullest window in Windows that applies to the model. Its
	// zero value means no applicable window was reported.
	Limit LimitState
	// CatalogSize is the number of models the CLI listed.
	CatalogSize int
	// Model is PreflightRequest.Model, or empty.
	Model string
	// ModelListed is true when Model is empty or matches a catalog entry
	// under the adapter's match rule.
	ModelListed bool
	// CLIVersion is the version `<bin> --version` printed. Empty when that
	// call failed.
	CLIVersion string
}

// PreflightFailureReason names why a Preflight gave no verdict. The set is
// closed.
//
// DHF-REQ: keel/requirement-235
type PreflightFailureReason string

const (
	// PreflightFailureReasonTimeout is a Preflight that did not finish within
	// its Timeout.
	PreflightFailureReasonTimeout PreflightFailureReason = "timeout"
	// PreflightFailureReasonExit is a Preflight process that exited non-zero
	// with no row of the auth table.
	PreflightFailureReasonExit PreflightFailureReason = "exit"
	// PreflightFailureReasonDecode is output that does not decode.
	PreflightFailureReasonDecode PreflightFailureReason = "decode"
	// PreflightFailureReasonUnknownShape is valid output in a shape the
	// adapter's verified CLI version does not produce.
	PreflightFailureReasonUnknownShape PreflightFailureReason = "unknown_shape"
	// PreflightFailureReasonAuthUnknown is an answer that decoded but that no
	// row of the auth table decides. The PreflightResult is returned with it.
	PreflightFailureReasonAuthUnknown PreflightFailureReason = "auth_unknown"
)

// PreflightError reports a Preflight that gave no verdict. It wraps
// [ErrPreflightFailed] and carries no account email.
//
// DHF-REQ: keel/requirement-235
type PreflightError struct {
	// Reason is the closed reason.
	Reason PreflightFailureReason
	// CLIVersion is the version `<bin> --version` printed, or empty.
	CLIVersion string
	// Duration is the time the Preflight took until it gave up.
	Duration time.Duration
	// Detail is the CLI's own text about the failure, redacted. It may be
	// empty.
	Detail string
}

// Error renders the reason, the CLI version, the duration and the detail.
func (e *PreflightError) Error() string {
	msg := fmt.Sprintf("keel/exec: preflight failed: reason %s, cli version %q, after %s", e.Reason, e.CLIVersion, e.Duration.Round(time.Millisecond))
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

// Unwrap returns [ErrPreflightFailed].
func (e *PreflightError) Unwrap() error { return ErrPreflightFailed }

// LimitReachedError is the Preflight refusal for an exhausted limit window.
// It wraps [ErrLimitReached]. A limit that a started run reports itself is
// not a LimitReachedError.
//
// DHF-REQ: keel/requirement-235
type LimitReachedError struct {
	// Windows is every exhausted window that applies to the run's model, in
	// the order the CLI reported them.
	Windows []LimitWindow
}

// Error names the first of Windows, its scope and its used percentage.
// With no window it is the text of [ErrLimitReached].
func (e *LimitReachedError) Error() string {
	if len(e.Windows) == 0 {
		return ErrLimitReached.Error()
	}
	w := e.Windows[0]
	scope := ""
	if w.Scope != "" {
		scope = fmt.Sprintf(" (scope %q)", w.Scope)
	}
	return fmt.Sprintf("limit window %q%s is at %.0f%%: %s", w.Name, scope, w.UsedFraction*100, ErrLimitReached.Error())
}

// Unwrap returns [ErrLimitReached].
func (e *LimitReachedError) Unwrap() error { return ErrLimitReached }
