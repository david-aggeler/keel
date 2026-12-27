package agy_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/internal/permgate"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
)

// An empty prompt, and an empty or unknown Mode, are refused before any
// process starts, and the error names the invalid input.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1120)
func TestRunRefusesInvalidPromptOrModeBeforeSpawn(t *testing.T) {
	cases := []struct {
		name   string
		req    agy.Request
		naming string
	}{
		{"empty prompt", agy.Request{Mode: agy.ModeAuto, Timeout: time.Minute}, "Prompt"},
		{"empty mode", agy.Request{Prompt: "p", Timeout: time.Minute}, `Mode ""`},
		{"plan", agy.Request{Prompt: "p", Mode: "plan", Timeout: time.Minute}, `Mode "plan"`},
		{"default", agy.Request{Prompt: "p", Mode: "default", Timeout: time.Minute}, `Mode "default"`},
		{"always-proceed", agy.Request{Prompt: "p", Mode: "always-proceed", Timeout: time.Minute}, `Mode "always-proceed"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := writeStub(t, emit(resultSuccess))
			tc.req.Bin = s.bin
			res, err := agy.Run(context.Background(), tc.req)
			if err == nil || res != nil {
				t.Fatalf("Run = %v, %v; want a refusal and no Result", res, err)
			}
			if !strings.HasPrefix(err.Error(), "keel/exec/agy:") || !strings.Contains(err.Error(), tc.naming) {
				t.Fatalf("err = %q, want a keel/exec/agy: error naming %s", err, tc.naming)
			}
			if n := s.invocations(t); n != 0 {
				t.Fatalf("stub ran %d times, want 0", n)
			}
		})
	}
}

// A Timeout of 0 or less is refused before any process starts, and the error
// names Timeout.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1185)
func TestRunRefusesNonPositiveTimeoutBeforeSpawn(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second} {
		s := writeStub(t, emit(resultSuccess))
		res, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: timeout, Bin: s.bin})
		if err == nil || res != nil {
			t.Fatalf("Timeout %s: Run = %v, %v; want a refusal", timeout, res, err)
		}
		if !strings.HasPrefix(err.Error(), "keel/exec/agy:") || !strings.Contains(err.Error(), "Timeout") {
			t.Fatalf("Timeout %s: err = %q, want a keel/exec/agy: error naming Timeout", timeout, err)
		}
		if n := s.invocations(t); n != 0 {
			t.Fatalf("Timeout %s: stub ran %d times, want 0", timeout, n)
		}
	}
}

// With no optional field set, the argv carries the fixed flags and the mode,
// carries no optional flag, and stdin is at EOF at once.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1121)
func TestRunArgvAndStdin(t *testing.T) {
	s := writeStub(t, emit(resultSuccess))
	if _, err := agy.Run(context.Background(), agy.Request{Prompt: "say OK", Mode: agy.ModeAcceptEdits, Timeout: time.Minute, Bin: s.bin}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	argv := s.argv(t)
	for _, seq := range [][]string{{"-p", "say OK"}, {"--output-format", "stream-json"}, {"--disable-slash-commands"}, {"--mode", "accept-edits"}} {
		if !containsSeq(argv, seq...) {
			t.Errorf("argv %q lacks %q", argv, seq)
		}
	}
	for _, flag := range []string{"--model", "--effort", "--conversation", "--json-schema", "--settings", "--dangerously-skip-permissions", "--log-file"} {
		if contains(argv, flag) {
			t.Errorf("argv %q carries %s", argv, flag)
		}
	}
	if got := strings.TrimSpace(s.read(t, "stdin")); got != "eof" {
		t.Errorf("first stdin read = %q, want eof", got)
	}
}

// Each Mode maps to one fixed argv; only bypass carries the skip flag. With
// the bypass gate off, bypass is refused before any process starts.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1162)
func TestRunModeMapping(t *testing.T) {
	t.Run("gate enabled", func(t *testing.T) {
		defer permgate.Set(permgate.AgyBypass, true)()
		want := map[agy.Mode][]string{
			agy.ModeAuto:        {"--mode", "auto"},
			agy.ModeAcceptEdits: {"--mode", "accept-edits"},
			agy.ModeBypass:      {"--mode", "auto", "--dangerously-skip-permissions"},
		}
		for _, mode := range []agy.Mode{agy.ModeAuto, agy.ModeAcceptEdits, agy.ModeBypass} {
			s := writeStub(t, emit(resultSuccess))
			if _, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: mode, Timeout: time.Minute, Bin: s.bin}); err != nil {
				t.Fatalf("%s: Run: %v", mode, err)
			}
			argv := s.argv(t)
			if !containsSeq(argv, want[mode]...) {
				t.Errorf("%s: argv %q lacks %q", mode, argv, want[mode])
			}
			if skip := contains(argv, "--dangerously-skip-permissions"); skip != (mode == agy.ModeBypass) {
				t.Errorf("%s: --dangerously-skip-permissions present = %v", mode, skip)
			}
		}
	})
	t.Run("gate not enabled", func(t *testing.T) {
		defer permgate.Set(permgate.AgyBypass, false)()
		s := writeStub(t, emit(resultSuccess))
		_, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeBypass, Timeout: time.Minute, Bin: s.bin})
		if !errors.Is(err, agy.ErrModeNotVerified) {
			t.Fatalf("err = %v, want agy.ErrModeNotVerified", err)
		}
		if !strings.HasPrefix(err.Error(), "keel/exec/agy:") || !strings.Contains(err.Error(), "bypass") {
			t.Fatalf("err = %q, want a keel/exec/agy: error naming bypass", err)
		}
		if n := s.invocations(t); n != 0 {
			t.Fatalf("stub ran %d times, want 0", n)
		}
	})
	t.Run("committed default", func(t *testing.T) {
		// keel/requirement-232, Permission table: agy bypass enabled = no.
		if permgate.Committed(permgate.AgyBypass) {
			t.Fatal("agy bypass gate is committed enabled; keel/requirement-232 says no")
		}
	})
}

// Each optional field adds exactly its one flag; the env built by NewEnv
// passes HOME and PATH only; agy's own log file never reaches a sink or the
// Result, and the adapter never opens agy's log directory.
//
// DHF-TEST: keel/requirement-233 (keel/ac-1174)
func TestRunOptionalFieldsEnvAndLogFile(t *testing.T) {
	base := []string{"-p", "p", "--output-format", "stream-json", "--disable-slash-commands", "--mode", "auto"}
	cases := []struct {
		name  string
		set   func(*agy.Request)
		extra []string
	}{
		{"model", func(r *agy.Request) { r.Model = "m1" }, []string{"--model", "m1"}},
		{"effort", func(r *agy.Request) { r.Effort = "low" }, []string{"--effort", "low"}},
		{"json schema", func(r *agy.Request) { r.JSONSchema = `{"type":"object"}` }, []string{"--json-schema", `{"type":"object"}`}},
		{"allowed tools", func(r *agy.Request) { r.AllowedTools = []string{"Bash(ls)"} }, []string{"--settings", `{"permissions":{"allow":["Bash(ls)"]}}`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pre := agyStubAllowingModel("m1")
			s := writeStubWith(t, pre, emit(resultSuccess))
			req := agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin}
			tc.set(&req)
			if _, err := agy.Run(context.Background(), req); err != nil {
				t.Fatalf("Run: %v", err)
			}
			want := append(append([]string{}, base...), tc.extra...)
			if got := s.argv(t); strings.Join(got, "\x00") != strings.Join(want, "\x00") {
				t.Fatalf("argv = %q, want %q", got, want)
			}
		})
	}

	t.Run("env and log file", func(t *testing.T) {
		home := t.TempDir()
		logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			t.Fatal(err)
		}
		const canary = "keel-canary-7f3a"
		if err := os.WriteFile(filepath.Join(logDir, "cli-20261227_000000.log"), []byte(canary+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "cli.log"), []byte(canary+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		trace := watchOpens(t, logDir)
		t.Setenv("HOME", home)
		t.Setenv("KEEL_AGY_UNRELATED", "unrelated-value")
		s := writeStub(t, emit(resultSuccess))
		logger, buf := captureLogger(t)
		res, err := agy.Run(context.Background(), agy.Request{Prompt: "p", Mode: agy.ModeAuto, Timeout: time.Minute, Bin: s.bin, Env: agy.NewEnv(), Logger: logger})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		env := s.read(t, "env")
		if !strings.Contains(env, "HOME="+home+"\n") || !strings.Contains(env, "PATH=") {
			t.Errorf("stub env lacks HOME or PATH:\n%s", env)
		}
		if strings.Contains(env, "KEEL_AGY_UNRELATED") {
			t.Errorf("stub env carries the unrelated variable")
		}
		if strings.Contains(buf.String(), canary) {
			t.Errorf("a log sink carries the agy log canary")
		}
		if strings.Contains(resultText(t, res), canary) {
			t.Errorf("the Result carries the agy log canary")
		}
		if opened := trace(); opened {
			t.Errorf("the adapter process opened agy's log directory")
		}
		// Positive control: the trace sees a deliberate read.
		if _, err := os.ReadFile(filepath.Join(logDir, "cli-20261227_000000.log")); err != nil {
			t.Fatal(err)
		}
		if opened := trace(); !opened && runtime.GOOS == "linux" {
			t.Errorf("the file-access trace missed a deliberate read; it proves nothing")
		}
	})
}

// agyStubAllowingModel returns the default agy Preflight stub whose catalog
// also lists model, so a Run with that model is not refused as unlisted.
func agyStubAllowingModel(model string) preflightstub.Stub {
	pre := preflightstub.Agy()
	pre.AgyModels = []string{emit(model + "\tStub Model")}
	return pre
}
