package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/logsink"
	"github.com/david-aggeler/keel/exec/internal/preflight"
	logging "github.com/david-aggeler/keel/log"
)

// VerifiedVersion is the agy version whose `usage --json` and `models`
// shapes and model-catalog match rule (id or label) a probe verified. Run
// applies the model-catalog refusal only when the installed agy prints this
// version; the capability matrix of keel/requirement-232 repeats it.
//
// DHF-REQ: keel/requirement-235, keel/requirement-233
const VerifiedVersion = "1.6.4"

// Auth table text of agy 1.6.4 (keel/requirement-235): a signed-out
// `agy usage --json` exits 1 with this text on stderr.
const signInText = "Please sign in"

// groupModelsPrefix starts a usage group description that lists the model
// families of the group.
const groupModelsPrefix = "Models within this group:"

// maxCommandBytes bounds the output of one Preflight command.
const maxCommandBytes = 1 << 20

// windowLengths maps the bucket windows agy reports to their durations. A
// window absent here leaves the length unreported rather than guessed.
var windowLengths = map[string]time.Duration{
	"weekly": 7 * 24 * time.Hour,
	"5h":     5 * time.Hour,
}

type usageGroup struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Buckets     []struct {
		ID                string   `json:"id"`
		Name              string   `json:"name"`
		Window            string   `json:"window"`
		RemainingFraction *float64 `json:"remaining_fraction"`
		ResetTime         string   `json:"reset_time"`
	} `json:"buckets"`
}

type usageAnswer struct {
	Command *struct {
		Data *struct {
			Groups *[]usageGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// catalogEntry is one line of `agy models`: the model id and its label.
type catalogEntry struct{ id, label string }

// commandOutput is one finished Preflight command.
type commandOutput struct {
	stdout, stderr string
	exit           int
}

// Preflight reads agy's login state, quota windows and model catalog
// without a model call: `<bin> --version`, `<bin> usage --json` and
// `<bin> models`. It never runs `agy -p`, and it never returns or logs the
// account email.
//
// A signed-out agy (usage --json exits 1 with `Please sign in` on stderr) is
// a verdict: Auth is [procexec.AuthStateFailed] and the error is nil. Each
// usage bucket is one [procexec.LimitWindow] with UsedFraction = 1 −
// remaining_fraction and Scope = its group name. A window applies to the
// model when the group description lists the model's label, or the label
// without its parenthesized suffix; with no model, or a model the catalog
// does not list, applicability is undecided and the window never refuses.
// The model matches the catalog by id or label. A Preflight with no verdict
// (another non-zero exit, output that does not decode, a timeout) returns
// the partial result and a *[procexec.PreflightError]. A Timeout of 0 or
// less is refused before any process starts. A ctx the caller cancels
// returns an error that wraps ctx.Err() and is not a
// *[procexec.PreflightError].
//
// DHF-REQ: keel/requirement-235
func Preflight(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, error) {
	res, _, err := preflightRun(ctx, req)
	return res, err
}

func preflightRun(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, preflight.Facts, error) {
	a, err := preflight.Begin(ctx, "keel/exec/agy", "agy", NewEnv, req)
	if err != nil {
		return a.Res, a.Facts, err
	}
	defer a.Close()

	usage, err := command(a, req, "usage", "--json")
	if err != nil {
		return a.Res, a.Facts, err
	}
	if usage.exit != 0 {
		if strings.Contains(usage.stderr, signInText) {
			// DHF-REQ: keel/requirement-235 (keel/ac-1134)
			a.Res.Auth, a.Res.AuthDetail = procexec.AuthStateFailed, firstLine(usage.stderr)
			return a.Res, a.Facts, nil
		}
		// DHF-REQ: keel/requirement-235 (keel/ac-1170)
		return a.Res, a.Facts, a.Fail(exitFail("usage --json", usage))
	}
	groups, err := decodeUsage(usage.stdout)
	if err != nil {
		return a.Res, a.Facts, a.Fail(err)
	}
	a.Res.Auth = procexec.AuthStateOK
	a.Res.Windows = usageWindows(groups)

	models, err := command(a, req, "models")
	if err != nil {
		return a.Res, a.Facts, err
	}
	if models.exit != 0 {
		// The auth verdict stands: a failed catalog read is a non-verdict.
		return a.Res, a.Facts, a.Fail(exitFail("models", models))
	}
	catalog, err := decodeCatalog(models.stdout)
	if err != nil {
		return a.Res, a.Facts, a.Fail(err)
	}
	ids := make([]string, len(catalog))
	label := ""
	for i, e := range catalog {
		ids[i] = e.id
		if req.Model != "" && (e.id == req.Model || e.label == req.Model) {
			label = e.label
		}
	}
	a.MarkCatalogRead(ids)
	a.Res.ModelListed = req.Model == "" || label != ""

	families := groupFamilies(groups)
	applies := func(w procexec.LimitWindow) bool {
		if label == "" {
			// Undecided applicability never refuses (keel/ac-1168).
			return false
		}
		for _, f := range families[w.Scope] {
			if f == label || f == stripVariant(label) {
				return true
			}
		}
		return false
	}
	a.Res.Limit = preflight.Limit(a.Res.Windows, applies)
	a.Facts.Exhausted = preflight.Exhausted(a.Res.Windows, applies)
	return a.Res, a.Facts, nil
}

// command runs one Preflight command of agy and returns its output. A CLI
// that cannot start is the run's own start failure, not a Preflight without
// a verdict; a timeout or cancel is mapped by Attempt.Fail.
func command(a *preflight.Attempt, req procexec.PreflightRequest, args ...string) (commandOutput, error) {
	logger := req.Logger
	if logsink.Absent(logger) {
		// DHF-REQ: keel/requirement-122
		logger = logging.Discard()
	}
	stdout, stderr := procexec.NewCapture(maxCommandBytes), procexec.NewCapture(maxCommandBytes)
	proc, err := procexec.Start(a.Ctx, procexec.Request{
		Program: a.Bin, Args: args, Dir: req.Dir, Env: a.Env,
		Stdout: stdout, Stderr: stderr, Logger: logger, MaxOutputBytes: 2 * maxCommandBytes,
		Cancel: cancelPolicy(),
	})
	if err != nil {
		return commandOutput{}, fmt.Errorf("keel/exec/agy: preflight: start %s: %w", strings.Join(args, " "), err)
	}
	res, waitErr := proc.Wait()
	out := commandOutput{
		stdout: stdout.String(),
		stderr: preflight.ScrubEmail(proc.RedactString(strings.TrimSpace(stderr.String()))),
		exit:   res.ExitCode,
	}
	if a.Ctx.Err() != nil {
		return out, a.Fail(preflight.NewFail(procexec.PreflightFailureReasonTimeout, strings.Join(args, " ")+": "+a.Ctx.Err().Error()))
	}
	if waitErr != nil && res.ExitCode == 0 {
		return out, a.Fail(preflight.NewFail(procexec.PreflightFailureReasonExit, strings.Join(args, " ")+": "+waitErr.Error()))
	}
	return out, nil
}

func exitFail(what string, out commandOutput) *preflight.Fail {
	detail := fmt.Sprintf("%s exited %d", what, out.exit)
	if out.stderr != "" {
		detail += " — stderr: " + trimDetail(out.stderr)
	}
	return preflight.NewFail(procexec.PreflightFailureReasonExit, detail)
}

// decodeUsage decodes the `usage --json` answer down to its groups.
//
// DHF-REQ: keel/requirement-235
func decodeUsage(stdout string) ([]usageGroup, error) {
	var ans usageAnswer
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &ans); err != nil {
		return nil, preflight.NewFail(procexec.PreflightFailureReasonDecode, "usage --json: "+err.Error())
	}
	if ans.Command == nil || ans.Command.Data == nil || ans.Command.Data.Groups == nil {
		return nil, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "usage --json: answer has no command.data.groups")
	}
	return *ans.Command.Data.Groups, nil
}

// usageWindows turns every bucket with a remaining_fraction into a window
// scoped to its group.
//
// DHF-REQ: keel/requirement-235
func usageWindows(groups []usageGroup) []procexec.LimitWindow {
	var windows []procexec.LimitWindow
	for _, g := range groups {
		for _, b := range g.Buckets {
			if b.RemainingFraction == nil {
				continue
			}
			name := b.Name
			if name == "" {
				name = b.ID
			}
			w := procexec.LimitWindow{Name: name, Scope: g.Name, UsedFraction: 1 - *b.RemainingFraction, Window: windowLengths[b.Window]}
			if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil {
				w.ResetsAt = t.UTC()
			}
			windows = append(windows, w)
		}
	}
	return windows
}

// groupFamilies maps each group name to the model families its description
// lists.
func groupFamilies(groups []usageGroup) map[string][]string {
	out := map[string][]string{}
	for _, g := range groups {
		list, ok := strings.CutPrefix(strings.TrimSpace(g.Description), groupModelsPrefix)
		if !ok {
			continue
		}
		for _, f := range strings.Split(list, ",") {
			if f = strings.TrimSpace(f); f != "" {
				out[g.Name] = append(out[g.Name], f)
			}
		}
	}
	return out
}

// stripVariant removes a trailing parenthesized variant from a label:
// "Gemini Neon (High)" becomes "Gemini Neon".
func stripVariant(label string) string {
	if i := strings.LastIndex(label, " ("); i > 0 && strings.HasSuffix(label, ")") {
		return label[:i]
	}
	return label
}

// decodeCatalog reads `agy models`: one model per line, id and label
// separated by a tab.
//
// DHF-REQ: keel/requirement-235
func decodeCatalog(stdout string) ([]catalogEntry, error) {
	var out []catalogEntry
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		id, label, ok := strings.Cut(line, "\t")
		if !ok || strings.TrimSpace(id) == "" {
			return nil, preflight.NewFail(procexec.PreflightFailureReasonUnknownShape, "models: a line is not <id><TAB><label>")
		}
		out = append(out, catalogEntry{id: strings.TrimSpace(id), label: strings.TrimSpace(label)})
	}
	return out, nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return trimDetail(line)
}
