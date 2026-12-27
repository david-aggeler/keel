package claude

import (
	"context"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/codex"
	"github.com/david-aggeler/keel/secret"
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
			prelude := preflightstub.ClaudePrelude()
			if adapter == "codex" {
				prelude = preflightstub.CodexPrelude()
			}
			if err := os.WriteFile(stub, []byte(prelude+"/usr/bin/env > '"+file+"'\nprintf '%s\\n' '"+protocol+"'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			var env *procexec.Env
			if explicit {
				env = procexec.NewEnv().Set("A", "1")
			}
			var err error
			if adapter == "claude" {
				_, err = Run(context.Background(), Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: stub, Prompt: "x", Env: env})
			} else {
				_, err = codex.Run(context.Background(), codex.Request{Timeout: time.Minute, Bin: stub, Prompt: "x", Env: env})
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
		if err := os.WriteFile(stub, []byte(preflightstub.Both().Prelude()+"printf '%s\\n' \"$DB_PW\" >&2\nexit 3\n"), 0700); err != nil {
			t.Fatal(err)
		}
		env := procexec.NewEnv().SetSecret("DB_PW", secret.New(canary))
		var err error
		if adapter == "claude" {
			_, err = Run(context.Background(), Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: stub, Prompt: "x", Env: env})
		} else {
			_, err = codex.Run(context.Background(), codex.Request{Timeout: time.Minute, Bin: stub, Prompt: "x", Env: env})
		}
		if err == nil || strings.Contains(err.Error(), canary) || !strings.Contains(err.Error(), "[REDACTED:DB_PW]") {
			t.Fatalf("%s secret error: %v", adapter, err)
		}
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-995
func TestAdapterProgressSecrets(t *testing.T) {
	// Every 4-byte window holds a byte outside [0-9a-f], so the random hex
	// process_id in the log cannot match a fragment (keel/issue-316).
	const canary = "canary-quokka"
	for i := 0; i+4 <= len(canary); i++ {
		if strings.Trim(canary[i:i+4], "0123456789abcdef") == "" {
			t.Fatalf("canary window %q is hex only", canary[i:i+4])
		}
	}
	for _, adapter := range []string{"claude", "codex"} {
		var logs strings.Builder
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		dir := t.TempDir()
		stub := filepath.Join(dir, "stub")
		// One visible marker plus a second secret crossing the 160-byte detail boundary.
		detail := canary + strings.Repeat("x", 155-len(canary)) + canary + strings.Repeat("x", 40)
		event := `{"type":"assistant","message":{"content":[{"type":"text","text":"` + detail + `"}]}}`
		if adapter == "codex" {
			event = `{"type":"item.completed","item":{"type":"agent_message","text":"` + detail + `"}}`
		}
		prelude := preflightstub.ClaudePrelude()
		if adapter == "codex" {
			prelude = preflightstub.CodexPrelude()
		}
		if err := os.WriteFile(stub, []byte(prelude+"printf '%s\\n' '"+event+"'\nprintf '%s\\n' \"$DB_PW\" >&2\nexit 3\n"), 0700); err != nil {
			t.Fatal(err)
		}
		env := procexec.NewEnv().SetSecret("DB_PW", secret.New(canary))
		var err error
		var exit int
		if adapter == "claude" {
			result, e := Run(context.Background(), Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: stub, Prompt: "x", Env: env, Logger: logger})
			err = e
			if result != nil {
				exit = result.Process.ExitCode
			} else {
				exit = -1
			}
		} else {
			result, e := codex.Run(context.Background(), codex.Request{Timeout: time.Minute, Bin: stub, Prompt: "x", Env: env, Logger: logger})
			err = e
			if result != nil {
				exit = result.Process.ExitCode
			} else {
				exit = -1
			}
		}
		facts, ok := procexec.ResultOf(err)
		if err == nil || !ok || facts.Facts()["exit_code"] != 3 || (exit != -1 && exit != 3) {
			t.Fatalf("%s outcome: exit=%d err=%v", adapter, exit, err)
		}
		if !strings.Contains(err.Error(), "[REDACTED:DB_PW]") {
			t.Fatalf("%s missing error marker", adapter)
		}
		text := logs.String()
		if !strings.Contains(text, adapter+" progress") || !strings.Contains(text, "detail=") || !strings.Contains(text, "[REDACTED:DB_PW]") {
			t.Fatalf("%s missing progress/marker", adapter)
		}
		progress := ""
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, adapter+" progress") {
				progress += line
			}
		}
		if !strings.Contains(progress, "[REDACTED:DB_PW]") {
			t.Fatalf("%s progress missing marker", adapter)
		}
		for i := 0; i+4 <= len(canary); i++ {
			if strings.Contains(text, canary[i:i+4]) || strings.Contains(err.Error(), canary[i:i+4]) {
				t.Fatalf("%s leaked secret fragment", adapter)
			}
		}
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-993
func TestAdapterNilEnvironmentRejectsProxy(t *testing.T) {
	if os.Getenv("KEEL_PROXY_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAdapterNilEnvironmentRejectsProxy$")
		cmd.Env = []string{"KEEL_PROXY_CHILD=1", "HTTPS_PROXY=http://u:proxy-canary-987@proxy:3128"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	for _, adapter := range []string{"claude", "codex"} {
		file := filepath.Join(t.TempDir(), "started")
		stub := filepath.Join(t.TempDir(), "stub")
		if err := os.WriteFile(stub, []byte(preflightstub.Both().Prelude()+"touch '"+file+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		var err error
		if adapter == "claude" {
			_, err = Run(context.Background(), Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: stub, Prompt: "x"})
		} else {
			_, err = codex.Run(context.Background(), codex.Request{Timeout: time.Minute, Bin: stub, Prompt: "x"})
		}
		if err == nil || !strings.Contains(err.Error(), "environment variable HTTPS_PROXY holds a credential") || strings.Contains(err.Error(), "proxy-canary-987") {
			t.Fatalf("%s: %v", adapter, err)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatal("child ran")
		}
	}
}
