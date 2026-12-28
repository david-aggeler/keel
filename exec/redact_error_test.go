package exec_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-242, keel/ac-1210
func TestProcessRedactError(t *testing.T) {
	const raw = "db-pw-0123456789"
	p, err := procexec.Start(context.Background(), procexec.Request{Program: "/bin/sh", Args: []string{"-c", "exit 0"}, Env: procexec.NewEnv().SetSecret("DB_PW", secret.New(raw))})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = p.Wait() }()
	r, ok := any(p).(interface{ RedactError(error) error })
	if !ok {
		t.Fatal("Process.RedactError is missing")
	}
	if r.RedactError(nil) != nil {
		t.Fatal("nil changed")
	}
	clean := errors.New("clean")
	if r.RedactError(clean) != clean {
		t.Fatal("clean identity lost")
	}
	original := fmt.Errorf("connect %s: %w", raw, fs.ErrPermission)
	w := r.RedactError(original)
	if w.Error() != "connect [REDACTED:DB_PW]: permission denied" || !errors.Is(w, fs.ErrPermission) {
		t.Fatalf("run engine: %v", w)
	}
}

// DHF-TEST: keel/requirement-242, keel/ac-1210
func TestAdaptersRedactError(t *testing.T) {
	const raw = "db-pw-0123456789"
	for _, name := range []string{"claude", "codex", "agy", "agy-session"} {
		t.Run(name, func(t *testing.T) {
			logger := errorEngineLogger{logging.Discard(), redact.Default()}
			if logger.Redactor().RedactString(raw) != raw {
				t.Fatal("request logger knows secret")
			}
			bin := retentionStub(t, "printf '%s\\n' \"$DB_PW\" >&2\nexit 3\n")
			env := procexec.NewEnv().Inherit("PATH").SetSecret("DB_PW", secret.New(raw))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var err error
			switch name {
			case "claude":
				_, err = claude.Run(ctx, claude.Request{PermissionMode: claude.PermissionModeDontAsk, MaxTurns: 4, Timeout: 5 * time.Second, Prompt: "x", Bin: bin, Env: env, Logger: logger})
			case "codex":
				_, err = codex.Run(ctx, codex.Request{Timeout: 5 * time.Second, Prompt: "x", Bin: bin, Env: env, Logger: logger})
			case "agy":
				_, err = agy.Run(ctx, agy.Request{Mode: agy.ModeAcceptEdits, Timeout: 5 * time.Second, Prompt: "x", Bin: bin, Env: env, Logger: logger})
			case "agy-session":
				s, startErr := agy.StartSession(ctx, agy.SessionRequest{Mode: agy.ModeAcceptEdits, Bin: bin, Env: env, Logger: logger})
				if startErr != nil {
					t.Fatal(startErr)
				}
				_, err = s.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "[REDACTED:DB_PW]") {
				t.Fatalf("missing run label: %v", err)
			}
			for i := 0; i+8 <= len(raw); i++ {
				if strings.Contains(err.Error(), raw[i:i+8]) {
					t.Fatal("secret fragment exposed")
				}
			}
			result, ok := procexec.ResultOf(err)
			if !ok || result.ExitCode != 3 {
				t.Fatalf("result=%+v ok=%v err=%v", result, ok, err)
			}
			if logger.Redactor().RedactString(raw) != raw {
				t.Fatal("request logger mutated")
			}
		})
	}
}

type errorEngineLogger struct {
	*slog.Logger
	engine *redact.Engine
}

func (l errorEngineLogger) Redactor() *redact.Engine { return l.engine }

// DHF-TEST: keel/requirement-242, keel/ac-1211
func TestStartRedactError(t *testing.T) {
	engine, err := redact.NewBuilder().AddSecret("start", secret.New("start-secret-0123")).Build()
	if err != nil {
		t.Fatal(err)
	}
	p, err := procexec.Start(context.Background(), procexec.Request{Program: "/nonexistent/start-secret-0123/tool", Logger: errorEngineLogger{logging.Discard(), engine}})
	if p != nil || err == nil || !strings.HasPrefix(err.Error(), "keel/exec: start ") || strings.Contains(err.Error(), "start-secret-0123") || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("p=%v err=%v", p, err)
	}
}
