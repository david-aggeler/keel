package claude

import (
	"context"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// recordedCase returns the absolute directory of one recorded claude case
// under testdata/recorded (keel/requirement-238).
func recordedCase(t *testing.T, name string) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "testdata", "recorded", "claude", name))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"stdout.jsonl", "stderr.txt", "exit.txt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("recorded case %s: %v", name, err)
		}
	}
	return dir
}

// writeReplayStub writes a stub claude that replays a recorded case verbatim:
// stdout.jsonl to stdout, stderr.txt to stderr, and the exit code in exit.txt.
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
	path := filepath.Join(t.TempDir(), "claude-replay")
	script := preflightstub.ClaudePrelude() +
		"cat " + shellQuote(filepath.Join(caseDir, "stdout.jsonl")) + "\n" +
		"cat " + shellQuote(filepath.Join(caseDir, "stderr.txt")) + " >&2\n" +
		"exit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func replay(t *testing.T, name string) (*Result, error) {
	t.Helper()
	bin := writeReplayStub(t, recordedCase(t, name))
	return Run(context.Background(), Request{Prompt: "replay " + name, Bin: bin, PermissionMode: PermissionModeDontAsk, MaxTurns: 3, Timeout: time.Minute})
}

// TestReplay_Success replays the recorded success run of claude 2.1.352. The
// expected values are read off the recording's terminal event by hand.
//
// DHF-TEST: keel/requirement-135
func TestReplay_Success(t *testing.T) {
	res, err := replay(t, "success")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "OK" || res.IsError || res.Turns != 1 || len(res.Denials) != 0 {
		t.Fatalf("Result = text %q is_error %v turns %d denials %d; want OK false 1 0", res.Text, res.IsError, res.Turns, len(res.Denials))
	}
	if res.ReportedDuration != 1066*time.Millisecond {
		t.Errorf("ReportedDuration = %s, want 1.066s", res.ReportedDuration)
	}
	if res.Usage.InputTokens != 2 || res.Usage.OutputTokens != 4 {
		t.Errorf("Usage = %+v, want input 2 output 4", res.Usage)
	}
	if res.Final == nil || len(res.Events) != 6 {
		t.Errorf("Events = %d, Final nil = %v; want 6 events and a terminal event", len(res.Events), res.Final == nil)
	}
	if res.Process.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", res.Process.ExitCode)
	}
}

// TestReplay_DeniedAction replays the recorded dontAsk write: claude exits 0
// with is_error false and one permission denial, and the denial fails the run.
//
// DHF-TEST: keel/requirement-135, keel/requirement-134
func TestReplay_DeniedAction(t *testing.T) {
	res, err := replay(t, "denied_action")
	if err == nil {
		t.Fatal("Run returned nil error; a denied action fails the run")
	}
	if !strings.HasPrefix(err.Error(), "keel/exec/claude:") || !strings.Contains(err.Error(), "1 denied action(s)") {
		t.Errorf("err = %v, want a keel/exec/claude: error naming 1 denied action", err)
	}
	if res == nil {
		t.Fatal("Result is nil; want it alongside the error")
	}
	if res.IsError || res.Turns != 2 {
		t.Errorf("is_error %v turns %d; want false 2", res.IsError, res.Turns)
	}
	if len(res.Denials) != 1 || res.Denials[0].ToolName != "Bash" {
		t.Fatalf("Denials = %+v, want one Bash denial", res.Denials)
	}
	if !strings.Contains(string(res.Denials[0].ToolInput), `"command"`) {
		t.Errorf("ToolInput = %s, want the verbatim tool input", res.Denials[0].ToolInput)
	}
}

// TestReplay_Interrupt replays the recorded interrupted tool run: claude exits
// 0 but its terminal event reports is_error, which fails the run.
//
// DHF-TEST: keel/requirement-135, keel/requirement-134
func TestReplay_Interrupt(t *testing.T) {
	res, err := replay(t, "interrupt")
	if err == nil {
		t.Fatal("Run returned nil error; a failing terminal event fails the run")
	}
	if !strings.HasPrefix(err.Error(), "keel/exec/claude:") || !strings.Contains(err.Error(), "terminal event reported failure") {
		t.Errorf("err = %v, want a keel/exec/claude: terminal-event failure", err)
	}
	if res == nil {
		t.Fatal("Result is nil; want it alongside the error")
	}
	if !res.IsError || res.Turns != 3 || len(res.Denials) != 0 {
		t.Errorf("is_error %v turns %d denials %d; want true 3 0", res.IsError, res.Turns, len(res.Denials))
	}
}

// TestReplay_ModelNotListed replays the recorded run with an unknown model
// (the Preflight is not consulted: Model is empty here). claude exits 1 and
// its terminal event reports is_error with the model text, which fails the
// run.
//
// DHF-TEST: keel/requirement-135, keel/requirement-238
func TestReplay_ModelNotListed(t *testing.T) {
	res, err := replay(t, "model_not_listed")
	if err == nil || !strings.HasPrefix(err.Error(), "keel/exec/claude:") {
		t.Fatalf("err = %v, want a keel/exec/claude: failure", err)
	}
	if res == nil {
		t.Fatal("Result is nil; want it alongside the error")
	}
	if !res.IsError || res.Process.ExitCode != 1 || !strings.Contains(res.Text, "issue with the selected model (keel-no-such-model)") {
		t.Errorf("is_error %v exit %d text %q; want true 1 and the model text", res.IsError, res.Process.ExitCode, res.Text)
	}
}

// TestReplay_QuotaExhausted replays the derived quota_exhausted run: exit 0,
// a successful terminal event, and a rate_limit_event whose status is
// rejected. The run itself succeeds; the reached limit is reported on the
// Result.
//
// DHF-TEST: keel/requirement-135, keel/requirement-238
func TestReplay_QuotaExhausted(t *testing.T) {
	res, err := replay(t, "quota_exhausted")
	if err != nil {
		t.Fatalf("Run: %v; a run that ended successfully is no failure", err)
	}
	if res.Text != "OK" || res.IsError || res.Process.ExitCode != 0 {
		t.Errorf("text %q is_error %v exit %d; want OK false 0", res.Text, res.IsError, res.Process.ExitCode)
	}
	// Read off the recording: status rejected, seven_day window at
	// utilization 1, resetsAt 1798416000.
	if !res.Limit.Reported || !res.Limit.Reached() || !res.Limit.ResetsAt.Equal(time.Unix(1798416000, 0)) {
		t.Errorf("Limit = %+v, want a reported, reached limit resetting at 1798416000", res.Limit)
	}
}
