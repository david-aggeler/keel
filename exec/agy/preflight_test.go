package agy_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
)

// usageJSON renders an agy 1.6.4 `usage --json` answer with the two recorded
// groups and the given remaining fractions.
func usageJSON(geminiWeekly, gemini5h, thirdWeekly, third5h string) string {
	return `{"conversation_id":"","status":"SUCCESS","response":"","command":{"name":"usage","data":{"groups":[` +
		`{"name":"Gemini Models","description":"Models within this group: Gemini Neon, Gemini Carbon, Gemini Helium, Gemini Hydrogen, Orchestrator (Neon), Orchestrator (Carbon)","buckets":[` +
		`{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":` + geminiWeekly + `,"reset_time":"2027-01-03T10:12:12Z"},` +
		`{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":` + gemini5h + `,"reset_time":"2026-12-27T17:15:01Z"}]},` +
		`{"name":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5, Claude Sonnet 5.5","buckets":[` +
		`{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":` + thirdWeekly + `},` +
		`{"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":` + third5h + `}]}]}}}`
}

func agyUsage(usage string) preflightstub.Stub {
	pre := preflightstub.Agy()
	pre.AgyUsage = []string{emit(usage)}
	return pre
}

// Preflight invokes agy only as --version, usage --json and models: never
// with -p.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1133)
func TestPreflightSendsNoModelRequest(t *testing.T) {
	s := writeStub(t, emit(resultSuccess))
	res, err := agy.Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: time.Minute})
	if err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	if res.Auth != procexec.AuthStateOK || res.CLIVersion != agy.VerifiedVersion || res.CatalogSize != 4 {
		t.Fatalf("PreflightResult = %+v", res)
	}
	got := strings.Split(strings.TrimSpace(s.read(t, "invocations")), "\n")
	want := []string{"--version", "usage --json", "models"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("invocations = %q, want %q", got, want)
	}
	if s.starts(t) != 0 {
		t.Fatalf("Preflight started a run")
	}
}

// A signed-out agy (usage --json exits 1 with `Please sign in`) is Auth
// failed, and Run refuses with exec.ErrAuthFailed before the run starts.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1134)
func TestRunRefusesSignedOutAgy(t *testing.T) {
	pre := preflightstub.Agy()
	pre.AgyUsage = preflightstub.AgySignedOut
	s := writeStubWith(t, pre, emit(resultSuccess))
	pf, err := agy.Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: time.Minute})
	if err != nil || pf.Auth != procexec.AuthStateFailed || !strings.Contains(pf.AuthDetail, "Please sign in") {
		t.Fatalf("Preflight = %+v, %v; want Auth failed naming the sign-in", pf, err)
	}
	res, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin})
	if res != nil || !errors.Is(err, procexec.ErrAuthFailed) {
		t.Fatalf("Run = %v, %v; want exec.ErrAuthFailed", res, err)
	}
	if s.starts(t) != 0 {
		t.Fatalf("run started %d times, want 0", s.starts(t))
	}
}

// An exhausted bucket in the group that lists the run's model refuses the
// run with exec.ErrLimitReached naming the window.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1135)
func TestRunRefusesExhaustedWindowOfModelGroup(t *testing.T) {
	s := writeStubWith(t, agyUsage(usageJSON("0.5", "0", "1", "1")), emit(resultSuccess))
	res, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin, Model: "gemini-4-hydrogen-low"})
	if res != nil || !errors.Is(err, procexec.ErrLimitReached) {
		t.Fatalf("Run = %v, %v; want exec.ErrLimitReached", res, err)
	}
	if !strings.Contains(err.Error(), "Five Hour Limit Remaining") || !strings.Contains(err.Error(), "Gemini Models") {
		t.Fatalf("err = %q, want it to name the window and its group", err)
	}
	if s.starts(t) != 0 {
		t.Fatalf("run started %d times, want 0", s.starts(t))
	}
}

// A full window of another group, or of a group whose applicability cannot
// be decided (no model), never refuses the run; Windows still lists it.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1168)
func TestRunStartsWhenFullWindowDoesNotApply(t *testing.T) {
	for _, tc := range []struct{ name, model string }{{"gemini model", "gemini-4-hydrogen-low"}, {"gemini label", "Gemini Neon (High)"}, {"no model", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			s := writeStubWith(t, agyUsage(usageJSON("0.9", "0.8", "0", "0.5")), emit(resultSuccess))
			res, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin, Model: tc.model})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if s.starts(t) != 1 {
				t.Fatalf("run started %d times, want 1", s.starts(t))
			}
			var full *procexec.LimitWindow
			for i, w := range res.Preflight.Windows {
				if w.Scope == "Claude and GPT models" && w.Name == "Weekly Limit Remaining" {
					full = &res.Preflight.Windows[i]
				}
			}
			if full == nil || full.UsedFraction != 1 || len(res.Preflight.Windows) != 4 {
				t.Fatalf("Windows = %+v, want 4 with the full third-party weekly window", res.Preflight.Windows)
			}
			if res.Preflight.Limit.Reached() {
				t.Fatalf("Limit = %+v, want not reached", res.Preflight.Limit)
			}
			if tc.model != "" && (!res.Preflight.Limit.Reported || res.Preflight.Limit.UsedFraction < 0.19 || res.Preflight.Limit.UsedFraction > 0.21) {
				t.Fatalf("Limit = %+v, want the fullest Gemini window (used 0.2)", res.Preflight.Limit)
			}
		})
	}
}

// A usage --json that exits 1 with no sign-in text is reason exit, not a
// failed login, and Run without the opt-out refuses it.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1170)
func TestPreflightOtherExitIsNoVerdict(t *testing.T) {
	pre := preflightstub.Agy()
	pre.AgyUsage = []string{emitErr("network unreachable"), preflightstub.Exit(1)}
	s := writeStubWith(t, pre, emit(resultSuccess))
	_, err := agy.Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: time.Minute})
	var pe *procexec.PreflightError
	if !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonExit || errors.Is(err, procexec.ErrAuthFailed) {
		t.Fatalf("Preflight err = %v, want PreflightError reason exit, not ErrAuthFailed", err)
	}
	if !strings.Contains(pe.Detail, "network unreachable") {
		t.Fatalf("Detail = %q, want the stderr", pe.Detail)
	}
	_, err = agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin})
	if !errors.Is(err, procexec.ErrPreflightFailed) || errors.Is(err, procexec.ErrAuthFailed) {
		t.Fatalf("Run err = %v, want exec.ErrPreflightFailed", err)
	}
	if s.starts(t) != 0 {
		t.Fatalf("run started %d times, want 0", s.starts(t))
	}
	res, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin, AllowInconclusivePreflight: true})
	if err != nil || res == nil || s.starts(t) != 1 {
		t.Fatalf("opted-out Run = %v, %v, starts %d; want a started run", res, err, s.starts(t))
	}
}

// A model that is neither an id nor a label of the catalog refuses the run
// with exec.ErrModelNotListed naming the model; an id or a label is listed.
//
// DHF-TEST: keel/requirement-235
func TestRunModelCatalogMatchesIDOrLabel(t *testing.T) {
	s := writeStub(t, emit(resultSuccess))
	_, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin, Model: "keel-no-such-model"})
	if !errors.Is(err, procexec.ErrModelNotListed) || !strings.Contains(err.Error(), "keel-no-such-model") || !strings.Contains(err.Error(), "gemini-4-neon-high") {
		t.Fatalf("err = %v, want exec.ErrModelNotListed naming the model and the catalog", err)
	}
	for _, model := range []string{"gemini-4-neon-high", "Gemini Neon (High)"} {
		pf, err := agy.Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: time.Minute, Model: model})
		if err != nil || !pf.ModelListed || pf.Model != model {
			t.Fatalf("model %q: Preflight = %+v, %v; want listed", model, pf, err)
		}
	}
}

// Output that does not decode, or decodes without groups, is a non-verdict.
//
// DHF-TEST: keel/requirement-235
func TestPreflightUndecodableOutputIsNoVerdict(t *testing.T) {
	for _, tc := range []struct {
		name   string
		usage  []string
		models []string
		reason procexec.PreflightFailureReason
	}{
		{"usage not json", []string{emit("not json")}, nil, procexec.PreflightFailureReasonDecode},
		{"usage without groups", []string{emit(`{"status":"SUCCESS","command":{"name":"usage","data":{}}}`)}, nil, procexec.PreflightFailureReasonUnknownShape},
		{"models without tab", nil, []string{emit("just-a-model")}, procexec.PreflightFailureReasonUnknownShape},
		{"models exit 2", nil, []string{emitErr("boom"), preflightstub.Exit(2)}, procexec.PreflightFailureReasonExit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pre := preflightstub.Agy()
			if tc.usage != nil {
				pre.AgyUsage = tc.usage
			}
			if tc.models != nil {
				pre.AgyModels = tc.models
			}
			s := writeStubWith(t, pre, emit(resultSuccess))
			_, err := agy.Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: time.Minute})
			var pe *procexec.PreflightError
			if !errors.As(err, &pe) || pe.Reason != tc.reason {
				t.Fatalf("err = %v, want reason %s", err, tc.reason)
			}
		})
	}
}

// A Timeout of 0 or less is refused before any process starts.
//
// DHF-TEST: keel/requirement-235
func TestPreflightRefusesNonPositiveTimeout(t *testing.T) {
	s := writeStub(t, emit(resultSuccess))
	if _, err := agy.Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin}); err == nil || s.invocations(t) != 0 {
		t.Fatalf("err = %v, invocations %d; want a refusal before spawn", err, s.invocations(t))
	}
}

// The default stub prints the version VerifiedVersion names.
func TestVerifiedVersionMatchesStub(t *testing.T) {
	if agy.VerifiedVersion != preflightstub.AgyVersion {
		t.Fatalf("VerifiedVersion %q != stub %q", agy.VerifiedVersion, preflightstub.AgyVersion)
	}
}
