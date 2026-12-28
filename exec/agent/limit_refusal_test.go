package agent_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agent"
	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
)

// DHF-TEST: keel/requirement-235 (keel/ac-1202)
func TestLimitRefusalCarriesWindows(t *testing.T) {
	r1 := time.Date(2027, 1, 3, 10, 12, 12, 0, time.UTC)
	r2 := r1.Add(24 * time.Hour)
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			st := defaultStub(cli)
			model, body := "", ""
			var want []procexec.LimitWindow
			switch cli {
			case "claude":
				model = "opus"
				st.Steps = []string{preflightstub.Read, preflightstub.Write(preflightstub.ClaudeInit), preflightstub.Read, preflightstub.Write(`{"type":"control_response","response":{"subtype":"success","request_id":"r1","response":{"rate_limits_available":true,"rate_limits":{"limits":[{"kind":"scoped","percent":100,"scope":{"model":{"display_name":"Opus"}},"resets_at":"2027-01-03T10:12:12Z"},{"kind":"second","percent":100,"resets_at":"2027-01-04T10:12:12Z"}],"extra_usage":{"is_enabled":false}}}}}`)}
				want = []procexec.LimitWindow{{Name: "scoped", Scope: "Opus", UsedFraction: 1, ResetsAt: r1}, {Name: "second", UsedFraction: 1, ResetsAt: r2}}
				body = `limit window "scoped" (scope "Opus") is at 100%: keel/exec: executor usage limit reached`
			case "codex":
				st.Steps = preflightstub.CodexSteps(`{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1798971132},"secondary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":1799057532}}}}`, preflightstub.CodexModels)
				want = []procexec.LimitWindow{{Name: "primary", UsedFraction: 1, Window: 5 * time.Hour, ResetsAt: r1}, {Name: "secondary", UsedFraction: 1, Window: 168 * time.Hour, ResetsAt: r2}}
				body = `limit window "primary" is at 100%: keel/exec: executor usage limit reached`
			case "agy":
				model = "gemini-4-hydrogen-low"
				usage := strings.ReplaceAll(preflightstub.AgyUsage, `"remaining_fraction":0.9`, `"remaining_fraction":0`)
				usage = strings.ReplaceAll(usage, `"remaining_fraction":0.8`, `"remaining_fraction":0`)
				usage = strings.ReplaceAll(usage, "2026-12-27T17:15:01Z", "2027-01-04T10:12:12Z")
				st.AgyUsage = []string{preflightstub.Write(usage)}
				want = []procexec.LimitWindow{{Name: "Weekly Limit Remaining", Scope: "Gemini Models", UsedFraction: 1, Window: 168 * time.Hour, ResetsAt: r1}, {Name: "Five Hour Limit Remaining", Scope: "Gemini Models", UsedFraction: 1, Window: 5 * time.Hour, ResetsAt: r2}}
				body = `limit window "Weekly Limit Remaining" (scope "Gemini Models") is at 100%: keel/exec: executor usage limit reached`
			}
			for _, entry := range []string{"native", "facade", "session"} {
				if entry == "session" && cli != "agy" {
					continue
				}
				t.Run(entry, func(t *testing.T) {
					s := newStub(t, cli, st, "exit 99\n")
					ctx := context.Background()
					var err error
					switch entry {
					case "facade":
						req := validRequest(cli)
						req.Model = model
						res, e := newAgent(cli, agent.Config{Bin: s.bin}).Run(ctx, req)
						err = e
						if res != nil {
							t.Fatal("non-nil Result")
						}
					case "session":
						res, e := agy.StartSession(ctx, agy.SessionRequest{Bin: s.bin, Model: model, Mode: agy.ModeAuto})
						err = e
						if res != nil {
							_, _ = res.Close()
							t.Fatal("non-nil Session")
						}
					default:
						switch cli {
						case "claude":
							res, e := claude.Run(ctx, claude.Request{Bin: s.bin, Model: model, Prompt: "hi", MaxTurns: 4, Timeout: time.Minute, PermissionMode: claude.PermissionModeDontAsk})
							err = e
							if res != nil {
								t.Fatal("non-nil Result")
							}
						case "codex":
							res, e := codex.Run(ctx, codex.Request{Bin: s.bin, Model: model, Prompt: "hi", Timeout: time.Minute})
							err = e
							if res != nil {
								t.Fatal("non-nil Result")
							}
						case "agy":
							res, e := agy.Run(ctx, agy.Request{Bin: s.bin, Model: model, Prompt: "hi", Timeout: time.Minute, Mode: agy.ModeAuto})
							err = e
							if res != nil {
								t.Fatal("non-nil Result")
							}
						}
					}
					if len(s.runArgs(t)) != 0 {
						t.Fatal("run process started")
					}
					if !errors.Is(err, procexec.ErrLimitReached) {
						t.Fatalf("error = %v", err)
					}
					if entry == "native" && err.Error() != "keel/exec/"+cli+": preflight: "+body {
						t.Fatalf("text = %q", err)
					}
					var le *procexec.LimitReachedError
					if !errors.As(err, &le) {
						t.Fatalf("errors.As *exec.LimitReachedError = false; error = %v", err)
					}
					if le.Error() != body {
						t.Fatalf("body = %q", le)
					}
					if !reflect.DeepEqual(le.Windows, want) {
						t.Fatalf("Windows = %+v; want %+v", le.Windows, want)
					}
				})
			}
		})
	}
}
