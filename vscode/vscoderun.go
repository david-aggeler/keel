// Package vscode holds the consumer-neutral core of the VS Code test-runner
// bridge: the run-event/lock/location/artifact wire types and the
// WorkspaceProfile port through which a consumer dev tool injects its
// repo-specific behavior.
//
// This package imports no consumer-specific devtool code. It is the shared
// discover/desired-state/run protocol and projection engine that downstream devtools
// wire to their own workspace adapters.
package vscode

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// RunEvent is one line of the neutral run-event JSONL protocol emitted to the
// VS Code extension. Field tags are the wire contract and must stay stable
// byte-for-byte across every consumer.
//
// DHF-REQ: keel/requirement-23
type RunEvent struct {
	// Version is the run-event wire protocol version (currently 1).
	// EventStamper.Stamp always sets it to 1; a zero value is invalid against
	// SchemaRunEvent.
	Version int `json:"version"`
	// Event identifies the run-event frame kind from the closed RunEventKind
	// set. An empty value causes NormalizeRunEvents to treat the line as output
	// and EventStamper.Stamp to demote it.
	Event RunEventKind `json:"event"`
	// Time is the UTC timestamp when the event was recorded. A zero time
	// indicates an unstamped event; EventStamper.Stamp populates it from Now or
	// time.Now().UTC().
	Time time.Time `json:"time"`
	// RunID identifies the test run this event belongs to. An empty string is
	// omitted from JSON. LatestLaneRun pairs a run_started with the
	// run_finished of the same RunID, so an empty RunID is a valid key there:
	// a run_started and a run_finished that both lack it pair with each other.
	RunID string `json:"run_id,omitempty"`
	// Source identifies the producer or initiating surface from RunEventSource.
	// An empty string is omitted from JSON.
	Source RunEventSource `json:"source,omitempty"`
	// Workspace identifies the workspace or worktree where the run executed. An
	// empty string is omitted from JSON.
	Workspace string `json:"workspace,omitempty"`
	// Live declares whether this frame belongs to a real test execution.
	// Dry-run preview frames set it false; committed runs set it true.
	Live *bool `json:"live,omitempty"`
	// Requested lists the test items requested on a run_started frame. A nil or
	// empty slice is omitted from JSON; LatestLaneRun attributes a stream only
	// when Requested has exactly one entry.
	Requested []RequestedItem `json:"requested,omitempty"`
	// TestID identifies the target discovery tree node for item-scoped events.
	// An empty string is omitted from JSON and indicates a run-scoped event.
	TestID string `json:"test_id,omitempty"`
	// Message carries human-readable output, diagnostic, or failure text. An
	// empty string is omitted from JSON.
	Message string `json:"message,omitempty"`
	// DurationMS is the elapsed duration of the item or run in milliseconds.
	// Zero is omitted from JSON; negative values are rejected by
	// EventStamper.Stamp.
	DurationMS int64 `json:"duration_ms,omitempty"`
	// Location points to the source position associated with a failure or
	// error. A nil pointer is omitted from JSON.
	Location *RunLocation `json:"location,omitempty"`
	// Artifact describes a file produced during the run on a
	// RunEventKindArtifact frame. A nil pointer is omitted from JSON.
	Artifact *RunArtifact `json:"artifact,omitempty"`
	// ExitCode is the process exit code carried on a RunEventKindRunFinished
	// frame. A nil pointer is omitted from JSON and distinguishes an absent
	// exit code from a zero exit code.
	ExitCode *int `json:"exit_code,omitempty"`
}

// RequestedItem records the exact test item a run was requested to execute.
type RequestedItem struct {
	// ID is the canonical test item identifier requested for execution. An
	// empty string is invalid against SchemaRunEvent.
	ID string `json:"id"`
	// Label is the human-readable display label of the requested item. An empty
	// string serializes as an empty JSON string.
	Label string `json:"label"`
}

// RunLocation is a source position reported alongside a run event.
// DHF-REQ: keel/requirement-23
type RunLocation struct {
	// URI is the file path or file URI of the source location. An empty string
	// is invalid against SchemaRunEvent.
	URI string `json:"uri"`
	// Line is the zero-based source line number. Zero selects the first line.
	Line int `json:"line"`
	// Column is the zero-based source column number. Zero selects the first
	// column.
	Column int `json:"column"`
}

// RunArtifact is a run byproduct (trace, screenshot, report) surfaced to the UI.
type RunArtifact struct {
	// Name is the display label for the artifact. An empty string is invalid
	// against SchemaRunEvent.
	Name string `json:"name"`
	// URI is the file URI or path locating the artifact; ImportExternalRun
	// requires a file URI inside the workspace. An empty string is invalid
	// against SchemaRunEvent.
	URI string `json:"uri"`
	// Kind classifies the artifact as one of "log", "trace", "screenshot",
	// "video", "coverage", "report", or "other". An empty or unknown string is
	// demoted by EventStamper.Stamp.
	Kind string `json:"kind"`
}

// RunLockFile is the on-disk representation of the cross-run lock that keeps a
// single VS Code test run active per workspace.
type RunLockFile struct {
	// PID is the operating system process identifier holding the run lock. Zero
	// is invalid against SchemaRunLock.
	PID int `json:"pid"`
	// CreatedAt is the RFC 3339 timestamp when the lock was acquired. An empty
	// string is invalid against SchemaRunLock.
	CreatedAt string `json:"created_at"`
	// IDs lists the selected test item identifiers held by the active run. An
	// empty, non-nil slice records no identifiers; a nil slice marshals as
	// JSON null, which SchemaRunLock rejects.
	IDs []string `json:"ids"`
	// Token is the ownership token that lets the lock acquirer prove ownership
	// before releasing the lock. It is required: keel/testbridge.ValidateDocument
	// rejects an empty Token. The JSON tag omits an empty value.
	Token string `json:"token,omitempty"`
}

// DiscoveryDocument is the JSON document emitted by a consumer devtool's
// `test-bridge tests discover --format json` command.
//
// DHF-REQ: keel/requirement-23, keel/requirement-34
type DiscoveryDocument struct {
	// Version is the discovery document wire schema version (currently 1). Zero
	// is invalid against SchemaDiscovery.
	Version int `json:"version"`
	// Workspace identifies the workspace or worktree described by the document.
	// An empty string is invalid against SchemaDiscovery.
	Workspace string `json:"workspace"`
	// ModulePath is the Go module path of the workspace. An empty string is
	// invalid against SchemaDiscovery.
	ModulePath string `json:"module_path"`
	// GeneratedAt is the timestamp when the discovery document was generated.
	// The zero time is invalid: keel/testbridge.ValidateDocument rejects it.
	GeneratedAt time.Time `json:"generated_at"`
	// Capabilities declares the Test Explorer behaviors and reconciliation
	// stamps the producer supports. A zero value disables all optional
	// capabilities.
	Capabilities DiscoveryCapabilities `json:"capabilities"`
	// Items holds the flat list of discovered TestItem nodes forming the test
	// tree. An empty, non-nil slice represents an empty test tree; a nil slice
	// marshals as JSON null, which SchemaDiscovery rejects.
	Items []TestItem `json:"items"`
}

// DiscoveryCapabilities advertises Test Explorer behavior supported by the
// producer. ClearResults, RefreshInvalidatesResults and NeutralParentRollups
// are advisory: the Keel Test Bridge VSIX declares them but does not read
// them. It acts on ClearResultsTestIDs, ClearStateTestIDs and
// ReconcileResults.
type DiscoveryCapabilities struct {
	// ClearResults advertises that the producer wants prior results cleared
	// globally on refresh. Advisory: the Keel Test Bridge VSIX does not read
	// it; a clear of all results is triggered through ClearResultsTestIDs.
	ClearResults bool `json:"clear_results"`
	// RefreshInvalidatesResults advertises that a discovery refresh
	// invalidates cached test results. Advisory: the Keel Test Bridge VSIX
	// does not read it.
	RefreshInvalidatesResults bool `json:"refresh_invalidates_results"`
	// NeutralParentRollups advertises that parent tree nodes stay visually
	// neutral instead of rolling up child outcomes. Advisory: the Keel Test
	// Bridge VSIX does not read it.
	NeutralParentRollups bool `json:"neutral_parent_rollups"`
	// ClearResultsTestIDs lists the test item identifiers that act as a
	// clear-results trigger. When a run reports passed for one of them, the
	// Keel Test Bridge VSIX clears all test results after the run and
	// refreshes discovery. keel/testbridge fills it with
	// MaintenanceClearResultsID. A nil or empty slice is omitted from JSON.
	ClearResultsTestIDs []string `json:"clear_results_test_ids,omitempty"`
	// ClearStateTestIDs lists the maintenance test item identifiers that the
	// VSIX command keel.tests.clearLocalState runs to clear local test state.
	// keel/testbridge fills it with MaintenanceClearStateID. A nil or empty
	// slice is omitted from JSON.
	ClearStateTestIDs []string `json:"clear_state_test_ids,omitempty"`
	// ReconcileResults is the bridge-computed rendered truth for
	// desired-state rows. Exclusive groups serve one stamp per row with a
	// run id (active row passed, every other row skipped). Non-exclusive
	// groups serve passed for satisfied run-id-bearing rows and no entry
	// for every other row. Consumers replay the entries verbatim through a
	// non-persisted test run on every discovery refresh, overwriting stale
	// (including persistence-restored) results.
	// DHF-REQ: keel/requirement-97, keel/requirement-145
	ReconcileResults []ReconcileResult `json:"reconcile_results,omitempty"`
}

// ReconcileResult is one bridge-computed rendered-state stamp for a
// desired-state row.
//
// DHF-REQ: keel/requirement-97, keel/requirement-145
type ReconcileResult struct {
	// TestID is the discovery item identifier of the desired-state row
	// receiving this stamp. An empty string is invalid against SchemaDiscovery.
	TestID string `json:"test_id"`
	// State is the reconciled status ("passed" or "skipped") replayed by the
	// consumer. An empty string is invalid against SchemaDiscovery.
	State ReconcileState `json:"state"`
	// Message is an optional diagnostic note attached to the reconciled state.
	// An empty string is omitted from JSON.
	Message string `json:"message,omitempty"`
}

// TestItem is one node in the discovered VS Code test tree.
// DHF-REQ: keel/requirement-23, keel/requirement-138
type TestItem struct {
	// ID is the unique canonical identifier for this tree node, formatted with
	// "::" segments. An empty string is invalid against SchemaDiscovery.
	ID string `json:"id"`
	// ParentID is the ID of the enclosing parent node in the discovery tree. An
	// empty string is omitted from JSON and marks a top-level item.
	ParentID string `json:"parent_id,omitempty"`
	// Label is the primary display name shown for this node in the Test
	// Explorer tree. An empty string is invalid against SchemaDiscovery.
	Label string `json:"label"`
	// Kind identifies the node's role in the tree from the closed TestItemKind
	// set. An empty string is invalid against SchemaDiscovery.
	Kind TestItemKind `json:"kind"`
	// Framework names the test framework backing this item (for example "go",
	// "vitest", or "playwright"). An empty string is omitted from JSON.
	Framework string `json:"framework,omitempty"`
	// Runner identifies the runner adapter that executes this item. An empty
	// string is omitted from JSON.
	Runner string `json:"runner,omitempty"`
	// RunnerLabel is the human-readable label of the runner executing this
	// item. An empty string is omitted from JSON.
	RunnerLabel string `json:"runner_label,omitempty"`
	// URI is the file URI or path to the source file defining this item. An
	// empty string is omitted from JSON.
	URI string `json:"uri,omitempty"`
	// Range is the zero-based source span within URI where this item is
	// defined. A nil pointer is omitted from JSON.
	Range *Range `json:"range,omitempty"`
	// Runnable reports whether the user can execute this item directly from
	// Test Explorer. False marks an informational or container-only node.
	Runnable bool `json:"runnable"`
	// Profiles lists supported execution profiles ("run", "debug", "coverage")
	// for this item. An empty slice indicates no runnable profiles.
	Profiles []string `json:"profiles"`
	// LaneID identifies the execution lane associated with this item for
	// preparation and run attribution. An empty string is omitted from JSON.
	LaneID string `json:"lane_id,omitempty"`
	// PlaywrightProject names the Playwright project associated with this item.
	// An empty string is omitted from JSON.
	PlaywrightProject string `json:"playwright_project,omitempty"`
	// CanonicalID is the cross-view canonical identifier linking this item to
	// its underlying target. An empty string is omitted from JSON.
	CanonicalID string `json:"canonical_id,omitempty"`
	// RequiredResources lists the resource names this item requires before
	// running. A nil or empty slice is omitted from JSON.
	RequiredResources []string `json:"required_resources,omitempty"`
	// Description is the producer's own human-readable prose for this item —
	// one string, not a composed line. Sequencing prose against anything else
	// belongs to the consumer, so the producer never joins.
	//
	// DHF-REQ: keel/requirement-138
	Description string `json:"description,omitempty"`
	// Findings are the typed validation findings raised against this item.
	// Absent when the item raised none.
	//
	// DHF-REQ: keel/requirement-138
	Findings []Finding `json:"findings,omitempty"`
	// Conditions are the persistent non-result conditions standing against
	// this item at discovery time — a source file that will not parse, a
	// prerequisite that cannot be satisfied. They are not run results and
	// have no run behind them, so they travel apart from both the prose
	// channel and the run-event stream. Absent when the item carries none.
	//
	// DHF-REQ: keel/requirement-140
	Conditions []Condition `json:"conditions,omitempty"`
	// LastRun is the typed measurement of the newest run attributable to this
	// item alone. Absent — never zeroed — when no run is attributable.
	//
	// DHF-REQ: keel/requirement-138
	LastRun *LastRunFacts `json:"last_run,omitempty"`
	// DesiredStateGroup carries typed facts when this item represents a
	// desired-state group. A nil pointer is omitted from JSON and indicates the
	// item is not a desired-state group.
	DesiredStateGroup *DesiredStateGroupFacts `json:"desired_state_group,omitempty"`
	// DesiredStateRow carries typed facts when this item represents a
	// desired-state row. A nil pointer is omitted from JSON and contributes no
	// desired-state description segments.
	DesiredStateRow *DesiredStateRowFacts `json:"desired_state_row,omitempty"`
}

// UnmarshalJSON refuses a discovery item that still carries the removed
// `limitations` array, so a producer that has not migrated to the scalar
// `description` channel fails loudly instead of having its prose silently
// dropped. It mirrors the refusal DesiredStateDocument already applies to the
// fields its v3 shape removed.
//
// DHF-REQ: keel/requirement-138
func (t *TestItem) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if _, ok := raw["limitations"]; ok {
		return fmt.Errorf("keel/vscode: removed field %q on discovery item; the prose channel is the scalar %q", "limitations", "description")
	}
	type testItem TestItem
	var decoded testItem
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*t = TestItem(decoded)
	return nil
}

// Finding is one typed validation finding a producer raises against a discovery
// item. The severity is the fact a consumer selects a surface by, so it travels
// as a closed enum rather than as a token inside a message a consumer would
// have to parse.
//
// DHF-REQ: keel/requirement-138
type Finding struct {
	// Rule identifies the validation rule code that produced this finding. An
	// empty string with empty Severity and Message causes FormatFinding to
	// return an empty string.
	Rule string `json:"rule"`
	// Severity selects the consumer surface ("error" or "warning") for this
	// finding. An empty string is invalid against SchemaDiscovery and makes
	// IsError return false.
	Severity FindingSeverity `json:"severity"`
	// Message describes the validation issue in plain text. An empty string is
	// invalid against SchemaDiscovery.
	Message string `json:"message"`
}

// Condition is one persistent non-result condition standing against a discovery
// item. Its lifetime is the reason it is not a run event: it holds until the
// producer stops reporting it, whereas a run result asserts an outcome for one
// execution that took place. The kind travels as a closed enum so a consumer
// selects behavior by it rather than by parsing the message.
//
// DHF-REQ: keel/requirement-140
type Condition struct {
	// Kind identifies the persistent condition type from the closed
	// ConditionKind set. An empty string is invalid against SchemaDiscovery.
	Kind ConditionKind `json:"kind"`
	// Message describes the persistent condition in plain text. An empty string
	// is invalid against SchemaDiscovery.
	Message string `json:"message"`
}

// conditionKinds is the closed set of kind values a Condition may carry.
var conditionKinds = map[ConditionKind]struct{}{
	ConditionKindParseError:              {},
	ConditionKindPrerequisiteUnsatisfied: {},
}

// IsConditionKind reports whether kind is one of the closed enum values a
// producer may stamp on a Condition. It is the single producer-side answer to
// that question, so a validator elsewhere cannot drift from this value set.
//
// DHF-REQ: keel/requirement-140
func IsConditionKind(kind ConditionKind) bool {
	_, ok := conditionKinds[kind]
	return ok
}

// LastRunFacts is the typed measurement of the newest run attributable to one
// discovery item. DurationMS and ExitCode are pointers so that a measured zero
// stays distinguishable from an absent measurement — the conflation the
// omitempty int64 on RunEvent.DurationMS already permits elsewhere on the wire.
//
// DHF-REQ: keel/requirement-138
type LastRunFacts struct {
	// At is the start timestamp of the newest run attributed to this item. The
	// zero time indicates an unset timestamp.
	At time.Time `json:"at"`
	// DurationMS is the measured duration of the attributed run in
	// milliseconds. A nil pointer is omitted from JSON and causes FormatLastRun
	// to return an empty string, distinguishing an unmeasured run from a
	// measured zero.
	DurationMS *int64 `json:"duration_ms,omitempty"`
	// ExitCode is the process exit code of the attributed run. A nil pointer is
	// omitted from JSON and distinguishes an absent exit code from zero.
	ExitCode *int `json:"exit_code,omitempty"`
}

// findingSeverities is the closed set of severity values a Finding may carry.
var findingSeverities = map[FindingSeverity]struct{}{
	FindingSeverityError:   {},
	FindingSeverityWarning: {},
}

// IsFindingSeverity reports whether severity is one of the closed enum values a
// producer may stamp on a Finding. It is the single producer-side answer to
// that question, so a validator elsewhere cannot drift from this value set.
//
// DHF-REQ: keel/requirement-138
func IsFindingSeverity(severity FindingSeverity) bool {
	_, ok := findingSeverities[severity]
	return ok
}

// IsError reports whether a finding's typed severity selects the
// consumer's persistent error surface rather than the composed description.
// The severity travels as a closed enum precisely so that this decision reads
// one member and parses no message (keel/ac-559).
//
// DHF-REQ: keel/requirement-140
func (finding Finding) IsError() bool {
	return finding.Severity == FindingSeverityError
}

// DesiredStateGroupFacts are the typed desired-state facts a discovery item
// carries when it is a desired-state group. Its presence is what identifies
// the item as one.
//
// DHF-REQ: keel/requirement-127
type DesiredStateGroupFacts struct {
	// MutuallyExclusive reports whether the desired-state group is exclusive:
	// a valid desired-state document has exactly one active row in it. On
	// discovery, keel/testbridge appends an Unknown State peer that is active
	// when no concrete row is satisfied, and marks every satisfied row active
	// when two or more are satisfied; only ValidateDocument on the
	// desired-state verb rejects that case. False indicates rows in the group
	// may be satisfied independently.
	MutuallyExclusive bool `json:"mutually_exclusive"`
}

// DesiredStateRowFacts are the typed desired-state facts a discovery item
// carries when it is a row inside a desired-state group. Its presence is what
// identifies the item as one.
//
// DHF-REQ: keel/requirement-127
type DesiredStateRowFacts struct {
	// Current describes the observed state of the resource, rendered as a
	// "current=" segment by RenderDescription. An empty string omits the
	// "current=" segment.
	Current string `json:"current"`
	// Action names the reconciliation action from DesiredStateAction, rendered
	// as an "action=" segment by RenderDescription. An empty string omits the
	// "action=" segment.
	Action DesiredStateAction `json:"action"`
	// Active reports whether this row is currently the active selection,
	// rendered as an "active=" segment by RenderDescription. False renders
	// "active=false".
	Active bool `json:"active"`
}

// desiredStateActions is the closed set of action values a desired-state row
// may carry, on the desired-state document and on the discovery item alike.
var desiredStateActions = map[DesiredStateAction]struct{}{
	DesiredStateActionReuse:               {},
	DesiredStateActionManualSetupRequired: {},
	DesiredStateActionReconcile:           {},
	DesiredStateActionReconcileDuringRun:  {},
}

// IsDesiredStateAction reports whether action is one of the closed enum values
// the producer emits.
//
// DHF-REQ: keel/requirement-127
func IsDesiredStateAction(action DesiredStateAction) bool {
	_, ok := desiredStateActions[action]
	return ok
}

// Range is a zero-based source range in a test item.
type Range struct {
	// StartLine is the zero-based starting line number of the range. Zero
	// selects the first line.
	StartLine int `json:"start_line"`
	// StartColumn is the zero-based starting column number of the range. Zero
	// selects the first column.
	StartColumn int `json:"start_column"`
	// EndLine is the zero-based ending line number of the range. Zero selects
	// the first line.
	EndLine int `json:"end_line"`
	// EndColumn is the zero-based ending column number of the range. Zero
	// selects the first column.
	EndColumn int `json:"end_column"`
}

// DesiredStateDocument is the JSON document emitted by
// `test-bridge tests desired-state --format json`.
//
// DHF-REQ: keel/requirement-23, keel/requirement-34, keel/requirement-60, keel/requirement-77
type DesiredStateDocument struct {
	// Version is the desired-state document wire schema version (currently 3).
	// Zero is invalid against SchemaDesiredState.
	Version int `json:"version"`
	// Devtool identifies the producer binary that generated this desired-state
	// document. A zero value carries empty metadata fields.
	Devtool DevtoolMetadata `json:"devtool"`
	// Workspace identifies the workspace or worktree inspected for this
	// document. An empty string is invalid against SchemaDesiredState.
	Workspace string `json:"workspace"`
	// GeneratedAt is the timestamp when the desired-state document was
	// generated. The zero time is invalid: keel/testbridge.ValidateDocument
	// rejects it.
	GeneratedAt time.Time `json:"generated_at"`
	// Groups lists the ordered clusters of desired-state rows reported by the
	// producer. An empty, non-nil slice represents no desired-state groups; a
	// nil slice marshals as JSON null, which SchemaDesiredState rejects.
	Groups []DesiredStateGroup `json:"groups"`
	// TeardownPolicy describes how owned resources are torn down after a run.
	// An empty string is omitted from JSON.
	TeardownPolicy string `json:"teardown_policy,omitempty"`
}

// DevtoolMetadata identifies the producer that generated a desired-state document.
type DevtoolMetadata struct {
	// Name is the binary or tool name of the producer. An empty string is
	// invalid against SchemaDesiredState.
	Name string `json:"name"`
	// Version is the semantic or release version string of the producer. An
	// empty string is invalid against SchemaDesiredState.
	Version string `json:"version"`
	// Commit is the source control commit hash the producer was built from. An
	// empty string means no commit hash was embedded.
	Commit string `json:"commit"`
	// BuiltAt is the build timestamp string embedded in the producer binary. An
	// empty string means no build timestamp was embedded.
	BuiltAt string `json:"built_at"`
}

// UnmarshalJSON accepts the v3 desired-state shape and rejects removed v2 fields
// before a caller can accidentally treat a legacy document as v3.
func (p *DesiredStateDocument) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, field := range []string{"items", "required_resources", "checks", "actions", "teardown", "limitations"} {
		if _, ok := raw[field]; ok {
			return fmt.Errorf("keel/vscode: removed field %q in desired-state v3", field)
		}
	}
	type desiredStateDocument DesiredStateDocument
	var decoded desiredStateDocument
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*p = DesiredStateDocument(decoded)
	return nil
}

// DesiredStateRow describes the target and current state for a required resource.
// RunID, when present, is the canonical devtool-served id that makes the row
// runnable through the ordinary run interaction (test-bridge tests run --id):
// a consumer that serves run_id MUST resolve that id in its run path. Rows
// without RunID are informational and are never submitted on the wire.
//
// DHF-REQ: keel/requirement-60
type DesiredStateRow struct {
	// RunID is the canonical test item identifier that makes this row runnable
	// through the test bridge. An empty string is omitted from JSON and marks
	// the row as informational only.
	RunID string `json:"run_id,omitempty"`
	// Resource names the required external or local resource represented by
	// this row. An empty string is invalid against SchemaDesiredState.
	Resource string `json:"resource"`
	// Kind classifies the resource category (for example "tool", "dependency",
	// "binary", "service", or "fixture-data"). An empty string is invalid
	// against SchemaDesiredState.
	Kind string `json:"kind"`
	// Desired states the target condition required for the resource. An empty
	// string is invalid against SchemaDesiredState.
	Desired string `json:"desired"`
	// Current states the observed condition of the resource when inspected. An
	// empty string is invalid against SchemaDesiredState.
	Current string `json:"current"`
	// Status reports whether the resource is satisfied, blocked, or
	// reconcilable using DesiredStateStatus. An empty string is invalid against
	// SchemaDesiredState.
	Status DesiredStateStatus `json:"status"`
	// Action reports how the resource can reach its desired state using
	// DesiredStateAction. An empty string is invalid against
	// SchemaDesiredState.
	Action DesiredStateAction `json:"action"`
	// Message summarizes the resource state or required action for the user. An
	// empty string serializes as an empty JSON string.
	Message string `json:"message"`
	// Detail provides extended diagnostic information beyond Message. An empty
	// string is omitted from JSON.
	Detail string `json:"detail,omitempty"`
	// Reusable reports whether an already-running or pre-existing resource
	// instance can be reused across runs. False means the resource cannot be
	// reused.
	Reusable bool `json:"reusable"`
	// Owned reports whether the devtool manages the lifecycle of this resource.
	// False indicates an externally managed resource.
	Owned bool `json:"owned"`
	// Active reports whether this row is the currently active option, such as
	// the selected row in a mutually exclusive group. False is omitted from
	// JSON.
	Active bool `json:"active,omitempty"`
}

// DesiredStateGroup is a consumer-declared desired-state row cluster.
type DesiredStateGroup struct {
	// Label is the display heading for this group of desired-state rows. An
	// empty string is invalid against SchemaDesiredState.
	Label string `json:"label"`
	// Order is the integer sort key controlling group display order. Zero sorts
	// ahead of positive order values.
	Order int `json:"order"`
	// MutuallyExclusive reports whether exactly one row in Rows must be active
	// at a time. False allows rows in the group to operate independently.
	MutuallyExclusive bool `json:"mutually_exclusive"`
	// Rows lists the desired-state rows belonging to this group. An empty slice
	// is invalid against SchemaDesiredState.
	Rows []DesiredStateRow `json:"rows"`
}

// RunEventSink is the sink a projector emits run events to.
type RunEventSink func(RunEvent)

// WorkspaceProfile supplies consumer-specific workspace metadata and lane
// preparation to the neutral engine. NewRunAttribution reads ConsumerID and
// Node, and RunEngine.Prepare calls PrepareLane and RemediationHint; the
// remaining methods expose workspace paths and output limits to callers that
// build on this port. A consumer dev tool supplies the concrete implementation
// so this package imports nothing consumer-specific.
type WorkspaceProfile interface {
	// RepoRoot is the absolute path to the consumer's repository root.
	RepoRoot() string
	// ModulePath returns the Go module path for the workspace, or "" when
	// it cannot be determined.
	ModulePath() string
	// LogDir is the directory run logs are written under.
	LogDir() string
	// MaxOutputBytes is the opt-in combined stdout/stderr volume limit for
	// a child test process. Consumers bound any retained output separately.
	MaxOutputBytes() int
	// RemediationHint is the consumer-specific guidance appended when desired-state
	// reconciliation is blocked.
	RemediationHint() string
	// ConsumerID identifies the consumer dev tool that owns a run (e.g.
	// "vscode"), for cross-consumer run attribution.
	ConsumerID() string
	// Node identifies the worktree or node a run executes on, for cross-node
	// run attribution.
	Node() string
	// PrepareLane reconciles the lane's required desired state (the desired-state
	// document) before a run. A non-empty LaneReadiness.Blocked means at least one
	// prerequisite could not be met and the run must not proceed. This is the
	// preparation/desired-state hook the neutral engine drives ahead of every
	// run so a missing prerequisite surfaces as a structured lane-blocked
	// result rather than a silent failure.
	PrepareLane(ctx context.Context, laneID string) LaneReadiness
}
