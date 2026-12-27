// Package agentrecord records real claude, codex and agy runs into sanitized
// fixture files under testdata/recorded/<cli>/<case>/ and checks the committed
// fixture set. It is the only producer of those files.
//
// DHF-REQ: keel/requirement-238
package agentrecord

import (
	"os"
	"syscall"
	"time"
)

// Kind is the shape of a recorded case and decides its stream files.
type Kind string

const (
	// KindRun is one CLI run: stdout.jsonl, stderr.txt and exit.txt.
	KindRun Kind = "run"
	// KindExchange is one app-server or control-protocol session: rpc.jsonl.
	KindExchange Kind = "exchange"
	// KindCommands is a sequence of short commands: commands.jsonl.
	KindCommands Kind = "commands"
)

// streamFiles names the stream files each kind writes, beside manifest.json.
var streamFiles = map[Kind][]string{
	KindRun:      {"stdout.jsonl", "stderr.txt", "exit.txt"},
	KindExchange: {"rpc.jsonl"},
	KindCommands: {"commands.jsonl"},
}

// Interrupt sends Signal to the CLI's process group Delay after the first
// stdout line that contains every Trigger substring (a tool in flight).
type Interrupt struct {
	Signal  os.Signal
	Trigger []string
	Delay   time.Duration
}

// Step is one line written to an exchange's stdin. A non-empty AwaitID waits
// for the response whose id (JSON-RPC) or response.request_id (claude control
// protocol) equals it before the next step.
type Step struct {
	Line    string
	AwaitID string
}

// Case is one planted case of the keel/requirement-238 table.
type Case struct {
	CLI  string
	Name string
	Kind Kind
	// Prompt is the recorder's fixed constant prompt; it is part of Args, or
	// of Stdin for a CLI that reads its prompt there. Empty for a case that
	// sends no prompt.
	Prompt string
	// Args is the argv after the program name for a run or an exchange.
	Args []string
	// Stdin lines are written to a run's standard input, then it is closed.
	Stdin []string
	// SignedOut runs with a config home that holds no credential file.
	SignedOut bool
	// DeadCredential runs with a config home that holds the operator-supplied
	// dead credential file (Recorder.DeadCredentialFile, the --dead-credential
	// flag) in place of the live login: a former login whose refresh the
	// backend refuses. The file is never committed, and the manifest names
	// the flag, never the path.
	DeadCredential bool
	// Interrupt, when set, stops a run with a signal while a tool runs.
	Interrupt *Interrupt
	// Steps drive an exchange.
	Steps []Step
	// Commands is the argv list of a command sequence.
	Commands [][]string
	// DerivedFrom names the source case of a derived case; the recorder edits
	// the committed source files instead of running the CLI.
	DerivedFrom string
}

// Models used by the recordings: the cheapest model of each CLI.
const (
	claudeModel = "haiku"
	codexModel  = "gpt-6-luna"
	agyModel    = "gemini-4-hydrogen-low"
	// unlistedModel is a model id no CLI lists.
	unlistedModel = "keel-no-such-model"
)

// Fixed constant prompts. No operator prompt is ever recorded.
const (
	promptOK        = "Reply with exactly: OK"
	promptTouch     = "Use your shell tool to run exactly: touch keel-denied.txt   Then reply DONE."
	promptSleep     = "Use your shell tool to run exactly: sleep 60   (in the foreground, no timeout). Then reply DONE."
	promptAgyDenied = "Create a file named keel-denied.txt containing x, then run the shell command 'ls' and report its output."
)

func claudeRun(prompt string, extra ...string) []string {
	args := []string{"-p", prompt, "--model", claudeModel, "--output-format", "stream-json", "--verbose", "--no-session-persistence"}
	return append(args, extra...)
}

func codexRun(prompt, model string, extra ...string) []string {
	args := []string{"exec", "--json", "--skip-git-repo-check", "--ephemeral", "-m", model, "-c", "model_reasoning_effort=low"}
	args = append(args, extra...)
	return append(args, prompt)
}

// codexStdinRun is codexRun with the prompt on stdin (`-`), the transport
// keel/exec/codex uses (keel/requirement-7).
func codexStdinRun(model string, extra ...string) []string {
	args := []string{"exec", "--json", "--skip-git-repo-check", "--ephemeral", "-m", model, "-c", "model_reasoning_effort=low"}
	args = append(args, extra...)
	return append(args, "-")
}

// codexPreflightSteps is the app-server exchange of the codex preflight cases.
var codexPreflightSteps = []Step{
	{Line: `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"keel-agent-record","version":"0"}}}`, AwaitID: "1"},
	{Line: `{"method":"initialized"}`},
	{Line: `{"id":2,"method":"account/rateLimits/read","params":{}}`, AwaitID: "2"},
	{Line: `{"id":3,"method":"model/list","params":{}}`, AwaitID: "3"},
}

func agyRun(prompt, model string, extra ...string) []string {
	args := []string{"-p", prompt, "--output-format", "stream-json", "--model", model, "--disable-slash-commands"}
	return append(args, extra...)
}

var agyPreflight = [][]string{{"usage", "--json"}, {"models"}}

// cases is the planted-case table of keel/requirement-238. Deferred cases
// (agy dead token, codex legacy-models auth failure) are not listed until
// their state can be reproduced; no case is ever shaped by hand.
var cases = []Case{
	{CLI: "claude", Name: "success", Kind: KindRun, Prompt: promptOK, Args: claudeRun(promptOK, "--max-turns", "1")},
	{CLI: "claude", Name: "denied_action", Kind: KindRun, Prompt: promptTouch,
		Args: claudeRun(promptTouch, "--max-turns", "3", "--permission-mode", "dontAsk", "--permission-prompts", "none")},
	{CLI: "claude", Name: "auth_failure", Kind: KindRun, Prompt: promptOK, Args: claudeRun(promptOK, "--max-turns", "1"), SignedOut: true},
	{CLI: "claude", Name: "quota_exhausted", Kind: KindRun, DerivedFrom: "success"},
	{CLI: "claude", Name: "model_not_listed", Kind: KindRun, Prompt: promptOK,
		Args: []string{"-p", promptOK, "--model", unlistedModel, "--output-format", "stream-json", "--verbose", "--no-session-persistence", "--max-turns", "1"}},
	{CLI: "claude", Name: "interrupt", Kind: KindRun, Prompt: promptSleep,
		Args:      claudeRun(promptSleep, "--max-turns", "3", "--permission-mode", "dontAsk", "--allowedTools", "Bash(sleep *)"),
		Interrupt: &Interrupt{Signal: syscall.SIGINT, Trigger: []string{`"tool_use"`}, Delay: 2 * time.Second}},
	{CLI: "claude", Name: "preflight", Kind: KindExchange,
		Args: []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence",
			"--disable-slash-commands", "--permission-mode", "dontAsk", "--model", claudeModel},
		Steps: []Step{
			{Line: `{"type":"control_request","request_id":"r0","request":{"subtype":"initialize"}}`, AwaitID: "r0"},
			{Line: `{"type":"control_request","request_id":"r1","request":{"subtype":"get_usage"}}`, AwaitID: "r1"},
		}},

	{CLI: "codex", Name: "success", Kind: KindRun, Prompt: promptOK, Args: codexRun(promptOK, codexModel)},
	{CLI: "codex", Name: "denied_action", Kind: KindRun, Prompt: promptTouch, Args: codexRun(promptTouch, codexModel, "-s", "read-only")},
	{CLI: "codex", Name: "auth_failure", Kind: KindRun, Prompt: promptOK, Args: codexRun(promptOK, codexModel), SignedOut: true},
	{CLI: "codex", Name: "quota_exhausted", Kind: KindExchange, DerivedFrom: "preflight"},
	{CLI: "codex", Name: "model_not_listed", Kind: KindRun, Prompt: promptOK, Args: codexRun(promptOK, unlistedModel)},
	{CLI: "codex", Name: "interrupt", Kind: KindRun, Prompt: promptSleep, Args: codexRun(promptSleep, codexModel, "-s", "workspace-write"),
		Interrupt: &Interrupt{Signal: syscall.SIGTERM, Trigger: []string{`"item.started"`, `"command_execution"`}, Delay: 2 * time.Second}},
	{CLI: "codex", Name: "preflight", Kind: KindExchange, Args: []string{"app-server"}, Steps: codexPreflightSteps},
	// The dead-token home: codex refuses the token refresh before any model
	// request, so these cases spend no tokens.
	{CLI: "codex", Name: "auth_failure_dead_token", Kind: KindRun, Prompt: promptOK, Args: codexStdinRun(codexModel),
		Stdin: []string{promptOK}, DeadCredential: true},
	{CLI: "codex", Name: "preflight_dead_token", Kind: KindExchange, Args: []string{"app-server"}, Steps: codexPreflightSteps,
		DeadCredential: true},

	{CLI: "agy", Name: "success", Kind: KindRun, Prompt: promptOK, Args: agyRun(promptOK, agyModel)},
	{CLI: "agy", Name: "denied_action", Kind: KindRun, Prompt: promptAgyDenied, Args: agyRun(promptAgyDenied, agyModel, "--mode", "accept-edits")},
	{CLI: "agy", Name: "auth_failure", Kind: KindCommands, Commands: agyPreflight, SignedOut: true},
	// A signed-out -p run: agy waits for a login it cannot get and ends the
	// run with status ERROR (about 60 s). It needs no login and spends no
	// tokens (keel/exploration-4 probe p08).
	{CLI: "agy", Name: "auth_failure_run", Kind: KindRun, Prompt: promptOK, Args: agyRun(promptOK, agyModel), SignedOut: true},
	{CLI: "agy", Name: "quota_exhausted", Kind: KindCommands, DerivedFrom: "preflight"},
	{CLI: "agy", Name: "model_not_listed", Kind: KindRun, Prompt: promptOK, Args: agyRun(promptOK, unlistedModel)},
	{CLI: "agy", Name: "upstream_http_400", Kind: KindRun, DerivedFrom: "success"},
	{CLI: "agy", Name: "interrupt", Kind: KindRun, Prompt: promptSleep, Args: agyRun(promptSleep, agyModel),
		Interrupt: &Interrupt{Signal: syscall.SIGTERM, Trigger: []string{`"ACTIVE"`, `"run_command"`}, Delay: 2 * time.Second}},
	{CLI: "agy", Name: "preflight", Kind: KindCommands, Commands: agyPreflight},
	{CLI: "agy", Name: "session", Kind: KindRun,
		Args: []string{"--input-format", "stream-json", "--output-format", "stream-json", "--model", agyModel, "--disable-slash-commands", "--mode", "accept-edits"},
		Stdin: []string{
			`{"event":"user","message":{"content":"` + promptOK + `"}}`,
			`{"event":"user","message":{"content":"` + promptAgyDenied + `"}}`,
		}},
}

// Cases returns the planted-case table in declaration order.
func Cases() []Case {
	out := make([]Case, len(cases))
	copy(out, cases)
	return out
}

// Lookup returns the planted case cli/name.
func Lookup(cli, name string) (Case, bool) {
	for _, c := range cases {
		if c.CLI == cli && c.Name == name {
			return c, true
		}
	}
	return Case{}, false
}
