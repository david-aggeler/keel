package vscode

// RunEventKind identifies one run-event wire frame.
// DHF-REQ: keel/requirement-33
type RunEventKind string

// Run-event wire values.
// DHF-REQ: keel/requirement-33
const (
	RunEventKindRunStarted  RunEventKind = "run_started"
	RunEventKindTestStarted RunEventKind = "test_started"
	RunEventKindOutput      RunEventKind = "output"
	RunEventKindPassed      RunEventKind = "passed"
	RunEventKindFailed      RunEventKind = "failed"
	RunEventKindErrored     RunEventKind = "errored"
	RunEventKindCancelled   RunEventKind = "cancelled"
	RunEventKindSkipped     RunEventKind = "skipped"
	RunEventKindCleared     RunEventKind = "cleared"
	RunEventKindArtifact    RunEventKind = "artifact"
	RunEventKindRunFinished RunEventKind = "run_finished"
)

// RunEventSource identifies the run-event producer or initiating surface.
// DHF-REQ: keel/requirement-33
type RunEventSource string

// Run-event source wire values.
// DHF-REQ: keel/requirement-33
const (
	RunEventSourceVSCode   RunEventSource = "vscode"
	RunEventSourceExternal RunEventSource = "external"
	RunEventSourceEditor   RunEventSource = "editor"
)

// FindingSeverity selects the surface for a validation finding.
// DHF-REQ: keel/requirement-33
type FindingSeverity string

// Finding severity wire values.
// DHF-REQ: keel/requirement-33
const (
	FindingSeverityError   FindingSeverity = "error"
	FindingSeverityWarning FindingSeverity = "warning"
)

// ConditionKind identifies a persistent non-result condition.
// DHF-REQ: keel/requirement-33
type ConditionKind string

// Persistent condition wire values.
// DHF-REQ: keel/requirement-33
const (
	ConditionKindParseError              ConditionKind = "parse_error"
	ConditionKindPrerequisiteUnsatisfied ConditionKind = "prerequisite_unsatisfied"
)

// DesiredStateStatus describes the current satisfaction of a target state.
// DHF-REQ: keel/requirement-33
type DesiredStateStatus string

// Desired-state status wire values.
// DHF-REQ: keel/requirement-33
const (
	DesiredStateStatusSatisfied    DesiredStateStatus = "satisfied"
	DesiredStateStatusBlocked      DesiredStateStatus = "blocked"
	DesiredStateStatusReconcilable DesiredStateStatus = "reconcilable"
)

// DesiredStateAction describes how a target state can be reached.
// DHF-REQ: keel/requirement-33
type DesiredStateAction string

// Desired-state action wire values.
// DHF-REQ: keel/requirement-33
const (
	DesiredStateActionReuse               DesiredStateAction = "reuse"
	DesiredStateActionManualSetupRequired DesiredStateAction = "manual_setup_required"
	DesiredStateActionReconcile           DesiredStateAction = "reconcile"
	DesiredStateActionReconcileDuringRun  DesiredStateAction = "reconcile_during_run"
)

// ReconcileState is a rendered desired-state result.
// DHF-REQ: keel/requirement-33
type ReconcileState string

// Reconciliation result wire values.
// DHF-REQ: keel/requirement-33
const (
	ReconcileStatePassed  ReconcileState = "passed"
	ReconcileStateSkipped ReconcileState = "skipped"
)

// TestItemKind identifies a discovery tree node's role.
// DHF-REQ: keel/requirement-33
type TestItemKind string

// Discovery node kind wire values.
// DHF-REQ: keel/requirement-33
const (
	TestItemKindRoot        TestItemKind = "root"
	TestItemKindLane        TestItemKind = "lane"
	TestItemKindPackage     TestItemKind = "package"
	TestItemKindFile        TestItemKind = "file"
	TestItemKindSuite       TestItemKind = "suite"
	TestItemKindTest        TestItemKind = "test"
	TestItemKindProject     TestItemKind = "project"
	TestItemKindGroup       TestItemKind = "group"
	TestItemKindMaintenance TestItemKind = "maintenance"
)
