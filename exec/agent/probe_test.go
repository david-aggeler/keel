package agent_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agent"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
)

// The probe tests force the inference_probe declaration through the
// package-internal test hook; none runs in parallel.

// The recipe constants of keel/requirement-236, stated here from the record,
// not read from the implementation.
const (
	recipePrompt = "Reply with the two words: hello world"
	codexLuna    = "gpt-5.6-luna"
)

// declareProbe forces the inference_probe declaration of every agent for
// the test.
func declareProbe(t *testing.T, declared bool) {
	t.Helper()
	for _, cli := range agentNames {
		t.Cleanup(agent.SetInferenceProbeDeclared(cli, declared))
	}
}

// prober returns the InferenceProber of the agent cli over bin.
func prober(t *testing.T, cli string, cfg agent.Config) agent.InferenceProber {
	t.Helper()
	p, ok := newAgent(cli, cfg).(agent.InferenceProber)
	if !ok {
		t.Fatalf("%s agent does not implement agent.InferenceProber", cli)
	}
	return p
}

// probeStub is the verified-version, valid-login stub of cli whose catalog
// lists the recipe model. The default codex catalog does not list
// gpt-5.6-luna.
func probeStub(cli string) preflightstub.Stub {
	st := defaultStub(cli)
	if cli == "codex" {
		st.Steps = preflightstub.CodexSteps(preflightstub.CodexRateLimits, `{"id":3,"result":{"data":[{"id":"gpt-6.3-astra"},{"id":"`+codexLuna+`"}],"nextCursor":null}}`)
	}
	return st
}

// probeReply is the successful run stream of cli: the answer "hello world",
// 821 input and 5 output tokens; claude reports total_cost_usd 0.0002.
func probeReply(cli string) string {
	switch cli {
	case "claude":
		return preflightstub.Write(`{"type":"result","subtype":"success","is_error":false,"result":"hello world","num_turns":1,"session_id":"s-1","total_cost_usd":0.0002,"usage":{"input_tokens":821,"output_tokens":5}}`) + "\n"
	case "codex":
		return preflightstub.Write(`{"type":"thread.started","thread_id":"t-1"}`) + "\n" +
			preflightstub.Write(`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"hello world"}}`) + "\n" +
			preflightstub.Write(`{"type":"turn.completed","usage":{"input_tokens":821,"cached_input_tokens":0,"output_tokens":5,"reasoning_output_tokens":0}}`) + "\n"
	case "agy":
		return preflightstub.Write(`{"event":"result","result":{"conversation_id":"c-1","status":"SUCCESS","response":"hello world","num_turns":1,"usage":{"input_tokens":821,"output_tokens":5}}}`) + "\n"
	}
	panic(cli)
}

// recordingBody records the argv (one argument per line), the environment,
// the working directory and its entry count, stdin, and a copy of the codex
// model_instructions_file into rec, then prints the reply of cli.
func recordingBody(cli, rec string) string {
	q := preflightstub.Quote
	return "printf '%s\\n' \"$@\" > " + q(filepath.Join(rec, "argv")) + "\n" +
		"env > " + q(filepath.Join(rec, "env")) + "\n" +
		"pwd > " + q(filepath.Join(rec, "cwd")) + "\n" +
		"ls -A | wc -l > " + q(filepath.Join(rec, "entries")) + "\n" +
		"for a in \"$@\"; do case \"$a\" in model_instructions_file=*) f=${a#model_instructions_file=}; f=${f#\\\"}; f=${f%\\\"}; cp \"$f\" " + q(filepath.Join(rec, "instructions")) + ";; esac; done\n" +
		"cat > " + q(filepath.Join(rec, "stdin")) + "\n" +
		probeReply(cli)
}

func readRec(t *testing.T, rec, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(rec, name))
	if err != nil {
		t.Fatalf("recorded %s: %v", name, err)
	}
	return string(data)
}

// TestInferenceProber_AdaptersImplementAgentDoesNotEmbed: the agents of
// NewClaude, NewCodex and NewAgy implement InferenceProber, and the Agent
// interface type has no ProbeInference method.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1140)
func TestInferenceProber_AdaptersImplementAgentDoesNotEmbed(t *testing.T) {
	for _, a := range []agent.Agent{agent.NewClaude(agent.Config{}), agent.NewCodex(agent.Config{}), agent.NewAgy(agent.Config{})} {
		if _, ok := a.(agent.InferenceProber); !ok {
			t.Errorf("%s agent does not implement agent.InferenceProber", a.Name())
		}
	}
	at := reflect.TypeFor[agent.Agent]()
	if _, has := at.MethodByName("ProbeInference"); has {
		t.Fatal("agent.Agent has a ProbeInference method; it must not embed InferenceProber")
	}
	pt := reflect.TypeFor[agent.InferenceProber]()
	if pt.NumMethod() != 1 || pt.Method(0).Name != "ProbeInference" {
		t.Fatalf("InferenceProber methods = %d; want exactly ProbeInference", pt.NumMethod())
	}
	if agent.InferenceProbeTimeout.Minutes() != 2 {
		t.Fatalf("InferenceProbeTimeout = %s, want 2m", agent.InferenceProbeTimeout)
	}
}

// TestProbeInference_UndeclaredIsRefusedBeforeAnyProcess: with the hook set
// to not declared and a stub whose Preflight would pass, ProbeInference
// returns ErrUnsupported naming inference_probe, and neither the Preflight
// nor the run starts.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1141)
func TestProbeInference_UndeclaredIsRefusedBeforeAnyProcess(t *testing.T) {
	declareProbe(t, false)
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			s := newStub(t, cli, probeStub(cli), probeReply(cli))
			a := newAgent(cli, agent.Config{Bin: s.bin})
			if a.Capabilities().Has(agent.CapabilityInferenceProbe) {
				t.Fatal("hook set to not declared, but Capabilities has inference_probe")
			}
			_, err := prober(t, cli, agent.Config{Bin: s.bin}).ProbeInference(context.Background())
			if !errors.Is(err, agent.ErrUnsupported) || !strings.Contains(err.Error(), "inference_probe") {
				t.Fatalf("err = %v; want ErrUnsupported naming inference_probe", err)
			}
			if s.starts(t) != 0 {
				t.Fatalf("starts = %d, want 0 (no Preflight, no run)", s.starts(t))
			}
		})
	}
}

// TestProbeInference_CommittedMatrixDeclaresNoProbe: without the hook no
// agent declares inference_probe, so ProbeInference refuses.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1141)
func TestProbeInference_CommittedMatrixDeclaresNoProbe(t *testing.T) {
	for _, cli := range agentNames {
		if newAgent(cli, agent.Config{}).Capabilities().Has(agent.CapabilityInferenceProbe) {
			t.Errorf("%s declares inference_probe in the committed matrix; it needs the live smoke first", cli)
		}
	}
}

// claudeAnswer wraps a control response body of the claude Preflight.
func claudeAnswer(requestID, body string) string {
	return `{"type":"control_response","response":{"subtype":"success","request_id":"` + requestID + `","response":` + body + `}}`
}

// TestProbeInference_PreflightRefusalMakesNoModelCall: with the hook set to
// declared, a Preflight that refuses or gives no verdict ends the probe with
// the matching error and no run process.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1141)
func TestProbeInference_PreflightRefusalMakesNoModelCall(t *testing.T) {
	declareProbe(t, true)
	claudeWith := func(init, usage string) preflightstub.Stub {
		st := preflightstub.Claude()
		st.Steps = []string{preflightstub.Read, preflightstub.Write(init), preflightstub.Read, preflightstub.Write(usage)}
		return st
	}
	cases := []struct {
		name string
		cli  string
		st   preflightstub.Stub
		want error
	}{
		{"auth failed", "claude", claudeWith(preflightstub.ClaudeInit, claudeAnswer("r1", `{"rate_limits_available":false,"rate_limits":null}`)), procexec.ErrAuthFailed},
		{"window at limit", "claude", claudeWith(preflightstub.ClaudeInit, claudeAnswer("r1", `{"rate_limits_available":true,"rate_limits":{"five_hour":null,"seven_day":{"utilization":40},"extra_usage":{"is_enabled":false},"limits":[{"kind":"weekly","percent":100,"resets_at":"2026-12-28T00:00:00+00:00","scope":null}]}}`)), procexec.ErrLimitReached},
		{"catalog without haiku", "claude", claudeWith(claudeAnswer("r0", `{"models":[{"value":"opus","resolvedModel":"claude-opus-5-5"}],"account":{"apiProvider":"firstParty"}}`), preflightstub.ClaudeUsage), procexec.ErrModelNotListed},
		{"unknown shape", "claude", claudeWith(preflightstub.ClaudeInit, claudeAnswer("r1", `{"usage":{}}`)), procexec.ErrPreflightFailed},
		{"catalog without luna", "codex", defaultStub("codex"), procexec.ErrModelNotListed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStub(t, tc.cli, tc.st, probeReply(tc.cli))
			res, err := prober(t, tc.cli, agent.Config{Bin: s.bin}).ProbeInference(context.Background())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v; want %v", err, tc.want)
			}
			if runs := s.runArgs(t); len(runs) != 0 {
				t.Fatalf("run invocations = %q, want none", runs)
			}
			if res.Text != "" {
				t.Fatalf("Text = %q, want empty on a refusal", res.Text)
			}
		})
	}
}

// TestProbeInference_ResultAndSpendsTokens: a passing Preflight and a reply
// of "hello world" with 821 input and 5 output tokens: START carries
// spends_tokens=true, the result carries the reply, the usage, the Preflight
// snapshot and a non-zero Duration, and exactly one run starts. CostUSD is
// set for claude and nil for codex and agy.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1142)
func TestProbeInference_ResultAndSpendsTokens(t *testing.T) {
	declareProbe(t, true)
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			s := newStub(t, cli, probeStub(cli), probeReply(cli))
			c := newCapture()
			cfg := agent.Config{Bin: s.bin, Logger: c.l}
			wantPF, err := newAgent(cli, agent.Config{Bin: s.bin}).Preflight(context.Background(), agent.Request{Model: map[string]string{"claude": "haiku", "codex": codexLuna, "agy": "gemini-4-hydrogen-low"}[cli]})
			if err != nil {
				t.Fatal(err)
			}
			res, err := prober(t, cli, cfg).ProbeInference(context.Background())
			if err != nil {
				t.Fatalf("ProbeInference: %v", err)
			}
			if got := c.runStart(t)["spends_tokens"]; got != "true" {
				t.Errorf("START spends_tokens = %v, want true", got)
			}
			if res.Text != "hello world" {
				t.Errorf("Text = %q, want hello world", res.Text)
			}
			if res.Usage.Input != 821 || res.Usage.Output != 5 {
				t.Errorf("Usage = %+v, want 821 input and 5 output", res.Usage)
			}
			if !reflect.DeepEqual(res.Preflight, wantPF) || !res.Preflight.ModelListed {
				t.Errorf("Preflight = %+v; want the stub's %+v", res.Preflight, wantPF)
			}
			if res.Duration <= 0 {
				t.Errorf("Duration = %s, want > 0", res.Duration)
			}
			if runs := s.runArgs(t); len(runs) != 1 {
				t.Errorf("run invocations = %d, want 1", len(runs))
			}
			switch cli {
			case "claude":
				if res.CostUSD == nil || *res.CostUSD != 0.0002 {
					t.Errorf("CostUSD = %v, want 0.0002", res.CostUSD)
				}
			default:
				if res.CostUSD != nil {
					t.Errorf("CostUSD = %v, want nil", *res.CostUSD)
				}
			}
		})
	}
}

// insideGitWorkTree asks git itself whether dir is inside a work tree. dir
// must exist, and git must run (else the test fails). The oracle is git discovery, not a .git lookup, so a stray
// .git entry that git rejects (an empty directory) is not a work tree.
func insideGitWorkTree(t *testing.T, dir string) bool {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--is-inside-work-tree")
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_")
	})
	out, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		// git did not run: the oracle has no answer, so it must not say "outside".
		t.Fatalf("git -C %s rev-parse: %v", dir, err)
	}
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// TestProbeInference_RecipePerAdapter: recording stubs capture argv,
// environment, cwd and stdin; they equal the recipe of keel/requirement-236.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1143)
func TestProbeInference_RecipePerAdapter(t *testing.T) {
	declareProbe(t, true)
	for _, cli := range agentNames {
		t.Run(cli, func(t *testing.T) {
			rec := t.TempDir()
			s := newStub(t, cli, probeStub(cli), recordingBody(cli, rec))
			if _, err := prober(t, cli, agent.Config{Bin: s.bin}).ProbeInference(context.Background()); err != nil {
				t.Fatalf("ProbeInference: %v", err)
			}
			argv := strings.Split(strings.TrimSuffix(readRec(t, rec, "argv"), "\n"), "\n")
			env := strings.Split(readRec(t, rec, "env"), "\n")
			cwd := strings.TrimSpace(readRec(t, rec, "cwd"))
			if n := strings.TrimSpace(readRec(t, rec, "entries")); n != "0" {
				t.Errorf("cwd %s held %s entries at run time, want 0", cwd, n)
			}
			// cwd is removed after the probe; its parent is the TMPDIR it was made in.
			if insideGitWorkTree(t, filepath.Dir(cwd)) {
				t.Errorf("cwd %s is inside a git work tree", cwd)
			}
			if _, err := os.Stat(cwd); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("cwd %s still exists after the probe (stat err %v); want it removed", cwd, err)
			}
			hasSeq := func(seq ...string) bool {
				for i := 0; i+len(seq) <= len(argv); i++ {
					if slices.Equal(argv[i:i+len(seq)], seq) {
						return true
					}
				}
				return false
			}
			want := func(seq ...string) {
				t.Helper()
				if !hasSeq(seq...) {
					t.Errorf("argv %q lacks %q", argv, seq)
				}
			}
			switch cli {
			case "claude":
				for _, v := range []string{"CLAUDE_CODE_DISABLE_CLAUDE_MDS", "CLAUDE_CODE_DISABLE_AUTO_MEMORY", "CLAUDE_CODE_DISABLE_ATTACHMENTS", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS"} {
					if !slices.Contains(env, v+"=1") {
						t.Errorf("env lacks %s=1", v)
					}
				}
				want("-p", recipePrompt)
				want("--model", "haiku")
				want("--max-turns", "1")
				want("--strict-mcp-config")
				want("--disable-slash-commands")
				want("--permission-mode", "dontAsk")
				want("--no-session-persistence")
				// --tools takes the empty value, and the prompt sits before it.
				i := slices.Index(argv, "--tools")
				if i < 0 || i+1 >= len(argv) || argv[i+1] != "" {
					t.Errorf("argv %q: want --tools followed by an empty value", argv)
				}
				if p := slices.Index(argv, recipePrompt); p < 0 || p > i {
					t.Errorf("argv %q: the prompt must come before --tools", argv)
				}
				j := slices.Index(argv, "--system-prompt")
				if j < 0 || j+1 >= len(argv) || argv[j+1] == "" || strings.Contains(argv[j+1], "\n") {
					t.Errorf("argv %q: want --system-prompt with one non-empty line", argv)
				}
			case "codex":
				want("exec")
				want("--ignore-user-config")
				want("--ignore-rules")
				want("--ephemeral")
				want("--skip-git-repo-check")
				want("-s", "read-only")
				want("-c", "project_doc_max_bytes=0")
				want("-c", "model_reasoning_effort=low")
				want("--model", codexLuna)
				// The tool features the recipe turns off (keel/exploration-8
				// Round 1, variant x6), stated here, not read from probe.go.
				for _, f := range []string{
					"shell_tool", "apps", "browser_use", "browser_use_external", "in_app_browser", "computer_use",
					"image_generation", "multi_agent", "goals", "sleep_tool", "view_image", "tool_suggest",
					"skill_mcp_dependency_install", "code_mode_host",
				} {
					want("--disable", f)
				}
				if argv[0] != "exec" {
					t.Errorf("argv[0] = %q, want exec", argv[0])
				}
				instr := readRec(t, rec, "instructions")
				if strings.Count(instr, "\n") != 1 || !strings.HasSuffix(instr, "\n") || strings.TrimSpace(instr) == "" {
					t.Errorf("model_instructions_file = %q, want one non-empty line", instr)
				}
				if got := strings.TrimSpace(readRec(t, rec, "stdin")); got != recipePrompt {
					t.Errorf("stdin prompt = %q, want %q", got, recipePrompt)
				}
			case "agy":
				want("-p", recipePrompt)
				want("--model", "gemini-4-hydrogen-low")
				want("--disable-slash-commands")
			}
		})
	}
}

// gitInitTree runs git init with flags on a new directory and returns it.
// Positive control: git itself reports the directory as a work tree.
func gitInitTree(t *testing.T, flags ...string) string {
	t.Helper()
	tree := t.TempDir()
	args := append(append([]string{"init", "-q"}, flags...), tree)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	if !insideGitWorkTree(t, tree) {
		t.Fatalf("positive control: git does not report %s as a work tree", tree)
	}
	return tree
}

// TestProbeInference_TempDirInsideGitWorkTreeIsRefused: a TMPDIR inside a
// git work tree cannot give a directory outside one, so the probe refuses
// with no process. The TMPDIR may name the work tree directly, through a
// symlink, or as a path relative to a cwd inside the work tree; git
// discovery resolves all three to the work tree.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1143)
func TestProbeInference_TempDirInsideGitWorkTreeIsRefused(t *testing.T) {
	declareProbe(t, true)
	for _, tc := range []struct {
		name string
		// tmpdir builds the case and returns the TMPDIR value and the
		// directory it resolves to inside the work tree.
		tmpdir func(t *testing.T) (tmpdir, resolved string)
	}{
		{"git directory", func(t *testing.T) (string, string) {
			tree := gitInitTree(t)
			return tree, tree
		}},
		{"gitfile", func(t *testing.T) (string, string) {
			tree := gitInitTree(t, "--separate-git-dir", filepath.Join(t.TempDir(), "gitdir"))
			return tree, tree
		}},
		{"symlink into a work tree", func(t *testing.T) (string, string) {
			target := filepath.Join(gitInitTree(t), "tmp")
			if err := os.Mkdir(target, 0o755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(t.TempDir(), "tmp-link")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if !insideGitWorkTree(t, link) {
				t.Fatalf("positive control: git does not report the symlink %s as inside a work tree", link)
			}
			return link, target
		}},
		{"relative path from a cwd in a work tree", func(t *testing.T) (string, string) {
			tree := gitInitTree(t)
			sub := filepath.Join(tree, "sub")
			if err := os.MkdirAll(filepath.Join(sub, "tmp"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Chdir(sub)
			return "tmp", filepath.Join(sub, "tmp")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStub(t, "agy", probeStub("agy"), probeReply("agy"))
			tmpdir, resolved := tc.tmpdir(t)
			t.Setenv("TMPDIR", tmpdir)
			_, err := prober(t, "agy", agent.Config{Bin: s.bin}).ProbeInference(context.Background())
			if err == nil || !strings.Contains(err.Error(), "git work tree") {
				t.Fatalf("err = %v; want a refusal naming the git work tree", err)
			}
			if s.starts(t) != 0 {
				t.Fatalf("starts = %d, want 0", s.starts(t))
			}
			entries, err := os.ReadDir(resolved)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), "keel-inference-probe-") {
					t.Fatalf("%s still holds %s after the refusal; want the temp dir removed", resolved, e.Name())
				}
			}
		})
	}
}

// TestProbeInference_StrayEmptyGitDirIsNotAWorkTree: an empty .git directory
// in TMPDIR is not a git work tree (git discovery rejects it), so the probe
// runs its one model call instead of refusing.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1143)
func TestProbeInference_StrayEmptyGitDirIsNotAWorkTree(t *testing.T) {
	declareProbe(t, true)
	tmp := t.TempDir()
	if err := os.Mkdir(filepath.Join(tmp, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if insideGitWorkTree(t, tmp) {
		t.Skipf("host: %s is inside a real git work tree; the negative case cannot be built here", tmp)
	}
	s := newStub(t, "agy", probeStub("agy"), probeReply("agy"))
	t.Setenv("TMPDIR", tmp)
	if _, err := prober(t, "agy", agent.Config{Bin: s.bin}).ProbeInference(context.Background()); err != nil {
		t.Fatalf("ProbeInference: %v; want the probe to run (an empty .git is not a work tree)", err)
	}
	if runs := s.runArgs(t); len(runs) != 1 {
		t.Fatalf("run invocations = %q, want exactly one", runs)
	}
}
