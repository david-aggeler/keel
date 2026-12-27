package exec_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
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
func TestStartupErrorsMaskRunSecrets(t *testing.T) {
	for _, api := range []string{"exec", "claude", "codex"} {
		for _, location := range []string{"program", "directory"} {
			for _, source := range []string{"env", "stdin"} {
				if api != "exec" && source == "stdin" {
					continue
				} // Adapters own their input streams.
				t.Run(api+"/"+location+"/"+source, func(t *testing.T) {
					const raw = "opaque-canary-48291376"
					missing := filepath.Join(t.TempDir(), raw)
					program, dir := missing, ""
					if location == "directory" {
						program, dir = "/bin/sh", missing
					}
					var records strings.Builder
					logger := slog.New(slog.NewTextHandler(&records, &slog.HandlerOptions{Level: slog.LevelDebug}))
					env := procexec.NewEnv()
					req := procexec.Request{Program: program, Dir: dir, Env: env, Logger: logger}
					label := "TOKEN"
					if source == "env" {
						env.SetSecret(label, secret.New(raw))
					} else {
						s := secret.New(raw)
						req.SecretStdin = &s
						label = "stdin"
					}
					var err error
					switch api {
					case "exec":
						var p *procexec.Process
						p, err = procexec.Start(context.Background(), req)
						if p != nil {
							t.Fatal("failed start returned process")
						}
					case "claude":
						_, err = claude.Run(context.Background(), claude.Request{PermissionMode: claude.PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Bin: program, Dir: dir, Prompt: "x", Env: env, Logger: logger})
					case "codex":
						_, err = codex.Run(context.Background(), codex.Request{Timeout: time.Minute, Bin: program, Dir: dir, Prompt: "x", Env: env, Logger: logger})
					}
					if err == nil {
						t.Fatal("start succeeded")
					}
					marker := "[REDACTED:" + label + "]"
					// An adapter starts its child in its own process group
					// (keel/requirement-237); a failed chdir is then reported as
					// fork/exec of the program, with no directory to mask.
					if strings.Contains(err.Error(), raw) || ((api == "exec" || location != "directory") && !strings.Contains(err.Error(), marker)) {
						t.Errorf("returned error is not masked: %s", err)
					}
					if strings.Contains(records.String(), raw) {
						t.Error("record leaked secret")
					}
					for _, event := range []string{"process_start", "process_end"} {
						found := false
						for _, line := range strings.Split(records.String(), "\n") {
							if strings.Contains(line, "event_type="+event) {
								found = true
								// Lifecycle records carry the program and working directory.
								if !strings.Contains(line, marker) {
									t.Errorf("%s missing marker: %s", event, line)
								}
							}
						}
						if !found {
							t.Errorf("missing %s", event)
						}
					}
					var cause *os.PathError
					if !errors.Is(err, os.ErrNotExist) || !errors.As(err, &cause) {
						t.Errorf("start cause lost: %v", err)
					}
					if _, ok := procexec.ResultOf(err); ok {
						t.Error("failed start has run facts")
					}
				})
			}
		}
	}
}
