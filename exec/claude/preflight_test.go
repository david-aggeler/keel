package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/preflight"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact/redacttest"
)

// pfStub is a stub claude whose prelude answers the Preflight and whose run
// body records each run start.
type pfStub struct {
	bin, invocations, received, runs string
}

const runOK = `printf '%s\n' '{"type":"result","is_error":false,"result":"ok","num_turns":1}'
`

func newPFStub(t *testing.T, st preflightstub.Stub, runBody string) pfStub {
	t.Helper()
	dir := t.TempDir()
	s := pfStub{bin: filepath.Join(dir, "claude"), invocations: filepath.Join(dir, "invocations"), received: filepath.Join(dir, "received"), runs: filepath.Join(dir, "runs")}
	st.Invocations, st.Received = s.invocations, s.received
	script := st.Prelude() + "echo run >> " + preflightstub.Quote(s.runs) + "\n" + runBody
	if err := os.WriteFile(s.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

func fileLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (s pfStub) runStarts(t *testing.T) int { return len(fileLines(t, s.runs)) }

func (s pfStub) versionStarts(t *testing.T) int {
	n := 0
	for _, line := range fileLines(t, s.invocations) {
		if line == "--version" {
			n++
		}
	}
	return n
}

// claudeStub returns the default claude prelude with the two answers
// replaced; an empty answer keeps the default.
func claudeStub(init, usage string) preflightstub.Stub {
	st := preflightstub.Claude()
	if init == "" {
		init = preflightstub.ClaudeInit
	}
	if usage == "" {
		usage = preflightstub.ClaudeUsage
	}
	st.Steps = []string{preflightstub.Read, preflightstub.Write(init), preflightstub.Read, preflightstub.Write(usage)}
	return st
}

func usageAnswer(body string) string {
	return `{"type":"control_response","response":{"subtype":"success","request_id":"r1","response":` + body + `}}`
}

func initAnswer(body string) string {
	return `{"type":"control_response","response":{"subtype":"success","request_id":"r0","response":` + body + `}}`
}

func run(t *testing.T, s pfStub, req Request) (*Result, error) {
	t.Helper()
	req.Bin = s.bin
	req.Prompt = "x"
	req.MaxTurns = 3
	req.Timeout = time.Minute
	req.PermissionMode = PermissionModeDontAsk
	return Run(context.Background(), req)
}

type captureLogger struct {
	buf    *bytes.Buffer
	logger *logging.Logger
}

func newCapture(t *testing.T) captureLogger {
	t.Helper()
	var buf bytes.Buffer
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &buf, ConsoleLevel: slog.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return captureLogger{&buf, l}
}

func (c captureLogger) records(t *testing.T) []map[string]any {
	return parseJSONLogRecords(t, c.buf.String())
}

// recordedRPCSteps turns the recorded control-protocol exchange into stub
// steps: each control_request is a read, each control_response a write.
func recordedRPCSteps(t *testing.T) []string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "testdata", "recorded", "claude", "preflight", "rpc.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// A missing recording fails the test; it never falls back to a stub.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("recorded fixture: %v", err)
	}
	var steps []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var msg struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatal(err)
		}
		if msg.Type == "control_request" {
			steps = append(steps, preflightstub.Read)
		} else {
			steps = append(steps, preflightstub.Write(line))
		}
	}
	return steps
}

const (
	usageUnavailable = `{"rate_limits_available":false,"rate_limits":null}`
	fullAccount      = `{"rate_limits_available":true,"rate_limits":{"five_hour":null,"seven_day":{"utilization":40},"extra_usage":{"is_enabled":false},"limits":[{"kind":"weekly","percent":100,"resets_at":"2026-12-28T00:00:00+00:00","scope":null}]}}`
)

// TestVerifiedVersionMatchesStub pins the version the default stub prints.
func TestVerifiedVersionMatchesStub(t *testing.T) {
	if preflightstub.ClaudeVersion != VerifiedVersion {
		t.Fatalf("preflightstub.ClaudeVersion = %q, VerifiedVersion = %q", preflightstub.ClaudeVersion, VerifiedVersion)
	}
}

// TestPreflight_RecordedExchangeSendsNoUserMessage replays the recorded
// claude 2.1.352 exchange: the stub receives only control_request lines and
// one --version.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1133)
func TestPreflight_RecordedExchangeSendsNoUserMessage(t *testing.T) {
	st := preflightstub.Claude()
	st.Steps = recordedRPCSteps(t)
	s := newPFStub(t, st, runOK)
	res, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Model: "haiku", Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	received := fileLines(t, s.received)
	if len(received) != 2 {
		t.Fatalf("received = %q; want two control requests", received)
	}
	for _, line := range received {
		if !strings.Contains(line, `"type":"control_request"`) || strings.Contains(line, `"type":"user"`) {
			t.Errorf("received %q; want only control_request lines", line)
		}
	}
	if s.versionStarts(t) != 1 || s.runStarts(t) != 0 {
		t.Errorf("--version starts %d, run starts %d; want 1, 0", s.versionStarts(t), s.runStarts(t))
	}
	for _, inv := range fileLines(t, s.invocations) {
		if strings.HasPrefix(inv, "--version") && inv != "--version" {
			t.Errorf("--version invocation %q carries more argv", inv)
		}
	}
	if res.Auth != procexec.AuthStateOK || res.CatalogSize != 5 || !res.ModelListed || res.CLIVersion != VerifiedVersion {
		t.Errorf("result = %+v; want ok, 5 models, haiku listed, %s", res, VerifiedVersion)
	}
	// Recorded: two limits[] entries (36 and 39 percent) and seven_day 36.
	if len(res.Windows) != 3 || res.Windows[0].UsedFraction != 0.36 || res.Windows[1].UsedFraction != 0.39 || res.Windows[2].Name != "seven_day" {
		t.Errorf("Windows = %+v; want 0.36, 0.39 (scoped) and seven_day", res.Windows)
	}
}

// TestRun_FailedLoginRefusedBeforeSpawn: a firstParty login whose
// get_usage reports rate_limits_available false.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1134)
func TestRun_FailedLoginRefusedBeforeSpawn(t *testing.T) {
	s := newPFStub(t, claudeStub("", usageAnswer(usageUnavailable)), runOK)
	res, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second})
	if err != nil || res.Auth != procexec.AuthStateFailed {
		t.Fatalf("Preflight = %+v, %v; want Auth failed and no error", res, err)
	}
	got, err := run(t, s, Request{})
	if !errors.Is(err, procexec.ErrAuthFailed) || got != nil {
		t.Fatalf("Run = %v, %v; want nil Result and ErrAuthFailed", got, err)
	}
	if s.runStarts(t) != 0 {
		t.Errorf("run starts = %d, want 0", s.runStarts(t))
	}
}

// TestRun_ExhaustedWindowRefusedBeforeSpawn: an account-wide limits[]
// entry at 100 percent with extra usage disabled.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1135)
func TestRun_ExhaustedWindowRefusedBeforeSpawn(t *testing.T) {
	s := newPFStub(t, claudeStub("", usageAnswer(fullAccount)), runOK)
	res, err := run(t, s, Request{Model: "haiku"})
	if !errors.Is(err, procexec.ErrLimitReached) || !strings.Contains(err.Error(), `"weekly"`) || res != nil {
		t.Fatalf("Run = %v, %v; want nil Result and ErrLimitReached naming weekly", res, err)
	}
	if s.runStarts(t) != 0 {
		t.Errorf("run starts = %d, want 0", s.runStarts(t))
	}
}

// TestRun_UnlistedModelRefusedBeforeSpawn: the claude match rule (value or
// resolvedModel) is verified for 2.1.352.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1136)
func TestRun_UnlistedModelRefusedBeforeSpawn(t *testing.T) {
	init := initAnswer(`{"models":[{"value":"legacy-a","resolvedModel":"claude-legacy-a"},{"value":"legacy-b","resolvedModel":"claude-legacy-b"}],"account":{"apiProvider":"firstParty"}}`)
	s := newPFStub(t, claudeStub(init, ""), runOK)
	res, err := run(t, s, Request{Model: "opus"})
	if !errors.Is(err, procexec.ErrModelNotListed) || res != nil {
		t.Fatalf("Run = %v, %v; want nil Result and ErrModelNotListed", res, err)
	}
	for _, want := range []string{"opus", "legacy-a", "legacy-b"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v; want it to name %s", err, want)
		}
	}
	if s.runStarts(t) != 0 {
		t.Errorf("run starts = %d, want 0", s.runStarts(t))
	}
	// resolvedModel matches too.
	listed := newPFStub(t, claudeStub(init, ""), runOK)
	if _, err := run(t, listed, Request{Model: "claude-legacy-b"}); err != nil || listed.runStarts(t) != 1 {
		t.Fatalf("resolvedModel match: err = %v, run starts %d; want nil and 1", err, listed.runStarts(t))
	}
}

// TestRun_CarriesPreflightSnapshotAndStartAttrs: a nine-model catalog.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1137)
func TestRun_CarriesPreflightSnapshotAndStartAttrs(t *testing.T) {
	var models []string
	for i := 1; i <= 9; i++ {
		models = append(models, fmt.Sprintf(`{"value":"m%d","resolvedModel":"claude-m%d","displayName":"M%d"}`, i, i, i))
	}
	init := initAnswer(`{"models":[` + strings.Join(models, ",") + `],"account":{"apiProvider":"firstParty"}}`)
	s := newPFStub(t, claudeStub(init, ""), runOK)
	c := newCapture(t)
	res, err := run(t, s, Request{Model: "m7", Logger: c.logger})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Preflight.CatalogSize != 9 || res.Preflight.Model != "m7" {
		t.Errorf("Preflight = %+v; want 9 models and m7", res.Preflight)
	}
	start := findLogRecord(t, runRecords(t, c.records(t)), "event_type", "process_start")
	if fmt.Sprint(start["catalog_size"]) != "9" || start["model"] != "m7" {
		t.Errorf("START catalog_size %v model %v; want 9, m7", start["catalog_size"], start["model"])
	}
}

// TestRun_InRunLoginFailureIsErrAuthFailed replays the recorded logged-out
// run. The recording's assistant error field is anonymized to <string>;
// this derived copy sets it to the authentication_failed value of claude
// 2.1.352.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1138)
func TestRun_InRunLoginFailureIsErrAuthFailed(t *testing.T) {
	recorded, err := os.ReadFile(filepath.Join(recordedCase(t, "auth_failure"), "stdout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(recorded)), "\n") {
		if strings.HasPrefix(line, `{"type":"assistant"`) {
			line = strings.Replace(line, `"error":"<string>"`, `"error":"authentication_failed"`, 1)
		}
		lines = append(lines, line)
	}
	derived := filepath.Join(t.TempDir(), "stdout.jsonl")
	if !strings.Contains(strings.Join(lines, "\n"), `"error":"authentication_failed"`) {
		t.Fatal("derived recording carries no authentication_failed error")
	}
	if err := os.WriteFile(derived, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newPFStub(t, preflightstub.Claude(), "cat "+shellQuote(derived)+"\nexit 1\n")
	c := newCapture(t)
	_, err = run(t, s, Request{Logger: c.logger})
	if !errors.Is(err, procexec.ErrAuthFailed) || !strings.Contains(err.Error(), "authentication_failed") {
		t.Fatalf("err = %v; want ErrAuthFailed naming authentication_failed", err)
	}
	records := c.records(t)
	runID := runRecords(t, records)[0]["process_id"]
	endIndex, errorIndex, count := -1, -1, 0
	for i, r := range records {
		if r["event_type"] == "process_end" && r["process_id"] == runID {
			endIndex = i
		}
		if r["level"] == "ERROR" && r["msg"] == "claude authentication failed" {
			errorIndex = i
			count++
		}
	}
	if count != 1 || endIndex < 0 || errorIndex < endIndex {
		t.Errorf("auth Error records %d at %d, run END at %d; want one after END", count, errorIndex, endIndex)
	}
	// Control: the same stream without the error field is not ErrAuthFailed.
	plain := newPFStub(t, preflightstub.Claude(), "cat "+shellQuote(filepath.Join(recordedCase(t, "auth_failure"), "stdout.jsonl"))+"\nexit 1\n")
	if _, err := run(t, plain, Request{}); err == nil || errors.Is(err, procexec.ErrAuthFailed) {
		t.Errorf("anonymized recording: err = %v; want a failure that is not ErrAuthFailed", err)
	}
}

// TestPreflight_NeverExposesEmail plants a canary address in initialize.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1139)
func TestPreflight_NeverExposesEmail(t *testing.T) {
	const canary = "canary.user@example.invalid"
	init := initAnswer(`{"models":[{"value":"haiku","resolvedModel":"claude-haiku-5-5"}],"account":{"email":"` + canary + `","apiProvider":"firstParty"}}`)
	s := newPFStub(t, claudeStub(init, ""), runOK)
	dir := t.TempDir()
	console, err := os.Create(filepath.Join(dir, "console.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	logger, err := logging.New(logging.Config{Service: "keel-preflight-test", Console: logging.ConsoleJSON, ConsoleWriter: console, ConsoleLevel: slog.LevelDebug, FileLevel: slog.LevelDebug, TextDir: dir, JSONLDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	res, preflightErr := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second, Logger: logger})
	_ = logger.Close()
	_ = console.Close()
	if preflightErr != nil {
		t.Fatalf("Preflight: %v", preflightErr)
	}
	for _, field := range []string{res.AuthDetail, res.Model, res.CLIVersion} {
		if strings.Contains(field, canary) {
			t.Errorf("PreflightResult field %q carries the canary", field)
		}
	}
	for _, w := range res.Windows {
		if strings.Contains(w.Name+w.Scope, canary) {
			t.Errorf("window %+v carries the canary", w)
		}
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil || len(paths) < 3 {
		t.Fatalf("sink files = %v, %v; want console, text and JSONL", paths, err)
	}
	hits, err := redacttest.Sweep(paths, []string{canary})
	if err != nil || len(hits) != 0 {
		t.Fatalf("sweep hits = %+v, %v; want none", hits, err)
	}
}

func shortenPreflightTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	t.Cleanup(preflight.ShortenRunTimeout(d))
}

func nonVerdictCases() []struct {
	name   string
	reason procexec.PreflightFailureReason
	steps  []string
} {
	return []struct {
		name   string
		reason procexec.PreflightFailureReason
		steps  []string
	}{
		{"timeout", procexec.PreflightFailureReasonTimeout, []string{preflightstub.Sleep("5")}},
		{"exit", procexec.PreflightFailureReasonExit, []string{preflightstub.Read, "echo 'boom' >&2", preflightstub.Exit(2)}},
		{"decode", procexec.PreflightFailureReasonDecode, []string{preflightstub.Read, preflightstub.Write("not json")}},
		{"unknown_shape", procexec.PreflightFailureReasonUnknownShape, []string{preflightstub.Read, preflightstub.Write(preflightstub.ClaudeInit), preflightstub.Read, preflightstub.Write(usageAnswer(`{"usage":{}}`))}},
	}
}

// TestRun_NonVerdictRefusesWithClosedReason runs the four non-verdicts of
// keel/ac-1163 through Run and the direct calls.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1163)
func TestRun_NonVerdictRefusesWithClosedReason(t *testing.T) {
	shortenPreflightTimeout(t, 500*time.Millisecond)
	for _, tc := range nonVerdictCases() {
		t.Run(tc.name, func(t *testing.T) {
			st := preflightstub.Claude()
			st.Steps = tc.steps
			s := newPFStub(t, st, runOK)
			res, err := run(t, s, Request{})
			var pe *procexec.PreflightError
			if !errors.Is(err, procexec.ErrPreflightFailed) || !errors.As(err, &pe) || res != nil {
				t.Fatalf("Run = %v, %v; want nil Result and a *PreflightError", res, err)
			}
			if pe.Reason != tc.reason || pe.CLIVersion != VerifiedVersion || pe.Duration <= 0 {
				t.Errorf("PreflightError = %+v; want reason %s, version %s, non-zero duration", pe, tc.reason, VerifiedVersion)
			}
			if s.runStarts(t) != 0 {
				t.Errorf("run starts = %d, want 0", s.runStarts(t))
			}
		})
	}
	t.Run("direct timeout 0", func(t *testing.T) {
		s := newPFStub(t, preflightstub.Claude(), runOK)
		if _, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin}); err == nil || len(fileLines(t, s.invocations)) != 0 {
			t.Fatalf("err = %v; want a Timeout error and no process", err)
		}
	})
	t.Run("direct unknown_shape", func(t *testing.T) {
		st := preflightstub.Claude()
		st.Steps = nonVerdictCases()[3].steps
		s := newPFStub(t, st, runOK)
		_, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second})
		var pe *procexec.PreflightError
		if !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonUnknownShape || pe.CLIVersion != VerifiedVersion || pe.Duration <= 0 {
			t.Fatalf("err = %v; want the unknown_shape PreflightError with version %s and a non-zero duration", err, VerifiedVersion)
		}
		if s.runStarts(t) != 0 {
			t.Errorf("run starts = %d, want 0", s.runStarts(t))
		}
	})
	t.Run("direct timeout 200ms", func(t *testing.T) {
		st := preflightstub.Claude()
		st.Steps = []string{preflightstub.Sleep("5")}
		s := newPFStub(t, st, runOK)
		_, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 200 * time.Millisecond})
		var pe *procexec.PreflightError
		if !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonTimeout {
			t.Fatalf("err = %v; want a timeout PreflightError", err)
		}
	})
}

// TestRun_OptOutStartsOnNonVerdictButNeverOnKnownRefusal covers both
// halves of keel/ac-1164 for claude.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1164)
func TestRun_OptOutStartsOnNonVerdictButNeverOnKnownRefusal(t *testing.T) {
	shortenPreflightTimeout(t, 500*time.Millisecond)
	for _, tc := range nonVerdictCases() {
		t.Run(tc.name, func(t *testing.T) {
			st := preflightstub.Claude()
			st.Steps = tc.steps
			s := newPFStub(t, st, runOK)
			c := newCapture(t)
			res, err := run(t, s, Request{AllowInconclusivePreflight: true, Logger: c.logger})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			n := 0
			for _, r := range c.records(t) {
				if r["level"] == "WARN" && r["reason"] == string(tc.reason) {
					n++
				}
			}
			if s.runStarts(t) != 1 || n != 1 || res.Preflight.Auth != procexec.AuthStateUnknown || res.Preflight.CLIVersion != VerifiedVersion {
				t.Errorf("run starts %d, Warn records %d, Preflight %+v; want 1, 1, the partial snapshot", s.runStarts(t), n, res.Preflight)
			}
		})
	}
	for name, tc := range map[string]struct {
		init, usage, model string
		want               error
	}{
		"refused login":  {"", usageAnswer(usageUnavailable), "", procexec.ErrAuthFailed},
		"window at 100":  {"", usageAnswer(fullAccount), "haiku", procexec.ErrLimitReached},
		"unlisted model": {"", "", "fable", procexec.ErrModelNotListed},
	} {
		t.Run(name, func(t *testing.T) {
			s := newPFStub(t, claudeStub(tc.init, tc.usage), runOK)
			if _, err := run(t, s, Request{AllowInconclusivePreflight: true, Model: tc.model}); !errors.Is(err, tc.want) || s.runStarts(t) != 0 {
				t.Fatalf("err = %v, run starts %d; want %v and 0", err, s.runStarts(t), tc.want)
			}
		})
	}
}

// TestRun_DecodedCatalogRefusesDespiteUsageNonVerdict: the third Given of
// keel/ac-1164. initialize answers a two-model catalog without fable;
// get_usage then gives no verdict (an undecodable answer, or none before the
// timeout). The decoded catalog is a known refusal input: Run refuses with
// ErrModelNotListed under the opt-out, and a direct Preflight reports the
// catalog size and ModelListed false.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1164)
func TestRun_DecodedCatalogRefusesDespiteUsageNonVerdict(t *testing.T) {
	shortenPreflightTimeout(t, 500*time.Millisecond)
	init := initAnswer(`{"models":[{"value":"haiku","resolvedModel":"claude-haiku-5-5","displayName":"Haiku"},{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus"}],"account":{"apiProvider":"firstParty"}}`)
	for name, usageSteps := range map[string][]string{
		"get_usage does not decode": {preflightstub.Read, preflightstub.Write("not json")},
		"get_usage never answers":   {preflightstub.Read, preflightstub.Sleep("5")},
	} {
		t.Run(name, func(t *testing.T) {
			st := preflightstub.Claude()
			st.Steps = append([]string{preflightstub.Read, preflightstub.Write(init)}, usageSteps...)
			s := newPFStub(t, st, runOK)
			_, err := run(t, s, Request{AllowInconclusivePreflight: true, Model: "fable"})
			if !errors.Is(err, procexec.ErrModelNotListed) || errors.Is(err, procexec.ErrPreflightFailed) || s.runStarts(t) != 0 {
				t.Fatalf("Run err = %v, run starts %d; want ErrModelNotListed only and 0", err, s.runStarts(t))
			}
			res, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Model: "fable", Timeout: 500 * time.Millisecond})
			var pe *procexec.PreflightError
			if !errors.As(err, &pe) {
				t.Fatalf("Preflight err = %v; want a *PreflightError for the get_usage non-verdict", err)
			}
			if res.CatalogSize != 2 || res.ModelListed {
				t.Errorf("PreflightResult CatalogSize %d, ModelListed %v; want 2 and false", res.CatalogSize, res.ModelListed)
			}
		})
	}
}

// TestRun_InapplicableFullWindowStarts: a Fable-scoped window at 100 with
// model haiku, and an account window at 100 with extra usage enabled.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1168)
func TestRun_InapplicableFullWindowStarts(t *testing.T) {
	init := initAnswer(`{"models":[{"value":"haiku","resolvedModel":"claude-haiku-5-5","displayName":"Haiku"},{"value":"fable","resolvedModel":"claude-fable-5-2","displayName":"Fable"}],"account":{"apiProvider":"firstParty"}}`)
	scoped := usageAnswer(`{"rate_limits_available":true,"rate_limits":{"seven_day":{"utilization":30},"extra_usage":{"is_enabled":false},"limits":[{"kind":"weekly_model","percent":100,"scope":{"model":{"display_name":"Fable"}}},{"kind":"weekly","percent":30,"scope":null}]}}`)
	overage := usageAnswer(`{"rate_limits_available":true,"rate_limits":{"seven_day":{"utilization":100},"extra_usage":{"is_enabled":true},"limits":[]}}`)
	for name, tc := range map[string]struct {
		usage, model    string
		fullName, scope string
		reached         bool
	}{
		"b scoped window, other model": {scoped, "haiku", "weekly_model", "Fable", false},
		"c overage":                    {overage, "haiku", "seven_day", "", true},
		"scoped window, no model":      {scoped, "", "weekly_model", "Fable", false},
	} {
		t.Run(name, func(t *testing.T) {
			s := newPFStub(t, claudeStub(init, tc.usage), runOK)
			res, err := run(t, s, Request{Model: tc.model})
			if err != nil || s.runStarts(t) != 1 {
				t.Fatalf("Run err = %v, run starts %d; want nil and 1", err, s.runStarts(t))
			}
			full := 0
			for _, w := range res.Preflight.Windows {
				if w.UsedFraction >= 1 {
					full++
					if w.Name != tc.fullName || w.Scope != tc.scope {
						t.Errorf("full window %+v; want name %q with scope %q", w, tc.fullName, tc.scope)
					}
				}
			}
			if full != 1 || res.Preflight.Limit.Reached() != tc.reached {
				t.Errorf("Windows %+v, Limit %+v; want one full window listed and Reached %v", res.Preflight.Windows, res.Preflight.Limit, tc.reached)
			}
		})
	}
	// The scoped window applies to its own model and refuses.
	s := newPFStub(t, claudeStub(init, scoped), runOK)
	if _, err := run(t, s, Request{Model: "fable"}); !errors.Is(err, procexec.ErrLimitReached) {
		t.Fatalf("model fable: err = %v; want ErrLimitReached", err)
	}
}

// TestPreflight_NonFirstPartyIsUnknown: a login that is not firstParty with
// no rate limits is unknown, not failed.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1170)
func TestPreflight_NonFirstPartyIsUnknown(t *testing.T) {
	init := initAnswer(`{"models":[{"value":"haiku"}],"account":{"apiProvider":"bedrock"}}`)
	s := newPFStub(t, claudeStub(init, usageAnswer(usageUnavailable)), runOK)
	res, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second})
	var pe *procexec.PreflightError
	if !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonAuthUnknown || res.Auth != procexec.AuthStateUnknown || errors.Is(err, procexec.ErrAuthFailed) {
		t.Fatalf("Preflight = %+v, %v; want auth_unknown, Auth unknown, not ErrAuthFailed", res, err)
	}
	if _, err := run(t, s, Request{}); !errors.Is(err, procexec.ErrPreflightFailed) || errors.Is(err, procexec.ErrAuthFailed) || s.runStarts(t) != 0 {
		t.Fatalf("Run err = %v, run starts %d; want ErrPreflightFailed only and 0", err, s.runStarts(t))
	}
}

// TestRun_UnverifiedVersionSkipsCatalogRefusal: claude row of keel/ac-1171.
// The facade Run row belongs to the exec/agent unit.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1171)
func TestRun_UnverifiedVersionSkipsCatalogRefusal(t *testing.T) {
	st := preflightstub.Claude()
	st.VersionLine = "2.1.400 (Claude Code)"
	s := newPFStub(t, st, runOK)
	c := newCapture(t)
	res, err := run(t, s, Request{Model: "fable", Logger: c.logger})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var warns []map[string]any
	for _, r := range c.records(t) {
		if r["level"] == "WARN" && r["msg"] == "cli_version_unverified" {
			warns = append(warns, r)
		}
	}
	if len(warns) != 1 || warns[0]["installed_version"] != "2.1.400" || warns[0]["verified_version"] != VerifiedVersion {
		t.Errorf("cli_version_unverified records = %v; want one naming 2.1.400 and %s", warns, VerifiedVersion)
	}
	if s.versionStarts(t) != 1 || s.runStarts(t) != 1 || res.Preflight.ModelListed {
		t.Errorf("--version starts %d, run starts %d, ModelListed %v; want 1, 1, false", s.versionStarts(t), s.runStarts(t), res.Preflight.ModelListed)
	}
	control := newPFStub(t, preflightstub.Claude(), runOK)
	if _, err := run(t, control, Request{Model: "fable"}); !errors.Is(err, procexec.ErrModelNotListed) || control.runStarts(t) != 0 {
		t.Fatalf("verified version: err = %v, run starts %d; want ErrModelNotListed and 0", err, control.runStarts(t))
	}
}

// TestRun_EmptyCatalogRefusesNamedModel: an initialize answer with an empty
// models list is a read catalog. A named model is not in it.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1136)
func TestRun_EmptyCatalogRefusesNamedModel(t *testing.T) {
	init := initAnswer(`{"models":[],"account":{"apiProvider":"firstParty"}}`)
	s := newPFStub(t, claudeStub(init, ""), runOK)
	res, err := run(t, s, Request{Model: "opus"})
	if !errors.Is(err, procexec.ErrModelNotListed) || res != nil || s.runStarts(t) != 0 {
		t.Fatalf("Run = %v, %v, run starts %d; want nil Result, ErrModelNotListed and 0", res, err, s.runStarts(t))
	}
	// No model: nothing to refuse.
	if _, err := run(t, s, Request{}); err != nil || s.runStarts(t) != 1 {
		t.Fatalf("no model: err = %v, run starts %d; want nil and 1", err, s.runStarts(t))
	}
}

// TestRun_ScopedWindowAppliesThroughAlias: the recorded catalog lists
// `default` and `opus`, both resolved to claude-opus-5-5. A window scoped to
// "Opus" applies to every name of that model.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1135, keel/ac-1168)
func TestRun_ScopedWindowAppliesThroughAlias(t *testing.T) {
	opusFull := usageAnswer(`{"rate_limits_available":true,"rate_limits":{"seven_day":{"utilization":30},"extra_usage":{"is_enabled":false},"limits":[{"kind":"weekly_model","percent":100,"scope":{"model":{"display_name":"Opus"}}}]}}`)
	for _, model := range []string{"default", "opus", "claude-opus-5-5"} {
		t.Run(model, func(t *testing.T) {
			s := newPFStub(t, claudeStub("", opusFull), runOK)
			if _, err := run(t, s, Request{Model: model}); !errors.Is(err, procexec.ErrLimitReached) || s.runStarts(t) != 0 {
				t.Fatalf("err = %v, run starts %d; want ErrLimitReached and 0", err, s.runStarts(t))
			}
		})
	}
	// Control: another model of the same catalog starts.
	s := newPFStub(t, claudeStub("", opusFull), runOK)
	if _, err := run(t, s, Request{Model: "haiku"}); err != nil || s.runStarts(t) != 1 {
		t.Fatalf("haiku: err = %v, run starts %d; want nil and 1", err, s.runStarts(t))
	}
}

// TestRun_CallerCancelDuringPreflightIsNotANonVerdict: a caller that cancels
// ctx while the Preflight waits gets its context error back, also with the
// opt-out set, and no run starts.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1163, keel/ac-1164)
func TestRun_CallerCancelDuringPreflightIsNotANonVerdict(t *testing.T) {
	st := preflightstub.Claude()
	st.Steps = []string{preflightstub.Sleep("5")}
	s := newPFStub(t, st, runOK)
	cancelSoon := func() context.Context {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(300*time.Millisecond, cancel)
		t.Cleanup(cancel)
		return ctx
	}
	_, err := Preflight(cancelSoon(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second})
	var pe *procexec.PreflightError
	if !errors.Is(err, context.Canceled) || errors.As(err, &pe) {
		t.Fatalf("Preflight err = %v; want context.Canceled and no *PreflightError", err)
	}
	res, err := Run(cancelSoon(), Request{Bin: s.bin, Prompt: "x", MaxTurns: 3, Timeout: time.Minute, PermissionMode: PermissionModeDontAsk, AllowInconclusivePreflight: true})
	if !errors.Is(err, context.Canceled) || errors.Is(err, procexec.ErrPreflightFailed) || res != nil {
		t.Fatalf("Run = %v, %v; want nil Result and context.Canceled, not ErrPreflightFailed", res, err)
	}
	if s.runStarts(t) != 0 {
		t.Errorf("run starts = %d, want 0", s.runStarts(t))
	}
}
