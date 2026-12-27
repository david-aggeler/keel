// Package preflight holds the parts of the token-free Preflight that every
// native CLI adapter shares: the refusal routine a Run applies to a
// Preflight, the limit snapshot, the version read and the line-oriented
// stdio session the adapters speak their control protocol over.
//
// DHF-REQ: keel/requirement-235
package preflight

import (
	"errors"
	"fmt"
	"strings"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/logsink"
	logging "github.com/david-aggeler/keel/log"
)

// Facts are the adapter-decided inputs of the refusal routine that the
// public PreflightResult does not carry.
//
// DHF-REQ: keel/requirement-235
type Facts struct {
	// Exhausted lists the windows that apply to the run's model, are at the
	// limit and are not suppressed by an adapter rule (claude overage).
	Exhausted []procexec.LimitWindow
	// Catalog is the list of model names the CLI listed.
	Catalog []string
	// CatalogRead is true when the catalog decoded, also when it is empty.
	CatalogRead bool
}

// Gate is one Run's application of the refusal routine.
//
// DHF-REQ: keel/requirement-235
type Gate struct {
	// Prefix is the adapter's error prefix, for example "keel/exec/codex".
	Prefix string
	// VerifiedVersion is the CLI version whose catalog match rule a probe
	// verified. Another installed version skips the catalog refusal.
	VerifiedVersion string
	// AllowInconclusive is Request.AllowInconclusivePreflight.
	AllowInconclusive bool
	// Logger receives the Warn records of the routine. Nil is silent.
	Logger procexec.Logger
}

// Decide applies the shared refusal order to one Preflight outcome and
// returns the error Run refuses with, or nil when Run may start.
//
// Order: a failed login, an applicable exhausted window and an unlisted
// model are known refusals and always win. A non-verdict (pfErr, a
// *PreflightError) refuses next, unless AllowInconclusive is set; then one
// Warn names the reason and Run starts. Any other pfErr refuses as is.
//
// DHF-REQ: keel/requirement-235
func (g Gate) Decide(res procexec.PreflightResult, facts Facts, pfErr error) error {
	log := g.Logger
	if logsink.Absent(log) {
		// DHF-REQ: keel/requirement-122
		log = logging.Discard()
	}
	var pe *procexec.PreflightError
	if pfErr != nil && !errors.As(pfErr, &pe) {
		// Not a non-verdict (a CLI that cannot start, an invalid request):
		// the adapter's error already carries its prefix.
		return pfErr
	}

	refuse := func(reason string, err error) error {
		// DHF-REQ: keel/requirement-235
		log.Error("preflight refused the run", "reason", reason, "cli_version", res.CLIVersion, "model", res.Model, "error", err.Error())
		return err
	}
	if res.Auth == procexec.AuthStateFailed {
		detail := res.AuthDetail
		if detail == "" {
			detail = "login refused"
		}
		return refuse("auth_failed", fmt.Errorf("%s: preflight: %s: %w", g.Prefix, detail, procexec.ErrAuthFailed))
	}
	if len(facts.Exhausted) > 0 {
		w := facts.Exhausted[0]
		scope := ""
		if w.Scope != "" {
			scope = fmt.Sprintf(" (scope %q)", w.Scope)
		}
		return refuse("limit_reached", fmt.Errorf("%s: preflight: limit window %q%s is at %.0f%%: %w",
			g.Prefix, w.Name, scope, w.UsedFraction*100, procexec.ErrLimitReached))
	}
	if res.Model != "" && facts.CatalogRead && !res.ModelListed {
		if res.CLIVersion == g.VerifiedVersion {
			listed := "the catalog is empty"
			if len(facts.Catalog) > 0 {
				listed = "listed models: " + strings.Join(facts.Catalog, ", ")
			}
			return refuse("model_not_listed", fmt.Errorf("%s: preflight: model %q is not in the catalog; %s: %w",
				g.Prefix, res.Model, listed, procexec.ErrModelNotListed))
		}
	}
	if res.CLIVersion != g.VerifiedVersion {
		// DHF-REQ: keel/requirement-235 (keel/ac-1171)
		log.Warn("cli_version_unverified",
			"installed_version", res.CLIVersion,
			"verified_version", g.VerifiedVersion,
			"detail", "the model-catalog refusal is skipped for an unverified CLI version")
	}
	if pe != nil {
		if !g.AllowInconclusive {
			return refuse(string(pe.Reason), fmt.Errorf("%s: %w", g.Prefix, pe))
		}
		// DHF-REQ: keel/requirement-235 (keel/ac-1164)
		log.Warn("preflight gave no verdict; run starts by AllowInconclusivePreflight",
			"reason", string(pe.Reason),
			"cli_version", pe.CLIVersion,
			"duration_ms", pe.Duration.Milliseconds(),
			"detail", pe.Detail)
	}
	return nil
}

// Limit returns the limit snapshot of the fullest window that applies, or
// the zero state when none applies. Ties keep the first window.
//
// DHF-REQ: keel/requirement-235
func Limit(windows []procexec.LimitWindow, applies func(procexec.LimitWindow) bool) procexec.LimitState {
	var best *procexec.LimitWindow
	for i := range windows {
		w := &windows[i]
		if !applies(*w) {
			continue
		}
		if best == nil || w.UsedFraction > best.UsedFraction {
			best = w
		}
	}
	if best == nil {
		return procexec.LimitState{}
	}
	return procexec.LimitState{Reported: true, UsedFraction: best.UsedFraction, Window: best.Window, ResetsAt: best.ResetsAt}
}

// Exhausted returns the windows that apply and are at the limit, in order.
//
// DHF-REQ: keel/requirement-235
func Exhausted(windows []procexec.LimitWindow, applies func(procexec.LimitWindow) bool) []procexec.LimitWindow {
	var out []procexec.LimitWindow
	for _, w := range windows {
		if applies(w) && w.UsedFraction >= procexec.LimitReachedFraction {
			out = append(out, w)
		}
	}
	return out
}
