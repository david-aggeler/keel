package testbridge

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/david-aggeler/keel/vscode"
)

var testItemIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*(::[A-Za-z0-9_.@/$:-]+)+$`)

// ValidateDocument validates package-emitted protocol documents against the
// embedded keel/vscode schema family. The stdlib has no JSON Schema evaluator,
// so this function first resolves the embedded schema and then enforces the
// schema's required fields and closed enums through the generated wire types.
//
// DHF-REQ: keel/requirement-58
func ValidateDocument(doc any) error {
	switch v := doc.(type) {
	case vscode.DiscoveryDocument:
		if err := requireSchema(vscode.SchemaDiscovery); err != nil {
			return err
		}
		return validateDiscovery(v)
	case vscode.DesiredStateDocument:
		if err := requireSchema(vscode.SchemaDesiredState); err != nil {
			return err
		}
		return validateDesiredStateDocument(v)
	case vscode.RunEvent:
		if err := requireSchema(vscode.SchemaRunEvent); err != nil {
			return err
		}
		return validateRunEvent(v)
	case vscode.RunLockFile:
		if err := requireSchema(vscode.SchemaRunLock); err != nil {
			return err
		}
		return validateRunLock(v)
	case vscode.TestBridgeConfig:
		if err := requireSchema(vscode.SchemaTestBridgeConfig); err != nil {
			return err
		}
		return validateConfig(v)
	default:
		return fmt.Errorf("keel/testbridge: unsupported protocol document %T", doc)
	}
}

// validateWorkspace checks the consumer-supplied workspace once, at bridge
// entry, before any protocol work runs. Node is the only field carrying a shape
// constraint: the bridge builds the desired-state anchor id from it, so a node
// the marker pair cannot round-trip is a wiring error the consumer must learn
// about here rather than by noticing that desired-state rows stopped appearing.
// An empty Node is not a supplied node — the bridge substitutes a neutral one
// (desiredStateRootID) — so it is left to that documented fallback.
//
// DHF-REQ: keel/requirement-126
func validateWorkspace(workspace Workspace) error {
	if workspace.Node == "" {
		return nil
	}
	if err := requireDesiredStateNode(workspace.Node); err != nil {
		return fmt.Errorf("keel/testbridge: workspace node: %w", err)
	}
	return nil
}

func requireSchema(name vscode.SchemaName) error {
	data, err := vscode.SchemaBytes(name)
	if err != nil {
		return err
	}
	var schema struct {
		ID string `json:"$id"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		return fmt.Errorf("keel/testbridge: parse embedded schema %s: %w", name, err)
	}
	if schema.ID == "" {
		return fmt.Errorf("keel/testbridge: embedded schema %s has no $id", name)
	}
	return nil
}

func validateDiscovery(doc vscode.DiscoveryDocument) error {
	if doc.Version != 1 {
		return fmt.Errorf("keel/testbridge: discovery version = %d, want 1", doc.Version)
	}
	if doc.Workspace == "" || doc.ModulePath == "" || doc.GeneratedAt.IsZero() {
		return fmt.Errorf("keel/testbridge: discovery missing workspace, module_path, or generated_at")
	}
	for _, item := range doc.Items {
		if item.ID == "" || item.Label == "" || item.Kind == "" {
			return fmt.Errorf("keel/testbridge: discovery item missing id, label, or kind")
		}
		if !testItemIDPattern.MatchString(item.ID) {
			return fmt.Errorf("keel/testbridge: discovery item id %q does not match schema pattern", item.ID)
		}
		if !in(item.Kind, vscode.TestItemKindRoot, vscode.TestItemKindLane, vscode.TestItemKindPackage, vscode.TestItemKindFile, vscode.TestItemKindSuite, vscode.TestItemKindTest, vscode.TestItemKindProject, vscode.TestItemKindGroup, vscode.TestItemKindMaintenance) {
			return fmt.Errorf("keel/testbridge: discovery item %q has invalid kind %q", item.ID, item.Kind)
		}
		for _, profile := range item.Profiles {
			if !in(profile, "run", "debug", "coverage") {
				return fmt.Errorf("keel/testbridge: discovery item %q has invalid profile %q", item.ID, profile)
			}
		}
		// DHF-REQ: keel/requirement-138
		if err := vscode.ValidateItemDescription(item); err != nil {
			return err
		}
		// The schema declares last_run.duration_ms with "minimum": 0 and nothing
		// evaluates that schema at run time, so the refusal validateRunEvent
		// applies to the sibling carrier is stated here too (keel/ac-574).
		// DHF-REQ: keel/requirement-138
		if item.LastRun != nil && item.LastRun.DurationMS != nil && *item.LastRun.DurationMS < 0 {
			return fmt.Errorf("keel/testbridge: discovery item %q has negative last_run.duration_ms %d", item.ID, *item.LastRun.DurationMS)
		}
		// DHF-REQ: keel/requirement-138
		for _, finding := range item.Findings {
			if finding.Rule == "" || finding.Message == "" {
				return fmt.Errorf("keel/testbridge: discovery item %q has a finding missing rule or message", item.ID)
			}
			if !vscode.IsFindingSeverity(finding.Severity) {
				return fmt.Errorf("keel/testbridge: discovery item %q has invalid finding severity %q", item.ID, finding.Severity)
			}
		}
		// The schema declares the condition kind a closed enum and its message
		// with "minLength": 1, and nothing evaluates that schema at run time, so
		// the sibling refusals the findings leg applies are stated here too
		// (keel/ac-577, keel/ac-578). vscode.IsConditionKind is the single
		// producer-side answer to what a valid kind is.
		// DHF-REQ: keel/requirement-140
		for _, condition := range item.Conditions {
			if condition.Message == "" {
				return fmt.Errorf("keel/testbridge: discovery item %q has a condition missing message", item.ID)
			}
			if !vscode.IsConditionKind(condition.Kind) {
				return fmt.Errorf("keel/testbridge: discovery item %q has invalid condition kind %q", item.ID, condition.Kind)
			}
		}
	}
	// DHF-REQ: keel/requirement-97
	for _, entry := range doc.Capabilities.ReconcileResults {
		if entry.TestID == "" {
			return fmt.Errorf("keel/testbridge: reconcile_results entry missing test_id")
		}
		if !in(entry.State, vscode.ReconcileStatePassed, vscode.ReconcileStateSkipped) {
			return fmt.Errorf("keel/testbridge: reconcile_results entry %q has invalid state %q", entry.TestID, entry.State)
		}
	}
	return nil
}

// DHF-REQ: keel/requirement-60
func validateDesiredStateDocument(desiredState vscode.DesiredStateDocument) error {
	if desiredState.Version != 3 {
		return fmt.Errorf("keel/testbridge: desired-state version = %d, want 3", desiredState.Version)
	}
	if desiredState.Devtool.Name == "" || desiredState.Devtool.Version == "" || desiredState.Workspace == "" || desiredState.GeneratedAt.IsZero() {
		return fmt.Errorf("keel/testbridge: desired-state missing devtool, workspace, or generated_at")
	}
	runIDs := map[string]string{}
	for _, group := range desiredState.Groups {
		if group.Label == "" {
			return fmt.Errorf("keel/testbridge: desired-state group missing label")
		}
		if len(group.Rows) == 0 {
			return fmt.Errorf("keel/testbridge: desired-state group %q has no rows", group.Label)
		}
		active := 0
		for _, state := range group.Rows {
			if err := validateDesiredStateRow(state); err != nil {
				return err
			}
			if state.RunID != "" {
				if owner, dup := runIDs[state.RunID]; dup {
					return fmt.Errorf("keel/testbridge: desired-state run_id %q served by both %q and %q; run ids must be unique", state.RunID, owner, state.Resource)
				}
				runIDs[state.RunID] = state.Resource
			}
			if state.Active {
				active++
			}
		}
		if group.MutuallyExclusive && active != 1 {
			return fmt.Errorf("keel/testbridge: desired-state exclusive group %q has %d active rows, want exactly one active row", group.Label, active)
		}
	}
	return nil
}

func validateDesiredStateRow(state vscode.DesiredStateRow) error {
	if state.Resource == "" || state.Kind == "" || state.Desired == "" || state.Current == "" || state.Status == "" || state.Action == "" {
		return fmt.Errorf("keel/testbridge: desired-state row %q missing required fields", state.Resource)
	}
	if !in(state.Kind, "tool", "dependency", "binary", "host-port-set", "fixture-data", "credential", "service", "unknown") {
		return fmt.Errorf("keel/testbridge: desired-state row %q has invalid kind %q", state.Resource, state.Kind)
	}
	if !in(state.Status, vscode.DesiredStateStatusSatisfied, vscode.DesiredStateStatusBlocked, vscode.DesiredStateStatusReconcilable) {
		return fmt.Errorf("keel/testbridge: desired-state row %q has invalid status %q", state.Resource, state.Status)
	}
	if !vscode.IsDesiredStateAction(state.Action) {
		return fmt.Errorf("keel/testbridge: desired-state row %q has invalid action %q", state.Resource, state.Action)
	}
	return nil
}

func validateRunEvent(event vscode.RunEvent) error {
	if event.Version != 1 || event.Event == "" || event.Time.IsZero() {
		return fmt.Errorf("keel/testbridge: run-event missing version, event, or time")
	}
	if !vscode.IsRunEvent(event.Event) {
		return fmt.Errorf("keel/testbridge: run-event has invalid event %q", event.Event)
	}
	if event.Source != "" && !vscode.IsRunEventSource(event.Source) {
		return fmt.Errorf("keel/testbridge: run-event has invalid source %q", event.Source)
	}
	if event.DurationMS < 0 {
		return fmt.Errorf("keel/testbridge: run-event has negative duration_ms")
	}
	if event.Artifact != nil && !in(event.Artifact.Kind, "log", "trace", "screenshot", "video", "coverage", "report", "other") {
		return fmt.Errorf("keel/testbridge: run-event artifact has invalid kind %q", event.Artifact.Kind)
	}
	return nil
}

func validateRunLock(lock vscode.RunLockFile) error {
	if lock.PID < 1 || lock.CreatedAt == "" {
		return fmt.Errorf("keel/testbridge: run-lock missing pid or created_at")
	}
	if _, err := time.Parse(time.RFC3339Nano, lock.CreatedAt); err != nil {
		return fmt.Errorf("keel/testbridge: run-lock created_at: %w", err)
	}
	for _, id := range lock.IDs {
		if id == "" {
			return fmt.Errorf("keel/testbridge: run-lock contains empty id")
		}
	}
	if lock.Token == "" {
		return fmt.Errorf("keel/testbridge: run-lock token is required")
	}
	return nil
}

func validateConfig(cfg vscode.TestBridgeConfig) error {
	if cfg.Version != vscode.CurrentConfigVersion {
		return fmt.Errorf("keel/testbridge: config version = %d, want %d", cfg.Version, vscode.CurrentConfigVersion)
	}
	if cfg.Command == "" || cfg.DisplayName == "" {
		return fmt.Errorf("keel/testbridge: config missing command or displayName")
	}
	if hasProtocolTokens(cfg.Args) {
		return fmt.Errorf("keel/testbridge: config v3 args must be launcher-only")
	}
	return nil
}

func hasProtocolTokens(args []string) bool {
	for i, arg := range args {
		if arg == "test-bridge" {
			return true
		}
		if arg == "vscode" && i+1 < len(args) && (args[i+1] == "tests" || args[i+1] == "config") {
			return true
		}
	}
	return false
}

func in[T ~string](got T, allowed ...T) bool {
	for _, want := range allowed {
		if got == want {
			return true
		}
	}
	return false
}
