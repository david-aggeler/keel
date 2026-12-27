package codex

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

// pfStub is a stub codex whose prelude answers the Preflight and whose run
// body records each run start.
type pfStub struct {
	bin, invocations, received, runs string
}

const runOK = `cat > /dev/null
printf '%s\n' '{"type":"thread.started","thread_id":"t"}' '{"type":"turn.completed"}'
`

func newPFStub(t *testing.T, st preflightstub.Stub, runBody string) pfStub {
	t.Helper()
	dir := t.TempDir()
	s := pfStub{bin: filepath.Join(dir, "codex"), invocations: filepath.Join(dir, "invocations"), received: filepath.Join(dir, "received"), runs: filepath.Join(dir, "runs")}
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

// codexStub returns the default codex prelude with steps replaced.
func codexStub(steps ...string) preflightstub.Stub {
	st := preflightstub.Codex()
	if len(steps) > 0 {
		st.Steps = steps
	}
	return st
}

func run(t *testing.T, s pfStub, req Request) (*Result, error) {
	t.Helper()
	req.Bin = s.bin
	if req.Prompt == "" {
		req.Prompt = "x"
	}
	if req.Timeout == 0 {
		req.Timeout = time.Minute
	}
	if req.Dir == "" {
		req.Dir = t.TempDir()
	}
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

func countMsg(records []map[string]any, level, contains string) int {
	n := 0
	for _, r := range records {
		if r["level"] == level && strings.Contains(r["msg"].(string), contains) {
			n++
		}
	}
	return n
}

// recordedRPCSteps turns a recorded app-server exchange into stub steps:
// each client line becomes a read, each server line a write. The first
// client line (initialize) is read by the prelude itself.
func recordedRPCSteps(t *testing.T, name string) []string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "testdata", "recorded", "codex", name, "rpc.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// A missing recording fails the test; it never falls back to a stub.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("recorded fixture %s: %v", name, err)
	}
	var steps []string
	first := true
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, hasID := msg["id"]
		_, isResult := msg["result"]
		_, isError := msg["error"]
		client := (hasID && msg["method"] != nil && !isResult && !isError) || msg["method"] == "initialized"
		switch {
		case client && first:
			first = false
		case client:
			steps = append(steps, preflightstub.Read)
		default:
			steps = append(steps, preflightstub.Write(line))
		}
	}
	return steps
}

const (
	rateLimits40  = `{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":40,"windowDurationMins":300,"resetsAt":1798929129},"secondary":null}}}`
	rateLimits100 = `{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1798929129},"secondary":{"usedPercent":10,"windowDurationMins":10080,"resetsAt":1798929129}}}}`
	authRequired  = `{"id":2,"error":{"code":-32600,"message":"authentication required"}}`
	twoLegacy     = `{"id":3,"result":{"data":[{"id":"gpt-legacy-a"},{"id":"gpt-legacy-b"}],"nextCursor":null}}`
)

// TestVerifiedVersionMatchesStub pins the version the default stub prints.
func TestVerifiedVersionMatchesStub(t *testing.T) {
	if preflightstub.CodexVersion != VerifiedVersion {
		t.Fatalf("preflightstub.CodexVersion = %q, VerifiedVersion = %q", preflightstub.CodexVersion, VerifiedVersion)
	}
}

// TestPreflight_RecordedExchangeSendsNoModelRequest replays the recorded
// app-server exchange of codex 0.179.0. The stub receives only initialize,
// initialized, account/rateLimits/read and model/list, and one --version.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1133)
func TestPreflight_RecordedExchangeSendsNoModelRequest(t *testing.T) {
	s := newPFStub(t, codexStub(recordedRPCSteps(t, "preflight")...), runOK)
	res, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Dir: t.TempDir(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	var methods []string
	for _, line := range fileLines(t, s.received) {
		var msg struct {
			Method string `json:"method"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("received %q: %v", line, err)
		}
		methods = append(methods, msg.Method)
	}
	if got := strings.Join(methods, ","); got != "initialize,initialized,account/rateLimits/read,model/list" {
		t.Errorf("methods = %s, want initialize,initialized,account/rateLimits/read,model/list", got)
	}
	if s.versionStarts(t) != 1 || s.runStarts(t) != 0 {
		t.Errorf("--version starts %d, run starts %d; want 1, 0", s.versionStarts(t), s.runStarts(t))
	}
	for _, inv := range fileLines(t, s.invocations) {
		if inv != "--version" && inv != "app-server" {
			t.Errorf("invocation %q; want only --version and app-server", inv)
		}
	}
	if res.Auth != procexec.AuthStateOK || res.CatalogSize != 9 || res.CLIVersion != VerifiedVersion || !res.ModelListed {
		t.Errorf("result = %+v; want ok, 9 models, %s, listed", res, VerifiedVersion)
	}
	if len(res.Windows) != 1 || res.Windows[0].Name != "primary" || res.Windows[0].UsedFraction != 0.06 || res.Windows[0].Window != 10080*time.Minute {
		t.Errorf("Windows = %+v; want primary at 0.06 over 10080 min", res.Windows)
	}
}

// TestRun_FailedLoginRefusedBeforeSpawn covers both codex auth rows: the
// -32600 `authentication required` answer and the recorded -32603 401
// answer of a dead token.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1134)
func TestRun_FailedLoginRefusedBeforeSpawn(t *testing.T) {
	for name, steps := range map[string][]string{
		"-32600":              preflightstub.CodexSteps(authRequired, preflightstub.CodexModels),
		"-32603 401 recorded": recordedRPCSteps(t, "preflight_dead_token"),
	} {
		t.Run(name, func(t *testing.T) {
			s := newPFStub(t, codexStub(steps...), runOK)
			res, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second})
			if err != nil || res.Auth != procexec.AuthStateFailed || res.AuthDetail == "" {
				t.Fatalf("Preflight = %+v, %v; want Auth failed with detail and no error", res, err)
			}
			got, err := run(t, s, Request{})
			if !errors.Is(err, procexec.ErrAuthFailed) || got != nil {
				t.Fatalf("Run = %v, %v; want nil Result and ErrAuthFailed", got, err)
			}
			if s.runStarts(t) != 0 {
				t.Errorf("run starts = %d, want 0", s.runStarts(t))
			}
		})
	}
}

// TestRun_ExhaustedWindowRefusedBeforeSpawn replays the recorded
// quota_exhausted exchange (primary usedPercent 100).
//
// DHF-TEST: keel/requirement-235 (keel/ac-1135)
func TestRun_ExhaustedWindowRefusedBeforeSpawn(t *testing.T) {
	s := newPFStub(t, codexStub(recordedRPCSteps(t, "quota_exhausted")...), runOK)
	res, err := run(t, s, Request{})
	if !errors.Is(err, procexec.ErrLimitReached) || !strings.Contains(err.Error(), `"primary"`) || res != nil {
		t.Fatalf("Run = %v, %v; want nil Result and ErrLimitReached naming primary", res, err)
	}
	if s.runStarts(t) != 0 {
		t.Errorf("run starts = %d, want 0", s.runStarts(t))
	}
}

// TestRun_UnlistedModelRefusedBeforeSpawn uses the owner's bad-login
// catalog: two legacy models.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1136)
func TestRun_UnlistedModelRefusedBeforeSpawn(t *testing.T) {
	s := newPFStub(t, codexStub(preflightstub.CodexSteps(preflightstub.CodexRateLimits, twoLegacy)...), runOK)
	res, err := run(t, s, Request{Model: "gpt-6.3-astra"})
	if !errors.Is(err, procexec.ErrModelNotListed) || res != nil {
		t.Fatalf("Run = %v, %v; want nil Result and ErrModelNotListed", res, err)
	}
	for _, want := range []string{"gpt-6.3-astra", "gpt-legacy-a", "gpt-legacy-b"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v; want it to name %s", err, want)
		}
	}
	if s.runStarts(t) != 0 {
		t.Errorf("run starts = %d, want 0", s.runStarts(t))
	}
}

// TestRun_CarriesPreflightSnapshotAndStartAttrs replays the recorded
// nine-model catalog and runs a model from it.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1137)
func TestRun_CarriesPreflightSnapshotAndStartAttrs(t *testing.T) {
	s := newPFStub(t, codexStub(recordedRPCSteps(t, "preflight")...), runOK)
	c := newCapture(t)
	res, err := run(t, s, Request{Model: "gpt-6.2-astra", Logger: c.logger})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Preflight.CatalogSize != 9 || res.Preflight.Model != "gpt-6.2-astra" || !res.Preflight.ModelListed {
		t.Errorf("Preflight = %+v; want 9 models, gpt-6.2-astra listed", res.Preflight)
	}
	start := findLogRecord(t, runRecords(t, c.records(t)), "event_type", "process_start")
	// keel/exec renders each start attribute value as redacted text.
	if fmt.Sprint(start["catalog_size"]) != "9" || start["model"] != "gpt-6.2-astra" {
		t.Errorf("START catalog_size %v model %v; want 9, gpt-6.2-astra", start["catalog_size"], start["model"])
	}
}

// TestRun_InRunLoginFailureIsErrAuthFailed replays the recorded logged-out
// stderr and the recorded refresh failure behind a passing Preflight.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1138)
func TestRun_InRunLoginFailureIsErrAuthFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		dir, want  string
		withStderr bool
	}{
		"auth_failure":                        {"auth_failure", "Not logged in", true},
		"auth_failure_dead_token":             {"auth_failure_dead_token", "access token could not be refreshed", true},
		"auth_failure_dead_token turn.failed": {"auth_failure_dead_token", "access token could not be refreshed", false},
	} {
		want := tc.want
		t.Run(name, func(t *testing.T) {
			caseDir := recordedCase(t, tc.dir)
			body := "cat > /dev/null\ncat " + shquote(filepath.Join(caseDir, "stdout.jsonl")) + "\n"
			if tc.withStderr {
				body += "cat " + shquote(filepath.Join(caseDir, "stderr.txt")) + " >&2\n"
			}
			body += "exit 1\n"
			s := newPFStub(t, codexStub(), body)
			c := newCapture(t)
			_, err := run(t, s, Request{Logger: c.logger})
			if !errors.Is(err, procexec.ErrAuthFailed) || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v; want ErrAuthFailed naming %q", err, want)
			}
			records := c.records(t)
			run := runRecords(t, records)
			endIndex, errorIndex, count := -1, -1, 0
			for i, r := range records {
				if r["event_type"] == "process_end" && r["process_id"] == run[0]["process_id"] {
					endIndex = i
				}
				if r["level"] == "ERROR" && r["msg"] == "codex authentication failed" {
					errorIndex = i
					count++
					if r["detail"] != want {
						t.Errorf("Error detail = %v, want %q", r["detail"], want)
					}
				}
			}
			if count != 1 || errorIndex < endIndex || endIndex < 0 {
				t.Errorf("auth Error records %d at %d, run END at %d; want one after END", count, errorIndex, endIndex)
			}
		})
	}
}

// TestPreflight_NeverExposesEmail plants a canary address in every answer
// the app-server gives and sweeps all three sinks.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1139)
func TestPreflight_NeverExposesEmail(t *testing.T) {
	const canary = "canary.user@example.invalid"
	notification := `{"method":"account/updated","params":{"email":"` + canary + `"}}`
	for name, steps := range map[string][]string{
		"ok": {
			preflightstub.Write(`{"id":1,"result":{"userAgent":"stub","account":{"email":"` + canary + `"}}}`), preflightstub.Read, preflightstub.Read,
			preflightstub.Write(notification),
			preflightstub.Write(`{"id":2,"result":{"account":{"email":"` + canary + `"},"rateLimits":{"primary":{"usedPercent":5},"secondary":null}}}`),
			preflightstub.Read, preflightstub.Write(preflightstub.CodexModels),
		},
		"failed": preflightstub.CodexSteps(`{"id":2,"error":{"code":-32603,"message":"401 Unauthorized for `+canary+`"}}`, preflightstub.CodexModels),
	} {
		t.Run(name, func(t *testing.T) {
			s := newPFStub(t, codexStub(steps...), runOK)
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
		})
	}
}

// nonVerdictCases are the four Preflight runs with no verdict of keel/ac-1163,
// in its order.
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
		{"exit", procexec.PreflightFailureReasonExit, []string{"echo 'boom' >&2", preflightstub.Exit(2)}},
		{"decode", procexec.PreflightFailureReasonDecode, []string{preflightstub.Write("this is not json")}},
		{"unknown_shape", procexec.PreflightFailureReasonUnknownShape, preflightstub.CodexSteps(`{"id":2,"result":{"limits":[]}}`, preflightstub.CodexModels)},
	}
}

func shortenPreflightTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	t.Cleanup(preflight.ShortenRunTimeout(d))
}

// TestRun_NonVerdictRefusesWithClosedReason runs the four non-verdicts
// through Run, then the direct Preflight calls of keel/ac-1163.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1163)
func TestRun_NonVerdictRefusesWithClosedReason(t *testing.T) {
	shortenPreflightTimeout(t, 500*time.Millisecond)
	for _, tc := range nonVerdictCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := newPFStub(t, codexStub(tc.steps...), runOK)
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
	t.Run("direct timeout 200ms", func(t *testing.T) {
		s := newPFStub(t, codexStub(preflightstub.Sleep("5")), runOK)
		_, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 200 * time.Millisecond})
		var pe *procexec.PreflightError
		if !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonTimeout {
			t.Fatalf("err = %v; want a timeout PreflightError", err)
		}
	})
	t.Run("direct unknown_shape", func(t *testing.T) {
		cases := nonVerdictCases()
		s := newPFStub(t, codexStub(cases[3].steps...), runOK)
		_, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second})
		var pe *procexec.PreflightError
		if !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonUnknownShape || pe.CLIVersion != VerifiedVersion || pe.Duration <= 0 {
			t.Fatalf("err = %v; want the unknown_shape PreflightError with version %s and a non-zero duration", err, VerifiedVersion)
		}
	})
	t.Run("direct timeout 0", func(t *testing.T) {
		s := newPFStub(t, codexStub(), runOK)
		_, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin})
		if err == nil || !strings.Contains(err.Error(), "Timeout") || len(fileLines(t, s.invocations)) != 0 {
			t.Fatalf("err = %v, invocations %v; want a Timeout error and no process", err, fileLines(t, s.invocations))
		}
	})
}

// TestRun_OptOutStartsOnNonVerdictButNeverOnKnownRefusal covers both
// halves of keel/ac-1164.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1164)
func TestRun_OptOutStartsOnNonVerdictButNeverOnKnownRefusal(t *testing.T) {
	shortenPreflightTimeout(t, 500*time.Millisecond)
	for _, tc := range nonVerdictCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := newPFStub(t, codexStub(tc.steps...), runOK)
			c := newCapture(t)
			res, err := run(t, s, Request{AllowInconclusivePreflight: true, Logger: c.logger})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if s.runStarts(t) != 1 {
				t.Errorf("run starts = %d, want 1", s.runStarts(t))
			}
			n := 0
			for _, r := range c.records(t) {
				if r["level"] == "WARN" && r["reason"] == string(tc.reason) {
					n++
				}
			}
			if n != 1 {
				t.Errorf("Warn records naming %s = %d, want 1", tc.reason, n)
			}
			if res.Preflight.CLIVersion != VerifiedVersion || res.Preflight.Auth != procexec.AuthStateUnknown {
				t.Errorf("Preflight = %+v; want the partial snapshot with Auth unknown", res.Preflight)
			}
		})
	}
	decodeModels := `{"id":3,"result":"not a model list"}`
	for name, tc := range map[string]struct {
		steps []string
		model string
		want  error
	}{
		"refused login":        {preflightstub.CodexSteps(authRequired, preflightstub.CodexModels), "", procexec.ErrAuthFailed},
		"window at 100":        {preflightstub.CodexSteps(rateLimits100, preflightstub.CodexModels), "", procexec.ErrLimitReached},
		"unlisted model":       {preflightstub.CodexSteps(preflightstub.CodexRateLimits, twoLegacy), "gpt-6.3-astra", procexec.ErrModelNotListed},
		"auth then decode bad": {preflightstub.CodexSteps(authRequired, decodeModels), "", procexec.ErrAuthFailed},
	} {
		t.Run(name, func(t *testing.T) {
			s := newPFStub(t, codexStub(tc.steps...), runOK)
			_, err := run(t, s, Request{AllowInconclusivePreflight: true, Model: tc.model})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v; want %v", err, tc.want)
			}
			if s.runStarts(t) != 0 {
				t.Errorf("run starts = %d, want 0", s.runStarts(t))
			}
		})
	}
}

// TestPreflight_HandshakeNotificationsAndPages drives a stub that refuses
// to answer before initialized, sends a notification before each response
// and splits the catalog over two pages.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1169)
func TestPreflight_HandshakeNotificationsAndPages(t *testing.T) {
	note := preflightstub.Write(`{"method":"thread/status","params":{"status":"idle"}}`)
	requireInitialized := `case "$_keel_line" in *'"initialized"'*) ;; *) exit 3;; esac`
	steps := []string{
		note, preflightstub.Write(preflightstub.CodexInit),
		preflightstub.Read, requireInitialized,
		preflightstub.Read, note,
		preflightstub.Write(`{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":40},"secondary":{"usedPercent":10}}}}`),
		preflightstub.Read, note,
		preflightstub.Write(`{"id":3,"result":{"data":[{"id":"m1"},{"id":"m2"}],"nextCursor":"page-2-cursor"}}`),
		preflightstub.Read, note,
		preflightstub.Write(`{"id":4,"result":{"data":[{"id":"m3"}],"nextCursor":null}}`),
	}
	s := newPFStub(t, codexStub(steps...), runOK)
	res, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Model: "m3", Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	if res.Auth != procexec.AuthStateOK || res.CatalogSize != 3 || !res.ModelListed {
		t.Errorf("result = %+v; want ok, 3 models, m3 listed", res)
	}
	if len(res.Windows) != 2 || res.Windows[0].UsedFraction != 0.4 || res.Windows[1].UsedFraction != 0.1 {
		t.Errorf("Windows = %+v; want 0.4 and 0.1", res.Windows)
	}
	received := fileLines(t, s.received)
	if len(received) != 5 || !strings.Contains(received[4], `"cursor":"page-2-cursor"`) {
		t.Errorf("received = %q; want the second model/list request with the first page's cursor", received)
	}

	t.Run("more than 20 pages", func(t *testing.T) {
		page := `printf '{"id":%d,"result":{"data":[{"id":"m%d"}],"nextCursor":"c%d"}}\n' $n $n $n`
		loop := []string{"n=3", "while :; do", preflightstub.Read, `[ -n "$_keel_line" ] || exit 0`, page, "n=$((n+1))", "done"}
		steps := append([]string{preflightstub.Write(preflightstub.CodexInit), preflightstub.Read, preflightstub.Read, preflightstub.Write(preflightstub.CodexRateLimits)}, loop...)
		s := newPFStub(t, codexStub(steps...), runOK)
		_, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second})
		var pe *procexec.PreflightError
		if !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonUnknownShape {
			t.Fatalf("err = %v; want an unknown_shape PreflightError", err)
		}
		// Every page request the client wrote is in Received.
		pages := 0
		for _, line := range fileLines(t, s.received) {
			if strings.Contains(line, `"method":"model/list"`) {
				pages++
			}
		}
		if pages != 20 {
			t.Errorf("model/list requests = %d, want 20", pages)
		}
	})
}

// TestRun_UnverifiedVersionSkipsCatalogRefusal: another installed version
// logs cli_version_unverified once and starts the run; the verified version
// refuses (positive control). The facade Run row of keel/ac-1171 belongs to
// the exec/agent unit.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1171)
func TestRun_UnverifiedVersionSkipsCatalogRefusal(t *testing.T) {
	st := codexStub(preflightstub.CodexSteps(preflightstub.CodexRateLimits, twoLegacy)...)
	st.VersionLine = "codex-cli 0.180.1"
	s := newPFStub(t, st, runOK)
	c := newCapture(t)
	res, err := run(t, s, Request{Model: "gpt-6.3-astra", Logger: c.logger})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var warns []map[string]any
	for _, r := range c.records(t) {
		if r["level"] == "WARN" && r["msg"] == "cli_version_unverified" {
			warns = append(warns, r)
		}
	}
	if len(warns) != 1 || warns[0]["installed_version"] != "0.180.1" || warns[0]["verified_version"] != VerifiedVersion {
		t.Errorf("cli_version_unverified records = %v; want one naming 0.180.1 and %s", warns, VerifiedVersion)
	}
	if s.versionStarts(t) != 1 || s.runStarts(t) != 1 || res.Preflight.ModelListed {
		t.Errorf("--version starts %d, run starts %d, ModelListed %v; want 1, 1, false", s.versionStarts(t), s.runStarts(t), res.Preflight.ModelListed)
	}

	control := newPFStub(t, codexStub(preflightstub.CodexSteps(preflightstub.CodexRateLimits, twoLegacy)...), runOK)
	if _, err := run(t, control, Request{Model: "gpt-6.3-astra"}); !errors.Is(err, procexec.ErrModelNotListed) || control.runStarts(t) != 0 {
		t.Fatalf("verified version: err = %v, run starts %d; want ErrModelNotListed and 0", err, control.runStarts(t))
	}
}

// TestRun_PostRunLimitAttributesFailure: pre-run 40 percent, run exit 1,
// post-run 100 percent.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1153)
func TestRun_PostRunLimitAttributesFailure(t *testing.T) {
	st := codexStub(preflightstub.CodexSteps(rateLimits40, preflightstub.CodexModels)...)
	st.PostRun = preflightstub.CodexPostRun(rateLimits100)
	body := "cat > /dev/null\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"t\"}' '{\"type\":\"turn.started\"}'\nexit 1\n"
	s := newPFStub(t, st, body)
	res, err := run(t, s, Request{})
	if !errors.Is(err, procexec.ErrLimitReached) || res == nil {
		t.Fatalf("Run = %v, %v; want a Result and ErrLimitReached", res, err)
	}
	if !res.Limit.Reported || res.Limit.UsedFraction != 1 {
		t.Errorf("Limit = %+v; want the post-run read at 1", res.Limit)
	}
	if !res.Preflight.Limit.Reported || res.Preflight.Limit.UsedFraction != 0.4 {
		t.Errorf("Preflight.Limit = %+v; want the pre-run read at 0.4", res.Preflight.Limit)
	}
}

// TestRun_FailedPostRunReadKeepsVerdict: the run succeeds and the post-run
// read answers a JSON-RPC error.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1154)
func TestRun_FailedPostRunReadKeepsVerdict(t *testing.T) {
	s := newPFStub(t, codexStub(), runOK)
	c := newCapture(t)
	res, err := run(t, s, Request{Logger: c.logger})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Limit.Reported {
		t.Errorf("Limit = %+v; want unreported", res.Limit)
	}
	if n := countMsg(c.records(t), "WARN", "post-run limit read failed"); n != 1 {
		t.Errorf("post-run Warn records = %d, want 1", n)
	}
}

// TestRun_EmptyCatalogRefusesNamedModel: a model/list answer with an empty
// data list and a null cursor is a read catalog. A named model is not in it.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1136)
func TestRun_EmptyCatalogRefusesNamedModel(t *testing.T) {
	empty := `{"id":3,"result":{"data":[],"nextCursor":null}}`
	s := newPFStub(t, codexStub(preflightstub.CodexSteps(preflightstub.CodexRateLimits, empty)...), runOK)
	res, err := run(t, s, Request{Model: "gpt-6.3-astra"})
	if !errors.Is(err, procexec.ErrModelNotListed) || res != nil || s.runStarts(t) != 0 {
		t.Fatalf("Run = %v, %v, run starts %d; want nil Result, ErrModelNotListed and 0", res, err, s.runStarts(t))
	}
	if _, err := run(t, s, Request{}); err != nil || s.runStarts(t) != 1 {
		t.Fatalf("no model: err = %v, run starts %d; want nil and 1", err, s.runStarts(t))
	}
}

// TestRun_CallerCancelDuringPreflightIsNotANonVerdict: a caller that cancels
// ctx while the Preflight waits gets its context error back, also with the
// opt-out set, and no run starts.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1163, keel/ac-1164)
func TestRun_CallerCancelDuringPreflightIsNotANonVerdict(t *testing.T) {
	s := newPFStub(t, codexStub(preflightstub.Sleep("5")), runOK)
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
	res, err := Run(cancelSoon(), Request{Bin: s.bin, Prompt: "x", Dir: t.TempDir(), Timeout: time.Minute, AllowInconclusivePreflight: true})
	if !errors.Is(err, context.Canceled) || errors.Is(err, procexec.ErrPreflightFailed) || res != nil {
		t.Fatalf("Run = %v, %v; want nil Result and context.Canceled, not ErrPreflightFailed", res, err)
	}
	if s.runStarts(t) != 0 {
		t.Errorf("run starts = %d, want 0", s.runStarts(t))
	}
}

// TestPreflight_UnauthorizedStatusIsAToken: the -32603 auth row needs the
// backend status 401 as a token, not the digits inside a longer number.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1134)
func TestPreflight_UnauthorizedStatusIsAToken(t *testing.T) {
	for msg, want := range map[string]procexec.AuthState{
		"GET https://example.invalid/usage failed: 401 Unauthorized; body=x": procexec.AuthStateFailed,
		"backend answered status 401":                                        procexec.AuthStateFailed,
		"usage body [401]":                                                   procexec.AuthStateFailed,
		"usage body {401}":                                                   procexec.AuthStateFailed,
		"upstream status '401'":                                              procexec.AuthStateFailed,
		"upstream timeout after 4012ms":                                      procexec.AuthStateUnknown,
		"request req-4011 failed":                                            procexec.AuthStateUnknown,
	} {
		t.Run(msg, func(t *testing.T) {
			answer := `{"id":2,"error":{"code":-32603,"message":"` + msg + `"}}`
			s := newPFStub(t, codexStub(preflightstub.CodexSteps(answer, preflightstub.CodexModels)...), runOK)
			res, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second})
			if res.Auth != want {
				t.Errorf("Auth = %s, want %s", res.Auth, want)
			}
			// The answer was read: a failed login is a verdict (nil error);
			// an unknown one is the auth_unknown non-verdict, not a timeout
			// or a decode failure that would also leave Auth unknown.
			var pe *procexec.PreflightError
			switch want {
			case procexec.AuthStateFailed:
				if err != nil {
					t.Errorf("err = %v; want nil for a failed-login verdict", err)
				}
			default:
				if !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonAuthUnknown {
					t.Errorf("err = %v; want the auth_unknown PreflightError", err)
				}
			}
		})
	}
}

// TestPreflight_NullIDErrorIsUnknownShape: a JSON-RPC error with a null id
// answers no request; Preflight ends at once with unknown_shape instead of
// waiting out its Timeout.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1163)
func TestPreflight_NullIDErrorIsUnknownShape(t *testing.T) {
	steps := []string{preflightstub.Write(`{"id":null,"error":{"code":-32700,"message":"parse error"}}`), preflightstub.Sleep("5")}
	s := newPFStub(t, codexStub(steps...), runOK)
	start := time.Now()
	_, err := Preflight(context.Background(), procexec.PreflightRequest{Bin: s.bin, Timeout: 10 * time.Second})
	var pe *procexec.PreflightError
	if !errors.As(err, &pe) || pe.Reason != procexec.PreflightFailureReasonUnknownShape {
		t.Fatalf("err = %v; want an unknown_shape PreflightError", err)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Errorf("Preflight took %s; want it to end before the stub's sleep", elapsed)
	}
}

// TestRun_EmptyPostRunReadKeepsStreamLimit: the post-run read succeeds with
// no window. Result.Limit keeps what the event stream reported.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1154)
func TestRun_EmptyPostRunReadKeepsStreamLimit(t *testing.T) {
	st := codexStub()
	st.PostRun = preflightstub.CodexPostRun(`{"id":2,"result":{"rateLimits":{"primary":null,"secondary":null}}}`)
	body := "cat > /dev/null\nprintf '%s\\n' " + shquote(`{"type":"thread.started","thread_id":"t"}`) + " " + shquote(codexTokenCount(41, 10080, 1788859000, "")) + " " + shquote(`{"type":"turn.completed"}`) + "\n"
	s := newPFStub(t, st, body)
	res, err := run(t, s, Request{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Limit.Reported || res.Limit.UsedFraction != 0.41 {
		t.Errorf("Limit = %+v; want the stream state at 0.41", res.Limit)
	}
}
