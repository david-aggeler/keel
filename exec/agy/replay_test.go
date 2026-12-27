package agy_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
)

// recordedCase returns the absolute directory of one recorded agy case under
// testdata/recorded (keel/requirement-238).
func recordedCase(t *testing.T, name string) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "testdata", "recorded", "agy", name))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatalf("recorded case %s: %v", name, err)
	}
	return dir
}

// writeReplayStub writes a stub agy that answers the default Preflight and
// replays a recorded run case verbatim: stdout.jsonl, stderr.txt and the exit
// code of exit.txt.
func writeReplayStub(t *testing.T, caseDir string) string {
	t.Helper()
	exitText, err := os.ReadFile(filepath.Join(caseDir, "exit.txt"))
	if err != nil {
		t.Fatal(err)
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(exitText)))
	if err != nil {
		t.Fatalf("exit.txt: %v", err)
	}
	path := filepath.Join(t.TempDir(), "agy-replay")
	script := preflightstub.AgyPrelude() +
		"cat " + preflightstub.Quote(filepath.Join(caseDir, "stdout.jsonl")) + "\n" +
		"cat " + preflightstub.Quote(filepath.Join(caseDir, "stderr.txt")) + " >&2\n" +
		"exit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func replay(t *testing.T, name string) (res *agy.Result, logs string, err error) {
	t.Helper()
	bin := writeReplayStub(t, recordedCase(t, name))
	logger, buf := captureLogger(t)
	res, err = agy.Run(context.Background(), agy.Request{Prompt: "replay " + name, Mode: agy.ModeAcceptEdits, Timeout: time.Minute, Bin: bin, Logger: logger})
	return res, buf.String(), err
}

// The recorded success run of agy 1.6.4. Expected values are read off the
// recording's terminal event by hand.
//
// DHF-TEST: keel/requirement-233
func TestReplay_Success(t *testing.T) {
	res, _, err := replay(t, "success")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "OK\n" || res.Status != agy.StatusSuccess || res.NumTurns != 1 || len(res.Denials) != 0 {
		t.Fatalf("Result = text %q status %s turns %d denials %d", res.Text, res.Status, res.NumTurns, len(res.Denials))
	}
	if res.Usage.InputTokens != 13462 || res.Usage.OutputTokens != 21 || res.Usage.ThinkingTokens != 19 || res.Usage.TotalTokens != 13483 {
		t.Errorf("Usage = %+v", res.Usage)
	}
	if len(res.Events) != 5 || res.Final == nil || res.Final != &res.Events[4] {
		t.Errorf("Events = %d, Final = %v; want 5 and the last", len(res.Events), res.Final)
	}
	if res.ConversationID != "<id>" {
		t.Errorf("ConversationID = %q, want the recorded placeholder", res.ConversationID)
	}
}

// The recorded accept-edits run whose shell call was auto-denied: exit 0,
// status SUCCESS, one denied action, and the run fails.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1122)
func TestReplay_DeniedAction(t *testing.T) {
	res, logs, err := replay(t, "denied_action")
	if err == nil || !strings.Contains(err.Error(), procexec.DecideCLIOutcome(0, false, 1).Reason) {
		t.Fatalf("err = %v, want the denied-action reason", err)
	}
	if res == nil || len(res.Denials) != 1 || res.Denials[0] != (agy.Denial{Action: "command", DisplayName: "Bash"}) {
		t.Fatalf("Denials = %+v", res)
	}
	// The run_command step ended in ERROR: one Warn progress record.
	if !strings.Contains(logs, `"msg":"agy progress"`) || !strings.Contains(logs, `"state":"ERROR"`) {
		t.Errorf("no ERROR progress record:\n%s", logs)
	}
}

// The recorded SIGTERM-interrupted run, replayed without a cancel: status
// ERROR, finished_reason interrupted, exit 1.
//
// DHF-TEST: keel/requirement-233
func TestReplay_Interrupt(t *testing.T) {
	res, _, err := replay(t, "interrupt")
	if err == nil || !strings.Contains(err.Error(), "exited 1 and its terminal event reported failure") {
		t.Fatalf("err = %v", err)
	}
	if res.Status != agy.StatusError || res.FinishedReason != "interrupted" {
		t.Fatalf("Status %s FinishedReason %q", res.Status, res.FinishedReason)
	}
}

// The recorded run with an unknown model (Preflight not consulted: Model is
// empty here): status ERROR, exit 1, and the error carries agy's text.
//
// DHF-TEST: keel/requirement-233
func TestReplay_ModelNotListed(t *testing.T) {
	res, _, err := replay(t, "model_not_listed")
	if err == nil || !strings.Contains(err.Error(), "invalid model selection") {
		t.Fatalf("err = %v, want agy's invalid model text", err)
	}
	if res.Status != agy.StatusError || res.FinishedReason != "error" || len(res.Events) != 1 {
		t.Fatalf("Result = %+v", res)
	}
}

// The derived upstream HTTP 400: exit 3, status ERROR, and the AGY_ERROR line
// decodes into CLIError.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1124)
func TestReplay_UpstreamHTTP400(t *testing.T) {
	res, _, err := replay(t, "upstream_http_400")
	if err == nil || !strings.Contains(err.Error(), "exited 3") {
		t.Fatalf("err = %v, want exited 3", err)
	}
	if res.CLIError == nil || res.CLIError.Status != "INVALID_ARGUMENT" || res.CLIError.Retryable || !strings.HasPrefix(res.CLIError.ShortError, "INVALID_ARGUMENT (code 400)") {
		t.Fatalf("CLIError = %+v", res.CLIError)
	}
}

// The recorded signed-out -p run: result ERROR with agy's authentication
// failure, exit 1. Run returns exec.ErrAuthFailed and logs it after END.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1138), keel/requirement-238 (keel/ac-1159)
func TestReplay_AuthFailureRun(t *testing.T) {
	bin := writeReplayStub(t, recordedCase(t, "auth_failure_run"))
	logger, buf := captureLogger(t)
	res, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: bin, Logger: logger})
	if !errors.Is(err, procexec.ErrAuthFailed) || !strings.Contains(err.Error(), "authentication failed or timed out") {
		t.Fatalf("err = %v, want exec.ErrAuthFailed naming the failure", err)
	}
	if res == nil || res.Status != agy.StatusError || res.Process.ExitCode != 1 {
		t.Fatalf("Result = %+v", res)
	}
	if strings.Contains(err.Error(), "code_challenge=") && !strings.Contains(err.Error(), "code_challenge=<string>") {
		t.Fatalf("err carries a login URL parameter: %v", err)
	}
	checkAuthErrorAfterEnd(t, buf)
}

// commandsStub returns an agy Preflight stub that answers usage --json and
// models from a recorded commands.jsonl case verbatim.
func commandsStub(t *testing.T, name string) preflightstub.Stub {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(recordedCase(t, name), "commands.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	pre := preflightstub.Agy()
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var c struct {
			Argv           []string
			Stdout, Stderr string
			Exit           int
		}
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatal(err)
		}
		steps := []string{"printf '%s' " + preflightstub.Quote(c.Stdout), "printf '%s' " + preflightstub.Quote(c.Stderr) + " >&2", preflightstub.Exit(c.Exit)}
		switch strings.Join(c.Argv[1:], " ") {
		case "usage --json":
			pre.AgyUsage = steps
		case "models":
			pre.AgyModels = steps
		default:
			t.Fatalf("unexpected recorded argv %q", c.Argv)
		}
	}
	return pre
}

// The recorded preflight of a valid login: Auth ok, four windows scoped to
// the two groups, the full catalog, and the Gemini windows apply to a Gemini
// model. Expected values are read off the recording by hand.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1133)
func TestReplay_Preflight(t *testing.T) {
	s := writeStubWith(t, commandsStub(t, "preflight"), emit(resultSuccess))
	pf, err := agy.Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: time.Minute, Model: "gemini-4-hydrogen-low"})
	if err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	if pf.Auth != procexec.AuthStateOK || pf.CatalogSize != 23 || !pf.ModelListed || len(pf.Windows) != 4 {
		t.Fatalf("PreflightResult = %+v", pf)
	}
	scopes := map[string]int{}
	for _, w := range pf.Windows {
		scopes[w.Scope]++
	}
	if scopes["Gemini Models"] != 2 || scopes["Claude and GPT models"] != 2 {
		t.Fatalf("window scopes = %v", scopes)
	}
	if !pf.Limit.Reported || pf.Limit.Reached() {
		t.Fatalf("Limit = %+v, want a reported Gemini window below the limit", pf.Limit)
	}
}

// The derived quota_exhausted preflight: every bucket at 0. A Gemini model
// is refused with exec.ErrLimitReached naming a Gemini window; with no model
// the run starts (applicability undecided).
//
// DHF-TEST: keel/requirement-235 (keel/ac-1135, keel/ac-1168)
func TestReplay_QuotaExhausted(t *testing.T) {
	s := writeStubWith(t, commandsStub(t, "quota_exhausted"), emit(resultSuccess))
	_, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin, Model: "gemini-4-hydrogen-low"})
	if !errors.Is(err, procexec.ErrLimitReached) || !strings.Contains(err.Error(), "Gemini Models") {
		t.Fatalf("err = %v, want exec.ErrLimitReached naming a Gemini window", err)
	}
	if s.starts(t) != 0 {
		t.Fatalf("run started %d times, want 0", s.starts(t))
	}
	res, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin})
	if err != nil || s.starts(t) != 1 || len(res.Preflight.Windows) != 4 {
		t.Fatalf("no-model Run = %v, %v, starts %d; want a started run with 4 windows", res, err, s.starts(t))
	}
}

// The recorded signed-out preflight: Auth failed, and Run refuses with
// exec.ErrAuthFailed before the run starts.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1134)
func TestReplay_AuthFailurePreflight(t *testing.T) {
	s := writeStubWith(t, commandsStub(t, "auth_failure"), emit(resultSuccess))
	_, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin})
	if !errors.Is(err, procexec.ErrAuthFailed) || !strings.Contains(err.Error(), "Please sign in") {
		t.Fatalf("err = %v, want exec.ErrAuthFailed naming the sign-in", err)
	}
	if s.starts(t) != 0 {
		t.Fatalf("run started %d times, want 0", s.starts(t))
	}
}
