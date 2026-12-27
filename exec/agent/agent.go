package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
)

// Agent names of the three implementations.
const (
	nameClaude = "claude"
	nameCodex  = "codex"
	nameAgy    = "agy"
)

// ErrUnsupported is matched by errors.Is on every refusal of a Request that
// sets a field whose capability the agent does not declare, or a Permission
// whose mapping is not enabled. The error text names the capability or the
// Permission value.
//
// DHF-REQ: keel/requirement-232
var ErrUnsupported = errors.New("keel/exec/agent: unsupported")

// Permission is the permission level of one run. The set is closed:
// PermissionAuto and PermissionBypass. It models permission levels, not
// sandboxes; keel selects no sandbox and no network policy.
//
// DHF-REQ: keel/requirement-232
type Permission string

const (
	// PermissionAuto: the CLI's own automatic review decides each action. An
	// action the review rejects is a denial and fails the run.
	PermissionAuto Permission = "auto"
	// PermissionBypass: the CLI's native bypass mode. Deny rules the CLI
	// enforces still apply, and a reported denial fails the run.
	PermissionBypass Permission = "bypass"
)

// Config configures one Agent.
//
// DHF-REQ: keel/requirement-232
type Config struct {
	// Bin is the CLI executable. Empty means the CLI's own name on PATH.
	Bin string
	// Logger receives the records of Version. Nil means no records.
	Logger procexec.Logger
}

// Request describes one run through an Agent. Prompt, Permission and Timeout
// are required, and MaxTurns is required on an agent that declares
// CapabilityTurnLimit; none has a default. A field gated by a capability the
// agent does not declare must stay at its zero value.
//
// DHF-REQ: keel/requirement-232
type Request struct {
	// Prompt is the user prompt. Required, non-empty.
	Prompt string
	// Permission is the permission level of the run. Required.
	Permission Permission
	// Dir is the working directory of the CLI process. Empty means the
	// current process working directory.
	Dir string
	// Model is the model the run uses. Empty means the CLI's default.
	Model string
	// Timeout bounds the run. Required, greater than 0.
	Timeout time.Duration
	// MaxTurns is the maximum number of model turns. Gated by
	// CapabilityTurnLimit: required, greater than 0, on an agent that
	// declares it, and 0 on one that does not.
	MaxTurns int
	// AllowedTools is the tool allow list in the CLI's own syntax; nil means
	// not set. Gated by CapabilityToolAllowList.
	AllowedTools []string
	// Resume is the session id to continue; empty means a new session.
	// Gated by CapabilityResume, which no agent declares.
	Resume string
	// JSONSchema is the inline JSON schema of the final answer; empty means
	// not set. Gated by CapabilityStructuredOutput.
	JSONSchema string
	// Env is the complete child environment when non-nil. Nil gives the
	// native adapter's profile.
	Env *procexec.Env
	// OutputBudgetBytes bounds the output the native adapter retains.
	OutputBudgetBytes int
	// Logger receives the process lifecycle and progress records of the run
	// and its Preflight. Nil produces no output.
	Logger procexec.Logger
	// OnEvent, if non-nil, receives each decoded event while the run is in
	// progress, on the decoding goroutine.
	OnEvent func(Event)
	// AllowInconclusivePreflight lets the run start after a Preflight that
	// gave no verdict (keel/requirement-235).
	AllowInconclusivePreflight bool
}

// Usage is the normalized token accounting of one run. Input counts the
// input tokens that were not read from cache, so Input + CacheRead +
// CacheCreation is the whole prompt. A class the CLI does not report is zero.
//
// DHF-REQ: keel/requirement-232
type Usage struct {
	Input         int
	Output        int
	CacheRead     int
	CacheCreation int
	Reasoning     int
}

// Event is one decoded event of the native stream.
//
// DHF-REQ: keel/requirement-232
type Event struct {
	// Type is the executor-native event type.
	Type string
	// Raw is the verbatim line.
	Raw json.RawMessage
}

// Denial is one action the CLI refused for lack of permission.
//
// DHF-REQ: keel/requirement-232
type Denial struct {
	// Tool is the tool name the CLI reports.
	Tool string
	// Raw is the CLI's verbatim entry.
	Raw json.RawMessage
}

// Result is a completed run through an Agent.
//
// DHF-REQ: keel/requirement-232
type Result struct {
	// Text is the final answer text of the run.
	Text string
	// SessionID is the claude session_id, codex thread_id or agy
	// conversation_id.
	SessionID string
	// Process is the exec.Result of the child.
	Process procexec.Result
	// Usage is the normalized token accounting.
	Usage Usage
	// CostUSD is the cost the CLI reports; nil unless CapabilityCostReport.
	CostUSD *float64
	// Preflight is the snapshot of the Preflight that gated the run.
	Preflight procexec.PreflightResult
	// Limit is the last in-run limit state when CapabilityLimitTelemetry,
	// else the post-run read (codex), else Preflight.Limit.
	Limit procexec.LimitState
	// Denials is nil unless CapabilityDenialReport and the CLI reported one.
	Denials []Denial
	// StructuredOutput is nil unless CapabilityStructuredOutput.
	StructuredOutput json.RawMessage
	// Events is every retained event.
	Events []Event
	// Native is the *claude.Result, *codex.Result or *agy.Result.
	Native any
}

// Preflighter runs the token-free Preflight of keel/requirement-235.
//
// DHF-REQ: keel/requirement-232
type Preflighter interface {
	// Preflight runs the native Preflight with Config.Bin, the Request's
	// Dir, Env, Model and Logger, and exec.DefaultPreflightTimeout.
	Preflight(ctx context.Context, req Request) (procexec.PreflightResult, error)
}

// Agent is one CLI behind the shared interface.
//
// DHF-REQ: keel/requirement-232
type Agent interface {
	Preflighter
	// Name returns claude, codex or agy.
	Name() string
	// Capabilities returns the static declared capability set.
	Capabilities() Capabilities
	// Version runs `<Config.Bin> --version` through keel/exec with
	// Config.Logger and returns the version number it prints.
	Version(ctx context.Context) (string, error)
	// Run translates req into the native Request, refuses before any process
	// starts, and runs the native adapter.
	Run(ctx context.Context, req Request) (*Result, error)
}

// cliAgent is the one implementation of Agent; name selects the native
// adapter.
type cliAgent struct {
	name string
	cfg  Config
}

// NewClaude returns the Agent over keel/exec/claude.
//
// DHF-REQ: keel/requirement-232
func NewClaude(cfg Config) Agent { return &cliAgent{name: nameClaude, cfg: cfg} }

// NewCodex returns the Agent over keel/exec/codex.
//
// DHF-REQ: keel/requirement-232
func NewCodex(cfg Config) Agent { return &cliAgent{name: nameCodex, cfg: cfg} }

// NewAgy returns the Agent over keel/exec/agy.
//
// DHF-REQ: keel/requirement-232
func NewAgy(cfg Config) Agent { return &cliAgent{name: nameAgy, cfg: cfg} }

func (a *cliAgent) Name() string { return a.name }

func (a *cliAgent) Capabilities() Capabilities { return matrix[a.name].caps }

func (a *cliAgent) Version(ctx context.Context) (string, error) {
	return "", errors.New("keel/exec/agent: not implemented")
}

func (a *cliAgent) Preflight(ctx context.Context, req Request) (procexec.PreflightResult, error) {
	return procexec.PreflightResult{}, errors.New("keel/exec/agent: not implemented")
}

func (a *cliAgent) Run(ctx context.Context, req Request) (*Result, error) {
	return nil, errors.New("keel/exec/agent: not implemented")
}
