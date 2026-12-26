// Package testbridge provides the reusable devtool side of keel's VS Code test
// bridge contract. A consumer devtool supplies content providers; this package
// owns the canonical argv tree, protocol JSON emission, config helpers, run
// event streaming, and run.lock serialization.
//
// DHF-REQ: keel/requirement-58
package testbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/david-aggeler/keel/cli"
	"github.com/david-aggeler/keel/vscode"
)

type runtimeKey struct{}
type desiredStateReportKey struct{}

// Runtime carries the process-local sinks and workspace root used while a
// canonical test-bridge command is executing.
// DHF-REQ: keel/requirement-58
type Runtime struct {
	// Root is the workspace root directory used for config files, run locks,
	// run streams, and provider requests. When empty, the bridge falls back to
	// Workspace.Root from the Bridge.
	Root string
	// Protocol receives canonical protocol JSON documents and line-delimited
	// JSON run events emitted by command handlers. When nil, protocol output
	// is discarded through io.Discard.
	Protocol io.Writer
	// Logger receives structured diagnostic records for command dispatch,
	// config outcomes, probe timeouts, stale lock recovery, and terminal run
	// events. When nil, the bridge emits no log records.
	Logger *slog.Logger
	// Now returns the clock time used to stamp desired-state documents, run
	// events, and generated run identifiers. When nil, time.Now is used.
	Now func() time.Time
	// RunID generates the identifier for each run invocation, which also names
	// the run stream file and serves as the run lock token. When nil or when
	// it returns an empty string, the bridge formats an identifier from the
	// current timestamp using Now or time.Now.
	RunID func() string
	// ProbeDeadline bounds one desired-state probe execution. Zero selects
	// DefaultDesiredStateProbeDeadline.
	//
	// DHF-REQ: keel/requirement-129
	ProbeDeadline time.Duration
}

const externalRunStreamRetentionLimit = 32

// externalRunStreamRetentionBytes bounds the spool in bytes, beside — not
// instead of — the count bound above (keel/ac-522).
//
// A count bound implies a volume bound only while runs are the same size.
// keel/change_request-209 broke that coupling: the file-lane path now emits a
// terminal per executed test rather than per package, so one stream's size
// tracks the repository's test count. Measured on the whole-module file lane at
// cr-216: 970 events, 227,070 bytes for one run, against the 469 per-test
// terminals keel/issue-91 recorded earlier — the per-run figure roughly doubled
// between those two observations. A full 32-stream window is therefore ~7.3 MB
// today, and grows with the test suite while the count bound reads as satisfied.
//
// 16 MiB leaves ~2.3x headroom over that measured full window, so the count
// bound keeps binding first at today's sizes and this bound takes over once the
// per-run figure roughly doubles again. It is deliberately not pinned to the
// observation itself: one lane run on one machine is a single sample.
const externalRunStreamRetentionBytes int64 = 16 << 20

// WithRuntime stores Runtime in ctx for a CommandSpec handler.
func WithRuntime(ctx context.Context, rt Runtime) context.Context {
	return context.WithValue(ctx, runtimeKey{}, rt)
}

// RuntimeFrom returns the Runtime stored in ctx by WithRuntime. It returns the
// zero Runtime and false when ctx carries no Runtime.
func RuntimeFrom(ctx context.Context) (Runtime, bool) {
	rt, ok := ctx.Value(runtimeKey{}).(Runtime)
	return rt, ok
}

func withDesiredStateReport(ctx context.Context) context.Context {
	return context.WithValue(ctx, desiredStateReportKey{}, true)
}

// DesiredStateReportRequested reports whether the current DesiredState call is
// serving the read-only desired-state document rather than planning a run.
func DesiredStateReportRequested(ctx context.Context) bool {
	requested, _ := ctx.Value(desiredStateReportKey{}).(bool)
	return requested
}

// Workspace identifies the consumer workspace in protocol envelopes.
type Workspace struct {
	// Root is the consumer workspace root directory. The bridge uses it when
	// Runtime.Root is empty; if both are empty, relative paths resolve against
	// the current working directory.
	Root string
	// Node is the single-segment consumer identifier stamped onto protocol
	// envelopes and used to build the desired-state anchor identifier. It must
	// not contain "::", or command dispatch fails with
	// ErrInvalidDesiredStateNode. When empty, desired-state derivation uses
	// "testbridge" and envelopes fall back to the base name of the resolved
	// root (Runtime.Root first, then Workspace.Root) or "unknown".
	Node string
	// ModulePath is the consumer module path, as informational workspace
	// metadata. keel/testbridge does not read it: the discovery document's
	// module_path comes from the DiscoveryProvider's document, and
	// ValidateDocument rejects that document when its module_path is empty.
	ModulePath string
}

// DiscoveryProvider supplies the test tree content. The package wraps the
// result in the canonical argv and JSON sink discipline.
type DiscoveryProvider interface {
	// Discover returns the consumer's discovery document. The discover verb
	// and every run call it. A non-nil error aborts the verb: discover writes
	// no document, and a run stops before run_started, so no run event is
	// written. The bridge then adds derived items and validates the result
	// with ValidateDocument before it writes it.
	Discover(context.Context) (vscode.DiscoveryDocument, error)
}

// DesiredStateProvider supplies declared desired-state rows for a selection.
// The package executes row probes to derive the protocol state fields.
type DesiredStateProvider interface {
	// DesiredState returns the declared groups and rows for ids; nil ids
	// means every row. A non-nil error has a different effect per verb.
	// discover: the bridge adds one diagnostic item under the desired-state
	// parent and writes the document. desired-state: the verb returns the
	// error and writes no document. run: the bridge writes an errored event
	// with no test id and hands the selections to Runner.Run.
	DesiredState(ctx context.Context, ids []string) (declaration DesiredStateDeclaration, err error)
}

// DesiredStateDeclaration is the consumer-declared structure for desired state.
// Current, Status, Action, and Message are derived by executing row probes.
//
// DHF-REQ: keel/requirement-77
type DesiredStateDeclaration struct {
	// Groups lists the consumer-declared desired-state clusters to probe and
	// render. When nil or empty, the bridge derives no desired-state groups or
	// rows.
	Groups []DesiredStateGroup
	// TeardownPolicy describes how owned resources are cleaned up after a run,
	// copied into the emitted DesiredStateDocument. When empty, no teardown
	// policy text is reported.
	TeardownPolicy string
}

// DesiredStateGroup is a consumer-declared desired-state row cluster.
type DesiredStateGroup struct {
	// Label is the human-readable group name and the source of the derived
	// group identifier segment and ExclusiveGroupResetRequest.GroupLabel. An
	// empty string fails ValidateDocument.
	Label string
	// Order is an integer sort key that orders derived groups in ascending
	// order during discovery while preserving declaration order for ties. Zero
	// sorts before positive values and is copied into the DesiredStateDocument
	// as given.
	Order int
	// MutuallyExclusive marks a group where a valid desired-state document
	// has exactly one active row. The bridge appends a synthesized Unknown State reset
	// peer and keeps the group item itself not runnable. The active row is the
	// one concrete row whose probe reports satisfied, or the Unknown State
	// peer when no concrete row does. When two or more concrete rows report
	// satisfied, all of them are marked active, the DesiredStateDocument fails
	// ValidateDocument and the desired-state verb returns that error. When
	// false, each row is evaluated independently without a synthesized reset
	// peer.
	MutuallyExclusive bool
	// Rows lists the consumer-declared resources in this group, evaluated in
	// slice order. When nil or empty in a group that is not mutually
	// exclusive, no row items are derived and DesiredStateDocument validation
	// rejects the empty group.
	Rows []DesiredStateRow
}

// DesiredStateRow is the consumer registration contract for one desired-state
// row. It deliberately carries no Current, Status, Action, or Active field:
// all four are rendered facts that keel/testbridge derives by executing Probe,
// so a consumer has nowhere to author one. Active is resolved further for a
// mutually-exclusive group, which is the single sanctioned override
// (keel/requirement-88) and still composes on top of the probe verdict.
//
// DHF-REQ: keel/requirement-75
type DesiredStateRow struct {
	// RunID is the test identifier used to run or reconcile this row, and must
	// be unique across a DesiredStateDocument when non-empty. When empty, the
	// row is informational only and cannot be run.
	RunID string
	// Resource names the dependency or environment resource this row
	// represents. Together with RunID and the workspace root it keys the
	// per-pass probe memo. An empty string fails ValidateDocument, which
	// checks rows only on the desired-state verb; discover and run do not
	// check it.
	Resource string
	// Kind classifies the resource using the desired-state schema vocabulary
	// ("tool", "dependency", "binary", "host-port-set", "fixture-data",
	// "credential", "service", or "unknown"). An empty or unrecognized value
	// fails ValidateDocument on the desired-state verb.
	Kind string
	// Desired states the target condition expected for Resource and appears in
	// the derived discovery label. An empty string fails ValidateDocument on
	// the desired-state verb.
	Desired string
	// Detail holds optional supplementary text copied into the derived
	// DesiredStateRow and used to distinguish anonymous row identifiers. When
	// empty, no extra detail is attached.
	Detail string
	// Reusable reports whether an already satisfied resource may be reused
	// across runs, copied into the derived DesiredStateRow. False marks the
	// resource as not reusable.
	Reusable bool
	// Owned reports whether the devtool owns the lifecycle and teardown of the
	// resource, copied into the derived DesiredStateRow. False means the
	// resource is externally managed.
	Owned bool
	// Probe inspects live state for this row and runs at most once per
	// derivation pass under the pass deadline (and runs again after a handled
	// reconcile). The bridge runs it on its own goroutine and stops waiting at
	// the deadline, but cannot stop it: a probe must honor ctx, or it keeps
	// running after the bridge has moved on. A probe abandoned at the deadline
	// renders the row as blocked with action manual_setup_required. A nil
	// Probe fails derivation with a "keel/testbridge:" error.
	Probe DesiredStateProbe
}

// DesiredStateProbe derives the live state for one desired-state row.
// DHF-REQ: keel/requirement-75
type DesiredStateProbe func(context.Context, DesiredStateProbeRequest) DesiredStateProbeResult

// DesiredStateProbeRequest describes the row probe invocation.
// DHF-REQ: keel/requirement-75, keel/requirement-129
type DesiredStateProbeRequest struct {
	// RunID is the RunID declared on the DesiredStateRow being probed. It is
	// empty for informational rows that declare no RunID.
	RunID string
	// Root is the resolved workspace root directory from Runtime.Root or
	// Workspace.Root. It is empty only when neither source supplies a root.
	Root string
}

// DesiredStateProbeResult is the state observed by a desired-state row probe.
type DesiredStateProbeResult struct {
	// Current is the observed state of the resource returned by the probe.
	// When empty, derivation substitutes "unknown".
	Current string
	// Satisfied reports whether Current satisfies the row's Desired state,
	// deriving status "satisfied", action "reuse", and active true. When
	// false, derivation produces status "reconcilable", action
	// "reconcile_during_run", and active false.
	Satisfied bool
	// Message explains the probe verdict for display and run events. When
	// empty, derivation formats "<Resource> is <status>".
	Message string
}

const (
	exclusiveUnknownResource = "Unknown State"
	exclusiveUnknownKind     = "unknown"
	exclusiveUnknownValue    = "unknown"
)

// Runner executes a selected run and emits run events through the package-owned
// writer. RunRequest.IDs may carry more than one selection when the bridge
// batches an editor multi-select or Run All (see runRemainingSelections): a
// conforming Run executes EVERY requested id — not a single representative —
// stopping at the first failing selection and returning its non-zero exit, so
// no member is silently unexecuted with exit 0 (keel/requirement-99). The
// reference consumer keel-demo-dev honors this; keel-dev's keelTestBridge.Run
// now iterates the same way (keel/issue-92).
type Runner interface {
	// Run executes req.IDs and writes their events through emit. A run can
	// call it more than once, one batch at a time.
	//
	// A non-nil error stops the run. The bridge writes skipped for every
	// selection not yet attempted, errored for each selection of the failed
	// batch that has no terminal event yet, and run_finished with the
	// returned exitCode. That exitCode is used as given, so (0, err) gives
	// run_finished exit 0 while the run verb still returns an error.
	//
	// A non-zero exitCode with a nil error does not stop the run: later
	// batches still run, run_finished carries the last non-zero code, and
	// the run verb returns a *RunError with that code.
	Run(ctx context.Context, req RunRequest, emit vscode.RunEventSink) (exitCode int, err error)
}

// ConfigProvider supplies the consumer's test-bridge config template.
type ConfigProvider interface {
	ConfigTemplate() vscode.TestBridgeConfig
}

// WorkspaceProvider supplies workspace metadata used by envelopes and run-event
// attribution.
type WorkspaceProvider interface {
	Workspace() Workspace
}

// MetadataProvider supplies devtool identity for desired-state documents.
type MetadataProvider interface {
	Metadata() vscode.DevtoolMetadata
}

// Bridge-owned maintenance vocabulary. Consumers may reference these ids from
// run handlers, but they do not author the discovery rows or capability arrays.
// DHF-REQ: keel/requirement-87
const (
	MaintenanceGroupID        = "testbridge" + "::maintenance"
	MaintenanceDetectLanesID  = MaintenanceGroupID + "::detect-lanes"
	MaintenanceUnlockID       = MaintenanceGroupID + "::unlock"
	MaintenanceClearResultsID = MaintenanceGroupID + "::clear-results"
	MaintenanceClearStateID   = MaintenanceGroupID + "::clear-state"
)

// DesiredStateGroupIDSuffix is the stable marker that identifies a consumer's
// desired-state anchor — the group the bridge derives desired-state rows under.
// A consumer names its anchor DesiredStateGroupID(<node>); the bridge matches
// that id. The anchor's Label is presentation only and carries no protocol
// meaning, so renaming or localizing the row cannot change derivation.
//
// DHF-REQ: keel/requirement-126
const DesiredStateGroupIDSuffix = "::desired-state"

// ErrInvalidDesiredStateNode names the refusal of a consumer node the
// desired-state marker pair cannot round-trip. Callers match it with
// errors.Is.
//
// DHF-REQ: keel/requirement-126
var ErrInvalidDesiredStateNode = errors.New("keel/testbridge: invalid desired-state node")

// isDesiredStateNode is the one definition of a valid consumer node: non-empty
// and a single segment. Both halves of the exported marker pair consult it, so
// the constructor cannot admit a node the recognizer refuses.
//
// DHF-REQ: keel/requirement-126
func isDesiredStateNode(node string) bool {
	return node != "" && !strings.Contains(node, "::")
}

// requireDesiredStateNode refuses a node that cannot round-trip, naming the
// node and the rule it broke.
func requireDesiredStateNode(node string) error {
	if isDesiredStateNode(node) {
		return nil
	}
	return fmt.Errorf("%w: %q must be non-empty and must not contain %q", ErrInvalidDesiredStateNode, node, "::")
}

// DesiredStateGroupID returns the desired-state anchor id for a consumer node:
// the node, then DesiredStateGroupIDSuffix. The node must be non-empty and a
// single segment — it must not contain "::" — because that is what
// IsDesiredStateGroupID accepts and what keeps ids derived beneath an anchor
// from reading as a second anchor. A node that breaks the rule is refused with
// ErrInvalidDesiredStateNode rather than turned into an id the bridge would
// silently ignore.
//
// DHF-REQ: keel/requirement-126
func DesiredStateGroupID(node string) (string, error) {
	if err := requireDesiredStateNode(node); err != nil {
		return "", err
	}
	return node + DesiredStateGroupIDSuffix, nil
}

// IsDesiredStateGroupID reports whether id is a consumer's desired-state
// anchor: a non-empty single-segment node followed by
// DesiredStateGroupIDSuffix. Ids derived beneath an anchor — group rows and the
// provider-failure diagnostic — are descendants, never a second anchor.
//
// DHF-REQ: keel/requirement-126
func IsDesiredStateGroupID(id string) bool {
	node, ok := strings.CutSuffix(id, DesiredStateGroupIDSuffix)
	return ok && isDesiredStateNode(node)
}

// LanesGroupIDSuffix and FrameworksGroupIDSuffix are the stable markers that
// identify the C and D members of the top-level frame, matching the marker
// discipline DesiredStateGroupIDSuffix already sets for B. A consumer names its
// group <node>::lanes and <node>::frameworks; the bridge matches the suffix, so
// the group's Label stays presentation and carries no protocol meaning.
//
// DHF-REQ: keel/requirement-137
const (
	LanesGroupIDSuffix      = "::lanes"
	FrameworksGroupIDSuffix = "::frameworks"
)

// topLevelFrameOrder is keel's fixed sequence for the four top-level groups. A
// producer owns the order of its own children; it does not own this frame, so
// the bridge restores the sequence whatever order the groups were emitted in
// (keel/ac-563). A root that is not a frame member ranks after all four and
// keeps its emitted position relative to the other non-members.
//
// DHF-REQ: keel/requirement-137, keel/requirement-69
var topLevelFrameOrder = []func(string) bool{
	func(id string) bool { return id == MaintenanceGroupID },
	IsDesiredStateGroupID,
	func(id string) bool { return strings.HasSuffix(id, LanesGroupIDSuffix) },
	func(id string) bool { return strings.HasSuffix(id, FrameworksGroupIDSuffix) },
}

// topLevelFrameRank ranks one root item within the fixed frame.
func topLevelFrameRank(id string) int {
	for rank, matches := range topLevelFrameOrder {
		if matches(id) {
			return rank
		}
	}
	return len(topLevelFrameOrder)
}

// orderTopLevelFrame returns items with the root items resorted into the fixed
// A, B, C, D frame and every non-root item left in its emitted position. Only
// roots move: sibling order below a root is the producer's registration order
// and is normative (keel/ac-547).
//
// DHF-REQ: keel/requirement-137
func orderTopLevelFrame(items []vscode.TestItem) []vscode.TestItem {
	roots := make([]vscode.TestItem, 0, len(items))
	rest := make([]vscode.TestItem, 0, len(items))
	for _, item := range items {
		if item.ParentID == "" {
			roots = append(roots, item)
			continue
		}
		rest = append(rest, item)
	}
	sort.SliceStable(roots, func(i, j int) bool {
		return topLevelFrameRank(roots[i].ID) < topLevelFrameRank(roots[j].ID)
	})
	return append(roots, rest...)
}

// StateClearer supplies the only consumer-owned action behind the
// bridge-owned Group-A vocabulary: clearing local devtool state. A bridge that
// does not implement it fails a run of MaintenanceClearStateID with a
// "keel/testbridge:" error.
type StateClearer interface {
	// ClearState runs when MaintenanceClearStateID is run; req.IDs holds only
	// that id. The int result is the exit code. On (0, nil) the bridge writes
	// passed for the maintenance item. A non-nil error or a non-zero exit
	// code stops the run: later selections are written as skipped and the
	// run verb returns an error.
	ClearState(context.Context, RunRequest, vscode.RunEventSink) (int, error)
}

// LaneProvider describes runnable lanes a consumer may fold into its discovery
// tree before returning a DiscoveryDocument. The detect-lanes maintenance item
// uses it only when the bridge does not implement LaneFileProvider.
type LaneProvider interface {
	// Lanes returns the lane items. detect-lanes writes each item with a
	// non-empty ID and kind lane (or no kind) to .vscode/test-lanes.json. A
	// non-nil error stops detect-lanes before the file is written and stops
	// the run.
	Lanes(context.Context) ([]vscode.TestItem, error)
}

// LaneFileProvider supplies the persisted .vscode/test-lanes.json rows when a
// consumer needs bridge-owned detect-lanes to preserve richer lane semantics.
// It takes precedence over LaneProvider. A bridge that implements neither
// writes an empty lane file.
type LaneFileProvider interface {
	// LaneFile returns the document that detect-lanes writes to
	// .vscode/test-lanes.json. A non-nil error stops detect-lanes before the
	// file is written and stops the run.
	LaneFile(context.Context) (LaneFile, error)
}

// LaneFile is the bridge-written .vscode/test-lanes.json document.
type LaneFile struct {
	// Version is the schema version written to .vscode/test-lanes.json. When
	// zero, detect-lanes defaults it to 1 before encoding.
	Version int `json:"version"`
	// Lanes holds the lane entries persisted to .vscode/test-lanes.json in
	// emission order. When nil, detect-lanes normalizes it to an empty JSON
	// array before encoding.
	Lanes []LaneEntry `json:"lanes"`
}

// LaneEntry is one persisted lane row in a bridge-written lane file.
// DHF-REQ: keel/requirement-51
type LaneEntry struct {
	// ID is the lane identifier written to .vscode/test-lanes.json and
	// reported in detect-lanes output events. An empty string is encoded as ""
	// without defaulting.
	ID string `json:"id"`
	// Label is the display name for the lane in .vscode/test-lanes.json. An
	// empty string is encoded as "" without defaulting.
	Label string `json:"label"`
	// Description summarizes what the lane runs for display in
	// .vscode/test-lanes.json. An empty string is encoded as "".
	Description string `json:"description"`
	// Framework names the test framework that executes the lane. When empty,
	// the field is omitted from the JSON output.
	Framework string `json:"framework,omitempty"`
	// RequiredResources lists the desired-state resource names the lane
	// depends on. When nil or empty, the field is omitted from the JSON
	// output.
	RequiredResources []string `json:"required_resources,omitempty"`
	// Members lists key-value descriptors identifying the test targets
	// belonging to the lane. A nil slice is encoded as JSON null; use an empty
	// slice to encode [].
	Members []map[string]string `json:"members"`
	// Prerequisites lists prerequisite names or lane identifiers required
	// before running the lane. A nil slice is encoded as JSON null; use an
	// empty slice to encode [].
	Prerequisites []string `json:"prerequisites"`
}

type bridgeLanesFile struct {
	Version int          `json:"version"`
	Lanes   []bridgeLane `json:"lanes"`
}

type bridgeLane struct {
	ID                string              `json:"id"`
	Label             string              `json:"label"`
	Framework         string              `json:"framework,omitempty"`
	RequiredResources []string            `json:"required_resources,omitempty"`
	Members           []map[string]string `json:"members,omitempty"`
}

// Bridge is the provider set required by the canonical command tree.
type Bridge interface {
	DiscoveryProvider
	DesiredStateProvider
	Runner
	ConfigProvider
	WorkspaceProvider
	MetadataProvider
}

type lockExemptRunner interface {
	LockExemptRun([]string) bool
}

// RunRequest is the package-owned runner invocation contract.
type RunRequest struct {
	// IDs lists the test identifiers to execute in order. Known identifiers
	// arrive resolved: an alias becomes its canonical id and a group expands
	// to its runnable leaves. On a real run (not --dry-run) an identifier
	// that discovery does not know is passed through unchanged, so a Runner
	// must handle ids it did not advertise. --dry-run rejects unknown ids
	// with a usage error instead.
	// The bridge invokes Runner.Run and StateClearer.ClearState only with a
	// non-empty slice; an empty slice means there is nothing to run.
	IDs []string
	// RunID is the identifier assigned to the enclosing run invocation,
	// matching the run identifier stamped on emitted run events. It is empty
	// only when constructed directly without a run identifier.
	RunID string
	// Root is the resolved workspace root directory from Runtime.Root or
	// Workspace.Root. It is empty only when neither source supplies a root.
	Root string
}

// NewCommandSpec returns a dispatch root for the canonical protocol token:
// test-bridge discover|desired-state|run and config-init|config-upgrade.
//
// DHF-REQ: keel/requirement-58, keel/requirement-60, keel/requirement-107
func NewCommandSpec(bridge Bridge) *cli.CommandSpec {
	var discoverFormat string
	var desiredStateFormat string
	var desiredStateIDs []string
	var runIDs []string
	var runDryRun bool
	var runSource string
	return &cli.CommandSpec{
		Subcommands: []*cli.CommandSpec{
			{
				Name:  "test-bridge",
				Short: "Serve VS Code test-bridge protocol commands.",
				Subcommands: []*cli.CommandSpec{
					{Name: "config-init", UsageSuffix: "test-bridge config-init", Short: "Write .vscode/test-bridge.json if absent.", HelpCategory: "Config", Positionals: []cli.PositionalSpec{{Name: "args", Min: 0, Max: 0}}, Handler: guardWorkspace(bridge, handleConfigInit(bridge))},
					{Name: "config-upgrade", UsageSuffix: "test-bridge config-upgrade", Short: "Upgrade .vscode/test-bridge.json to the current schema.", HelpCategory: "Config", Positionals: []cli.PositionalSpec{{Name: "args", Min: 0, Max: 0}}, Handler: guardWorkspace(bridge, handleConfigUpgrade(bridge))},
					{Name: "discover", UsageSuffix: "test-bridge discover [--format json]", Short: "Emit the test discovery document.", HelpCategory: "Tests", Positionals: []cli.PositionalSpec{{Name: "args", Min: 0, Max: 0}}, Flags: []cli.FlagSpec{{Name: "format", Placeholder: "json", Default: "json", Enum: []string{"json"}, Description: "Output format.", StringTarget: &discoverFormat}}, Handler: guardWorkspace(bridge, handleDiscover(bridge, &discoverFormat))},
					{Name: "desired-state", UsageSuffix: "test-bridge desired-state [--format json] [--id test-id]", Short: "Emit the read-only desired-state document.", HelpCategory: "Tests", Positionals: []cli.PositionalSpec{{Name: "args", Min: 0, Max: 0}}, Flags: []cli.FlagSpec{{Name: "format", Placeholder: "json", Default: "json", Enum: []string{"json"}, Description: "Output format.", StringTarget: &desiredStateFormat}, {Name: "id", Placeholder: "test-id", Repeatable: true, Description: "Selected test id.", StringSliceTarget: &desiredStateIDs}}, Handler: guardWorkspace(bridge, handleDesiredState(bridge, &desiredStateFormat, &desiredStateIDs))},
					{Name: "run", UsageSuffix: "test-bridge run [--dry-run] [--source surface] --id test-id", Short: "Run selected tests.", HelpCategory: "Tests", Positionals: []cli.PositionalSpec{{Name: "args", Min: 0, Max: 0}}, Flags: []cli.FlagSpec{{Name: "id", Placeholder: "test-id", Repeatable: true, Required: true, Description: "Selected test id.", StringSliceTarget: &runIDs}, {Name: "dry-run", Description: "Resolve selected test ids without executing them.", BoolTarget: &runDryRun}, {Name: "source", Placeholder: "surface", Default: defaultRunSource, Enum: runSourceSurfaces, Description: "Initiating surface stamped onto every run event.", StringTarget: &runSource}}, Handler: guardWorkspace(bridge, handleRun(bridge, &runIDs, &runDryRun, &runSource))},
				},
			},
		},
	}
}

// guardWorkspace validates the consumer's workspace once per dispatch, before
// any protocol work runs. CommandSpec is the bridge's only entry point, so
// every command surface inherits the check from here.
//
// DHF-REQ: keel/requirement-126
func guardWorkspace(bridge Bridge, next cli.Handler) cli.Handler {
	return func(ctx context.Context, args []string) error {
		if err := validateWorkspace(bridge.Workspace()); err != nil {
			return err
		}
		return next(ctx, args)
	}
}

func handleDiscover(bridge Bridge, format *string) cli.Handler {
	return func(ctx context.Context, args []string) error {
		rt := runtimeOrDefault(ctx, bridge)
		_ = format
		logBridgeDispatch(rt, "discover", bridgeDispatchLog{Args: args})
		ctx = withProbePass(ctx, rt.ProbeDeadline)
		doc, err := discoverWithDerivedDesiredState(ctx, bridge)
		if err != nil {
			return err
		}
		return writeDocument(rt, doc)
	}
}

func discoverWithDerivedDesiredState(ctx context.Context, bridge Bridge) (vscode.DiscoveryDocument, error) {
	doc, err := bridge.Discover(ctx)
	if err != nil {
		return vscode.DiscoveryDocument{}, err
	}
	doc, err = deriveMaintenanceDiscovery(doc)
	if err != nil {
		return vscode.DiscoveryDocument{}, err
	}
	doc, err = deriveDesiredStateDiscovery(ctx, bridge, doc)
	if err != nil {
		return vscode.DiscoveryDocument{}, err
	}
	doc.Items = orderTopLevelFrame(doc.Items)
	return doc, nil
}

// DHF-REQ: keel/requirement-87
func deriveMaintenanceDiscovery(doc vscode.DiscoveryDocument) (vscode.DiscoveryDocument, error) {
	doc.Capabilities.ClearResultsTestIDs = []string{MaintenanceClearResultsID}
	doc.Capabilities.ClearStateTestIDs = []string{MaintenanceClearStateID}
	doc.Items = appendMissingDiscoveryItems(doc.Items, bridgeMaintenanceItems()...)
	return doc, nil
}

func bridgeMaintenanceItems() []vscode.TestItem {
	return []vscode.TestItem{
		{
			ID:       MaintenanceGroupID,
			Label:    "A - Test Bridge Maintenance",
			Kind:     vscode.TestItemKindGroup,
			Profiles: []string{},
		},
		bridgeMaintenanceItem(MaintenanceDetectLanesID, "detect lanes"),
		bridgeMaintenanceItem(MaintenanceUnlockID, "unlock test bridge"),
		bridgeMaintenanceItem(MaintenanceClearResultsID, "clear test results"),
		bridgeMaintenanceItem(MaintenanceClearStateID, "clear local test state"),
	}
}

func bridgeMaintenanceItem(id, label string) vscode.TestItem {
	return vscode.TestItem{
		ID:          id,
		ParentID:    MaintenanceGroupID,
		Label:       label,
		Kind:        vscode.TestItemKindMaintenance,
		Framework:   "testbridge",
		Runner:      "testbridge",
		RunnerLabel: "testbridge",
		Runnable:    true,
		Profiles:    []string{"run"},
	}
}

func appendMissingDiscoveryItems(items []vscode.TestItem, candidates ...vscode.TestItem) []vscode.TestItem {
	seen := make(map[string]struct{}, len(items)+len(candidates))
	for _, item := range items {
		seen[item.ID] = struct{}{}
	}
	for _, item := range candidates {
		if _, ok := seen[item.ID]; ok {
			continue
		}
		items = append(items, item)
		seen[item.ID] = struct{}{}
	}
	return items
}

// DHF-REQ: keel/requirement-74, keel/requirement-83, keel/requirement-95
func deriveDesiredStateDiscovery(ctx context.Context, bridge Bridge, doc vscode.DiscoveryDocument) (vscode.DiscoveryDocument, error) {
	parent, ok := desiredStateParent(doc.Items)
	if !ok {
		return doc, nil
	}
	doc.Items = withoutDesiredStateChildren(doc.Items, parent.ID)
	desiredState, err := bridge.DesiredState(ctx, nil)
	if err != nil {
		doc.Items = append(doc.Items, desiredStateDiagnosticItem(parent.ID, err))
		if err := validateUniqueDiscoveryItemIDs(doc.Items); err != nil {
			return vscode.DiscoveryDocument{}, err
		}
		return doc, nil
	}
	rt := runtimeOrDefault(ctx, bridge)
	items, reconcile, err := desiredStateDeclarationDiscoveryItems(ctx, runtimeRoot(rt, bridge), parent.ID, desiredState.Groups)
	if err != nil {
		return vscode.DiscoveryDocument{}, err
	}
	doc.Items = append(doc.Items, items...)
	doc.Capabilities.ReconcileResults = reconcile
	if err := validateUniqueDiscoveryItemIDs(doc.Items); err != nil {
		return vscode.DiscoveryDocument{}, err
	}
	return doc, nil
}

func validateUniqueDiscoveryItemIDs(items []vscode.TestItem) error {
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if _, ok := seen[item.ID]; ok {
			return fmt.Errorf("keel/testbridge: duplicate discovery item id %q", item.ID)
		}
		seen[item.ID] = struct{}{}
	}
	return nil
}

func withoutDesiredStateChildren(items []vscode.TestItem, parentID string) []vscode.TestItem {
	remove := map[string]bool{}
	changed := true
	for changed {
		changed = false
		for _, item := range items {
			if item.ParentID == parentID || remove[item.ParentID] {
				if !remove[item.ID] {
					remove[item.ID] = true
					changed = true
				}
			}
		}
	}
	filtered := items[:0]
	for _, item := range items {
		if remove[item.ID] {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}

// desiredStateParent resolves the anchor the consumer emitted, keyed on the
// exported marker. The anchor's Label never enters the decision.
//
// DHF-REQ: keel/requirement-126
func desiredStateParent(items []vscode.TestItem) (vscode.TestItem, bool) {
	for _, item := range items {
		if item.Kind == vscode.TestItemKindGroup && IsDesiredStateGroupID(item.ID) {
			return item, true
		}
	}
	return vscode.TestItem{}, false
}

func desiredStateDiagnosticItem(parentID string, err error) vscode.TestItem {
	return vscode.TestItem{
		ID:       parentID + "::diagnostic::desired-state",
		ParentID: parentID,
		Label:    "desired-state unavailable",
		Kind:     vscode.TestItemKindGroup,
		Runnable: false,
		Profiles: []string{},
		// DHF-REQ: keel/requirement-138
		Description: err.Error(),
	}
}

// desiredStateDeclarationDiscoveryItems derives the B-group discovery items
// and, alongside them, the bridge-computed reconcile_results capability
// content: one rendered-state stamp per mutually-exclusive row with a run
// id — the derived-active row passed, every other row (including the
// synthetic Unknown State peer) skipped. Non-exclusive groups emit passed for
// satisfied rows with run ids and no entry for every other row. Consumers
// replay exactly those stamps on every refresh, overwriting stale rendered
// results.
//
// DHF-REQ: keel/requirement-75, keel/requirement-83, keel/requirement-88, keel/requirement-97, keel/requirement-145
func desiredStateDeclarationDiscoveryItems(ctx context.Context, root, parentID string, groups []DesiredStateGroup) ([]vscode.TestItem, []vscode.ReconcileResult, error) {
	groups = append([]DesiredStateGroup(nil), groups...)
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].Order < groups[j].Order })
	items := make([]vscode.TestItem, 0)
	var reconcile []vscode.ReconcileResult
	for _, group := range groups {
		groupID := parentID + "::group::" + stableIDSegment(group.Label)
		derivedRows, err := deriveDesiredStateGroupRows(ctx, root, parentID, group)
		if err != nil {
			return nil, nil, err
		}
		runnable := !group.MutuallyExclusive && desiredStateGroupHasRunnableRows(group)
		profiles := []string{}
		if runnable {
			profiles = []string{"run"}
		}
		groupItem := vscode.TestItem{
			ID:                groupID,
			ParentID:          parentID,
			Label:             group.Label,
			Kind:              vscode.TestItemKindGroup,
			Runnable:          runnable,
			Profiles:          profiles,
			DesiredStateGroup: &vscode.DesiredStateGroupFacts{MutuallyExclusive: group.MutuallyExclusive},
		}
		items = append(items, groupItem)
		rowIDs := make([]string, 0, len(derivedRows))
		for _, row := range derivedRows {
			if row.Declaration.RunID != "" {
				rowIDs = append(rowIDs, row.Declaration.RunID)
			}
		}
		// A desired-state row reports the same measured last run a lane does:
		// both are runnable items, and a tree that reports a duration for one
		// and not the other differs in what it says about the same fact
		// (keel/ac-579). The enclosing group is not a row — running it runs its
		// rows — so no stream is attributable to it and it carries no
		// measurement.
		//
		// DHF-REQ: keel/requirement-138
		lastRuns := vscode.LatestLaneRuns(root, rowIDs)
		for _, row := range derivedRows {
			item := desiredStateDeclarationDiscoveryItem(groupID, row.Declaration, row.State)
			item.LastRun = lastRuns[item.ID].Facts()
			items = append(items, item)
		}
		if group.MutuallyExclusive {
			reconcile = append(reconcile, exclusiveGroupReconcileResults(derivedRows)...)
		} else {
			reconcile = append(reconcile, nonExclusiveGroupReconcileResults(derivedRows)...)
		}
	}
	return items, reconcile, nil
}

// exclusiveGroupReconcileResults renders one stamp per runnable row of an
// exclusive group: the derived-active row passed, every other row skipped,
// each message naming the active member.
//
// DHF-REQ: keel/requirement-97
func exclusiveGroupReconcileResults(derivedRows []derivedDesiredStateRow) []vscode.ReconcileResult {
	activeResource := ""
	for _, row := range derivedRows {
		if row.State.Active {
			activeResource = row.State.Resource
			break
		}
	}
	results := make([]vscode.ReconcileResult, 0, len(derivedRows))
	for _, row := range derivedRows {
		if row.State.RunID == "" {
			continue
		}
		if row.State.Active {
			results = append(results, vscode.ReconcileResult{
				TestID:  row.State.RunID,
				State:   vscode.ReconcileStatePassed,
				Message: row.State.Resource + " is active",
			})
			continue
		}
		message := "not active"
		if activeResource != "" {
			message = "not active (" + activeResource + " is active)"
		}
		results = append(results, vscode.ReconcileResult{
			TestID:  row.State.RunID,
			State:   vscode.ReconcileStateSkipped,
			Message: message,
		})
	}
	return results
}

// nonExclusiveGroupReconcileResults renders only the rows whose current
// bridge-derived state is satisfied. Non-satisfied rows are omitted so
// discovery never asserts failed or skipped for a row that did not run.
//
// DHF-REQ: keel/requirement-145
func nonExclusiveGroupReconcileResults(derivedRows []derivedDesiredStateRow) []vscode.ReconcileResult {
	results := make([]vscode.ReconcileResult, 0, len(derivedRows))
	for _, row := range derivedRows {
		if row.State.RunID == "" || row.State.Status != vscode.DesiredStateStatusSatisfied {
			continue
		}
		results = append(results, vscode.ReconcileResult{
			TestID:  row.State.RunID,
			State:   vscode.ReconcileStatePassed,
			Message: row.State.Resource + " is satisfied (current=" + row.State.Current + ")",
		})
	}
	return results
}

func desiredStateGroupHasRunnableRows(group DesiredStateGroup) bool {
	for _, row := range group.Rows {
		if row.RunID != "" {
			return true
		}
	}
	return false
}

func desiredStateDeclarationDiscoveryItem(parentID string, row DesiredStateRow, derived vscode.DesiredStateRow) vscode.TestItem {
	action := derived.Action
	id := row.RunID
	if id == "" {
		id = parentID + "::row::" + stableIDSegment(strings.Join([]string{row.Resource, row.Kind, row.Desired, row.Detail}, "-"))
	}
	profiles := []string{}
	if row.RunID != "" {
		profiles = []string{"run"}
	}
	return vscode.TestItem{
		ID:       id,
		ParentID: parentID,
		Label:    fmt.Sprintf("%s: %s", row.Resource, row.Desired),
		Kind:     vscode.TestItemKindGroup,
		Runnable: row.RunID != "",
		Profiles: profiles,
		DesiredStateRow: &vscode.DesiredStateRowFacts{
			Current: derived.Current,
			Action:  action,
			Active:  derived.Active,
		},
	}
}

func stableIDSegment(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "diagnostic"
	}
	return out
}

// DHF-REQ: keel/requirement-60, keel/requirement-107
func handleDesiredState(bridge Bridge, format *string, ids *[]string) cli.Handler {
	return func(ctx context.Context, args []string) error {
		rt := runtimeOrDefault(ctx, bridge)
		_ = format
		selected := append([]string(nil), (*ids)...)
		logBridgeDispatch(rt, "desired-state", bridgeDispatchLog{Args: args, IDs: selected})
		ctx = withProbePass(ctx, rt.ProbeDeadline)
		doc, err := deriveDesiredStateDeclaration(ctx, bridge, selected)
		if err != nil {
			return err
		}
		return writeDocument(rt, doc)
	}
}

// DHF-REQ: keel/requirement-75, keel/requirement-88
// DHF-REQ: keel/requirement-84
func deriveDesiredStateDeclaration(ctx context.Context, bridge Bridge, ids []string) (vscode.DesiredStateDocument, error) {
	var err error
	ids, err = resolveDesiredStateSelectionIDs(ctx, bridge, ids)
	if err != nil {
		return vscode.DesiredStateDocument{}, err
	}
	reportCtx := withDesiredStateReport(ctx)
	declared, err := bridge.DesiredState(reportCtx, ids)
	if err != nil {
		return vscode.DesiredStateDocument{}, err
	}
	rt := runtimeOrDefault(ctx, bridge)
	root := runtimeRoot(rt, bridge)
	rootID, err := desiredStateRootID(bridge)
	if err != nil {
		return vscode.DesiredStateDocument{}, err
	}
	groups := make([]vscode.DesiredStateGroup, 0, len(declared.Groups))
	for _, group := range declared.Groups {
		derivedRows, err := deriveDesiredStateGroupRows(reportCtx, root, rootID, group)
		if err != nil {
			return vscode.DesiredStateDocument{}, err
		}
		rows := make([]vscode.DesiredStateRow, 0, len(derivedRows))
		for _, row := range derivedRows {
			rows = append(rows, row.State)
		}
		groups = append(groups, vscode.DesiredStateGroup{
			Label:             group.Label,
			Order:             group.Order,
			MutuallyExclusive: group.MutuallyExclusive,
			Rows:              rows,
		})
	}
	return vscode.DesiredStateDocument{
		Version:        3,
		Devtool:        bridge.Metadata(),
		Workspace:      workspaceNode(bridge.Workspace(), root),
		GeneratedAt:    runtimeNow(rt),
		Groups:         groups,
		TeardownPolicy: declared.TeardownPolicy,
	}, nil
}

func resolveDesiredStateSelectionIDs(ctx context.Context, bridge Bridge, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if !hasDesiredStateGroupSelection(ids) {
		return ids, nil
	}
	doc, err := discoverWithDerivedDesiredState(ctx, bridge)
	if err != nil {
		return nil, err
	}
	items := make(map[string]vscode.TestItem, len(doc.Items))
	for _, item := range doc.Items {
		items[item.ID] = item
	}
	resolved := make([]string, 0, len(ids))
	seen := map[string]struct{}{}
	appendID := func(id string) {
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		resolved = append(resolved, id)
	}
	for _, id := range ids {
		item, ok := items[id]
		if !ok {
			appendID(id)
			continue
		}
		targetID := item.ID
		if item.CanonicalID != "" {
			targetID = item.CanonicalID
		}
		target, ok := items[targetID]
		if !ok {
			appendID(targetID)
			continue
		}
		if !desiredStateGroupItem(target) {
			appendID(targetID)
			continue
		}
		for _, child := range runnableDesiredStateGroupChildren(doc.Items, targetID) {
			appendID(child.ID)
		}
	}
	return resolved, nil
}

func hasDesiredStateGroupSelection(ids []string) bool {
	for _, id := range ids {
		if strings.Contains(id, "::group::") {
			return true
		}
	}
	return false
}

type derivedDesiredStateRow struct {
	Declaration DesiredStateRow
	State       vscode.DesiredStateRow
}

// DHF-REQ: keel/requirement-88
func deriveDesiredStateGroupRows(ctx context.Context, root, parentID string, group DesiredStateGroup) ([]derivedDesiredStateRow, error) {
	rows := make([]derivedDesiredStateRow, 0, len(group.Rows)+1)
	satisfied := make([]int, 0, len(group.Rows))
	for _, row := range group.Rows {
		derived, err := deriveDesiredStateRow(ctx, root, row)
		if err != nil {
			return nil, err
		}
		if group.MutuallyExclusive && derived.Status == vscode.DesiredStateStatusSatisfied {
			satisfied = append(satisfied, len(rows))
		}
		rows = append(rows, derivedDesiredStateRow{Declaration: row, State: derived})
	}
	if !group.MutuallyExclusive {
		return rows, nil
	}
	for i := range rows {
		rows[i].State.Active = false
	}
	unknownActive := len(satisfied) == 0
	if len(satisfied) == 1 {
		rows[satisfied[0]].State.Active = true
	} else if len(satisfied) > 1 {
		for _, index := range satisfied {
			rows[index].State.Active = true
		}
	}
	unknown := exclusiveUnknownState(parentID, group.Label, unknownActive)
	rows = append(rows, derivedDesiredStateRow{
		Declaration: DesiredStateRow{
			RunID:    unknown.RunID,
			Resource: unknown.Resource,
			Kind:     unknown.Kind,
			Desired:  unknown.Desired,
			Reusable: unknown.Reusable,
			Owned:    unknown.Owned,
		},
		State: unknown,
	})
	return rows, nil
}

func exclusiveUnknownState(parentID, groupLabel string, active bool) vscode.DesiredStateRow {
	message := "no concrete alternative is active"
	if !active {
		message = "a concrete alternative is active"
	}
	return vscode.DesiredStateRow{
		RunID:    exclusiveUnknownRunID(parentID, groupLabel),
		Resource: exclusiveUnknownResource,
		Kind:     exclusiveUnknownKind,
		Desired:  exclusiveUnknownValue,
		Current:  exclusiveUnknownValue,
		Status:   vscode.DesiredStateStatusSatisfied,
		Action:   vscode.DesiredStateActionReuse,
		Message:  message,
		Reusable: true,
		Owned:    false,
		Active:   active,
	}
}

func exclusiveUnknownRunID(parentID, groupLabel string) string {
	return parentID + "::group::" + stableIDSegment(groupLabel) + "::unknown"
}

func desiredStateRootID(bridge Bridge) (string, error) {
	node := bridge.Workspace().Node
	if node == "" {
		node = "testbridge"
	}
	return DesiredStateGroupID(node)
}

func isExclusiveUnknownRunID(id string) bool {
	return strings.Contains(id, "::desired-state::group::") && strings.HasSuffix(id, "::unknown")
}

// DHF-REQ: keel/requirement-129, keel/requirement-75
func deriveDesiredStateRow(ctx context.Context, root string, row DesiredStateRow) (vscode.DesiredStateRow, error) {
	if row.Probe == nil {
		return vscode.DesiredStateRow{}, fmt.Errorf("keel/testbridge: desired-state row %q has no probe", row.Resource)
	}
	result, err := executeDesiredStateProbe(ctx, root, row)
	if err != nil {
		var bound probeBoundError
		if !errors.As(err, &bound) {
			return vscode.DesiredStateRow{}, err
		}
		logDesiredStateProbeAbandoned(ctx, bound)
		return abandonedDesiredState(row, bound), nil
	}
	current := result.Current
	if current == "" {
		current = "unknown"
	}
	status := vscode.DesiredStateStatusReconcilable
	action := vscode.DesiredStateActionReconcileDuringRun
	if result.Satisfied {
		status = vscode.DesiredStateStatusSatisfied
		action = vscode.DesiredStateActionReuse
	}
	message := result.Message
	if message == "" {
		message = fmt.Sprintf("%s is %s", row.Resource, status)
	}
	return vscode.DesiredStateRow{
		RunID:    row.RunID,
		Resource: row.Resource,
		Kind:     row.Kind,
		Desired:  row.Desired,
		Current:  current,
		Status:   status,
		Action:   action,
		Message:  message,
		Detail:   row.Detail,
		Reusable: row.Reusable,
		Owned:    row.Owned,
		// The probe is the single source for all four rendered facts. A row is
		// active exactly when its probe reports the resource satisfied; the
		// mutually-exclusive resolution keel/requirement-88 owns composes on top
		// of this derived base rather than on a consumer-declared value.
		Active: result.Satisfied,
	}, nil
}

// defaultRunSource is the run-event source a bridge run stamps when the caller
// declares no initiating surface. It is the historical value, so a caller that
// predates the --source flag keeps producing the stream it always produced.
//
// runSourceSurfaces are the surfaces a caller may declare. "external" is not
// among them: it names an imported stream, which no bridge run produces.
//
// DHF-REQ: keel/requirement-36
const defaultRunSource = "vscode"

var runSourceSurfaces = []string{defaultRunSource, editorRunSource}

// editorRunSource marks a run the VS Code editor itself initiated, so the
// extension's external-run mirror can skip the spool file that run writes.
const editorRunSource = "editor"

// DHF-REQ: keel/requirement-58, keel/requirement-107
// DHF-REQ: keel/requirement-147
// DHF-REQ: keel/requirement-86
// DHF-REQ: keel/requirement-36
func handleRun(bridge Bridge, ids *[]string, dryRun *bool, source *string) cli.Handler {
	return func(ctx context.Context, args []string) error {
		rt := runtimeOrDefault(ctx, bridge)
		selected := append([]string(nil), (*ids)...)
		strict := *dryRun
		logBridgeDispatch(rt, "run", bridgeDispatchLog{Args: args, IDs: selected, DryRun: boolPtr(*dryRun)})
		ctx = withProbePass(ctx, rt.ProbeDeadline)
		requests, err := resolveRunRequests(ctx, bridge, selected, strict)
		if err != nil {
			logBridgeDispatch(rt, "run", bridgeDispatchLog{Args: args, IDs: selected, DryRun: boolPtr(*dryRun), Err: err})
			return err
		}
		if *dryRun {
			writer := newRunProtocolWriter(rt, bridge.Workspace(), newRunID(rt), *source)
			// DHF-REQ: keel/requirement-147 (keel/ac-609)
			writer(vscode.RunEvent{Event: vscode.RunEventKindRunStarted, Live: boolPtr(false), Requested: runResolutionRequests(requests)})
			return nil
		}
		selected = runResolutionIDs(requests)
		runID := newRunID(rt)
		writer, closeWriter, err := newRunWriter(rt, bridge.Workspace(), runID, *source)
		if err != nil {
			return err
		}
		defer closeWriter()
		settled := newRunEventSettlementTracker(writer)
		writer = settled.Write
		exitCode := 1
		writer(vscode.RunEvent{Event: vscode.RunEventKindRunStarted, Live: boolPtr(true), Requested: runResolutionRequests(requests)})
		if !bridgeLockExempt(bridge, selected) {
			releaseLock, err := acquireRunLock(runtimeRoot(rt, bridge), selected, runID, rt.Logger)
			if err != nil {
				vscode.EmitRunError(selected, err.Error(), writer)
				writer(vscode.RunEvent{Event: vscode.RunEventKindRunFinished, ExitCode: &exitCode})
				return err
			}
			defer func() {
				if err := releaseLock(); err != nil && rt.Logger != nil {
					rt.Logger.Warn("release testbridge run lock", "error", err.Error())
				}
			}()
		}

		root := runtimeRoot(rt, bridge)
		var remaining []runResolution
		var erroredIDs []string
		exitCode, remaining, runErr := runDesiredStateSelections(ctx, bridge, requests, writer)
		if runErr != nil {
			erroredIDs = settled.UnsettledRunResolutionIDs(requests)
		}
		if runErr == nil && len(remaining) > 0 {
			exitCode, erroredIDs, runErr = runRemainingSelections(ctx, bridge, remaining, runID, root, writer)
		}
		if runErr != nil {
			erroredIDs = settled.UnsettledIDs(erroredIDs)
			if len(erroredIDs) > 0 {
				vscode.EmitRunError(erroredIDs, runErr.Error(), writer)
			} else {
				writer(vscode.RunEvent{Event: vscode.RunEventKindErrored, Message: runErr.Error()})
			}
		}
		writer(vscode.RunEvent{Event: vscode.RunEventKindRunFinished, ExitCode: &exitCode})
		if runErr != nil {
			return &RunError{code: exitCode, Err: runErr}
		}
		if exitCode != 0 {
			return &RunError{code: exitCode, Err: fmt.Errorf("keel/testbridge: run exited %d", exitCode)}
		}
		return nil
	}
}

func bridgeLockExempt(bridge Bridge, ids []string) bool {
	if len(ids) == 1 && ids[0] == MaintenanceUnlockID {
		return true
	}
	locker, ok := bridge.(lockExemptRunner)
	return ok && locker.LockExemptRun(ids)
}

type runEventSettlementTracker struct {
	write   vscode.RunEventSink
	settled map[string]struct{}
}

func newRunEventSettlementTracker(write vscode.RunEventSink) *runEventSettlementTracker {
	return &runEventSettlementTracker{
		write:   write,
		settled: map[string]struct{}{},
	}
}

// Write prevents duplicate terminal events for the same test_id from leaving
// the producer stream. Run-level terminal events without a test_id still pass
// through because they do not settle a row.
//
// DHF-REQ: keel/requirement-71
func (t *runEventSettlementTracker) Write(event vscode.RunEvent) {
	if event.TestID != "" {
		if vscode.IsTerminalRunEvent(event.Event) {
			if _, ok := t.settled[event.TestID]; ok {
				return
			}
			t.settled[event.TestID] = struct{}{}
		}
	}
	t.write(event)
}

// DHF-REQ: keel/requirement-71
func (t *runEventSettlementTracker) UnsettledRunResolutionIDs(requests []runResolution) []string {
	ids := make([]string, 0, len(requests))
	seen := map[string]struct{}{}
	for _, request := range requests {
		id := request.Request.ID
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		if _, ok := t.settled[id]; ok {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

func (t *runEventSettlementTracker) UnsettledIDs(ids []string) []string {
	unsettled := make([]string, 0, len(ids))
	seen := map[string]struct{}{}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		if _, ok := t.settled[id]; ok {
			continue
		}
		unsettled = append(unsettled, id)
	}
	return unsettled
}

// DHF-REQ: keel/requirement-75, keel/requirement-88, keel/requirement-98
func runDesiredStateSelections(ctx context.Context, bridge Bridge, requests []runResolution, writer vscode.RunEventSink) (int, []runResolution, error) {
	ids := runResolutionIDs(requests)
	declared, err := bridge.DesiredState(ctx, ids)
	if err != nil {
		// A failed resolution degrades visibly rather than aborting the run
		// (the symmetric choice with the discovery path's diagnostic item):
		// the selections still fall through to the remaining-selection path,
		// but the failure is stated in the event stream and in the log
		// instead of sharing the no-rows-matched return shape.
		// DHF-REQ: keel/requirement-124
		logDesiredStateResolutionFailure(runtimeOrDefault(ctx, bridge), ids, err)
		writer(vscode.RunEvent{
			Event:   vscode.RunEventKindErrored,
			Message: fmt.Sprintf("desired-state resolution failed for %s: %s", strings.Join(ids, ", "), err.Error()),
		})
		return 0, append([]runResolution{}, requests...), nil
	}
	rt := runtimeOrDefault(ctx, bridge)
	rows := desiredStateDeclarationsByRunID(declared)
	remaining := make([]runResolution, 0, len(requests))
	exitCode := 0
	for _, request := range requests {
		id := request.Request.ID
		if isExclusiveUnknownRunID(id) {
			writer(vscode.RunEvent{Event: vscode.RunEventKindTestStarted, TestID: id})
			resetExit, resetErr := runExclusiveGroupReset(ctx, bridge, declared, id, runtimeRoot(rt, bridge), writer)
			if resetErr != nil {
				writer(vscode.RunEvent{Event: vscode.RunEventKindFailed, TestID: id, Message: resetErr.Error()})
				return 1, remaining, resetErr
			}
			if resetExit != 0 {
				writer(vscode.RunEvent{Event: vscode.RunEventKindFailed, TestID: id, Message: fmt.Sprintf("exclusive group reset exited %d", resetExit)})
				exitCode = 1
				continue
			}
			emitExclusiveDesiredStateSiblingClears(request.ExclusiveSiblingIDs, id, writer)
			continue
		}
		row, ok := rows[id]
		if !ok {
			remaining = append(remaining, request)
			continue
		}
		// The row's started event precedes the work that settles it. Deriving
		// first and announcing afterwards reported the row as running only once
		// it had stopped running, so a row whose reconcile takes real time was
		// never on screen in flight (keel/ac-580).
		writer(vscode.RunEvent{Event: vscode.RunEventKindTestStarted, TestID: id})
		root := runtimeRoot(rt, bridge)
		handled, reconcileExit, reconcileErr := reconcileDesiredStateRow(ctx, bridge, root, row, writer)
		if reconcileErr != nil {
			writer(vscode.RunEvent{Event: vscode.RunEventKindFailed, TestID: id, Message: reconcileErr.Error()})
			return 1, remaining, reconcileErr
		}
		if handled && reconcileExit != 0 {
			writer(vscode.RunEvent{Event: vscode.RunEventKindFailed, TestID: id, Message: fmt.Sprintf("reconcile of %s exited %d", row.Resource, reconcileExit)})
			exitCode = 1
			continue
		}
		derived, err := deriveDesiredStateRow(ctx, root, row)
		if err != nil {
			return 1, remaining, err
		}
		if derived.Status == vscode.DesiredStateStatusSatisfied {
			writer(vscode.RunEvent{Event: vscode.RunEventKindPassed, TestID: id, Message: derived.Message})
			emitExclusiveDesiredStateSiblingClears(request.ExclusiveSiblingIDs, id, writer)
			continue
		}
		writer(vscode.RunEvent{Event: vscode.RunEventKindFailed, TestID: id, Message: derived.Message})
		exitCode = 1
	}
	if exitCode != 0 {
		return exitCode, remaining, fmt.Errorf("keel/testbridge: desired-state row failed")
	}
	return exitCode, remaining, nil
}

// DesiredStateReconcileRequest identifies the desired-state row a run is
// executing, for a consumer that reconciles the row rather than only reporting
// it.
//
// DHF-REQ: keel/requirement-75
type DesiredStateReconcileRequest struct {
	// RunID is the RunID of the DesiredStateRow being reconciled. The bridge
	// only dispatches rows with a non-empty RunID; an empty string occurs only
	// in a directly constructed request.
	RunID string
	// Resource is the Resource name copied from the DesiredStateRow being
	// reconciled. It is empty only when the row declared no Resource.
	Resource string
	// Kind is the resource classification copied from the DesiredStateRow
	// being reconciled. It is empty only when the row declared no Kind.
	Kind string
	// Desired is the target condition copied from the DesiredStateRow being
	// reconciled. It is empty only when the row declared no Desired value.
	Desired string
	// Root is the resolved workspace root directory from Runtime.Root or
	// Workspace.Root. It is empty only when neither source supplies a root.
	Root string
}

// DesiredStateRowReconciler is an optional consumer interface: perform the
// row's named reconcile action during a run, between the row's test_started
// event and the verdict the bridge settles it with. It reports whether it
// handled the row, so a consumer reconciles the rows it owns an action for and
// leaves every other row to the read-only path.
//
// A consumer that does not implement it is unaffected: a row's run stays a
// re-read of the row's probe. When the method returns handled true, the
// bridge forgets the row's memoized probe result and runs the probe again
// rather than reusing it, because the point of reconciling is to change what
// the probe observes. When it returns handled false, the memoized probe
// result is reused.
//
// DHF-REQ: keel/requirement-75, keel/requirement-129
type DesiredStateRowReconciler interface {
	// ReconcileDesiredStateRow reconciles one row. A non-nil err, whatever
	// handled is, writes failed for the row and stops the run with exit code
	// 1; the run verb returns that error. handled true with a non-zero
	// exitCode writes failed for the row; the bridge settles the remaining
	// desired-state rows, then ends the run with exit code 1 and writes
	// errored for every selection still unsettled, so Runner.Run is not
	// called. handled true with exit 0 settles the row from a fresh probe:
	// passed when it reports satisfied, else failed. exitCode is ignored when
	// handled is false.
	ReconcileDesiredStateRow(ctx context.Context, req DesiredStateReconcileRequest, emit vscode.RunEventSink) (handled bool, exitCode int, err error)
}

// reconcileDesiredStateRow dispatches the optional consumer reconcile hook for
// one row and drops that row's memoized probe outcome when the hook handled it.
//
// DHF-REQ: keel/requirement-75, keel/requirement-129
func reconcileDesiredStateRow(ctx context.Context, bridge Bridge, root string, row DesiredStateRow, writer vscode.RunEventSink) (bool, int, error) {
	reconciler, ok := bridge.(DesiredStateRowReconciler)
	if !ok {
		return false, 0, nil
	}
	handled, exitCode, err := reconciler.ReconcileDesiredStateRow(ctx, DesiredStateReconcileRequest{
		RunID:    row.RunID,
		Resource: row.Resource,
		Kind:     row.Kind,
		Desired:  row.Desired,
		Root:     root,
	}, writer)
	if handled {
		forgetDesiredStateProbe(ctx, root, row)
	}
	return handled, exitCode, err
}

// ExclusiveGroupResetRequest identifies the mutually-exclusive desired-state group
// whose synthesized Unknown State reset peer was run.
type ExclusiveGroupResetRequest struct {
	// GroupLabel is the Label of the mutually exclusive DesiredStateGroup
	// being reset. It is empty only when constructed directly without a group
	// label.
	GroupLabel string
	// RunID is the synthesized Unknown State test identifier that triggered
	// the reset. The bridge uses it as TestID on the events it writes for the
	// reset; a resetter that writes events through the sink sets TestID
	// itself. It is empty only when constructed directly without an
	// identifier.
	RunID string
	// Root is the resolved workspace root directory from Runtime.Root or
	// Workspace.Root. It is empty only when neither source supplies a root.
	Root string
}

// ExclusiveGroupResetter is an optional consumer interface: deactivate
// whatever makes a member of the named mutually-exclusive group derive
// active, so the next derivation yields the Unknown State reset peer as the
// sole active row. Consumers that do not implement it keep the pass-through
// behavior with an explicit "group reset not supported" message.
//
// DHF-REQ: keel/requirement-98
type ExclusiveGroupResetter interface {
	// ResetExclusiveGroup runs when the group's Unknown State peer is run.
	// The int result is the exit code. On (0, nil) the bridge writes passed
	// for the peer and cleared for its siblings. A non-zero exit code with a
	// nil error writes failed for the peer; the bridge settles the remaining
	// desired-state rows, then ends the run with exit code 1 and writes
	// errored for every selection still unsettled. A non-nil error writes
	// failed for the peer and stops the run with exit code 1; the run verb
	// returns that error.
	ResetExclusiveGroup(context.Context, ExclusiveGroupResetRequest, vscode.RunEventSink) (int, error)
}

// runExclusiveGroupReset dispatches the consumer reset hook for the exclusive
// group owning unknownID and emits the terminal passed event on success.
//
// DHF-REQ: keel/requirement-98
func runExclusiveGroupReset(ctx context.Context, bridge Bridge, declared DesiredStateDeclaration, unknownID, root string, writer vscode.RunEventSink) (int, error) {
	resetter, ok := bridge.(ExclusiveGroupResetter)
	if !ok {
		writer(vscode.RunEvent{Event: vscode.RunEventKindPassed, TestID: unknownID, Message: "selected Unknown State; group reset not supported by this devtool"})
		return 0, nil
	}
	label, ok := exclusiveGroupLabelForUnknownRunID(declared, unknownID)
	if !ok {
		return 0, fmt.Errorf("keel/testbridge: no mutually-exclusive group owns unknown id %q", unknownID)
	}
	exit, err := resetter.ResetExclusiveGroup(ctx, ExclusiveGroupResetRequest{GroupLabel: label, RunID: unknownID, Root: root}, writer)
	if err != nil || exit != 0 {
		return exit, err
	}
	writer(vscode.RunEvent{Event: vscode.RunEventKindPassed, TestID: unknownID, Message: "reset exclusive group " + label})
	return 0, nil
}

// exclusiveGroupLabelForUnknownRunID matches a synthesized unknown run id back
// to its declared exclusive group via the stable label segment, independent of
// which parent id (discovery B-parent or desired-state root) minted the id.
func exclusiveGroupLabelForUnknownRunID(declared DesiredStateDeclaration, unknownID string) (string, bool) {
	for _, group := range declared.Groups {
		if group.MutuallyExclusive && strings.HasSuffix(unknownID, "::group::"+stableIDSegment(group.Label)+"::unknown") {
			return group.Label, true
		}
	}
	return "", false
}

// emitExclusiveDesiredStateSiblingClears emits a bridge-owned "cleared" event
// per exclusive sibling so the VSIX drops the sibling's stale result to
// no-result (verbatim apply), rather than a "skipped" terminal state that
// merely swaps the icon. This satisfies requirement-88's at-most-one-result
// invariant: after activating a concrete member or Unknown, every other member
// of the exclusive group shows no result.
//
// DHF-REQ: keel/requirement-88
func emitExclusiveDesiredStateSiblingClears(ids []string, selectedID string, writer vscode.RunEventSink) {
	for _, id := range ids {
		writer(vscode.RunEvent{
			Event:   vscode.RunEventKindCleared,
			TestID:  id,
			Message: fmt.Sprintf("%s deactivated by exclusive desired-state selection of %s", id, selectedID),
		})
	}
}

// DHF-REQ: keel/requirement-71, keel/requirement-86, keel/requirement-88
func runRemainingSelections(ctx context.Context, bridge Bridge, requests []runResolution, runID, root string, writer vscode.RunEventSink) (int, []string, error) {
	type batchResult struct {
		exitCode  int
		errored   []string
		err       error
		attempted bool
	}
	runBatch := func(batch []runResolution) batchResult {
		if len(batch) == 0 {
			return batchResult{}
		}
		ids := runResolutionIDs(batch)
		if err := ctx.Err(); err != nil {
			return batchResult{exitCode: 1, err: err}
		}
		exitCode, err := bridge.Run(ctx, RunRequest{IDs: ids, RunID: runID, Root: root}, writer)
		if err != nil {
			return batchResult{exitCode: exitCode, errored: ids, err: err, attempted: true}
		}
		if exitCode != 0 {
			return batchResult{exitCode: exitCode, attempted: true}
		}
		for _, request := range batch {
			emitExclusiveDesiredStateSiblingClears(request.ExclusiveSiblingIDs, request.Request.ID, writer)
		}
		return batchResult{attempted: true}
	}
	emitSkipped := func(pending []runResolution, reason string) {
		for _, request := range pending {
			writer(vscode.RunEvent{Event: vscode.RunEventKindSkipped, TestID: request.Request.ID, Message: reason})
		}
	}
	mergeExit := func(current, next int) int {
		if next != 0 {
			return next
		}
		return current
	}

	exitCode := 0
	batch := make([]runResolution, 0, len(requests))
	for i, request := range requests {
		if bridgeHandlesMaintenanceRun(request.Request.ID) {
			result := runBatch(batch)
			if result.err != nil {
				if result.attempted {
					emitSkipped(requests[i:], result.err.Error())
				} else {
					emitSkipped(append(batch, requests[i:]...), result.err.Error())
				}
				return result.exitCode, result.errored, result.err
			}
			exitCode = mergeExit(exitCode, result.exitCode)
			batch = batch[:0]
			if exitCode, err := runBridgeMaintenance(ctx, bridge, root, runID, request.Request.ID, writer); err != nil || exitCode != 0 {
				if err != nil {
					emitSkipped(requests[i+1:], err.Error())
				} else {
					emitSkipped(requests[i+1:], fmt.Sprintf("run stopped after %s exited %d", request.Request.ID, exitCode))
				}
				return exitCode, []string{request.Request.ID}, err
			}
			continue
		}
		if !request.ExpandedGroupChild {
			batch = append(batch, request)
			continue
		}
		result := runBatch(batch)
		if result.err != nil {
			if result.attempted {
				emitSkipped(requests[i:], result.err.Error())
			} else {
				emitSkipped(append(batch, requests[i:]...), result.err.Error())
			}
			return result.exitCode, result.errored, result.err
		}
		exitCode = mergeExit(exitCode, result.exitCode)
		batch = batch[:0]
		result = runBatch([]runResolution{request})
		if result.err != nil {
			if result.attempted {
				emitSkipped(requests[i+1:], result.err.Error())
			} else {
				emitSkipped(requests[i:], result.err.Error())
			}
			return result.exitCode, result.errored, result.err
		}
		exitCode = mergeExit(exitCode, result.exitCode)
	}
	result := runBatch(batch)
	if result.err != nil {
		if !result.attempted {
			emitSkipped(batch, result.err.Error())
		}
		return result.exitCode, result.errored, result.err
	}
	exitCode = mergeExit(exitCode, result.exitCode)
	return exitCode, nil, nil
}

func bridgeHandlesMaintenanceRun(id string) bool {
	switch id {
	case MaintenanceDetectLanesID, MaintenanceUnlockID, MaintenanceClearResultsID, MaintenanceClearStateID:
		return true
	default:
		return false
	}
}

// DHF-REQ: keel/requirement-87
func runBridgeMaintenance(ctx context.Context, bridge Bridge, root, runID, id string, writer vscode.RunEventSink) (int, error) {
	writer(vscode.RunEvent{Event: vscode.RunEventKindTestStarted, TestID: id})
	passedMessage := ""
	switch id {
	case MaintenanceDetectLanesID:
		message, err := writeBridgeDetectedLanes(ctx, bridge, root, writer)
		if err != nil {
			return 1, err
		}
		passedMessage = message
	case MaintenanceUnlockID:
		if err := os.Remove(RunLockPath(root)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 1, err
		}
	case MaintenanceClearResultsID:
	case MaintenanceClearStateID:
		clearer, ok := bridge.(StateClearer)
		if !ok {
			return 1, fmt.Errorf("keel/testbridge: bridge does not implement clear-state callback")
		}
		exitCode, err := clearer.ClearState(ctx, RunRequest{IDs: []string{id}, RunID: runID, Root: root}, writer)
		if err != nil || exitCode != 0 {
			return exitCode, err
		}
	default:
		return 2, cli.NewUsageError("unknown bridge maintenance id %q", id)
	}
	writer(vscode.RunEvent{Event: vscode.RunEventKindPassed, TestID: id, Message: passedMessage})
	return 0, nil
}

func writeBridgeDetectedLanes(ctx context.Context, bridge Bridge, root string, writer vscode.RunEventSink) (string, error) {
	var data []byte
	var err error
	var laneIDs []string
	if provider, ok := bridge.(LaneFileProvider); ok {
		provided, err := provider.LaneFile(ctx)
		if err != nil {
			return "", err
		}
		if provided.Version == 0 {
			provided.Version = 1
		}
		if provided.Lanes == nil {
			provided.Lanes = []LaneEntry{}
		}
		for _, lane := range provided.Lanes {
			laneIDs = append(laneIDs, lane.ID)
		}
		data, err = json.MarshalIndent(provided, "", "  ")
		if err != nil {
			return "", err
		}
	} else if provider, ok := bridge.(LaneProvider); ok {
		provided, err := provider.Lanes(ctx)
		if err != nil {
			return "", err
		}
		file := bridgeLanesFile{Version: 1, Lanes: bridgeLaneFileRows(provided)}
		for _, lane := range file.Lanes {
			laneIDs = append(laneIDs, lane.ID)
		}
		data, err = json.MarshalIndent(file, "", "  ")
		if err != nil {
			return "", err
		}
	} else {
		writer(vscode.RunEvent{Event: vscode.RunEventKindOutput, TestID: MaintenanceDetectLanesID, Message: "no LaneProvider; wrote empty .vscode/test-lanes.json"})
		data, err = json.MarshalIndent(bridgeLanesFile{Version: 1, Lanes: []bridgeLane{}}, "", "  ")
		if err != nil {
			return "", err
		}
	}
	path := filepath.Join(root, ".vscode", "test-lanes.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return "", err
	}
	for _, id := range laneIDs {
		writer(vscode.RunEvent{Event: vscode.RunEventKindOutput, TestID: MaintenanceDetectLanesID, Message: fmt.Sprintf("detected %s", id)})
	}
	return "wrote .vscode/test-lanes.json", nil
}

func bridgeLaneFileRows(items []vscode.TestItem) []bridgeLane {
	lanes := make([]bridgeLane, 0, len(items))
	for _, item := range items {
		if item.ID == "" || (item.Kind != "" && item.Kind != vscode.TestItemKindLane) {
			continue
		}
		id := bridgeLaneFileID(item)
		lanes = append(lanes, bridgeLane{
			ID:                id,
			Label:             bridgeLaneFileLabel(item, id),
			Framework:         item.Framework,
			RequiredResources: append([]string(nil), item.RequiredResources...),
			Members:           bridgeLaneFileMembers(item, id),
		})
	}
	return lanes
}

func bridgeLaneFileID(item vscode.TestItem) string {
	if _, suffix, ok := strings.Cut(strings.TrimSpace(item.ID), "::lane::"); ok && suffix != "" {
		return suffix
	}
	if prefix, suffix, ok := strings.Cut(strings.TrimSpace(item.ID), "::"); ok && prefix != "" && suffix != "" {
		parts := strings.Split(suffix, "::")
		return parts[len(parts)-1]
	}
	return item.ID
}

func bridgeLaneFileLabel(item vscode.TestItem, id string) string {
	label := item.Label
	if label == "" {
		label = id
	}
	return label
}

func bridgeLaneFileMembers(item vscode.TestItem, id string) []map[string]string {
	switch {
	case strings.Contains(id, "vsix"):
		return []map[string]string{{"root": "vsix"}}
	case strings.Contains(item.Framework, "go") || strings.HasPrefix(id, "go-") || id == "lint" || id == "test-fast" || id == "test-coverage" || id == "ci":
		return []map[string]string{{"root": "go"}}
	default:
		return nil
	}
}

func desiredStateDeclarationsByRunID(desiredState DesiredStateDeclaration) map[string]DesiredStateRow {
	rows := map[string]DesiredStateRow{}
	for _, group := range desiredState.Groups {
		for _, row := range group.Rows {
			if row.RunID != "" {
				rows[row.RunID] = row
			}
		}
	}
	return rows
}

// DHF-REQ: keel/requirement-58, keel/requirement-72
// DHF-REQ: keel/requirement-84, keel/requirement-86
func resolveRunRequests(ctx context.Context, bridge Bridge, ids []string, strict bool) ([]runResolution, error) {
	doc, err := discoverWithDerivedDesiredState(ctx, bridge)
	if err != nil {
		return nil, err
	}
	items := make(map[string]vscode.TestItem, len(doc.Items))
	for _, item := range doc.Items {
		items[item.ID] = item
	}
	resolved := make([]runResolution, 0, len(ids))
	resolvedIDs := map[string]struct{}{}
	appendResolved := func(request runResolution) {
		if _, ok := resolvedIDs[request.Request.ID]; ok {
			return
		}
		resolvedIDs[request.Request.ID] = struct{}{}
		resolved = append(resolved, request)
	}
	for _, id := range ids {
		item, ok := items[id]
		if !ok {
			if !strict {
				appendResolved(runResolution{Request: vscode.RequestedItem{ID: id, Label: id}})
				continue
			}
			return nil, cli.NewUsageError("unknown test id %q", id)
		}
		targetID := item.ID
		if item.CanonicalID != "" {
			targetID = item.CanonicalID
		}
		target, ok := items[targetID]
		if !ok {
			return nil, cli.NewUsageError("test id %q resolves to unknown canonical id %q", id, targetID)
		}
		for {
			if desiredStateGroupItem(target) {
				children := runnableDesiredStateGroupChildren(doc.Items, targetID)
				if len(children) == 0 {
					return nil, cli.NewUsageError("desired-state group %q has no runnable rows", targetID)
				}
				if !target.Runnable {
					return nil, cli.NewUsageError("test id %q resolves to non-runnable desired-state group %q", id, targetID)
				}
				for _, child := range children {
					appendResolved(runResolution{Request: runRequestForTestItem(child)})
				}
				break
			}
			if nonDesiredStateGroupItemWithDescendants(doc.Items, target) {
				children := runnableDescendantLeafItems(doc.Items, targetID)
				if len(children) == 0 {
					ancestor, ok := nearestRunnableAncestor(items, target)
					if !ok {
						return nil, cli.NewUsageError("group %q has no runnable descendants", targetID)
					}
					targetID = ancestor.ID
					target = ancestor
					continue
				}
				for _, child := range children {
					appendResolved(runResolution{Request: runRequestForTestItem(child), ExpandedGroupChild: true})
				}
				break
			}
			if !target.Runnable && (strict || item.CanonicalID != "") {
				return nil, cli.NewUsageError("test id %q resolves to non-runnable id %q", id, targetID)
			}
			appendResolved(runResolution{Request: runRequestForTestItem(target), ExclusiveSiblingIDs: exclusiveDesiredStateSiblingIDs(doc.Items, target)})
			break
		}
	}
	return resolved, nil
}

type runResolution struct {
	Request             vscode.RequestedItem
	ExpandedGroupChild  bool
	ExclusiveSiblingIDs []string
}

// desiredStateGroupItem reports whether the item is a desired-state group. The
// typed facts are the carrier: an item that declares them is one, and the
// answer no longer depends on parsing a display string.
//
// DHF-REQ: keel/requirement-127
func desiredStateGroupItem(item vscode.TestItem) bool {
	return item.Kind == vscode.TestItemKindGroup && item.ParentID != "" && item.DesiredStateGroup != nil
}

func nonDesiredStateGroupItemWithDescendants(items []vscode.TestItem, item vscode.TestItem) bool {
	if item.Kind != vscode.TestItemKindGroup || desiredStateGroupItem(item) {
		return false
	}
	for _, candidate := range items {
		if candidate.ParentID == item.ID {
			return true
		}
	}
	return false
}

func runnableDesiredStateGroupChildren(items []vscode.TestItem, groupID string) []vscode.TestItem {
	children := make([]vscode.TestItem, 0)
	for _, item := range items {
		if item.ParentID == groupID && item.Runnable {
			children = append(children, item)
		}
	}
	return children
}

func exclusiveDesiredStateSiblingIDs(items []vscode.TestItem, selected vscode.TestItem) []string {
	if selected.ParentID == "" {
		return nil
	}
	parent, ok := testItemByID(items, selected.ParentID)
	if !ok || !desiredStateGroupItem(parent) || !parent.DesiredStateGroup.MutuallyExclusive {
		return nil
	}
	siblings := make([]string, 0)
	for _, item := range items {
		if item.ParentID != selected.ParentID || item.ID == selected.ID || !item.Runnable {
			continue
		}
		siblings = append(siblings, item.ID)
	}
	return siblings
}

func testItemByID(items []vscode.TestItem, id string) (vscode.TestItem, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return vscode.TestItem{}, false
}

// DHF-REQ: keel/requirement-86
func nearestRunnableAncestor(items map[string]vscode.TestItem, item vscode.TestItem) (vscode.TestItem, bool) {
	for parentID := item.ParentID; parentID != ""; {
		parent, ok := items[parentID]
		if !ok {
			return vscode.TestItem{}, false
		}
		if parent.Runnable {
			return parent, true
		}
		parentID = parent.ParentID
	}
	return vscode.TestItem{}, false
}

func runnableDescendantLeafItems(items []vscode.TestItem, groupID string) []vscode.TestItem {
	childrenByParent := make(map[string][]vscode.TestItem)
	for _, item := range items {
		if item.ParentID == "" {
			continue
		}
		childrenByParent[item.ParentID] = append(childrenByParent[item.ParentID], item)
	}

	leaves := make([]vscode.TestItem, 0)
	var walk func(string)
	walk = func(parentID string) {
		for _, child := range childrenByParent[parentID] {
			if len(childrenByParent[child.ID]) > 0 {
				walk(child.ID)
				continue
			}
			if child.Runnable {
				leaves = append(leaves, child)
			}
		}
	}
	walk(groupID)
	return leaves
}

func runRequestForTestItem(item vscode.TestItem) vscode.RequestedItem {
	label := item.Label
	if label == "" {
		label = item.ID
	}
	return vscode.RequestedItem{ID: item.ID, Label: label}
}

func handleConfigInit(bridge Bridge) cli.Handler {
	return func(ctx context.Context, args []string) error {
		rt := runtimeOrDefault(ctx, bridge)
		logBridgeDispatch(rt, "config-init", bridgeDispatchLog{Args: args})
		result, err := InitConfig(runtimeRoot(rt, bridge), bridge.ConfigTemplate())
		if err != nil {
			return err
		}
		logConfigOutcome(rt, "config-init", result, "created", "already present")
		return nil
	}
}

func handleConfigUpgrade(bridge Bridge) cli.Handler {
	return func(ctx context.Context, args []string) error {
		rt := runtimeOrDefault(ctx, bridge)
		logBridgeDispatch(rt, "config-upgrade", bridgeDispatchLog{Args: args})
		result, err := UpgradeConfig(runtimeRoot(rt, bridge), bridge.ConfigTemplate())
		if err != nil {
			return err
		}
		logConfigOutcome(rt, "config-upgrade", result, "upgraded", "already current")
		return nil
	}
}

// logConfigOutcome records what a config verb did to the workspace config
// file, so the operator learns it without inspecting the filesystem. The
// record goes to keel/log, never to the protocol stream.
//
// DHF-REQ: keel/requirement-168
func logConfigOutcome(rt Runtime, verb string, result ConfigResult, changed, unchanged string) {
	if rt.Logger == nil {
		return
	}
	outcome := unchanged
	if result.Changed {
		outcome = changed
	}
	rt.Logger.Info("testbridge config",
		"verb", verb,
		"path", result.Path,
		"outcome", outcome,
		"from_version", result.FromVersion,
		"to_version", result.ToVersion,
	)
}

func writeDocument(rt Runtime, doc any) error {
	if err := ValidateDocument(doc); err != nil {
		return err
	}
	return EncodeDocument(rt.Protocol, doc)
}

// EncodeDocument writes doc to out as canonical test-bridge protocol JSON: one
// JSON object followed by a newline, with HTML escaping disabled. It performs no
// schema validation — callers that emit schema-typed protocol documents validate
// through ValidateDocument (or the package dispatch path) first. Consumer
// devtools route their protocol output through this function so JSON assembly
// stays owned by keel/testbridge rather than being hand-rolled per consumer.
//
// DHF-REQ: keel/requirement-63
func EncodeDocument(out io.Writer, doc any) error {
	if out == nil {
		out = io.Discard
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return enc.Encode(doc)
}

func runtimeOrDefault(ctx context.Context, bridge Bridge) Runtime {
	rt, ok := RuntimeFrom(ctx)
	if !ok {
		return Runtime{Root: bridge.Workspace().Root, Protocol: io.Discard}
	}
	if rt.Root == "" {
		rt.Root = bridge.Workspace().Root
	}
	if rt.Protocol == nil {
		rt.Protocol = io.Discard
	}
	return rt
}

// logDesiredStateResolutionFailure records a failed bridge.DesiredState call
// for the selected ids, so a degraded run states its cause.
//
// DHF-REQ: keel/requirement-124
func logDesiredStateResolutionFailure(rt Runtime, ids []string, err error) {
	if rt.Logger == nil {
		return
	}
	rt.Logger.Warn("testbridge desired-state resolution failed",
		"ids", append([]string{}, ids...),
		"error", err.Error(),
	)
}

// DHF-REQ: keel/requirement-78
func logBridgeDispatch(rt Runtime, verb string, record bridgeDispatchLog) {
	if rt.Logger == nil {
		return
	}
	attrs := []any{
		"verb", verb,
		"args", append([]string{}, record.Args...),
	}
	if record.IDs != nil {
		attrs = append(attrs, "ids", append([]string{}, record.IDs...))
	}
	if record.DryRun != nil {
		attrs = append(attrs, "dry_run", *record.DryRun)
	}
	if record.Err != nil {
		attrs = append(attrs, "error", record.Err.Error())
	}
	rt.Logger.Info("testbridge dispatch", attrs...)
}

type bridgeDispatchLog struct {
	Args   []string
	IDs    []string
	DryRun *bool
	Err    error
}

func runtimeRoot(rt Runtime, bridge Bridge) string {
	if rt.Root != "" {
		return rt.Root
	}
	return bridge.Workspace().Root
}

// newRunWriter opens the run's spool file and returns the stamping writer. The
// source argument is the initiating surface the caller declared; an empty
// value falls back to defaultRunSource, so an in-process caller that knows
// nothing about surfaces produces the historical stream.
//
// DHF-REQ: keel/requirement-36
func newRunWriter(rt Runtime, workspace Workspace, runID, source string) (vscode.RunEventSink, func(), error) {
	if source == "" {
		source = defaultRunSource
	}
	root := rt.Root
	if root == "" {
		root = workspace.Root
	}
	runDir := filepath.Join(root, ".devtools", "vscode-runs")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return nil, nil, err
	}
	external, err := os.Create(filepath.Join(runDir, runID+".jsonl"))
	if err != nil {
		return nil, nil, err
	}
	closeFn := func() { _ = external.Close() }
	stamper := newRunEventStamper(rt, workspace, root, runID, vscode.RunEventSource(source))
	out := rt.Protocol
	if out == nil {
		out = io.Discard
	}
	runLog := bridgeRunLog{logger: rt.Logger}
	return func(event vscode.RunEvent) {
		stamped := stamper.Stamp(event)
		if err := ValidateDocument(stamped); err != nil {
			if rt.Logger != nil {
				rt.Logger.Error("validate testbridge run event", "error", err.Error())
			}
			return
		}
		line, err := vscode.MarshalRunEventJSONL(stamped)
		if err != nil {
			if rt.Logger != nil {
				rt.Logger.Error("marshal testbridge run event", "error", err.Error())
			}
			return
		}
		_, _ = out.Write(line)
		_, _ = external.Write(line)
		runLog.observe(stamped)
		if stamped.Event == vscode.RunEventKindRunFinished {
			if err := pruneCompletedRunStreams(runDir, externalRunStreamRetentionLimit); err != nil && rt.Logger != nil {
				rt.Logger.Warn("prune testbridge run streams", "error", err.Error())
			}
			if err := pruneRunStreamsToByteCeiling(runDir, externalRunStreamRetentionBytes); err != nil && rt.Logger != nil {
				rt.Logger.Warn("prune testbridge run streams to byte ceiling", "error", err.Error())
			}
		}
	}, closeFn, nil
}

func newRunProtocolWriter(rt Runtime, workspace Workspace, runID, source string) vscode.RunEventSink {
	if source == "" {
		source = defaultRunSource
	}
	root := rt.Root
	if root == "" {
		root = workspace.Root
	}
	stamper := newRunEventStamper(rt, workspace, root, runID, vscode.RunEventSource(source))
	out := rt.Protocol
	if out == nil {
		out = io.Discard
	}
	return func(event vscode.RunEvent) {
		stamped := stamper.Stamp(event)
		if err := ValidateDocument(stamped); err != nil {
			if rt.Logger != nil {
				rt.Logger.Error("validate testbridge run event", "error", err.Error())
			}
			return
		}
		line, err := vscode.MarshalRunEventJSONL(stamped)
		if err != nil {
			if rt.Logger != nil {
				rt.Logger.Error("marshal testbridge run event", "error", err.Error())
			}
			return
		}
		_, _ = out.Write(line)
	}
}

func newRunEventStamper(rt Runtime, workspace Workspace, root, runID string, source vscode.RunEventSource) vscode.EventStamper {
	return vscode.EventStamper{
		Now:       rt.Now,
		RunID:     runID,
		Source:    source,
		Workspace: workspaceNode(workspace, root),
		Logf: func(message string) {
			if rt.Logger != nil {
				rt.Logger.Warn("testbridge protocol event rejected", "detail", message)
			}
		},
	}
}

type completedRunStream struct {
	path        string
	name        string
	completedAt time.Time
	size        int64
}

// collectCompletedRunStreams returns the prunable streams in runDir, newest
// first. Only completed streams are candidates: the run.lock path is not a
// .jsonl file and a stream still lacking run_finished has no completion time,
// so neither can enter the slice. Both retention bounds share this scan, so the
// exemptions keel/ac-302 states hold for the byte bound too.
func collectCompletedRunStreams(runDir string) ([]completedRunStream, error) {
	entries, err := os.ReadDir(runDir)
	if err != nil {
		return nil, err
	}
	completed := make([]completedRunStream, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(runDir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		completedAt, ok := completedRunStreamTime(path, info.ModTime())
		if !ok {
			continue
		}
		completed = append(completed, completedRunStream{path: path, name: entry.Name(), completedAt: completedAt, size: info.Size()})
	}
	sort.Slice(completed, func(i, j int) bool {
		if completed[i].completedAt.Equal(completed[j].completedAt) {
			return completed[i].name > completed[j].name
		}
		return completed[i].completedAt.After(completed[j].completedAt)
	})
	return completed, nil
}

// removeRunStreams deletes the given streams, accumulating rather than
// short-circuiting: one undeletable file must not strand the rest above bound.
func removeRunStreams(streams []completedRunStream) error {
	var errs []error
	for _, stream := range streams {
		if err := os.Remove(stream.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// DHF-REQ: keel/requirement-92
func pruneCompletedRunStreams(runDir string, keep int) error {
	if keep < 1 {
		return nil
	}
	completed, err := collectCompletedRunStreams(runDir)
	if err != nil {
		return err
	}
	if len(completed) <= keep {
		return nil
	}
	return removeRunStreams(completed[keep:])
}

// pruneRunStreamsToByteCeiling drops oldest-first until the completed streams
// fit under maxBytes. It is the byte-axis sibling of the count bound above and
// runs at the same enforcement point (keel/ac-522).
//
// The newest completed stream is always retained, even when it alone exceeds
// the ceiling: a single oversized run must not erase itself and leave the mirror
// with nothing to import. Pruning is best-effort housekeeping — like the count
// bound, it never fails the run that triggered it.
//
// DHF-REQ: keel/requirement-92
func pruneRunStreamsToByteCeiling(runDir string, maxBytes int64) error {
	if maxBytes < 1 {
		return nil
	}
	completed, err := collectCompletedRunStreams(runDir)
	if err != nil {
		return err
	}
	var total int64
	for _, stream := range completed {
		total += stream.size
	}
	if total <= maxBytes {
		return nil
	}
	keep := 0
	var kept int64
	for _, stream := range completed {
		if keep > 0 && kept+stream.size > maxBytes {
			break
		}
		kept += stream.size
		keep++
	}
	return removeRunStreams(completed[keep:])
}

func completedRunStreamTime(path string, fallback time.Time) (time.Time, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, false
	}
	completedAt := time.Time{}
	completed := false
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event vscode.RunEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		if event.Event != vscode.RunEventKindRunFinished {
			continue
		}
		completed = true
		if !event.Time.IsZero() && (completedAt.IsZero() || event.Time.After(completedAt)) {
			completedAt = event.Time
		}
	}
	if completed && completedAt.IsZero() {
		completedAt = fallback
	}
	return completedAt, completed
}

type bridgeRunLog struct {
	logger   *slog.Logger
	terminal []vscode.RunEvent
}

// DHF-REQ: keel/requirement-78
func (l *bridgeRunLog) observe(event vscode.RunEvent) {
	if l.logger == nil {
		return
	}
	if isTerminalRunEvent(event) {
		l.terminal = append(l.terminal, event)
		return
	}
	if event.Event != vscode.RunEventKindRunFinished || event.ExitCode == nil {
		return
	}
	exitCode := *event.ExitCode
	for _, terminal := range l.terminal {
		attrs := []any{
			"test_id", terminal.TestID,
			"verdict", terminal.Event,
			"exit_code", exitCode,
		}
		if terminal.Message != "" {
			attrs = append(attrs, "message", terminal.Message)
		}
		l.logger.Info("testbridge terminal event", attrs...)
	}
}

func isTerminalRunEvent(event vscode.RunEvent) bool {
	switch event.Event {
	case vscode.RunEventKindErrored:
		return true
	case vscode.RunEventKindPassed, vscode.RunEventKindFailed, vscode.RunEventKindSkipped, vscode.RunEventKindCancelled:
		return event.TestID != ""
	default:
		return false
	}
}

func workspaceNode(workspace Workspace, root string) string {
	if workspace.Node != "" {
		return workspace.Node
	}
	if root != "" {
		return filepath.Base(root)
	}
	return "unknown"
}

func runtimeNow(rt Runtime) time.Time {
	if rt.Now != nil {
		return rt.Now().UTC()
	}
	return time.Now().UTC()
}

// RunLockTokenEnv carries the lock holder's token to descendant processes.
// The run verb exports it after acquisition; a nested tests-run whose
// environment token matches the on-disk lock token runs inside the ancestor's
// critical section instead of being refused (requirement-96). The on-disk lock
// stays the single source of truth — the env var is only the capability handed
// down the process tree, never authoritative on its own.
// DHF-REQ: keel/requirement-96
const RunLockTokenEnv = "KEEL_TESTBRIDGE_RUN_LOCK_TOKEN"

// DHF-REQ: keel/requirement-58, keel/requirement-67, keel/requirement-96, keel/requirement-102
func acquireRunLock(root string, ids []string, token string, logger *slog.Logger) (func() error, error) {
	runDir := filepath.Join(root, ".devtools", "vscode-runs")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return nil, err
	}
	path := RunLockPath(root)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("keel/testbridge: create run lock: %w", err)
		}
		// Collision branch order (requirement-102): ancestor-token
		// reentrancy → dead-PID reclaim → refuse.
		if heldByAncestorRun(path) {
			// Reentrant descent (requirement-96): the lock belongs to an
			// ancestor run that exported its token. Proceed without
			// acquiring; only the ancestor releases. Ancestor reentrancy
			// wins even if the recorded PID is dead — the token match is
			// evaluated before liveness.
			return func() error { return nil }, nil
		}
		// Steal-if-dead (requirement-102): reclaim a lock whose recorded
		// owner is gone; a live foreign holder is still refused. On success
		// file is an open handle to a freshly re-created lock — fall through
		// to stamp our own lock into it.
		file, err = reclaimDeadLock(path, logger)
		if err != nil {
			return nil, err
		}
	}
	lock := vscode.RunLockFile{
		PID:       os.Getpid(),
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		IDs:       append([]string{}, ids...),
		Token:     token,
	}
	if err := ValidateDocument(lock); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, err
	}
	encErr := json.NewEncoder(file).Encode(lock)
	closeErr := file.Close()
	if encErr != nil || closeErr != nil {
		_ = os.Remove(path)
		if encErr != nil {
			return nil, encErr
		}
		return nil, closeErr
	}
	// Export the token so descendant processes inherit the critical section
	// (requirement-96). The release closure restores the prior environment.
	prevToken, hadToken := os.LookupEnv(RunLockTokenEnv)
	if err := os.Setenv(RunLockTokenEnv, token); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("keel/testbridge: export run lock token: %w", err)
	}
	return func() error {
		if hadToken {
			_ = os.Setenv(RunLockTokenEnv, prevToken)
		} else {
			_ = os.Unsetenv(RunLockTokenEnv)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		var current vscode.RunLockFile
		if err := json.Unmarshal(data, &current); err != nil {
			return err
		}
		if current.Token != token {
			return fmt.Errorf("keel/testbridge: run lock token mismatch at %s", path)
		}
		return os.Remove(path)
	}, nil
}

// heldByAncestorRun reports whether the existing lock at path was written by an
// ancestor run whose token this process inherited via RunLockTokenEnv. An
// absent env token, an unreadable or corrupt lock file, or a token mismatch all
// answer false, so the caller falls through to the refusal path (fail-closed).
//
// DHF-REQ: keel/requirement-96
func heldByAncestorRun(path string) bool {
	envToken := os.Getenv(RunLockTokenEnv)
	if envToken == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var current vscode.RunLockFile
	if err := json.Unmarshal(data, &current); err != nil {
		return false
	}
	return current.Token != "" && current.Token == envToken
}

// reclaimDeadLock decides the fate of an existing lock that is not held by a
// reentrant ancestor. When the recorded PID is a live process — or liveness
// is uncertain (EPERM), the lock is unreadable/corrupt, or no sane PID is
// recorded — it returns the standard refusal, preserving cross-run
// serialization for genuine concurrent runs (requirement-58, ac-365). When
// the recorded PID is provably dead it removes the stale lock, re-creates it
// O_EXCL, logs a WARN naming the stolen dead PID, and returns the open handle
// for acquireRunLock to stamp (ac-364). Losing the race to re-create (a live
// run beat us to it) also refuses.
//
// DHF-REQ: keel/requirement-102
func reclaimDeadLock(path string, logger *slog.Logger) (*os.File, error) {
	refuse := func() (*os.File, error) {
		return nil, fmt.Errorf("keel/testbridge: run lock already exists at %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return refuse()
	}
	var current vscode.RunLockFile
	if err := json.Unmarshal(data, &current); err != nil {
		return refuse()
	}
	if current.PID <= 0 || processAlive(current.PID) {
		return refuse()
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("keel/testbridge: reclaim stale run lock at %s: %w", path, err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		// A live run re-created the lock between our remove and re-open.
		return refuse()
	}
	if logger != nil {
		logger.Warn("keel/testbridge: reclaimed run lock from dead process", "path", path, "dead_pid", current.PID)
	}
	return file, nil
}

// processAlive reports whether pid refers to a live process using a signal-0
// probe (kill -0 semantics): ESRCH ⇒ dead, EPERM ⇒ a process exists that we
// may not signal ⇒ treat as alive (never steal), any other error ⇒
// fail-closed to alive. On Windows, where signal-0 is unsupported, every
// recorded holder is treated as alive so steal-if-dead narrows to unix.
//
// DHF-REQ: keel/requirement-102
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	switch err := proc.Signal(syscall.Signal(0)); {
	case err == nil:
		return true
	case errors.Is(err, os.ErrProcessDone), errors.Is(err, syscall.ESRCH):
		return false
	default:
		// EPERM (alive but not ours) and any unexpected error fail closed.
		return true
	}
}

// RunLockPath returns the package-owned cross-run lock path.
// DHF-REQ: keel/requirement-47
func RunLockPath(root string) string {
	return filepath.Join(root, ".devtools", "vscode-runs", "run.lock")
}

func newRunID(rt Runtime) string {
	if rt.RunID != nil {
		if id := rt.RunID(); id != "" {
			return id
		}
	}
	now := time.Now()
	if rt.Now != nil {
		now = rt.Now()
	}
	return "run-" + now.UTC().Format("20060102T150405.000000000Z")
}

func runResolutionIDs(requests []runResolution) []string {
	out := make([]string, 0, len(requests))
	for _, request := range requests {
		out = append(out, request.Request.ID)
	}
	return out
}

func runResolutionRequests(requests []runResolution) []vscode.RequestedItem {
	out := make([]vscode.RequestedItem, 0, len(requests))
	for _, request := range requests {
		out = append(out, request.Request)
	}
	return out
}

func boolPtr(v bool) *bool { return &v }

// RunError reports a non-zero run result while preserving CLI-level error
// handling for callers.
// DHF-REQ: keel/requirement-33
type RunError struct {
	code int
	// Err is the underlying error that caused the run to fail, returned by
	// Unwrap. When nil or when its message is empty, Error formats the exit
	// code as "keel/testbridge: run exited N" instead.
	Err error
}

// Error renders the run failure with exactly one keel/testbridge: prefix:
// a wrapped error that already carries the prefix is not prefixed again. A
// missing or empty wrapped error renders the exit status instead. A nil
// *RunError renders empty.
//
// DHF-REQ: keel/requirement-33
func (e *RunError) Error() string {
	if e == nil {
		return ""
	}
	const prefix = "keel/testbridge: "
	msg := ""
	if e.Err != nil {
		msg = e.Err.Error()
	}
	if msg == "" {
		return fmt.Sprintf(prefix+"run exited %d", e.code)
	}
	if strings.HasPrefix(msg, prefix) {
		return msg
	}
	return prefix + msg
}

// Unwrap returns the wrapped runner error; nil for a nil *RunError.
func (e *RunError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// ExitCode returns the failed run status; 0 for a nil *RunError.
func (e *RunError) ExitCode() int {
	if e == nil {
		return 0
	}
	return e.code
}
