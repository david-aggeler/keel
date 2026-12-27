// Package preflightstub renders the shell prelude a stub claude, codex or agy
// binary needs to answer the token-free Preflight every native Run performs
// before it spawns the run. A test prepends the prelude to its run body: the
// prelude answers `--version` and the Preflight session and exits; any other
// argv falls through to the body.
//
// DHF-REQ: keel/requirement-235
package preflightstub

import (
	"strconv"
	"strings"
)

// Verified versions the default stubs print. They equal the VerifiedVersion
// constants of keel/exec/claude, keel/exec/codex and keel/exec/agy; a test in
// each package pins the equality.
const (
	ClaudeVersion = "2.1.352"
	CodexVersion  = "0.179.0"
	AgyVersion    = "1.6.4"
)

// Read is the step that reads one stdin line (and records it when the stub
// has a Received file).
const Read = "@READ@"

// Write returns the step that prints line and a newline on stdout.
func Write(line string) string { return "printf '%s\\n' " + Quote(line) }

// Sleep returns the step that sleeps seconds.
func Sleep(seconds string) string { return "sleep " + seconds }

// Exit returns the step that ends the session with code.
func Exit(code int) string { return "exit " + strconv.Itoa(code) }

// Drain is the step that reads stdin to its end. The session branches end
// with it; when the stub has a Received file, they record every line the
// drain reads too, so a request the client sends after the scripted steps
// is visible to the test.
const Drain = "cat > /dev/null"

// Stub configures the prelude of one stub binary.
type Stub struct {
	// CLI is "claude", "codex", "agy" or "both" (every CLI).
	CLI string
	// VersionLine is what `--version` prints.
	VersionLine string
	// VersionSteps, when non-empty, replaces the --version answer.
	VersionSteps []string
	// Steps answer the Preflight session. For codex they start after the
	// initialize line was read.
	Steps []string
	// PostRun answers the codex post-run read, after its initialize line.
	PostRun []string
	// AgyUsage answers `agy usage --json`; AgyModels answers `agy models`.
	// Each branch exits 0 after its steps unless a step exits first.
	AgyUsage, AgyModels []string
	// Invocations, when set, is a file that gets one line per invocation:
	// the argv joined by spaces.
	Invocations string
	// Received, when set, is a file that gets every stdin line the
	// Preflight sessions read.
	Received string
}

// Quote single-quotes s for sh.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Prelude renders the shebang and the prelude.
func (s Stub) Prelude() string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	if s.Invocations != "" {
		b.WriteString("printf '%s\\n' \"$*\" >> " + Quote(s.Invocations) + "\n")
	}
	b.WriteString("if [ \"$1\" = \"--version\" ]; then\n")
	if len(s.VersionSteps) > 0 {
		s.steps(&b, s.VersionSteps)
	} else {
		b.WriteString(Write(s.VersionLine) + "\n")
	}
	b.WriteString("exit 0\nfi\n")
	if s.CLI == "both" {
		claude, codex := Claude(), Codex()
		claude.Received, codex.Received = s.Received, s.Received
		claude.writeSession(&b)
		codex.writeSession(&b)
		Agy().writeSession(&b)
		return b.String()
	}
	s.writeSession(&b)
	return b.String()
}

// writeSession renders the Preflight session branch of s.CLI.
func (s Stub) writeSession(b *strings.Builder) {
	switch s.CLI {
	case "claude":
		b.WriteString("if [ \"$1\" = \"-p\" ] && [ \"$2\" = \"--input-format\" ]; then\n")
		s.steps(b, s.Steps)
		b.WriteString(s.drain() + "\nexit 0\nfi\n")
	case "codex":
		b.WriteString("if [ \"$1\" = \"app-server\" ]; then\n")
		b.WriteString(s.read() + "\n")
		b.WriteString("case \"$_keel_line\" in *keel-postrun*)\n")
		s.steps(b, s.PostRun)
		b.WriteString(s.drain() + "\nexit 0;;\nesac\n")
		s.steps(b, s.Steps)
		b.WriteString(s.drain() + "\nexit 0\nfi\n")
	case "agy":
		b.WriteString("if [ \"$1\" = \"usage\" ]; then\n")
		s.steps(b, s.AgyUsage)
		b.WriteString("exit 0\nfi\n")
		b.WriteString("if [ \"$1\" = \"models\" ]; then\n")
		s.steps(b, s.AgyModels)
		b.WriteString("exit 0\nfi\n")
	}
}

func (s Stub) read() string {
	cmd := "IFS= read -r _keel_line || true"
	if s.Received != "" {
		cmd += "; printf '%s\\n' \"$_keel_line\" >> " + Quote(s.Received)
	}
	return cmd
}

// drain reads stdin to its end and, with a Received file, records each line.
func (s Stub) drain() string {
	if s.Received == "" {
		return Drain
	}
	return "while IFS= read -r _keel_line; do printf '%s\\n' \"$_keel_line\" >> " + Quote(s.Received) + "; done"
}

func (s Stub) steps(b *strings.Builder, steps []string) {
	for _, step := range steps {
		if step == Read {
			step = s.read()
		}
		b.WriteString(step + "\n")
	}
}

// ClaudeInit is the default initialize answer: a firstParty login and a
// catalog of four models.
const ClaudeInit = `{"type":"control_response","response":{"subtype":"success","request_id":"r0","response":{"models":[{"value":"default","resolvedModel":"claude-opus-5-5","displayName":"Default (recommended)"},{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus"},{"value":"sonnet","resolvedModel":"claude-sonnet-5-5","displayName":"Sonnet"},{"value":"haiku","resolvedModel":"claude-haiku-5-5","displayName":"Haiku"}],"account":{"apiProvider":"firstParty"}}}}`

// ClaudeUsage is the default get_usage answer: limits available, every
// window well below its limit, no extra usage.
const ClaudeUsage = `{"type":"control_response","response":{"subtype":"success","request_id":"r1","response":{"rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":10,"resets_at":"2026-12-28T00:00:00+00:00"},"seven_day":{"utilization":20,"resets_at":"2026-12-31T00:00:00+00:00"},"extra_usage":{"is_enabled":false},"limits":[]}}}}`

// CodexInit is the default initialize answer.
const CodexInit = `{"id":1,"result":{"userAgent":"stub"}}`

// CodexRateLimits is the default account/rateLimits/read answer.
const CodexRateLimits = `{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":5,"windowDurationMins":10080,"resetsAt":1798929129},"secondary":null}}}`

// CodexModels is the default model/list answer: one page of three models.
const CodexModels = `{"id":3,"result":{"data":[{"id":"gpt-6.3-astra"},{"id":"gpt-6.2-astra"},{"id":"gpt-6.2-sol"}],"nextCursor":null}}`

// CodexPostRunError is the default post-run answer: a JSON-RPC error, so the
// post-run read keeps the limit state the event stream reported.
const CodexPostRunError = `{"id":2,"error":{"code":-32603,"message":"stub: no post-run limit read"}}`

// Claude returns the default claude stub: the verified version and a valid
// login.
func Claude() Stub {
	return Stub{CLI: "claude", VersionLine: ClaudeVersion + " (Claude Code)", Steps: []string{Read, Write(ClaudeInit), Read, Write(ClaudeUsage)}}
}

// Codex returns the default codex stub: the verified version, a valid
// login, and a post-run read that fails.
func Codex() Stub {
	return Stub{
		CLI: "codex", VersionLine: "codex-cli " + CodexVersion,
		Steps:   CodexSteps(CodexRateLimits, CodexModels),
		PostRun: []string{Write(CodexInit), Read, Read, Write(CodexPostRunError)},
	}
}

// CodexSteps answers initialize, reads initialized and the rate-limit
// request, writes rateLimits, then answers one model/list request per page.
func CodexSteps(rateLimits string, pages ...string) []string {
	steps := []string{Write(CodexInit), Read, Read, Write(rateLimits)}
	for _, page := range pages {
		steps = append(steps, Read, Write(page))
	}
	return steps
}

// CodexPostRun answers the post-run read with rateLimits.
func CodexPostRun(rateLimits string) []string {
	return []string{Write(CodexInit), Read, Read, Write(rateLimits)}
}

// AgyUsage is the default `agy usage --json` answer of agy 1.6.4: both groups
// well below their limits. Each group description lists its model families.
const AgyUsage = `{"conversation_id":"","status":"SUCCESS","response":"","duration_seconds":0,"num_turns":0,"command":{"name":"usage","data":{"description":"Within each group, models share a weekly limit and a 5-hour limit.","groups":[` +
	`{"name":"Gemini Models","description":"Models within this group: Gemini Neon, Gemini Carbon, Gemini Helium, Gemini Hydrogen, Orchestrator (Neon), Orchestrator (Carbon)","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.9,"reset_time":"2027-01-03T10:12:12Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.8,"reset_time":"2026-12-27T17:15:01Z"}]},` +
	`{"name":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5, Claude Sonnet 5.5","buckets":[{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":1},{"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1}]}]}}}`

// AgyModels is the default `agy models` answer: one id and label per line.
const AgyModels = "gemini-4-neon-high\tGemini Neon (High)\ngemini-4-hydrogen-low\tGemini Hydrogen (Low)\norchestrator-neon\tOrchestrator (Neon)\nclaude-opus-5-5-low\tClaude Opus 5.5 (Low)"

// AgySignedOut is the `agy usage --json` answer of a signed-out agy 1.6.4:
// the stderr line and exit 1.
var AgySignedOut = []string{"printf '%s\\n' 'Error: Please sign in to view account usage. Launch the CLI without arguments to sign in.' >&2", Exit(1)}

// Agy returns the default agy stub: the verified version, a valid login and a
// catalog of four models.
func Agy() Stub {
	return Stub{CLI: "agy", VersionLine: AgyVersion, AgyUsage: []string{Write(AgyUsage)}, AgyModels: []string{Write(AgyModels)}}
}

// AgyPrelude is the default agy prelude.
func AgyPrelude() string { return Agy().Prelude() }

// Both returns a stub that answers the Preflight of any CLI. Its
// --version prints the claude version, so a codex Run through it logs
// cli_version_unverified.
func Both() Stub {
	return Stub{CLI: "both", VersionLine: ClaudeVersion + " (Claude Code)"}
}

// ClaudePrelude is the default claude prelude.
func ClaudePrelude() string { return Claude().Prelude() }

// CodexPrelude is the default codex prelude.
func CodexPrelude() string { return Codex().Prelude() }
