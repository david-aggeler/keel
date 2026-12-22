package claude

import (
	"context"
	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/codex"
	"github.com/david-aggeler/keel/redact"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-156, keel/ac-643, keel/ac-969, keel/ac-1015
func TestAdapterEnvironmentBoundary(t *testing.T) {
	if os.Getenv("KEEL_ADAPTER_ENV_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAdapterEnvironmentBoundary$")
		cmd.Env = []string{"KEEL_ADAPTER_ENV_CHILD=1", "PATH=/usr/bin:/bin", "CANARY=hidden", "CLAUDE_CONFIG_DIR=/config/claude", "CODEX_HOME=/config/codex"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	for _, adapter := range []string{"claude", "codex"} {
		for _, explicit := range []bool{false, true} {
			dir := t.TempDir()
			file := filepath.Join(dir, "env")
			stub := filepath.Join(dir, "stub")
			protocol := fixtureResult
			if adapter == "codex" {
				protocol = `{"type":"turn.completed"}`
			}
			if err := os.WriteFile(stub, []byte("#!/bin/sh\n/usr/bin/env > '"+file+"'\nprintf '%s\\n' '"+protocol+"'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			var env *procexec.Env
			if explicit {
				env = procexec.NewEnv().Set("A", "1")
			}
			var err error
			if adapter == "claude" {
				_, err = Run(context.Background(), Request{Bin: stub, Prompt: "x", Env: env})
			} else {
				_, err = codex.Run(context.Background(), codex.Request{Bin: stub, Prompt: "x", Env: env})
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "CANARY=") {
				t.Fatal("parent canary inherited")
			}
			if explicit {
				for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
					if line != "A=1" && !strings.HasPrefix(line, "PWD=") {
						t.Fatalf("unexpected variable: %s", line)
					}
				}
			}
		}
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-995
func TestAdapterSecretErrors(t *testing.T) {
	const canary = "canary-7f3a9c"
	for _, adapter := range []string{"claude", "codex"} {
		dir := t.TempDir()
		stub := filepath.Join(dir, "stub")
		if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"$DB_PW\" >&2\nexit 3\n"), 0700); err != nil {
			t.Fatal(err)
		}
		env := procexec.NewEnv().SetSecret("DB_PW", redact.NewSecret(canary))
		var err error
		if adapter == "claude" {
			_, err = Run(context.Background(), Request{Bin: stub, Prompt: "x", Env: env})
		} else {
			_, err = codex.Run(context.Background(), codex.Request{Bin: stub, Prompt: "x", Env: env})
		}
		if err == nil || strings.Contains(err.Error(), canary) || !strings.Contains(err.Error(), "[REDACTED:DB_PW]") {
			t.Fatalf("%s secret error: %v", adapter, err)
		}
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-995
func TestAdapterProgressSecrets(t *testing.T) {
	const canary = "canary-7f3a9c"
	for _, adapter := range []string{"claude", "codex"} {
		var logs strings.Builder
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		dir := t.TempDir()
		stub := filepath.Join(dir, "stub")
		event := `{"type":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", 155) + canary + `"}]}}`
		if adapter == "codex" {
			event = `{"type":"item.completed","item":{"type":"agent_message","text":"` + canary + `"}}`
		}
		if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' '"+event+"'\nexit 3\n"), 0700); err != nil {
			t.Fatal(err)
		}
		env := procexec.NewEnv().SetSecret("DB_PW", redact.NewSecret(canary))
		if adapter == "claude" {
			_, _ = Run(context.Background(), Request{Bin: stub, Prompt: "x", Env: env, Logger: logger})
		} else {
			_, _ = codex.Run(context.Background(), codex.Request{Bin: stub, Prompt: "x", Env: env, Logger: logger})
		}
		if strings.Contains(logs.String(), canary[:5]) {
			t.Fatalf("%s progress leaked", adapter)
		}
	}
}
