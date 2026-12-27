package codex

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
)

// deniedStream is the all-denied shape of keel/exploration-4 Round 5: two
// command_execution items the sandbox denied, one failed command that was not
// denied, and a turn.completed terminal event, all at exit 0.
var deniedStream = []string{
	`{"type":"thread.started","thread_id":"t"}`,
	`{"type":"turn.started"}`,
	`{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"touch a","aggregated_output":"Command denied by sandbox","exit_code":1,"status":"failed"}}`,
	`{"type":"item.completed","item":{"id":"item_2","type":"command_execution","command":"false","aggregated_output":"exit status 1","exit_code":1,"status":"failed"}}`,
	`{"type":"item.completed","item":{"id":"item_3","type":"command_execution","command":"touch b","aggregated_output":"Command denied by sandbox","exit_code":1,"status":"failed"}}`,
	`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`,
}

// TestRun_SandboxDeniedCommandsFailTheRun proves a run whose commands were
// denied by the sandbox fails even though codex exited 0 and ended with
// turn.completed, that the error carries the shared Reason for two denials,
// and that Result.Denials holds exactly the two denied items.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1152)
func TestRun_SandboxDeniedCommandsFailTheRun(t *testing.T) {
	dir := t.TempDir()
	stub := writeStreamStub(t, filepath.Join(dir, "argv"), filepath.Join(dir, "stdin"), deniedStream, 0)

	res, err := Run(context.Background(), Request{Prompt: "x", Dir: dir, Bin: stub, Timeout: time.Minute})
	if err == nil {
		t.Fatal("Run returned nil error; two sandbox denials must fail the run")
	}
	want := procexec.DecideCLIOutcome(0, false, 2).Reason
	if !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want it to carry %q", err, want)
	}
	if res == nil {
		t.Fatal("Result is nil; want it alongside the error")
	}
	if len(res.Denials) != 2 {
		t.Fatalf("Denials = %+v, want exactly 2", res.Denials)
	}
	for i, cmd := range []string{"touch a", "touch b"} {
		d := res.Denials[i]
		if d.Command != cmd || !strings.Contains(d.Output, "Command denied by sandbox") {
			t.Errorf("Denials[%d] = command %q output %q, want %q and the sandbox text", i, d.Command, d.Output, cmd)
		}
		if !strings.Contains(string(d.Raw), `"`+cmd+`"`) {
			t.Errorf("Denials[%d].Raw = %s, want the verbatim item line", i, d.Raw)
		}
	}
}

// TestRun_FailedCommandWithoutSandboxTextIsNotADenial proves a failed command
// that was not denied leaves Denials empty and the run successful.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1152)
func TestRun_FailedCommandWithoutSandboxTextIsNotADenial(t *testing.T) {
	dir := t.TempDir()
	stub := writeStreamStub(t, filepath.Join(dir, "argv"), filepath.Join(dir, "stdin"), []string{
		deniedStream[0], deniedStream[1], deniedStream[3], deniedStream[5],
	}, 0)
	res, err := Run(context.Background(), Request{Prompt: "x", Dir: dir, Bin: stub, Timeout: time.Minute})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Denials) != 0 {
		t.Errorf("Denials = %+v, want none", res.Denials)
	}
}

// staleTokenMessage is the turn.failed message of codex 0.179's dead-token stream.
const staleTokenMessage = "Your access token could not be refreshed. Please log out and sign in again."

// TestRun_TurnFailedFailsTheRunAtExitZero proves turn.failed is a terminal
// failure even at exit 0: an auth message matches exec.ErrAuthFailed and is
// carried on the error, and a turn.failed naming no auth failure fails the
// run without ErrAuthFailed.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1182)
func TestRun_TurnFailedFailsTheRunAtExitZero(t *testing.T) {
	cases := map[string]struct {
		lines []string
		auth  bool
		text  string
	}{
		"auth message": {lines: []string{
			`{"type":"thread.started","thread_id":"t"}`, `{"type":"turn.started"}`,
			`{"type":"error","message":"` + staleTokenMessage + `"}`,
			`{"type":"turn.failed","error":{"message":"` + staleTokenMessage + `"}}`,
		}, auth: true, text: staleTokenMessage},
		"other message": {lines: []string{
			`{"type":"thread.started","thread_id":"t"}`, `{"type":"turn.started"}`,
			`{"type":"turn.failed","error":{"message":"stream disconnected before completion"}}`,
		}, auth: false, text: "stream disconnected before completion"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			stub := writeStreamStub(t, filepath.Join(dir, "argv"), filepath.Join(dir, "stdin"), tc.lines, 0)
			res, err := Run(context.Background(), Request{Prompt: "x", Dir: dir, Bin: stub, Timeout: time.Minute})
			if err == nil {
				t.Fatal("Run returned nil error; turn.failed must fail the run at exit 0")
			}
			if got := errors.Is(err, procexec.ErrAuthFailed); got != tc.auth {
				t.Errorf("errors.Is(err, ErrAuthFailed) = %v, want %v: %v", got, tc.auth, err)
			}
			if !strings.Contains(err.Error(), tc.text) {
				t.Errorf("err = %q, want the turn.failed message %q", err, tc.text)
			}
			if res == nil || res.LastEvent == nil || res.LastEvent.Type != "turn.failed" {
				t.Fatalf("LastEvent = %+v, want the turn.failed event", res)
			}
		})
	}
}
