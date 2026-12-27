package exec_test

import (
	"context"
	"errors"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"log/slog"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-211, keel/ac-995
func TestAdapterRuntimeErrorsMaskRunSecrets(t *testing.T) {
	for _, api := range []string{"claude", "codex"} {
		for _, mode := range []string{"exit", "protocol", "empty", "ceiling", "timeout"} {
			if api == "codex" && mode == "empty" {
				continue
			} // Empty successful codex output is accepted.
			t.Run(api+"/"+mode, func(t *testing.T) {
				const raw = "opaque-canary-48291376"
				body := "exit 3\n"
				switch mode {
				case "protocol":
					if api == "claude" {
						body = "printf '%s\\n' '{\"type\":\"result\",\"is_error\":true,\"result\":\"failed\"}'\nexit 3\n"
					} else {
						body = "printf '%s\\n' '{\"type\":\"turn.failed\",\"error\":{\"message\":\"failed\"}}'\nexit 3\n"
					}
				case "empty":
					body = "exit 0\n"
				case "ceiling":
					body = "i=0; while [ $i -lt 500 ]; do printf 'output-output-output\\n'; i=$((i+1)); done\n"
				case "timeout":
					body = "exec /bin/sleep 3\n"
				}
				bin := filepath.Join(t.TempDir(), raw)
				if err := os.WriteFile(bin, []byte(preflightstub.Both().Prelude()+body), 0700); err != nil {
					t.Fatal(err)
				}
				var records strings.Builder
				logger := slog.New(slog.NewTextHandler(&records, &slog.HandlerOptions{Level: slog.LevelDebug}))
				env := procexec.NewEnv().SetSecret("TOKEN", secret.New(raw))
				timeout := 5 * time.Second
				var ceiling int
				if mode == "ceiling" {
					ceiling = 100
				}
				if mode == "timeout" {
					timeout = 100 * time.Millisecond
				}
				var err error
				if api == "claude" {
					_, err = claude.Run(context.Background(), claude.Request{PermissionMode: claude.PermissionModeDontAsk, MaxTurns: 4, Bin: bin, Prompt: "x", Env: env, Logger: logger, Timeout: timeout, OutputBudgetBytes: ceiling})
				} else {
					_, err = codex.Run(context.Background(), codex.Request{Bin: bin, Prompt: "x", Env: env, Logger: logger, Timeout: timeout, OutputBudgetBytes: ceiling})
				}
				if err == nil {
					t.Fatal("expected runtime error")
				}
				if strings.Contains(err.Error(), raw) || !strings.Contains(err.Error(), "[REDACTED:TOKEN]") {
					t.Errorf("unmasked runtime error: %s", err)
				}
				if strings.Contains(records.String(), raw) {
					t.Error("record leaked run secret")
				}
				facts, ok := procexec.ResultOf(err)
				if !ok {
					t.Fatal("runtime error lost process facts")
				}
				if (mode == "exit" || mode == "protocol") && facts.Facts()["exit_code"] != 3 {
					t.Errorf("exit code = %v", facts.Facts()["exit_code"])
				}
				if mode == "exit" && api == "claude" {
					var cause *osexec.ExitError
					if !errors.As(err, &cause) {
						t.Error("lost exit error cause")
					}
				}
				if mode == "ceiling" && !errors.Is(err, procexec.ErrOutputLimitExceeded) {
					t.Error("lost output limit identity")
				}
				if mode == "timeout" && api == "codex" && !errors.Is(err, context.DeadlineExceeded) {
					t.Error("lost deadline identity")
				}
			})
		}
	}
}
