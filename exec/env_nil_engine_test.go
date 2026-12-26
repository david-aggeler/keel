package exec_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

type nilEngineLogger struct{ *slog.Logger }

func (nilEngineLogger) Redactor() *redact.Engine { return nil }

type nilEngineHandler struct{ slog.Handler }

func (nilEngineHandler) Redactor() *redact.Engine { return nil }

// DHF-TEST: keel/requirement-211, keel/ac-995
func TestEnvironmentNilLoggerEngine(t *testing.T) {
	for _, surface := range []string{"logger", "handler"} {
		for _, source := range []string{"env", "stdin"} {
			t.Run(surface+"/"+source, func(t *testing.T) {
				const raw = "opaque-canary-48291376"
				var records strings.Builder
				h := nilEngineHandler{slog.NewTextHandler(&records, &slog.HandlerOptions{Level: slog.LevelDebug})}
				l := nilEngineLogger{slog.New(h)}
				req := procexec.Request{
					Program: "/bin/sh",
					Args:    []string{"-c", "printf '%s\\n' \"$1\"; printf '%s\\n' \"$1\" >&2; exit 3", "stub", raw},
					Env:     procexec.NewEnv(), Logger: l,
				}
				if surface == "handler" {
					req.Logger = l.Logger
				}
				label := "TOKEN"
				if source == "env" {
					req.Env.SetSecret("TOKEN", secret.New(raw))
				} else {
					s := secret.New(raw)
					req.SecretStdin = &s
					label = "stdin"
				}
				p, err := procexec.Start(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				_, err = p.Wait()
				if err == nil {
					t.Fatal("expected child failure")
				}
				if strings.Contains(records.String(), raw) || strings.Contains(err.Error(), raw) {
					t.Fatal("run secret leaked")
				}
				marker := "[REDACTED:" + label + "]"
				for _, event := range []string{"process_start", "process_output", "process_output_tail", "process_end"} {
					found := false
					for _, line := range strings.Split(records.String(), "\n") {
						if strings.Contains(line, "event_type="+event) {
							found = true
							if !strings.Contains(line, marker) {
								t.Fatalf("%s missing marker", event)
							}
						}
					}
					if !found {
						t.Fatalf("missing %s", event)
					}
				}
				if p.RedactString(raw) != marker {
					t.Fatal("run engine missing secret")
				}
				if l.Redactor() != nil || h.Redactor() != nil {
					t.Fatal("caller engine changed")
				}
				if redact.Default().RedactString(raw) != raw {
					t.Fatal("secret escaped into default engine")
				}
			})
		}
	}
}
