package claude

import (
	"context"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/codex"
)

// DHF-TEST: keel/requirement-156, keel/requirement-211, keel/ac-1015, keel/ac-642, keel/ac-643, keel/ac-644, keel/ac-969
func TestAdapterEnvironmentContract(t *testing.T) {
	if os.Getenv("KEEL_CONTRACT_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAdapterEnvironmentContract$")
		cmd.Env = []string{"KEEL_CONTRACT_CHILD=1", "PATH=/usr/bin:/bin", "HOME=/parent", "CANARY=hidden", "GH_TOKEN=private-token", "GOFLAGS=-bad", "ANTHROPIC_API_KEY=private-claude", "OPENAI_API_KEY=private-codex", "CLAUDE_CONFIG_DIR=/config/claude", "CODEX_HOME=/config/codex", "HTTPS_PROXY=http://u:canary-7f3a9c@proxy:3128"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		cmd = exec.Command(os.Args[0], "-test.run=^TestAdapterEnvironmentContract$")
		cmd.Env = []string{"KEEL_CONTRACT_CHILD=1", "PATH=/usr/bin:/bin", "HOME=/parent", "CANARY=hidden", "GH_TOKEN=private-token", "GOFLAGS=-bad", "ANTHROPIC_API_KEY=private-claude", "OPENAI_API_KEY=private-codex", "CLAUDE_CONFIG_DIR=/config/claude", "CODEX_HOME=/config/codex"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	ctx := context.Background()
	before := os.Environ()
	normalize := func(entries []string) string {
		entries = append([]string(nil), entries...)
		sort.Strings(entries)
		return strings.Join(entries, "\n")
	}
	for _, adapter := range []string{"claude", "codex"} {
		t.Run(adapter, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "environment")
			stub := filepath.Join(dir, "stub")
			protocol := fixtureResult
			config := "CLAUDE_CONFIG_DIR=/config/claude"
			fresh := NewEnv
			if adapter == "codex" {
				protocol = `{"type":"turn.completed"}`
				config = "CODEX_HOME=/config/codex"
				fresh = codex.NewEnv
			}
			// The shell creates PWD itself; remove it before observing the supplied environment.
			// The prelude answers the Preflight; its --version branch records
			// the environment like the run does, so Version is observed too.
			prelude := preflightstub.Claude()
			if adapter == "codex" {
				prelude = preflightstub.Codex()
			}
			prelude.VersionSteps = []string{"unset PWD", "/usr/bin/env > '" + file + "'", preflightstub.Write("stub 1.0")}
			body := prelude.Prelude() + "unset PWD\n/usr/bin/env > '" + file + "'\nprintf '%s\\n' '" + protocol + "'\n"
			if err := os.WriteFile(stub, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			run := func(env *procexec.Env) string {
				var err error
				if adapter == "claude" {
					_, err = Run(ctx, Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: stub, Prompt: "x", Env: env})
				} else {
					_, err = codex.Run(ctx, codex.Request{Timeout: time.Minute, Bin: stub, Prompt: "x", Env: env})
				}
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, os.Environ()) {
					t.Fatal("caller environment changed")
				}
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				return normalize(strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"))
			}
			if got := run(procexec.NewEnv().InheritAll()); got != normalize(before) {
				t.Fatalf("InheritAll: %q", got)
			}
			// A set proxy replaces the parent's credential-bearing proxy, in the process fixture only.
			// Nil/default tests run in a separate fixture below so no global mutation is needed.
			for _, env := range []*procexec.Env{fresh().Set("HOME", "/a").Set("HTTPS_PROXY", "http://proxy:3128"), procexec.NewEnv().InheritAll().Set("HOME", "/a"), procexec.NewEnv().Set("HOME", "/a").InheritAll(), fresh().Set("HOME", "/b").Set("HOME", "/a").Set("HTTPS_PROXY", "http://proxy:3128")} {
				got := strings.Split(run(env), "\n")
				count := 0
				for _, e := range got {
					if strings.HasPrefix(e, "HOME=") {
						count++
						if e != "HOME=/a" {
							t.Fatalf("HOME: %s", e)
						}
					}
				}
				if count != 1 {
					t.Fatalf("HOME count %d", count)
				}
			}
			for _, tc := range []struct {
				env  *procexec.Env
				want string
			}{{procexec.NewEnv(), ""}, {procexec.NewEnv().Set("A", "1"), "A=1"}} {
				if got := run(tc.env); got != tc.want {
					t.Fatalf("explicit: %q", got)
				}
			}
			if os.Getenv("HTTPS_PROXY") == "" {
				want := normalize([]string{"PATH=/usr/bin:/bin", "HOME=/parent", config})
				nilEnv := run(nil)
				if nilEnv != want || run(fresh()) != nilEnv {
					t.Fatalf("nil/profile: %q", nilEnv)
				}
			}
			var err error
			if adapter == "claude" {
				_, err = Version(ctx, stub)
			} else {
				_, err = codex.Version(ctx, stub)
			}
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if got := normalize(strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")); got != normalize([]string{"PATH=/usr/bin:/bin", "HOME=/parent", config}) {
				t.Fatalf("Version: %q", got)
			}
		})
	}
}

// DHF-TEST: keel/requirement-156, keel/ac-644
func TestAdapterSourceEnvironmentMutation(t *testing.T) {
	for _, dir := range []string{".", "../codex"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			for _, call := range []string{"os.Setenv(", "os.Unsetenv("} {
				if strings.Contains(string(b), call) {
					t.Fatalf("%s: %s", entry.Name(), call)
				}
			}
		}
	}
}
