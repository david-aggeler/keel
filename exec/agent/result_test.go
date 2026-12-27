package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// nativeRun runs the native adapter with the Request the facade derives from
// validRequest(cli).
func nativeRun(t *testing.T, cli, bin string) (any, error) {
	t.Helper()
	ctx := context.Background()
	switch cli {
	case "claude":
		return claude.Run(ctx, claude.Request{Prompt: "hi", Bin: bin, MaxTurns: 4, Timeout: time.Minute, PermissionMode: claude.PermissionModeBypassPermissions})
	case "codex":
		return codex.Run(ctx, codex.Request{Prompt: "hi", Bin: bin, Timeout: time.Minute, ExtraArgs: []string{"--dangerously-bypass-approvals-and-sandbox"}})
	case "agy":
		return agy.Run(ctx, agy.Request{Prompt: "hi", Bin: bin, Timeout: time.Minute, Mode: agy.ModeAuto})
	}
	panic(cli)
}

// terminalRaw is the terminal event the native adapter decoded.
func terminalRaw(t *testing.T, native any) []byte {
	t.Helper()
	switch r := native.(type) {
	case *claude.Result:
		if r.Final != nil {
			return r.Final.Raw
		}
	case *codex.Result:
		if r.LastEvent != nil {
			return r.LastEvent.Raw
		}
	case *agy.Result:
		if r.Final != nil {
			return r.Final.Raw
		}
	}
	t.Fatalf("native %T has no terminal event", native)
	return nil
}

// TestRun_FailureMatchesNativeAdapter: a stream whose terminal event reports
// failure gives the same error through the facade as through the native
// adapter, and Result.Native is the native Result with the same terminal
// event.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1119)
func TestRun_FailureMatchesNativeAdapter(t *testing.T) {
	codexFailed := preflightstub.Drain + "\n" + preflightstub.Write(codexOK1) + "\n" +
		preflightstub.Write(`{"type":"turn.failed","error":{"message":"stub turn failed"}}`) + "\n"
	bodies := map[string]string{
		"claude": replayBody(t, "claude", "interrupt"),
		"codex":  codexFailed,
		"agy":    replayBody(t, "agy", "interrupt"),
	}
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			s := newStub(t, cli, defaultStub(cli), bodies[cli])
			native, nativeErr := nativeRun(t, cli, s.bin)
			if nativeErr == nil {
				t.Fatal("native Run returned nil error; the terminal event reports failure")
			}
			res, err := newAgent(cli, agent.Config{Bin: s.bin}).Run(context.Background(), validRequest(cli))
			if err == nil || res == nil {
				t.Fatalf("facade Run = %v, %v; want a Result and an error", res, err)
			}
			if !strings.HasPrefix(err.Error(), "keel/exec/agent:") || !strings.HasSuffix(err.Error(), nativeErr.Error()) {
				t.Errorf("facade err = %q; want keel/exec/agent: wrapping %q", err, nativeErr)
			}
			for _, class := range []error{procexec.ErrAuthFailed, procexec.ErrLimitReached, procexec.ErrOutputLimitExceeded, context.Canceled, context.DeadlineExceeded} {
				if errors.Is(err, class) != errors.Is(nativeErr, class) {
					t.Errorf("errors.Is(%v): facade %v, native %v", class, errors.Is(err, class), errors.Is(nativeErr, class))
				}
			}
			fr, ok1 := procexec.ResultOf(err)
			nr, ok2 := procexec.ResultOf(nativeErr)
			if ok1 != ok2 || fr.ExitCode != nr.ExitCode {
				t.Errorf("ResultOf: facade %v/%d, native %v/%d", ok1, fr.ExitCode, ok2, nr.ExitCode)
			}
			if !bytes.Equal(terminalRaw(t, res.Native), terminalRaw(t, native)) {
				t.Errorf("Native terminal event differs:\nfacade %s\nnative %s", terminalRaw(t, res.Native), terminalRaw(t, native))
			}
			switch n := res.Native.(type) {
			case *claude.Result:
				d := native.(*claude.Result)
				if n.IsError != d.IsError || n.Text != d.Text || n.Turns != d.Turns {
					t.Errorf("claude Native %+v, direct %+v", n, d)
				}
			case *agy.Result:
				d := native.(*agy.Result)
				if n.Status != d.Status || n.FinishedReason != d.FinishedReason || n.Text != d.Text {
					t.Errorf("agy Native status %s/%s, direct %s/%s", n.Status, n.FinishedReason, d.Status, d.FinishedReason)
				}
			case *codex.Result:
				if n.ThreadID != native.(*codex.Result).ThreadID {
					t.Errorf("codex ThreadID differs")
				}
			default:
				t.Fatalf("Native is %T", res.Native)
			}
		})
	}
}

// TestRun_ResultMapsRecordedSuccess: over the recorded successful runs the
// facade Result carries the fields the native adapter decoded and the Usage
// of the mapping table. Expected values are read off the recordings.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1172)
func TestRun_ResultMapsRecordedSuccess(t *testing.T) {
	rows := []struct {
		cli       string
		text      string
		sessionID string
		usage     agent.Usage
		cost      *float64
		events    int
	}{
		// claude: input 2, cache_creation 7295, cache_read 11901, output 4, thinking 0.
		{"claude", "OK", "<id>", agent.Usage{Input: 2, Output: 4, CacheRead: 11901, CacheCreation: 7295}, ptr(0.0015802100000000003), 6},
		// codex: input 11989 with 9600 cached and 0 written: Input 2389.
		{"codex", "OK", "<id>", agent.Usage{Input: 2389, Output: 5, CacheRead: 9600}, nil, 4},
		// agy: input 13462, output 21, thinking 19, cache_read 0.
		{"agy", "OK\n", "<id>", agent.Usage{Input: 13462, Output: 21, Reasoning: 19}, nil, 5},
	}
	for _, row := range rows {
		t.Run(row.cli, func(t *testing.T) {
			s := newStub(t, row.cli, defaultStub(row.cli), replayBody(t, row.cli, "success"))
			var seen []agent.Event
			req := validRequest(row.cli)
			req.OnEvent = func(e agent.Event) { seen = append(seen, e) }
			res, err := newAgent(row.cli, agent.Config{Bin: s.bin}).Run(context.Background(), req)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if res.Text != row.text || res.SessionID != row.sessionID {
				t.Errorf("Text %q SessionID %q; want %q %q", res.Text, res.SessionID, row.text, row.sessionID)
			}
			if res.Usage != row.usage {
				t.Errorf("Usage = %+v, want %+v", res.Usage, row.usage)
			}
			if (res.CostUSD == nil) != (row.cost == nil) || (res.CostUSD != nil && *res.CostUSD != *row.cost) {
				t.Errorf("CostUSD = %v, want %v", res.CostUSD, row.cost)
			}
			if res.StructuredOutput != nil {
				t.Errorf("StructuredOutput = %s, want nil", res.StructuredOutput)
			}
			if len(res.Events) != row.events || len(seen) != row.events {
				t.Errorf("Events %d, OnEvent %d; want %d", len(res.Events), len(seen), row.events)
			}
			var native []agent.Event
			var pf procexec.PreflightResult
			switch n := res.Native.(type) {
			case *claude.Result:
				pf = n.Preflight
				for _, e := range n.Events {
					native = append(native, agent.Event{Type: e.Type, Raw: e.Raw})
				}
			case *codex.Result:
				pf = n.Preflight
				for _, e := range n.Events {
					native = append(native, agent.Event{Type: e.Type, Raw: e.Raw})
				}
			case *agy.Result:
				pf = n.Preflight
				for _, e := range n.Events {
					native = append(native, agent.Event{Type: e.Type, Raw: e.Raw})
				}
			default:
				t.Fatalf("Native is %T", res.Native)
			}
			if len(native) != len(res.Events) {
				t.Fatalf("native events %d, facade %d", len(native), len(res.Events))
			}
			for i := range native {
				if native[i].Type != res.Events[i].Type || !bytes.Equal(native[i].Raw, res.Events[i].Raw) || seen[i].Type != native[i].Type {
					t.Errorf("event %d differs", i)
				}
			}
			if pf.Auth != res.Preflight.Auth || pf.CatalogSize != res.Preflight.CatalogSize || pf.CLIVersion != res.Preflight.CLIVersion || res.Preflight.Auth != procexec.AuthStateOK {
				t.Errorf("Preflight = %+v, native %+v", res.Preflight, pf)
			}
			if res.Process.ExitCode != 0 {
				t.Errorf("Process.ExitCode = %d, want 0", res.Process.ExitCode)
			}
		})
	}
}

func ptr(f float64) *float64 { return &f }

// TestRun_CodexUsageExcludesCachedInput: the codex Usage rule of
// keel/requirement-232 on the figure keel/ac-1172 names.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1172)
func TestRun_CodexUsageExcludesCachedInput(t *testing.T) {
	body := preflightstub.Drain + "\n" + preflightstub.Write(codexOK1) + "\n" + preflightstub.Write(codexOK2) + "\n" +
		preflightstub.Write(`{"type":"turn.completed","usage":{"input_tokens":41799,"cached_input_tokens":37294,"cache_write_input_tokens":0,"output_tokens":120,"reasoning_output_tokens":64}}`) + "\n"
	s := newStub(t, "codex", defaultStub("codex"), body)
	res, err := agent.NewCodex(agent.Config{Bin: s.bin}).Run(context.Background(), validRequest("codex"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := agent.Usage{Input: 4505, CacheRead: 37294, Output: 120, Reasoning: 64}
	if res.Usage != want {
		t.Errorf("Usage = %+v, want %+v", res.Usage, want)
	}
	// A cache write is its own class and leaves Input.
	body = strings.Replace(body, `"cache_write_input_tokens":0`, `"cache_write_input_tokens":500`, 1)
	s = newStub(t, "codex", defaultStub("codex"), body)
	res, err = agent.NewCodex(agent.Config{Bin: s.bin}).Run(context.Background(), validRequest("codex"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Usage.Input != 4005 || res.Usage.CacheCreation != 500 {
		t.Errorf("Usage = %+v; want Input 4005 and CacheCreation 500", res.Usage)
	}
}

// TestRun_UsageMapsEveryCell: every Usage cell of the mapping table of
// keel/requirement-232 for claude and agy, on streams where each source
// field is non-zero and distinct, so a dropped cell or a wrong source field fails.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1172)
func TestRun_UsageMapsEveryCell(t *testing.T) {
	claudeStream := `{"type":"result","subtype":"success","is_error":false,"result":"OK","num_turns":1,"session_id":"s-1","total_cost_usd":0.25,` +
		`"usage":{"input_tokens":11,"output_tokens":22,"cache_read_input_tokens":33,"cache_creation_input_tokens":44,"output_tokens_details":{"thinking_tokens":55}}}`
	s := newStub(t, "claude", defaultStub("claude"), preflightstub.Write(claudeStream)+"\n")
	res, err := agent.NewClaude(agent.Config{Bin: s.bin}).Run(context.Background(), validRequest("claude"))
	if err != nil {
		t.Fatalf("claude Run: %v", err)
	}
	if want := (agent.Usage{Input: 11, Output: 22, CacheRead: 33, CacheCreation: 44, Reasoning: 55}); res.Usage != want {
		t.Errorf("claude Usage = %+v, want %+v", res.Usage, want)
	}

	agyStream := `{"event":"result","result":{"conversation_id":"c-1","status":"SUCCESS","response":"OK","num_turns":1,` +
		`"usage":{"input_tokens":11,"output_tokens":22,"thinking_tokens":55,"cache_read_tokens":33,"total_tokens":33}}}`
	s = newStub(t, "agy", defaultStub("agy"), preflightstub.Write(agyStream)+"\n")
	res, err = agent.NewAgy(agent.Config{Bin: s.bin}).Run(context.Background(), validRequest("agy"))
	if err != nil {
		t.Fatalf("agy Run: %v", err)
	}
	if want := (agent.Usage{Input: 11, Output: 22, CacheRead: 33, Reasoning: 55}); res.Usage != want {
		t.Errorf("agy Usage = %+v, want %+v", res.Usage, want)
	}
}

// TestRun_LimitPrecedence: Result.Limit is the post-run read for codex, the
// last in-run state for claude, and Result.Preflight.Limit for agy.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1172)
func TestRun_LimitPrecedence(t *testing.T) {
	// codex: the post-run read reports 77 percent, the Preflight 5 percent.
	st := preflightstub.Codex()
	st.PostRun = preflightstub.CodexPostRun(`{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":77,"windowDurationMins":10080,"resetsAt":1798929129},"secondary":null}}}`)
	s := newStub(t, "codex", st, okBody("codex"))
	res, err := agent.NewCodex(agent.Config{Bin: s.bin}).Run(context.Background(), validRequest("codex"))
	if err != nil {
		t.Fatalf("codex Run: %v", err)
	}
	if !res.Limit.Reported || res.Limit.UsedFraction != 0.77 || res.Preflight.Limit.UsedFraction != 0.05 {
		t.Errorf("codex Limit %+v, Preflight.Limit %+v; want the post-run 0.77 over the Preflight 0.05", res.Limit, res.Preflight.Limit)
	}
	// claude: the recorded success has one rate_limit_event at 0.36.
	s = newStub(t, "claude", defaultStub("claude"), replayBody(t, "claude", "success"))
	res, err = agent.NewClaude(agent.Config{Bin: s.bin}).Run(context.Background(), validRequest("claude"))
	if err != nil {
		t.Fatalf("claude Run: %v", err)
	}
	if !res.Limit.Reported || res.Limit.UsedFraction != 0.36 || !res.Limit.ResetsAt.Equal(time.Unix(1798416000, 0)) {
		t.Errorf("claude Limit = %+v; want the in-run 0.36 resetting at 1798416000", res.Limit)
	}
	// agy: no in-run state; the Preflight's limit (Gemini 5h window, 0.2
	// used) for a Gemini model.
	s = newStub(t, "agy", defaultStub("agy"), okBody("agy"))
	req := validRequest("agy")
	req.Model = "gemini-4-neon-high"
	res, err = agent.NewAgy(agent.Config{Bin: s.bin}).Run(context.Background(), req)
	if err != nil {
		t.Fatalf("agy Run: %v", err)
	}
	if !res.Limit.Reported || res.Limit != res.Preflight.Limit || res.Limit.UsedFraction < 0.19 || res.Limit.UsedFraction > 0.21 {
		t.Errorf("agy Limit %+v, Preflight.Limit %+v; want the Preflight limit at 0.2", res.Limit, res.Preflight.Limit)
	}
}

// TestRun_DenialsCarryToolAndRaw: a recorded denial reaches Result.Denials
// with the tool name and the verbatim entry.
//
// DHF-TEST: keel/requirement-232 (keel/ac-1172)
func TestRun_DenialsCarryToolAndRaw(t *testing.T) {
	rows := []struct {
		cli, tool, rawHas string
	}{
		{"claude", "Bash", `"tool_name":"Bash"`},
		{"agy", "Bash", `{"action":"command","display_name":"Bash"}`},
	}
	for _, row := range rows {
		t.Run(row.cli, func(t *testing.T) {
			s := newStub(t, row.cli, defaultStub(row.cli), replayBody(t, row.cli, "denied_action"))
			res, err := newAgent(row.cli, agent.Config{Bin: s.bin}).Run(context.Background(), validRequest(row.cli))
			if err == nil || res == nil {
				t.Fatalf("Run = %v, %v; a denial fails the run and the Result comes with the error", res, err)
			}
			if len(res.Denials) != 1 || res.Denials[0].Tool != row.tool || !strings.Contains(string(res.Denials[0].Raw), row.rawHas) {
				t.Fatalf("Denials = %+v; want one %s denial carrying %s", res.Denials, row.tool, row.rawHas)
			}
			if !json.Valid(res.Denials[0].Raw) {
				t.Errorf("Raw %s is not one JSON value", res.Denials[0].Raw)
			}
		})
	}
	// claude: Raw is the verbatim permission_denials entry.
	s := newStub(t, "claude", defaultStub("claude"), replayBody(t, "claude", "denied_action"))
	res, _ := agent.NewClaude(agent.Config{Bin: s.bin}).Run(context.Background(), validRequest("claude"))
	if res == nil || len(res.Denials) != 1 || !strings.HasPrefix(string(res.Denials[0].Raw), `{"tool_name":"Bash","tool_use_id":"<id>","tool_input":{"command":"<string>"`) {
		t.Fatalf("claude Denials = %+v; want the verbatim entry", res)
	}
}

// TestRun_AgyStructuredOutput: agy declares structured_output; JSONSchema
// reaches the CLI and Result.StructuredOutput carries the answer.
//
// DHF-TEST: keel/requirement-232
func TestRun_AgyStructuredOutput(t *testing.T) {
	body := preflightstub.Write(`{"event":"result","result":{"conversation_id":"c-1","status":"SUCCESS","response":"{}","num_turns":1,"structured_output":{"answer":42}}}`) + "\n"
	s := newStub(t, "agy", defaultStub("agy"), body)
	req := validRequest("agy")
	req.JSONSchema = `{"type":"object"}`
	req.AllowedTools = []string{"read_file"}
	res, err := agent.NewAgy(agent.Config{Bin: s.bin}).Run(context.Background(), req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if string(res.StructuredOutput) != `{"answer":42}` || res.SessionID != "c-1" {
		t.Errorf("StructuredOutput %s SessionID %q; want {\"answer\":42} c-1", res.StructuredOutput, res.SessionID)
	}
	if runs := s.runArgs(t); len(runs) != 1 || !strings.Contains(runs[0], `--json-schema {"type":"object"}`) || !strings.Contains(runs[0], "read_file") {
		t.Errorf("run argv = %q; want --json-schema and the allow list", runs)
	}
}

// TestRun_ClaudePassesTurnLimitAndAllowList: claude declares turn_limit and
// tool_allow_list; MaxTurns and AllowedTools reach its argv.
//
// DHF-TEST: keel/requirement-232
func TestRun_ClaudePassesTurnLimitAndAllowList(t *testing.T) {
	s := newStub(t, "claude", defaultStub("claude"), okBody("claude"))
	req := validRequest("claude")
	req.AllowedTools = []string{"Read"}
	if _, err := agent.NewClaude(agent.Config{Bin: s.bin}).Run(context.Background(), req); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if runs := s.runArgs(t); len(runs) != 1 || !strings.Contains(runs[0], "--max-turns 4") || !strings.Contains(runs[0], "--allowedTools Read") {
		t.Errorf("run argv = %q; want --max-turns 4 and --allowedTools Read", runs)
	}
}
