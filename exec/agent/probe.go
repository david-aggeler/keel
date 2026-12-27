package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/agy"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
	"github.com/david-aggeler/keel/exec/internal/nativeargs"
)

// InferenceProbeTimeout bounds the one model call of ProbeInference. It is
// the native Timeout of every probe recipe.
//
// DHF-REQ: keel/requirement-236
const InferenceProbeTimeout = 2 * time.Minute

// InferenceProber makes one model call that proves the inference path
// answers. It spends model tokens. Agent does not embed it: a consumer that
// holds an Agent asks for it by type assertion or takes it as a parameter, so
// the token spend is visible in the consumer's own signature. The agents of
// NewClaude, NewCodex and NewAgy implement it. No keel code calls it.
//
// DHF-REQ: keel/requirement-236
type InferenceProber interface {
	// ProbeInference refuses with ErrUnsupported naming inference_probe,
	// before any process starts, when the agent does not declare
	// CapabilityInferenceProbe. It then runs Preflight and refuses with no
	// model call when Preflight refuses (exec.ErrAuthFailed,
	// exec.ErrLimitReached, exec.ErrModelNotListed) or gives no verdict
	// (exec.ErrPreflightFailed; there is no opt-out). It then makes exactly
	// one model call with the adapter's fixed recipe and model, in a new
	// empty temporary directory outside any git work tree, bounded by
	// InferenceProbeTimeout. The START record of that call carries
	// spends_tokens=true. Records go to Config.Logger.
	ProbeInference(ctx context.Context) (InferenceProbeResult, error)
}

// The one agent type behind NewClaude, NewCodex and NewAgy implements
// InferenceProber (compile-time check).
//
// DHF-REQ: keel/requirement-236 (keel/ac-1140)
var _ InferenceProber = (*cliAgent)(nil)

// InferenceProbeResult is the result of one ProbeInference call.
//
// DHF-REQ: keel/requirement-236
type InferenceProbeResult struct {
	// Text is the model's answer text.
	Text string
	// Usage is the token usage the CLI reported, mapped as Result.Usage.
	Usage Usage
	// CostUSD is the cost the CLI reports; nil when the CLI reports none.
	CostUSD *float64
	// Preflight is the snapshot of the Preflight that gated the call.
	Preflight procexec.PreflightResult
	// Duration is the wall time of the model call, without the Preflight.
	Duration time.Duration
}

// The constants of the probe recipes of keel/requirement-236.
const (
	// probePrompt is the prompt of every recipe.
	probePrompt = "Reply with the two words: hello world"
	// probeInstructions is the one-line system prompt (claude) and
	// model_instructions_file (codex).
	probeInstructions = "Answer tersely."
	// The fixed model of each recipe, verified on the CLI versions of
	// keel/requirement-236.
	probeModelClaude = "haiku"
	probeModelCodex  = "gpt-5.6-luna"
	probeModelAgy    = "gemini-4-hydrogen-low"
)

// claudeProbeEnv are the variables the claude recipe sets to 1 on top of the
// native NewEnv profile.
var claudeProbeEnv = []string{
	"CLAUDE_CODE_DISABLE_CLAUDE_MDS",
	"CLAUDE_CODE_DISABLE_AUTO_MEMORY",
	"CLAUDE_CODE_DISABLE_ATTACHMENTS",
	"CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS",
}

// claudeProbeArgs are the claude recipe flags claude.Request does not model.
// --model, --max-turns and --permission-mode come from the native Request.
func claudeProbeArgs() []string {
	return []string{"--strict-mcp-config", "--disable-slash-commands", "--tools", "", "--system-prompt", probeInstructions, "--no-session-persistence"}
}

// codexProbeDisabledFeatures are the codex tool features the recipe turns
// off (keel/exploration-8 Round 1, variant x6).
var codexProbeDisabledFeatures = []string{
	"shell_tool", "apps", "browser_use", "browser_use_external", "in_app_browser", "computer_use",
	"image_generation", "multi_agent", "goals", "sleep_tool", "view_image", "tool_suggest",
	"skill_mcp_dependency_install", "code_mode_host",
}

// codexProbeArgs are the codex recipe flags, passed through
// codex.Request.ExtraArgs. The deprecated -c overrides stay in this one
// function, so a move to a profile file is one change.
func codexProbeArgs(instructionsFile string) []string {
	args := []string{
		"--ignore-user-config", "--ignore-rules", "--ephemeral", "--skip-git-repo-check", "-s", "read-only",
		"-c", "project_doc_max_bytes=0",
		"-c", "model_instructions_file=" + strconv.Quote(instructionsFile),
		"-c", "model_reasoning_effort=low",
	}
	for _, f := range codexProbeDisabledFeatures {
		args = append(args, "--disable", f)
	}
	return append(args, "--no-subagents")
}

// probeDeclared holds the test override of the inference_probe declaration,
// keyed by agent name. The package-internal test hook writes it; production
// code only reads it.
var probeDeclared struct {
	sync.RWMutex
	m map[string]bool
}

// probeOverride returns the test override for name, if one is set.
func probeOverride(name string) (declared, set bool) {
	probeDeclared.RLock()
	defer probeDeclared.RUnlock()
	declared, set = probeDeclared.m[name]
	return declared, set
}

// setProbeDeclared forces whether the agent name declares inference_probe
// and returns a function that restores the previous state. It is the
// package-internal test hook of keel/requirement-236; export_test.go exposes
// it to the external tests.
func setProbeDeclared(name string, declared bool) (restore func()) {
	probeDeclared.Lock()
	defer probeDeclared.Unlock()
	prev, had := probeDeclared.m[name]
	if probeDeclared.m == nil {
		probeDeclared.m = map[string]bool{}
	}
	probeDeclared.m[name] = declared
	return func() {
		probeDeclared.Lock()
		defer probeDeclared.Unlock()
		if had {
			probeDeclared.m[name] = prev
		} else {
			delete(probeDeclared.m, name)
		}
	}
}

// ProbeInference makes one model call with the adapter's fixed recipe. It
// spends model tokens. See [InferenceProber].
//
// DHF-REQ: keel/requirement-236 (keel/ac-1140, keel/ac-1141, keel/ac-1142, keel/ac-1143)
func (a *cliAgent) ProbeInference(ctx context.Context) (InferenceProbeResult, error) {
	caps := a.Capabilities()
	if !caps.Has(CapabilityInferenceProbe) {
		return InferenceProbeResult{}, fmt.Errorf("%w: %s does not declare capability %s", ErrUnsupported, a.name, CapabilityInferenceProbe)
	}
	dir, err := os.MkdirTemp("", "keel-inference-probe-")
	if err != nil {
		return InferenceProbeResult{}, fmt.Errorf("keel/exec/agent: inference probe: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// git discovery walks the physical cwd, so the check walks the absolute
	// path with every symlink resolved: a relative or symlinked TMPDIR must
	// not hide a work tree. The probe runs in the resolved path.
	dir, err = physicalDir(dir)
	if err != nil {
		return InferenceProbeResult{}, fmt.Errorf("keel/exec/agent: inference probe: %w", err)
	}
	if root, inside := gitWorkTreeOf(dir); inside {
		return InferenceProbeResult{}, fmt.Errorf("keel/exec/agent: inference probe: temporary directory %s is inside the git work tree %s; set TMPDIR outside any work tree", dir, root)
	}
	return a.probe(ctx, probePrompt, dir)
}

// physicalDir returns dir as an absolute path with every symlink resolved.
func physicalDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve temporary directory %s: %w", dir, err)
	}
	phys, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve temporary directory %s: %w", dir, err)
	}
	return phys, nil
}

// gitWorkTreeOf reports the nearest directory at or above dir whose .git
// entry git itself would accept (see [isGitEntry]). A .git entry git rejects,
// such as an empty directory, does not make a work tree.
func gitWorkTreeOf(dir string) (string, bool) {
	for d := dir; ; d = filepath.Dir(d) {
		if isGitEntry(filepath.Join(d, ".git")) {
			return d, true
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// isGitEntry reports whether path is a .git entry that git discovery
// accepts: a gitfile whose content starts with "gitdir: ", or a directory
// holding HEAD, objects and refs.
func isGitEntry(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	if fi.Mode().IsRegular() {
		b, err := os.ReadFile(path)
		return err == nil && strings.HasPrefix(string(b), "gitdir: ")
	}
	if !fi.IsDir() {
		return false
	}
	for _, name := range []string{"HEAD", "objects", "refs"} {
		if _, err := os.Stat(filepath.Join(path, name)); err != nil {
			return false
		}
	}
	return true
}

// probe runs the recipe of the agent with prompt in dir. ProbeInference
// passes the fixed prompt and a new empty directory; the live smokes pass the
// codeword prompt and a marker directory (the package-internal prompt hook of
// keel/ac-1144). The native Run performs the Preflight and refuses before the
// model call; AllowInconclusivePreflight stays false.
//
// DHF-REQ: keel/requirement-236
func (a *cliAgent) probe(ctx context.Context, prompt, dir string) (InferenceProbeResult, error) {
	attrs := []any{"capabilities", a.Capabilities().startValue(), "spends_tokens", true}
	var (
		res *Result
		err error
	)
	switch a.name {
	case nameClaude:
		res, err = a.probeClaude(ctx, prompt, dir, attrs)
	case nameCodex:
		res, err = a.probeCodex(ctx, prompt, dir, attrs)
	default:
		res, err = a.probeAgy(ctx, prompt, dir, attrs)
	}
	if err != nil {
		return probeResult(res), fmt.Errorf("keel/exec/agent: %s inference probe: %w", a.name, err)
	}
	return probeResult(res), nil
}

// probeResult maps a run Result; nil gives the zero result.
func probeResult(res *Result) InferenceProbeResult {
	if res == nil {
		return InferenceProbeResult{}
	}
	return InferenceProbeResult{Text: res.Text, Usage: res.Usage, CostUSD: res.CostUSD, Preflight: res.Preflight, Duration: res.Process.Duration}
}

// claudeProbeRequest is the native Request of the claude recipe.
func (a *cliAgent) claudeProbeRequest(prompt, dir string, attrs []any) claude.Request {
	env := claude.NewEnv()
	for _, name := range claudeProbeEnv {
		env.Set(name, "1")
	}
	return claude.Request{
		Prompt: prompt, Dir: dir, Model: probeModelClaude, MaxTurns: 1, Timeout: InferenceProbeTimeout,
		PermissionMode: claude.PermissionModeDontAsk, Bin: a.cfg.Bin, Env: env, Logger: a.cfg.Logger, StartAttrs: attrs,
	}
}

func (a *cliAgent) probeClaude(ctx context.Context, prompt, dir string, attrs []any) (*Result, error) {
	res, err := claude.Run(nativeargs.With(ctx, claudeProbeArgs()), a.claudeProbeRequest(prompt, dir, attrs))
	if res == nil {
		return nil, err
	}
	return fromClaude(res), err
}

// codexProbeRequest is the native Request of the codex recipe.
func (a *cliAgent) codexProbeRequest(prompt, dir, instructionsFile string, attrs []any) codex.Request {
	return codex.Request{
		Prompt: prompt, Dir: dir, Bin: a.cfg.Bin, Model: probeModelCodex, Timeout: InferenceProbeTimeout,
		ExtraArgs: codexProbeArgs(instructionsFile), Env: codex.NewEnv(), Logger: a.cfg.Logger, StartAttrs: attrs,
	}
}

// probeCodex writes the one-line model_instructions_file into its own
// temporary directory, so the working directory stays empty.
func (a *cliAgent) probeCodex(ctx context.Context, prompt, dir string, attrs []any) (*Result, error) {
	scratch, err := os.MkdirTemp("", "keel-inference-probe-codex-")
	if err != nil {
		return nil, fmt.Errorf("instructions file: %w", err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	file := filepath.Join(scratch, "instructions.md")
	if err := os.WriteFile(file, []byte(probeInstructions+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("instructions file: %w", err)
	}
	res, err := codex.Run(ctx, a.codexProbeRequest(prompt, dir, file, attrs))
	if res == nil {
		return nil, err
	}
	return fromCodex(res), err
}

// agyProbeRequest is the native Request of the agy recipe. No agy flag skips
// the workspace rule files, so the empty directory is what drops them;
// --disable-slash-commands is on every native agy run.
func (a *cliAgent) agyProbeRequest(prompt, dir string, attrs []any) agy.Request {
	return agy.Request{
		Prompt: prompt, Mode: agy.ModeAuto, Model: probeModelAgy, Dir: dir, Timeout: InferenceProbeTimeout,
		Bin: a.cfg.Bin, Env: agy.NewEnv(), Logger: a.cfg.Logger, StartAttrs: attrs,
	}
}

func (a *cliAgent) probeAgy(ctx context.Context, prompt, dir string, attrs []any) (*Result, error) {
	res, err := agy.Run(ctx, a.agyProbeRequest(prompt, dir, attrs))
	if res == nil {
		return nil, err
	}
	return fromAgy(res), err
}
