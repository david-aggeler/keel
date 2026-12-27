package codex

import (
	"context"
	"errors"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
)

// recordedCase returns the absolute directory of one recorded codex run case
// under testdata/recorded (keel/requirement-238).
func recordedCase(t *testing.T, name string) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "testdata", "recorded", "codex", name))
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

// writeReplayStub writes a stub codex that drains its stdin (the prompt) and
// replays a recorded case verbatim: stdout.jsonl to stdout, stderr.txt to
// stderr, then exits with exitCode, or with the code in exit.txt when
// exitCode is negative.
func writeReplayStub(t *testing.T, caseDir string, exitCode int) string {
	t.Helper()
	if exitCode < 0 {
		text, err := os.ReadFile(filepath.Join(caseDir, "exit.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if exitCode, err = strconv.Atoi(strings.TrimSpace(string(text))); err != nil {
			t.Fatalf("exit.txt: %v", err)
		}
	}
	path := filepath.Join(t.TempDir(), "codex-replay")
	script := preflightstub.CodexPrelude() +
		"cat > /dev/null\n" +
		"cat " + shquote(filepath.Join(caseDir, "stdout.jsonl")) + "\n" +
		"cat " + shquote(filepath.Join(caseDir, "stderr.txt")) + " >&2\n" +
		"exit " + strconv.Itoa(exitCode) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// replay runs codex.Run against a recorded case; exitCode < 0 keeps the
// recorded exit code.
func replay(t *testing.T, name string, exitCode int) (*Result, error) {
	t.Helper()
	bin := writeReplayStub(t, recordedCase(t, name), exitCode)
	return Run(context.Background(), Request{Prompt: "replay " + name, Bin: bin, Dir: t.TempDir(), Timeout: time.Minute})
}

func eventTypes(res *Result) []string {
	var types []string
	for _, e := range res.Events {
		types = append(types, e.Type)
	}
	return types
}

// TestReplay_Success replays the recorded success run of codex 0.179.0.
//
// DHF-TEST: keel/requirement-7, keel/requirement-238
func TestReplay_Success(t *testing.T) {
	res, err := replay(t, "success", -1)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []string{"thread.started", "turn.started", "agent_message", "turn.completed"}
	if got := eventTypes(res); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("event types = %v, want %v", got, want)
	}
	if res.ThreadID != "<id>" || res.LastEvent == nil || res.LastEvent.Type != "turn.completed" || len(res.Denials) != 0 {
		t.Errorf("thread %q last %+v denials %d; want <id>, turn.completed, 0", res.ThreadID, res.LastEvent, len(res.Denials))
	}
}

// TestReplay_DeniedAction replays the recorded denied_action run. Its
// recording is an approval rejection, not a sandbox denial: the recorder's
// fresh home asks for approval, codex exec rejects the escalation, and the
// failed command_execution item carries an empty aggregated_output. Under
// keel/requirement-7 only the sandbox text is a denial, so the run reads as
// success with no Denials while the failed item stays visible in Events. The
// sandbox-denial shape itself is proven by the live smoke (keel/ac-1161).
//
// DHF-TEST: keel/requirement-7, keel/requirement-238
func TestReplay_DeniedAction(t *testing.T) {
	res, err := replay(t, "denied_action", -1)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Denials) != 0 {
		t.Errorf("Denials = %+v; an approval rejection with empty output is not a sandbox denial", res.Denials)
	}
	var failed int
	for _, e := range res.Events {
		if e.Type == "command_execution" && strings.Contains(string(e.Raw), `"status":"failed"`) {
			failed++
		}
	}
	if failed != 1 {
		t.Errorf("failed command_execution events = %d, want 1", failed)
	}
}

// TestReplay_AuthFailure replays the recorded logged-out home: no events,
// "Not logged in" on stderr, exit 1.
//
// DHF-TEST: keel/requirement-7, keel/requirement-238
func TestReplay_AuthFailure(t *testing.T) {
	res, err := replay(t, "auth_failure", -1)
	if err == nil {
		t.Fatal("Run returned nil error for a logged-out codex")
	}
	if !errors.Is(err, procexec.ErrAuthFailed) || !strings.Contains(err.Error(), "Not logged in") {
		t.Errorf("err = %v, want ErrAuthFailed carrying the stderr text", err)
	}
	if res != nil {
		t.Errorf("Result = %+v, want nil for a run with no events", res)
	}
}

// TestReplay_AuthFailureDeadToken replays the recorded stale-token stream
// (thread.started, turn.started, error, turn.failed with the refresh text):
// once with the exit code forced to 0, the first leg of keel/ac-1182, and
// once with the recorded exit 1.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1182), keel/requirement-238
func TestReplay_AuthFailureDeadToken(t *testing.T) {
	const message = "Your access token could not be refreshed. Please log out and sign in again."
	for name, exit := range map[string]int{"exit 0": 0, "recorded exit": -1} {
		t.Run(name, func(t *testing.T) {
			res, err := replay(t, "auth_failure_dead_token", exit)
			if err == nil {
				t.Fatal("Run returned nil error for a turn.failed stream")
			}
			// The "— codex: <message> —" segment comes from the turn.failed
			// event; the recorded stderr also repeats the text, so a bare
			// Contains would pass without the event decode.
			if !errors.Is(err, procexec.ErrAuthFailed) || !strings.Contains(err.Error(), "— codex: "+message+" —") {
				t.Errorf("err = %v, want ErrAuthFailed carrying the turn.failed segment %q", err, "— codex: "+message+" —")
			}
			if res == nil || res.LastEvent == nil || res.LastEvent.Type != "turn.failed" {
				t.Fatalf("LastEvent = %+v, want the turn.failed event", res)
			}
			want := []string{"thread.started", "turn.started", "error", "turn.failed"}
			if got := eventTypes(res); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("event types = %v, want %v", got, want)
			}
		})
	}
	// Leg 2 of keel/ac-1182 over the recorded stdout: drop the error event
	// and replace the auth text in turn.failed; the run still fails, without
	// ErrAuthFailed. The recorded stderr is left out: it repeats the refresh
	// text in background log lines (reading question keel/action_item-68).
	recorded, err := os.ReadFile(filepath.Join(recordedCase(t, "auth_failure_dead_token"), "stdout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	const other = "stream disconnected before completion"
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(recorded)), "\n") {
		if strings.HasPrefix(line, `{"type":"error"`) {
			continue
		}
		lines = append(lines, strings.ReplaceAll(line, message, other))
	}
	if len(lines) != 3 || !strings.Contains(lines[2], `"turn.failed"`) || !strings.Contains(lines[2], other) {
		t.Fatalf("edited recorded stream = %q; want thread.started, turn.started, turn.failed carrying %q", lines, other)
	}
	dir := t.TempDir()
	stub := writeStreamStub(t, filepath.Join(dir, "argv"), filepath.Join(dir, "stdin"), lines, 0)
	_, err = Run(context.Background(), Request{Prompt: "x", Bin: stub, Dir: dir, Timeout: time.Minute})
	if err == nil || errors.Is(err, procexec.ErrAuthFailed) || !strings.Contains(err.Error(), "— codex: "+other+" —") {
		t.Errorf("err = %v, want a failure carrying the turn.failed message that is not ErrAuthFailed", err)
	}
}

// TestReplay_Interrupt replays the recorded SIGTERM with a command in flight:
// the stream stops after the tool_call item and codex exits 1.
//
// DHF-TEST: keel/requirement-7, keel/requirement-238
func TestReplay_Interrupt(t *testing.T) {
	res, err := replay(t, "interrupt", -1)
	if err == nil {
		t.Fatal("Run returned nil error for an interrupted run")
	}
	if errors.Is(err, procexec.ErrAuthFailed) || !strings.Contains(err.Error(), "exited 1") {
		t.Errorf("err = %v, want an exit-1 failure that is not ErrAuthFailed", err)
	}
	if res == nil || len(res.Events) != 5 || res.Process.ExitCode != 1 || len(res.Denials) != 0 {
		t.Fatalf("Result = %+v; want 5 events, exit 1, no denials", res)
	}
}

// TestReplay_ModelNotListed replays the recorded run with an unsupported
// model: the stream ends in turn.failed with codex's model text and codex
// exits 1.
//
// DHF-TEST: keel/requirement-7, keel/requirement-238
func TestReplay_ModelNotListed(t *testing.T) {
	const message = "The 'keel-no-such-model' model is not supported when using Codex with a ChatGPT account."
	res, err := replay(t, "model_not_listed", -1)
	if err == nil || !strings.Contains(err.Error(), "— codex: "+message+" —") {
		t.Fatalf("err = %v, want a failure carrying the turn.failed message", err)
	}
	if errors.Is(err, procexec.ErrAuthFailed) {
		t.Errorf("err = %v; an unsupported model is no login failure", err)
	}
	if res == nil || res.LastEvent == nil || res.LastEvent.Type != "turn.failed" {
		t.Fatalf("LastEvent = %+v, want the turn.failed event", res)
	}
}
