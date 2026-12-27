package agy_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agy"
	logging "github.com/david-aggeler/keel/log"
)

func run(t *testing.T, s stub, logger *logging.Logger) (*agy.Result, error) {
	t.Helper()
	req := agy.Request{Prompt: "p", Mode: agy.ModeAcceptEdits, Timeout: time.Minute, Bin: s.bin}
	if logger != nil {
		req.Logger = logger
	}
	return agy.Run(context.Background(), req)
}

// Exit 0, status SUCCESS and one denied action fail the run, and the Result
// carries the denial (the shape of probe p11).
//
// DHF-TEST: keel/requirement-233 (keel/ac-1122)
func TestRunDeniedActionFailsTheRun(t *testing.T) {
	s := writeStub(t, emit(`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"","num_turns":1,"denied_actions":[{"action":"command","display_name":"Bash"}]}}`))
	res, err := run(t, s, nil)
	if err == nil {
		t.Fatal("Run returned nil error; a denied action fails the run")
	}
	if res == nil || len(res.Denials) != 1 || res.Denials[0].Action != "command" || res.Denials[0].DisplayName != "Bash" {
		t.Fatalf("Result = %+v, want one denial command/Bash", res)
	}
	if want := procexec.DecideCLIOutcome(0, false, 1).Reason; !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want it to carry %q", err, want)
	}
}

// Exit 0 with a terminal status other than SUCCESS, an unknown one included,
// fails the run, and Result.Status is the emitted value.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1123)
func TestRunNonSuccessStatusFailsTheRun(t *testing.T) {
	for _, status := range []string{"ERROR", "INTERRUPTED", "WAITING", "FUTURE_STATUS"} {
		t.Run(status, func(t *testing.T) {
			s := writeStub(t, emit(`{"event":"result","result":{"status":"`+status+`","response":""}}`))
			res, err := run(t, s, nil)
			if err == nil {
				t.Fatalf("status %s: Run returned nil error", status)
			}
			if res == nil || string(res.Status) != status {
				t.Fatalf("status %s: Result.Status = %v", status, res)
			}
		})
	}
}

// A status-only AGY_ERROR line decodes with Retryable false; a full one
// carries all four values; a malformed one leaves CLIError nil and is logged
// once at Warn.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1124)
func TestRunDecodesAgyErrorLine(t *testing.T) {
	t.Run("status only", func(t *testing.T) {
		s := writeStub(t, emitErr(`AGY_ERROR: {"status":"DEADLINE_EXCEEDED"}`)+"\nexit 3")
		res, err := run(t, s, nil)
		if err == nil {
			t.Fatal("Run returned nil error for exit 3")
		}
		if res == nil || res.CLIError == nil || res.CLIError.Status != "DEADLINE_EXCEEDED" || res.CLIError.Retryable {
			t.Fatalf("CLIError = %+v, want status DEADLINE_EXCEEDED, retryable false", cliError(res))
		}
	})
	t.Run("all fields", func(t *testing.T) {
		s := writeStub(t, emitErr(`AGY_ERROR: {"status":"INVALID_ARGUMENT","short_error":"bad request","retryable":true,"reason":"schema"}`)+"\nexit 3")
		res, _ := run(t, s, nil)
		want := agy.CLIError{Status: "INVALID_ARGUMENT", ShortError: "bad request", Retryable: true, Reason: "schema"}
		if res == nil || res.CLIError == nil || *res.CLIError != want {
			t.Fatalf("CLIError = %+v, want %+v", cliError(res), want)
		}
	})
	t.Run("malformed", func(t *testing.T) {
		s := writeStub(t, emitErr(`AGY_ERROR: {not json`)+"\n"+emit(resultSuccess))
		logger, buf := captureLogger(t)
		res, err := run(t, s, logger)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.CLIError != nil {
			t.Fatalf("CLIError = %+v, want nil", res.CLIError)
		}
		var warns int
		for _, rec := range records(buf) {
			if rec["level"] == "WARN" && strings.Contains(rec["msg"].(string), "AGY_ERROR") {
				warns++
			}
		}
		if warns != 1 {
			t.Fatalf("Warn records naming the AGY_ERROR line = %d, want 1:\n%s", warns, buf)
		}
	})
}

func cliError(res *agy.Result) any {
	if res == nil {
		return "<nil Result>"
	}
	return res.CLIError
}

// A caller deny-rule hit is one Warn progress record and not a denial.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1125)
func TestRunDenyRuleHitIsWarnNotDenial(t *testing.T) {
	s := writeStub(t, emit(`{"event":"step_update","step_update":{"conversation_id":"c","step_index":4,"state":"ERROR","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","error":{"type":"permission","message":"permission check failed: denied by rule Bash(rm *)"}}}}`)+"\n"+
		emit(`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"done"}}`))
	logger, buf := captureLogger(t)
	res, err := run(t, s, logger)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Denials) != 0 {
		t.Fatalf("Denials = %+v, want none", res.Denials)
	}
	var progress []map[string]any
	for _, rec := range records(buf) {
		if rec["msg"] == "agy progress" {
			progress = append(progress, rec)
		}
	}
	if len(progress) != 1 || progress[0]["level"] != "WARN" || progress[0]["step_index"] != float64(4) || progress[0]["tool_name"] != "run_command" {
		t.Fatalf("agy progress records = %#v, want one Warn naming step 4 run_command", progress)
	}
}

// Every DONE or ERROR step_update gives one progress record with the text
// aggregated per step_index; an ACTIVE step gives none.
//
// DHF-TEST: keel/requirement-233
func TestRunProgressAggregatesStepText(t *testing.T) {
	s := writeStub(t, emit(`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"Hel"}}`)+"\n"+
		emit(`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"lo"}}`)+"\n"+
		emit(resultSuccess))
	logger, buf := captureLogger(t)
	if _, err := run(t, s, logger); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var progress []map[string]any
	for _, rec := range records(buf) {
		if rec["msg"] == "agy progress" {
			progress = append(progress, rec)
		}
	}
	if len(progress) != 1 || progress[0]["level"] != "INFO" || progress[0]["text"] != "Hello" || progress[0]["step_type"] != "agent_response" {
		t.Fatalf("agy progress records = %#v, want one Info with text Hello", progress)
	}
}

// A result without SUCCESS whose error is the agy authentication failure
// matches exec.ErrAuthFailed, names it, and is logged once at Error after
// the process END record.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1138)
func TestRunInRunAuthFailure(t *testing.T) {
	s := writeStub(t, emit(`{"event":"result","result":{"conversation_id":"","status":"ERROR","response":"","error":"authentication failed or timed out","finished_reason":"error"}}`)+"\nexit 1")
	logger, buf := captureLogger(t)
	_, err := run(t, s, logger)
	if !errors.Is(err, procexec.ErrAuthFailed) {
		t.Fatalf("err = %v, want exec.ErrAuthFailed", err)
	}
	if !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("err = %q, want it to name the auth failure", err)
	}
	checkAuthErrorAfterEnd(t, buf)
}

func checkAuthErrorAfterEnd(t *testing.T, buf *bytes.Buffer) {
	t.Helper()
	recs := records(buf)
	end, authErr, authCount := -1, -1, 0
	for i, rec := range recs {
		if rec["event_type"] == "process_end" {
			if _, run := rec["catalog_size"]; run {
				end = i
			}
		}
		if rec["level"] == "ERROR" && strings.Contains(rec["msg"].(string), "authentication failed") {
			authErr, authCount = i, authCount+1
		}
	}
	if authCount != 1 || end < 0 || authErr < end {
		t.Fatalf("auth Error record at %d (count %d), run END at %d; want one after END", authErr, authCount, end)
	}
}

// A run with no result event leaves the verdict to the exit code.
//
// DHF-TEST: keel/requirement-233
func TestRunMissingResultLeavesVerdictToExitCode(t *testing.T) {
	ok := writeStub(t, emit(`{"event":"init","conversation_id":"c1"}`))
	res, err := run(t, ok, nil)
	if err != nil || res == nil || res.Final != nil || res.ConversationID != "c1" {
		t.Fatalf("exit 0 without result: res %+v err %v; want success, no Final, conversation c1", res, err)
	}
	bad := writeStub(t, emit(`{"event":"init","conversation_id":"c1"}`)+"\nexit 2")
	if _, err := run(t, bad, nil); err == nil || !strings.Contains(err.Error(), "exited 2") {
		t.Fatalf("exit 2 without result: err %v, want exited 2", err)
	}
}

// A successful run surfaces the result fields.
//
// DHF-TEST: keel/requirement-233
func TestRunSurfacesResultFields(t *testing.T) {
	s := writeStub(t, emit(`{"event":"init","conversation_id":"conv-9","init":{"model":"m"}}`)+"\n"+
		emit(`{"event":"result","result":{"conversation_id":"conv-9","status":"SUCCESS","response":"hi","duration_seconds":2.5,"num_turns":3,"usage":{"input_tokens":1,"output_tokens":2,"thinking_tokens":3,"cache_read_tokens":4,"total_tokens":5},"structured_output":{"a":1}}}`))
	var seen []string
	res, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin, OnEvent: func(e agy.Event) { seen = append(seen, e.Type) }})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "hi" || res.Status != agy.StatusSuccess || res.NumTurns != 3 || res.Duration != 2500*time.Millisecond || res.ConversationID != "conv-9" {
		t.Fatalf("Result = %+v", res)
	}
	if res.Usage != (agy.Usage{InputTokens: 1, OutputTokens: 2, ThinkingTokens: 3, CacheReadTokens: 4, TotalTokens: 5}) {
		t.Fatalf("Usage = %+v", res.Usage)
	}
	if string(res.StructuredOutput) != `{"a":1}` || res.Final == nil || res.Final.Type != "result" || len(res.Events) != 2 {
		t.Fatalf("StructuredOutput %s Final %v Events %d", res.StructuredOutput, res.Final, len(res.Events))
	}
	if strings.Join(seen, ",") != "init,result" {
		t.Fatalf("OnEvent saw %q", seen)
	}
}
