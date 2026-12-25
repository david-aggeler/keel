package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/david-aggeler/keel/cli"
	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/testbridge"
	"github.com/david-aggeler/keel/vscode"
)

const (
	vscodeGroupMaintenance  = testbridge.MaintenanceGroupID
	vscodeGroupDesiredState = "keel" + testbridge.DesiredStateGroupIDSuffix
	vscodeGroupLanes        = "keel::lanes"
	vscodeGroupFrameworks   = "keel::frameworks"

	vscodeMaintenanceDetectLanes = testbridge.MaintenanceDetectLanesID

	vscodeLaneLint         = "keel::lane::lint"
	vscodeLaneTestFast     = "keel::lane::test-fast"
	vscodeLaneTestCoverage = "keel::lane::test-coverage"
	vscodeLaneVSIXGate     = "keel::lane::vsix-ci"
	vscodeLaneCI           = "keel::lane::ci"

	vscodeDesiredStateGoToolchain  = "keel::desired-state::go-toolchain"
	vscodeDesiredStateModuleRoot   = "keel::desired-state::keel-module-root"
	vscodeDesiredStateStubBinaries = "keel::desired-state::stub-binaries"

	// vscodeGroupDesiredStateLabel is display only — the Test Explorer row text
	// and its sort prefix. The bridge identifies the group by
	// vscodeGroupDesiredState, so this string is free to change (keel/requirement-126).
	vscodeGroupDesiredStateLabel = "B - Desired State"
)

var vscodeLaneIDs = []string{vscodeLaneLint, vscodeLaneTestFast, vscodeLaneTestCoverage, vscodeLaneVSIXGate, vscodeLaneCI}

var vscodeGateLaneDefs = []testFileLane{
	{ID: "lint", Label: "lint", Description: "Run keel-dev lint checks.", Members: []laneMember{{Root: "go"}}},
	{ID: "test-fast", Label: "test-fast", Description: "Run the fast Go test lane.", Members: []laneMember{{Root: "go"}}},
	{ID: "test-coverage", Label: "test-coverage", Description: "Run the coverage test lane.", Members: []laneMember{{Root: "go"}}},
	{ID: "vsix-ci", Label: "vsix ci", Description: "Run the VSIX gate.", Members: []laneMember{{Root: "vsix"}}},
	{ID: "ci", Label: "ci", Description: "Run the full keel-dev CI gate.", Members: []laneMember{{Lane: "lint"}, {Lane: "test-coverage"}}},
}

var vsixCIToolResources = []string{"pnpm", "node", "xvfb-run"}

type vsixRuntimeLibraryResource struct {
	soname      string
	packageName string
}

// DHF-REQ: keel/requirement-159
var vsixCIRuntimeLibraryResources = []vsixRuntimeLibraryResource{
	// Direct host-side DT_NEEDED entries for the pinned VS Code 1.135.0
	// Linux x64 runtime. libffmpeg.so is bundled in the downloaded runtime
	// directory, so it is not a host prerequisite.
	{soname: "libdl.so.2", packageName: "libc6"},
	{soname: "libpthread.so.0", packageName: "libc6"},
	{soname: "libglib-2.0.so.0", packageName: "libglib2.0-0t64"},
	{soname: "libgobject-2.0.so.0", packageName: "libglib2.0-0t64"},
	{soname: "libgio-2.0.so.0", packageName: "libglib2.0-0t64"},
	{soname: "libnspr4.so", packageName: "libnspr4"},
	{soname: "libnss3.so", packageName: "libnss3"},
	{soname: "libnssutil3.so", packageName: "libnss3"},
	{soname: "libsmime3.so", packageName: "libnss3"},
	{soname: "libatk-1.0.so.0", packageName: "libatk1.0-0t64"},
	{soname: "libatk-bridge-2.0.so.0", packageName: "libatk-bridge2.0-0t64"},
	{soname: "libcups.so.2", packageName: "libcups2t64"},
	{soname: "libdbus-1.so.3", packageName: "libdbus-1-3"},
	{soname: "libcairo.so.2", packageName: "libcairo2"},
	{soname: "libgtk-3.so.0", packageName: "libgtk-3-0t64"},
	{soname: "libpango-1.0.so.0", packageName: "libpango-1.0-0"},
	{soname: "libX11.so.6", packageName: "libx11-6"},
	{soname: "libXcomposite.so.1", packageName: "libxcomposite1"},
	{soname: "libXdamage.so.1", packageName: "libxdamage1"},
	{soname: "libXext.so.6", packageName: "libxext6"},
	{soname: "libXfixes.so.3", packageName: "libxfixes3"},
	{soname: "libXrandr.so.2", packageName: "libxrandr2"},
	{soname: "libgbm.so.1", packageName: "libgbm1"},
	{soname: "libexpat.so.1", packageName: "libexpat1"},
	{soname: "libxcb.so.1", packageName: "libxcb1"},
	{soname: "libxkbcommon.so.0", packageName: "libxkbcommon0"},
	{soname: "libudev.so.1", packageName: "libudev1"},
	{soname: "libasound.so.2", packageName: "libasound2t64"},
	{soname: "libatspi.so.0", packageName: "libatspi2.0-0t64"},
	{soname: "libm.so.6", packageName: "libc6"},
	{soname: "libgcc_s.so.1", packageName: "libgcc-s1"},
	{soname: "libc.so.6", packageName: "libc6"},
	{soname: "ld-linux-x86-64.so.2", packageName: "libc6"},
}

var vsixRuntimeLibraryResolved = defaultVSIXRuntimeLibraryResolved

type testLanesFile struct {
	Version int            `json:"version"`
	Lanes   []testFileLane `json:"lanes"`
}

type testFileLane struct {
	ID            string       `json:"id"`
	Label         string       `json:"label"`
	Description   string       `json:"description"`
	Members       []laneMember `json:"members"`
	Prerequisites []string     `json:"prerequisites"`
}

type laneMember struct {
	Go      string `json:"go,omitempty"`
	Root    string `json:"root,omitempty"`
	VSIX    string `json:"vsix,omitempty"`
	Lane    string `json:"lane,omitempty"`
	rawKeys []string
}

func (m *laneMember) UnmarshalJSON(data []byte) error {
	var raw map[string]string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.rawKeys = m.rawKeys[:0]
	for key, value := range raw {
		m.rawKeys = append(m.rawKeys, key)
		switch key {
		case "go":
			m.Go = value
		case "root":
			m.Root = value
		case "vsix":
			m.VSIX = value
		case "lane":
			m.Lane = value
		}
	}
	sort.Strings(m.rawKeys)
	return nil
}

type laneFinding struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

type effectiveLane struct {
	lane             testFileLane
	id               string
	goPackages       []string
	vsixFiles        []string
	directGoPackages []string
	directVSIXFiles  []string
	directRootIDs    []string
	systemLanes      []string
	laneRefs         []string
	prerequisites    []string
	findings         []laneFinding
}

type lanesState struct {
	root string
	path string
	file testLanesFile
	// order is the lane ids in the file's own sequence. The file's sequence is
	// the lane ordering fact — there is no ordinal to sort by and nothing
	// derives one, so a reader that needs lanes in order walks this slice
	// rather than sorting a map (keel/ac-548).
	order        []string
	byID         map[string]testFileLane
	effective    map[string]effectiveLane
	diagnostics  []vscode.TestItem
	wholeFileErr error
	// packages is the invocation's Go test-package index. Value copies share
	// it through the pointer; nil scans directly on every call.
	packages *goPackageIndex
}

type lanesListDocument struct {
	Version     int              `json:"version"`
	Workspace   string           `json:"workspace"`
	GeneratedAt time.Time        `json:"generated_at"`
	Lanes       []laneListRecord `json:"lanes"`
}

type laneListRecord struct {
	ID            string                `json:"id"`
	Source        string                `json:"source"`
	Label         string                `json:"label"`
	Description   string                `json:"description,omitempty"`
	Members       []laneMemberListEntry `json:"members"`
	Expanded      laneExpandedMembers   `json:"expanded"`
	Prerequisites []string              `json:"prerequisites"`
	Findings      []laneFinding         `json:"findings"`
	LastRun       *laneLastRun          `json:"last_run"`
}

type laneMemberListEntry map[string]string

type laneExpandedMembers struct {
	GoPackages  []string `json:"go_packages"`
	VSIXFiles   []string `json:"vsix_files"`
	SystemLanes []string `json:"system_lanes"`
	LaneRefs    []string `json:"lane_refs"`
}

type laneLastRun struct {
	RunID      string    `json:"run_id"`
	At         time.Time `json:"at"`
	DurationMS int64     `json:"duration_ms"`
	ExitCode   int       `json:"exit_code"`
}

// DHF-REQ: keel/requirement-59, keel/requirement-60
func testBridgeCommandSpec() *cli.CommandSpec {
	spec := testbridge.NewCommandSpec(keelTestBridge{})
	return spec.Subcommands[0]
}

type keelTestBridge struct{}

// DHF-REQ: keel/requirement-63
func (keelTestBridge) Discover(ctx context.Context) (vscode.DiscoveryDocument, error) {
	state := stateFrom(ctx)
	return buildVSCodeDiscoveryFrom(state.root, goPackageIndexFor(ctx, state.logger, state.root))
}

// DHF-REQ: keel/requirement-63, keel/requirement-75
func (keelTestBridge) DesiredState(ctx context.Context, ids []string) (testbridge.DesiredStateDeclaration, error) {
	return buildVSCodeDesiredStateDeclaration(stateFrom(ctx).root, ids)
}

// DHF-REQ: keel/requirement-63, keel/requirement-99
func (keelTestBridge) Run(ctx context.Context, req testbridge.RunRequest, writer vscode.RunEventSink) (int, error) {
	state := stateFrom(ctx)
	root := req.Root
	if root == "" {
		root = state.root
	}
	// requirement-99: a batched RunRequest.IDs carries multiple independent
	// selections (an editor multi-select or Run All). Execute EVERY requested id
	// under its own id — not a single representative — matching the reference
	// consumer keel-demo-dev. Selections run in request order; the first failing
	// selection stops the batch and returns its exit code, so no member is
	// silently unexecuted with exit 0 (issue-92). Earlier selections keep the
	// terminals they already emitted.
	profile := newKeelWorkspaceProfile(root)
	engine := vscode.NewRunEngine(profile)
	for _, id := range req.IDs {
		exitCode, err := runVSCodeSelection(ctx, state, engine, profile, root, id, req.RunID, writer)
		if err != nil || exitCode != 0 {
			return exitCode, err
		}
	}
	return 0, nil
}

// runVSCodeSelection prepares and executes one selection id, settling it under
// its own id. It is the per-id unit keelTestBridge.Run iterates over so every id
// in a batched RunRequest is honored (requirement-99).
//
// DHF-REQ: keel/requirement-63, keel/requirement-99
func runVSCodeSelection(ctx context.Context, state runState, engine *vscode.RunEngine, profile keelWorkspaceProfile, root, id, runID string, writer vscode.RunEventSink) (int, error) {
	if ready := engine.Prepare(ctx, id, []string{id}, writer); !ready {
		return 1, fmt.Errorf("vscode lane blocked")
	}
	// The run stream settles descendants under their own ids; the selected id's
	// green comes from here only when the stream did not already settle it
	// (requirement-71 AC 6: exactly one terminal event per id).
	settled := false
	observe := func(event vscode.RunEvent) {
		if event.TestID == id && vscode.IsTerminalRunEvent(event.Event) {
			settled = true
		}
		writer(event)
	}
	exitCode, err := runVSCodeLane(ctx, state.logger, root, id, runID, profile.MaxOutputBytes(), observe)
	if err != nil {
		if settled {
			return exitCode, nil
		}
		return exitCode, err
	}
	if !settled {
		writer(vscode.RunEvent{Event: vscode.RunEventKindPassed, TestID: id})
	}
	return exitCode, nil
}

// DHF-REQ: keel/requirement-63
func (keelTestBridge) LockExemptRun(ids []string) bool {
	return len(ids) == 1 && ids[0] == testbridge.MaintenanceUnlockID
}

// DHF-REQ: keel/requirement-87
func (keelTestBridge) ClearState(_ context.Context, req testbridge.RunRequest, _ vscode.RunEventSink) (int, error) {
	if err := clearVSCodeDevtoolsState(req.Root); err != nil {
		return 1, err
	}
	return 0, nil
}

// DHF-REQ: keel/requirement-87
func (keelTestBridge) Lanes(ctx context.Context) ([]vscode.TestItem, error) {
	root := stateFrom(ctx).root
	if root == "" {
		if rt, ok := testbridge.RuntimeFrom(ctx); ok {
			root = rt.Root
		}
	}
	families, err := detectGoFamilies(goPackageIndexFor(ctx, stateFrom(ctx).logger, root))
	if err != nil {
		return nil, err
	}
	generated := generatedLanesFile(families)
	items := make([]vscode.TestItem, 0, len(generated.Lanes))
	for _, lane := range generated.Lanes {
		items = append(items, laneItem("keel::lane::"+lane.ID, lane.Label))
	}
	return items, nil
}

// DHF-REQ: keel/requirement-87
func (keelTestBridge) LaneFile(ctx context.Context) (testbridge.LaneFile, error) {
	root := stateFrom(ctx).root
	if root == "" {
		if rt, ok := testbridge.RuntimeFrom(ctx); ok {
			root = rt.Root
		}
	}
	families, err := detectGoFamilies(goPackageIndexFor(ctx, stateFrom(ctx).logger, root))
	if err != nil {
		return testbridge.LaneFile{}, err
	}
	generated := generatedLanesFile(families)
	file := testbridge.LaneFile{Version: generated.Version, Lanes: make([]testbridge.LaneEntry, 0, len(generated.Lanes))}
	for _, lane := range generated.Lanes {
		file.Lanes = append(file.Lanes, testbridge.LaneEntry{
			ID:            lane.ID,
			Label:         lane.Label,
			Description:   lane.Description,
			Members:       laneMembersForBridge(lane.Members),
			Prerequisites: append([]string(nil), lane.Prerequisites...),
		})
	}
	return file, nil
}

// DHF-REQ: keel/requirement-63
func (keelTestBridge) ConfigTemplate() vscode.TestBridgeConfig {
	return vscode.DefaultTestBridgeConfig()
}

// DHF-REQ: keel/requirement-63
func (keelTestBridge) Workspace() testbridge.Workspace {
	return testbridge.Workspace{ModulePath: modulePath}
}

// DHF-REQ: keel/requirement-63
func (keelTestBridge) Metadata() vscode.DevtoolMetadata {
	return vscode.DevtoolMetadata{Name: "keel-dev", Version: versionString(), Commit: buildCommit(), BuiltAt: buildTime()}
}

// buildVSCodeDiscoveryFrom assembles the discovery document with every Go
// consumer reading one package index. A nil index scans per consumer.
//
// DHF-REQ: keel/requirement-66
func buildVSCodeDiscoveryFrom(root string, index *goPackageIndex) (vscode.DiscoveryDocument, error) {
	items := []vscode.TestItem{
		groupItem(vscodeGroupDesiredState, "", vscodeGroupDesiredStateLabel),
		groupItem(vscodeGroupLanes, "", "C - Lanes"),
		groupItem(vscodeGroupFrameworks, "", "D - Frameworks"),
	}
	packages, err := index.load(root)
	if err != nil {
		return vscode.DiscoveryDocument{}, err
	}
	goItems := goTestItems(packages)
	lanes, err := loadLanesStateWith(root, index)
	if err != nil {
		return vscode.DiscoveryDocument{}, err
	}
	items = append(items, lanes.discoveryItems()...)
	items = append(items, goItems...)
	vsixItems, err := discoverVSIXTestItems(root)
	if err != nil {
		return vscode.DiscoveryDocument{}, err
	}
	items = append(items, vsixItems...)
	return vscode.DiscoveryDocument{
		Version:     1,
		Workspace:   workspaceNode(root),
		ModulePath:  modulePath,
		GeneratedAt: time.Now().UTC(),
		Capabilities: vscode.DiscoveryCapabilities{
			ClearResults:              true,
			RefreshInvalidatesResults: true,
			NeutralParentRollups:      true,
		},
		Items: items,
	}, nil
}

func groupItem(id, parentID, label string) vscode.TestItem {
	return vscode.TestItem{
		ID:       id,
		ParentID: parentID,
		Label:    label,
		Kind:     vscode.TestItemKindGroup,
		Runnable: false,
		Profiles: []string{},
	}
}

// DHF-REQ: keel/requirement-75
func buildVSCodeDesiredStateDeclaration(root string, ids []string) (testbridge.DesiredStateDeclaration, error) {
	return testbridge.DesiredStateDeclaration{
		Groups: []testbridge.DesiredStateGroup{{
			Label: "Test Preconditions",
			Order: 10,
			Rows: []testbridge.DesiredStateRow{
				{RunID: vscodeDesiredStateGoToolchain, Resource: "go-toolchain", Kind: "tool", Desired: "available", Reusable: true, Probe: probeGoToolchain},
				{RunID: vscodeDesiredStateModuleRoot, Resource: "keel-module-root", Kind: "unknown", Desired: modulePath, Reusable: true, Probe: probeKeelModuleRoot},
				{RunID: vscodeDesiredStateStubBinaries, Resource: "stub-binaries", Kind: "binary", Desired: "buildable", Reusable: true, Probe: probeStubBinaries},
			},
		}},
	}, nil
}

func probeGoToolchain(context.Context, testbridge.DesiredStateProbeRequest) testbridge.DesiredStateProbeResult {
	_, goErr := exec.LookPath("go")
	goReady := goErr == nil
	return testbridge.DesiredStateProbeResult{
		Current:   statusWord(goReady),
		Satisfied: goReady,
		Message:   "Install Go if this check is blocked.",
	}
}

func probeKeelModuleRoot(_ context.Context, req testbridge.DesiredStateProbeRequest) testbridge.DesiredStateProbeResult {
	path := filepath.Join(req.Root, "go.mod")
	data, err := os.ReadFile(path)
	if err != nil {
		return testbridge.DesiredStateProbeResult{Current: "go.mod absent", Message: "Repair workspace root: go.mod is absent."}
	}
	current := modulePathFromGoMod(data)
	if current == "" {
		return testbridge.DesiredStateProbeResult{Current: "module path absent", Message: "Repair workspace root: go.mod has no module declaration."}
	}
	return testbridge.DesiredStateProbeResult{
		Current:   current,
		Satisfied: current == modulePath,
		Message:   fmt.Sprintf("keel module root observed %s; want %s.", current, modulePath),
	}
}

func modulePathFromGoMod(data []byte) string {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	return ""
}

// DHF-REQ: keel/requirement-205 (keel/ac-940)
func probeStubBinaries(ctx context.Context, req testbridge.DesiredStateProbeRequest) testbridge.DesiredStateProbeResult {
	stdout := procexec.NewCapture(procexec.DefaultCaptureBytes)
	stderr := procexec.NewCapture(procexec.DefaultCaptureBytes)
	proc, err := procexec.Start(ctx, procexec.Request{
		Stdout:  stdout,
		Stderr:  stderr,
		Program: "go",
		Args:    []string{"test", "./exec/codex", "./exec/claude"},
		Dir:     req.Root,
		Logger:  vscodeDiscardLogger(),
	})
	if err != nil {
		return testbridge.DesiredStateProbeResult{Current: "stub fixture packages not buildable", Message: "Repair stub fixture packages: " + err.Error()}
	}
	result, waitErr := proc.Wait()
	if waitErr != nil || result.ExitCode != 0 {
		msg := strings.TrimSpace(stdout.String() + stderr.String())
		if msg == "" && waitErr != nil {
			msg = waitErr.Error()
		}
		return testbridge.DesiredStateProbeResult{Current: "stub fixture packages not buildable", Message: "Repair stub fixture packages: " + msg}
	}
	return testbridge.DesiredStateProbeResult{Current: "buildable", Satisfied: true, Message: "stub fixture packages build."}
}

// DHF-REQ: keel/requirement-65
func writeVSCodeLanesList(root string, out io.Writer) error {
	lanes, err := loadLanesState(root)
	if err != nil {
		return err
	}
	doc := lanesListDocument{
		Version:     1,
		Workspace:   workspaceNode(root),
		GeneratedAt: time.Now().UTC(),
	}
	for _, id := range lanes.orderedIDs() {
		eff := lanes.effective[id]
		doc.Lanes = append(doc.Lanes, laneListRecord{
			ID:          eff.id,
			Source:      "file",
			Label:       eff.lane.Label,
			Description: eff.lane.Description,
			Members:     laneMembersForList(eff.lane.Members),
			Expanded: laneExpandedMembers{
				GoPackages:  eff.goPackages,
				VSIXFiles:   eff.vsixFiles,
				SystemLanes: eff.systemLanes,
				LaneRefs:    eff.laneRefs,
			},
			Prerequisites: eff.prerequisites,
			Findings:      eff.findings,
			LastRun:       latestLaneRun(root, eff.id),
		})
	}
	return testbridge.EncodeDocument(out, doc)
}

// generatedLanesFile renders the detected lanes file from the per-family
// test-package counts of one scan (detectGoFamilies).
func generatedLanesFile(families map[string]int) testLanesFile {
	updated := testLanesFile{Version: 1}
	updated.Lanes = append(updated.Lanes, vscodeGateLaneDefs...)
	for _, family := range sortedFamilies(families) {
		id := detectedFamilyLaneID(family)
		member := detectedFamilyLaneMember(family)
		updated.Lanes = append(updated.Lanes, testFileLane{
			ID:          id,
			Label:       detectedFamilyLaneLabel(family),
			Description: fmt.Sprintf("detected category - %d packages", families[family]),
			Members:     []laneMember{member},
		})
	}
	return updated
}

func laneItem(id, label string) vscode.TestItem {
	profiles := []string{"run"}
	if id == vscodeLaneTestCoverage {
		profiles = []string{"coverage"}
	}
	return vscode.TestItem{
		ID:                id,
		ParentID:          vscodeGroupLanes,
		Label:             label,
		Kind:              vscode.TestItemKindLane,
		Framework:         "go",
		Runner:            "keel-dev",
		RunnerLabel:       "keel-dev",
		Runnable:          true,
		Profiles:          profiles,
		LaneID:            id,
		RequiredResources: laneRequiredResources(id),
	}
}

// DHF-REQ: keel/requirement-90
func laneRequiredResources(id string) []string {
	resources := []string{"go-toolchain", "keel-module-root", "stub-binaries"}
	if id == vscodeLaneVSIXGate {
		resources = []string{"go-toolchain", "keel-module-root"}
		resources = append(resources, vsixCIToolResources...)
		resources = append(resources, vsixRuntimeLibraryResourceNames()...)
	}
	return resources
}

func vsixRuntimeLibraryResourceNames() []string {
	names := make([]string, 0, len(vsixCIRuntimeLibraryResources))
	for _, resource := range vsixCIRuntimeLibraryResources {
		names = append(names, resource.soname)
	}
	return names
}

func requireVSIXRuntimeSharedLibraries(ctx context.Context, logger *slog.Logger) error {
	blocked := blockedVSIXRuntimeSharedLibraries(ctx, logger)
	if len(blocked) == 0 {
		return nil
	}
	missing := make([]string, 0, len(blocked))
	for _, prereq := range blocked {
		missing = append(missing, fmt.Sprintf("%s (%s)", prereq.Resource, prereq.Detail))
	}
	return fmt.Errorf("keel-dev vsix ci: required VS Code runtime shared libraries not found: %s", strings.Join(missing, "; "))
}

func blockedVSIXRuntimeSharedLibraries(ctx context.Context, logger *slog.Logger) []vscode.BlockedPrereq {
	var blocked []vscode.BlockedPrereq
	for _, resource := range vsixCIRuntimeLibraryResources {
		if vsixRuntimeLibraryResolved(ctx, logger, resource.soname) {
			continue
		}
		blocked = append(blocked, vscode.BlockedPrereq{
			Resource: resource.soname,
			Detail:   fmt.Sprintf("install package %s", resource.packageName),
		})
	}
	return blocked
}

func defaultVSIXRuntimeLibraryResolved(ctx context.Context, logger *slog.Logger, soname string) bool {
	out, ok := ldconfigSharedLibraryCache(ctx, logger)
	if !ok {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == soname {
			return true
		}
	}
	return false
}

func ldconfigSharedLibraryCache(ctx context.Context, logger *slog.Logger) (string, bool) {
	candidates := []string{}
	if path, err := exec.LookPath("ldconfig"); err == nil {
		candidates = append(candidates, path)
	}
	candidates = append(candidates, "/sbin/ldconfig", "/usr/sbin/ldconfig")
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		out, _, err := capture(ctx, logger, "", candidate, "-p")
		if err == nil {
			return out, true
		}
	}
	return "", false
}

// DHF-REQ: keel/requirement-51, keel/requirement-54, keel/requirement-65
// DHF-REQ: keel/requirement-51, keel/requirement-73
func loadLanesState(root string) (lanesState, error) {
	return loadLanesStateWith(root, newGoPackageIndex(context.Background(), logging.Discard(), root))
}

// loadLanesStateWith loads the lanes file and expands it against index, so one
// load scans the module's Go test files at most once (keel/ac-800).
//
// DHF-REQ: keel/requirement-66
func loadLanesStateWith(root string, index *goPackageIndex) (lanesState, error) {
	state := lanesState{
		root:      root,
		path:      filepath.Join(root, ".vscode", "test-lanes.json"),
		byID:      map[string]testFileLane{},
		effective: map[string]effectiveLane{},
		packages:  index,
	}
	data, err := os.ReadFile(state.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, nil
		}
		state.wholeFileErr = err
		state.diagnostics = append(state.diagnostics, lanesDiagnosticItem("lanes-file", err.Error()))
		return state, nil
	}
	if err := json.Unmarshal(data, &state.file); err != nil {
		state.wholeFileErr = err
		state.diagnostics = append(state.diagnostics, lanesDiagnosticItem("lanes-file", err.Error()))
		return state, nil
	}
	if state.file.Version != 1 {
		state.wholeFileErr = fmt.Errorf("unsupported test-lanes.json version %d", state.file.Version)
		state.diagnostics = append(state.diagnostics, lanesDiagnosticItem("lanes-file", state.wholeFileErr.Error()))
		return state, nil
	}
	seen := map[string]bool{}
	for _, lane := range state.file.Lanes {
		if lane.ID == "" {
			state.diagnostics = append(state.diagnostics, lanesDiagnosticItem("lane-missing-id", "lane id is required"))
			continue
		}
		if seen[lane.ID] {
			state.diagnostics = append(state.diagnostics, lanesDiagnosticItem(lane.ID, "duplicate lane id "+lane.ID))
			continue
		}
		seen[lane.ID] = true
		state.order = append(state.order, lane.ID)
		state.byID[lane.ID] = lane
	}
	for _, id := range state.order {
		if _, err := state.expand(id, nil, 0); err != nil {
			// Cycles and over-depth invalidate the discovery view of the file:
			// record one file-level diagnostic. Detect-lanes can still replace
			// the file from compiled/workspace knowledge.
			if errors.Is(err, errLaneCycle) || errors.Is(err, errLaneDepth) {
				if state.wholeFileErr == nil {
					state.wholeFileErr = err
					state.diagnostics = append(state.diagnostics, lanesDiagnosticItem("lanes-file", err.Error()))
				}
				continue
			}
			state.diagnostics = append(state.diagnostics, lanesDiagnosticItem(id, err.Error()))
		}
	}
	return state, nil
}

// errLaneCycle and errLaneDepth are whole-file composition errors per the Test
// Lanes spec §11: they invalidate the discovery view of the file (one
// non-runnable diagnostic) rather than suppressing a single lane.
var (
	errLaneCycle = errors.New("lane composition cycle")
	errLaneDepth = errors.New("lane composition depth > 8")
)

// orderedIDs returns the ids of every lane that expanded, in the lane file's
// own sequence. The sequence is the ordering fact: nothing derives an ordinal
// from it and nothing parses one back out of a display field (keel/ac-548).
//
// DHF-REQ: keel/requirement-137
func (s lanesState) orderedIDs() []string {
	ids := make([]string, 0, len(s.effective))
	for _, id := range s.order {
		if _, ok := s.effective[id]; ok {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *lanesState) expand(id string, stack []string, depth int) (effectiveLane, error) {
	if got, ok := s.effective[id]; ok {
		return got, nil
	}
	lane, ok := s.byID[id]
	if !ok {
		return effectiveLane{}, fmt.Errorf("unresolved lane ref %q", id)
	}
	if depth > 8 {
		path := append(append([]string{}, stack...), id)
		return effectiveLane{}, fmt.Errorf("%w: %s", errLaneDepth, strings.Join(path, " -> "))
	}
	for _, seen := range stack {
		if seen == id {
			path := append(append([]string{}, stack...), id)
			return effectiveLane{}, fmt.Errorf("%w: %s", errLaneCycle, strings.Join(path, " -> "))
		}
	}
	if lane.Label == "" || len(lane.Members) == 0 {
		return effectiveLane{}, fmt.Errorf("lane %q missing required label or members", id)
	}
	eff := effectiveLane{lane: lane, id: "keel::lane::" + id}
	// A lanes file authored before the ordinal was retired may still carry the
	// prefix inside its own label. Emitting it would put the ordering fact back
	// on the label, which is the carrier keel/ac-545 closes, so the prefix is
	// dropped here and the drop is reported rather than made silently.
	if trimmed, found := trimLaneLabelOrdinal(lane.Label); found {
		eff.lane.Label = trimmed
		eff.findings = append(eff.findings, laneFinding{
			Rule:     "V5",
			Severity: "warning",
			Message:  "lane label carried an ordinal prefix and it was dropped: sibling order is the lane file's own sequence (" + lane.Label + ")",
		})
	}
	prereq := map[string]bool{}
	for _, resource := range lane.Prerequisites {
		prereq[resource] = true
	}
	pkgSet := map[string]bool{}
	systemSet := map[string]bool{}
	vsixSet := map[string]bool{}
	rootSet := map[string]bool{}
	// direct* hold only this lane's own concrete members; lane-ref members are
	// aliased single-level in covers and never re-expanded into these sets.
	directPkgSet := map[string]bool{}
	directVsixSet := map[string]bool{}
	for _, member := range lane.Members {
		switch {
		case len(member.rawKeys) != 1:
			return effectiveLane{}, fmt.Errorf("unknown member form in lane %q", id)
		case member.Go != "":
			packages := s.packagesForGoPattern(member.Go)
			for _, pkg := range packages {
				pkgSet[pkg] = true
				directPkgSet[pkg] = true
			}
			prereq["go-toolchain"] = true
			prereq["keel-module-root"] = true
			if len(packages) == 0 {
				eff.findings = append(eff.findings, laneFinding{Rule: "V6", Severity: "warning", Message: "go member matches no test-bearing packages: " + member.Go})
			}
		case member.Root != "":
			switch member.Root {
			case "go":
				packages := s.packagesForGoPattern("./...")
				for _, pkg := range packages {
					pkgSet[pkg] = true
					directPkgSet[pkg] = true
				}
				rootSet["go::root"] = true
				prereq["go-toolchain"] = true
				prereq["keel-module-root"] = true
			case "vsix":
				rootSet["vsix::root"] = true
				for _, resource := range laneRequiredResources(vscodeLaneVSIXGate) {
					prereq[resource] = true
				}
			default:
				return effectiveLane{}, fmt.Errorf("unknown root member %q in lane %q", member.Root, id)
			}
		case member.VSIX != "":
			vsixSet[filepath.ToSlash(member.VSIX)] = true
			directVsixSet[filepath.ToSlash(member.VSIX)] = true
			prereq["pnpm"] = true
			if !vsixTestFileExists(filepath.Dir(filepath.Dir(s.path)), member.VSIX) {
				eff.findings = append(eff.findings, laneFinding{Rule: "V10", Severity: "warning", Message: "vsix test file not found: " + member.VSIX})
			}
		case member.Lane != "":
			if short, ok := systemLaneShortID(member.Lane); ok {
				fullID := "keel::lane::" + short
				if !systemSet[fullID] {
					eff.systemLanes = append(eff.systemLanes, fullID)
					systemSet[fullID] = true
				}
				for _, resource := range laneRequiredResources(fullID) {
					prereq[resource] = true
				}
				continue
			}
			child, err := s.expand(member.Lane, append(stack, id), depth+1)
			if err != nil {
				return effectiveLane{}, err
			}
			eff.laneRefs = append(eff.laneRefs, "keel::lane::"+member.Lane)
			for _, pkg := range child.goPackages {
				pkgSet[pkg] = true
			}
			for _, sys := range child.systemLanes {
				if !systemSet[sys] {
					eff.systemLanes = append(eff.systemLanes, sys)
					systemSet[sys] = true
				}
			}
			for _, file := range child.vsixFiles {
				vsixSet[file] = true
			}
			for _, resource := range child.prerequisites {
				prereq[resource] = true
			}
		default:
			return effectiveLane{}, fmt.Errorf("unknown member form in lane %q", id)
		}
	}
	eff.goPackages = sortedKeys(pkgSet)
	eff.vsixFiles = sortedKeys(vsixSet)
	eff.directGoPackages = sortedKeys(directPkgSet)
	eff.directVSIXFiles = sortedKeys(directVsixSet)
	eff.directRootIDs = sortedKeys(rootSet)
	eff.prerequisites = orderedResources(prereq)
	s.effective[id] = eff
	return eff, nil
}

// laneLabelOrdinal is the ordinal grammar a lane label must not carry: a
// letter, a dot, digits, and a space. It is matched case-insensitively because
// the fact was authored lower-case and rendered upper-case, which is the drift
// keel/requirement-137 retires.
var laneLabelOrdinal = regexp.MustCompile(`(?i)^[a-z]\.[0-9]+ +`)

// trimLaneLabelOrdinal removes a leading ordinal from an authored lane label
// and reports whether one was there. An all-ordinal label keeps its text, so
// trimming can never leave a lane with no label at all.
//
// DHF-REQ: keel/requirement-137
func trimLaneLabelOrdinal(label string) (string, bool) {
	match := laneLabelOrdinal.FindString(label)
	if match == "" {
		return label, false
	}
	trimmed := strings.TrimSpace(label[len(match):])
	if trimmed == "" {
		return label, false
	}
	return trimmed, true
}

func (s lanesState) discoveryItems() []vscode.TestItem {
	items := append([]vscode.TestItem{}, s.diagnostics...)
	if s.wholeFileErr != nil {
		return items
	}
	for _, id := range s.orderedIDs() {
		eff := s.effective[id]
		item := laneItem(eff.id, eff.lane.Label)
		item.RequiredResources = eff.prerequisites
		// The producer's own prose travels scalar and alone: the consumer
		// composes the rendered line from the typed facts (keel/ac-549).
		// DHF-REQ: keel/requirement-138
		item.Description = eff.lane.Description
		// The measurement travels typed, never as formatted text, and stays
		// absent when no run is attributable (keel/ac-550, keel/ac-564).
		// DHF-REQ: keel/requirement-138
		lastRun := vscode.LatestLaneRun(s.root, eff.id)
		item.LastRun = lastRun.Facts()
		// Each finding travels as its own rule/severity/message triple
		// (keel/ac-551).
		// DHF-REQ: keel/requirement-138
		for _, finding := range eff.findings {
			item.Findings = append(item.Findings, vscode.Finding{Rule: finding.Rule, Severity: vscode.FindingSeverity(finding.Severity), Message: finding.Message})
		}
		items = append(items, item)
		items = append(items, s.coverItems(eff)...)
	}
	return items
}

// DHF-REQ: keel/requirement-54
func (s lanesState) coverItems(eff effectiveLane) []vscode.TestItem {
	if len(eff.directGoPackages) == 0 && len(eff.directVSIXFiles) == 0 && len(eff.directRootIDs) == 0 && len(eff.systemLanes) == 0 && len(eff.laneRefs) == 0 {
		return nil
	}
	coversID := eff.id + "::covers"
	items := []vscode.TestItem{{
		ID:       coversID,
		ParentID: eff.id,
		Label:    "covers",
		Kind:     vscode.TestItemKindGroup,
		Runnable: false,
		Profiles: []string{},
	}}
	seen := map[string]string{}
	// addAlias publishes one covers alias. uri/rng are the canonical item's
	// location, forwarded verbatim so the alias resolves to the same source
	// position (ac-506); an alias must never re-derive a path of its own.
	// Alias kinds that name no source position pass "" and nil.
	addAlias := func(parentID, canonicalID, label, kind, uri string, rng *vscode.Range) string {
		if canonicalID == "" {
			return ""
		}
		if id, ok := seen[canonicalID]; ok {
			return id
		}
		id := coversID + "::" + StableIDSegment(canonicalID)
		seen[canonicalID] = id
		items = append(items, vscode.TestItem{
			ID:          id,
			ParentID:    parentID,
			Label:       label,
			Kind:        vscode.TestItemKind(kind),
			URI:         uri,
			Range:       rng,
			Runnable:    false,
			Profiles:    []string{},
			CanonicalID: canonicalID,
		})
		return id
	}
	packages, _ := s.packages.load(s.root)
	byPkg := map[string]discoveredGoPackage{}
	for _, pkg := range packages {
		byPkg[pkg.rel] = pkg
	}
	for _, pkgRel := range eff.directGoPackages {
		pkgID := "go::pkg::" + filepath.ToSlash(pkgRel)
		// A package alias names a directory, not a source position: no location.
		pkgAliasID := addAlias(coversID, pkgID, pkgRel, "package", "", nil)
		for _, file := range byPkg[pkgRel].files {
			fileID := "go::file::" + filepath.ToSlash(file.rel)
			fileURI := filepath.ToSlash(file.rel)
			fileAliasID := addAlias(pkgAliasID, fileID, filepath.Base(file.rel), "file", fileURI, nil)
			for _, test := range file.tests {
				rng := test.rng
				addAlias(fileAliasID, "go::test::"+filepath.ToSlash(pkgRel)+"::"+test.name, test.name, "test", fileURI, &rng)
			}
		}
	}
	for _, rel := range eff.directVSIXFiles {
		slashRel := filepath.ToSlash(rel)
		// The vsix file and test items carry the same uri and no range; the
		// aliases forward exactly that.
		fileURI := filepath.ToSlash(filepath.Join("vsix", rel))
		fileAliasID := addAlias(coversID, "vsix::file::"+slashRel, filepath.Base(rel), "file", fileURI, nil)
		// requirement-94 (ac-308): with vsix::test items discovered, a
		// vsix-member lane's covers expands file→test like the Go tree.
		for _, entry := range vsixFileTestEntries(filepath.Join(s.root, "vsix", filepath.FromSlash(rel))) {
			addAlias(fileAliasID, vsixTestID(slashRel, entry.slug), entry.title, "test", fileURI, nil)
		}
	}
	// A root alias names a framework and a lane alias names another lane.
	// Neither is a source position, so both stay location-free on purpose —
	// this is the answer ac-506 leaves to the projection, not an oversight.
	for _, rootID := range eff.directRootIDs {
		switch rootID {
		case "go::root":
			addAlias(coversID, rootID, "Go", "root", "", nil)
		case "vsix::root":
			addAlias(coversID, rootID, "Mocha (vsix)", "root", "", nil)
		default:
			addAlias(coversID, rootID, strings.TrimSuffix(strings.TrimPrefix(rootID, "keel::"), "::root"), "root", "", nil)
		}
	}
	for _, laneID := range eff.systemLanes {
		if laneID == eff.id {
			continue
		}
		addAlias(coversID, laneID, strings.TrimPrefix(laneID, "keel::lane::"), "lane", "", nil)
	}
	for _, laneID := range eff.laneRefs {
		addAlias(coversID, laneID, strings.TrimPrefix(laneID, "keel::lane::"), "lane", "", nil)
	}
	return items
}

func lanesDiagnosticItem(id, message string) vscode.TestItem {
	return vscode.TestItem{
		ID:       "keel::lane-diagnostic::" + StableIDSegment(id),
		ParentID: vscodeGroupLanes,
		Label:    "lanes diagnostic: " + message,
		Kind:     vscode.TestItemKindGroup,
		Runnable: false,
		Profiles: []string{},
		// DHF-REQ: keel/requirement-138
		Description: message,
	}
}

func (s lanesState) packagesForGoPattern(pattern string) []string {
	packages, err := s.packages.load(s.root)
	if err != nil {
		return nil
	}
	var out []string
	for _, pkg := range packages {
		if goPackageMatchesPattern(pkg.rel, pattern) {
			out = append(out, pkg.rel)
		}
	}
	sort.Strings(out)
	return out
}

func goPackageMatchesPattern(pkg, pattern string) bool {
	pattern = filepath.ToSlash(strings.TrimSpace(pattern))
	switch pattern {
	case "./...", "...":
		return true
	case "./":
		return pkg == "."
	}
	pattern = strings.TrimPrefix(pattern, "./")
	if strings.HasSuffix(pattern, "/...") {
		prefix := strings.TrimSuffix(pattern, "/...")
		return pkg == prefix || strings.HasPrefix(pkg, prefix+"/")
	}
	return pkg == strings.TrimSuffix(pattern, "/")
}

func vsixTestFileExists(root, rel string) bool {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return false
	}
	if _, err := os.Stat(filepath.Join(root, "vsix", clean)); err == nil {
		return true
	}
	_, err := os.Stat(filepath.Join(root, clean))
	return err == nil
}

func systemLaneShortID(id string) (string, bool) {
	short := strings.TrimPrefix(id, "keel::lane::")
	switch "keel::lane::" + short {
	case vscodeLaneLint, vscodeLaneTestFast, vscodeLaneTestCoverage, vscodeLaneVSIXGate, vscodeLaneCI:
		return short, true
	default:
		return "", false
	}
}

func laneMembersForList(members []laneMember) []laneMemberListEntry {
	out := make([]laneMemberListEntry, 0, len(members))
	for _, member := range members {
		entry := laneMemberListEntry{}
		switch {
		case member.Go != "":
			entry["go"] = member.Go
		case member.Root != "":
			entry["root"] = member.Root
		case member.VSIX != "":
			entry["vsix"] = member.VSIX
		case member.Lane != "":
			entry["lane"] = member.Lane
		default:
			for _, key := range member.rawKeys {
				entry[key] = ""
			}
		}
		out = append(out, entry)
	}
	return out
}

func laneMembersForBridge(members []laneMember) []map[string]string {
	out := make([]map[string]string, 0, len(members))
	for _, member := range laneMembersForList(members) {
		entry := map[string]string{}
		for key, value := range member {
			entry[key] = value
		}
		out = append(out, entry)
	}
	return out
}

// latestLaneRun adapts the neutral attribution to the lanes-list document's
// own record shape. The rule itself lives in keel/vscode so keel-demo-dev
// resolves the same lane run from the same streams.
//
// DHF-REQ: keel/requirement-53, keel/requirement-138
func latestLaneRun(root, laneID string) *laneLastRun {
	run := vscode.LatestLaneRun(root, laneID)
	if run == nil {
		return nil
	}
	return &laneLastRun{RunID: run.RunID, At: run.At, DurationMS: run.DurationMS, ExitCode: run.ExitCode}
}

// detectGoFamilies returns the test-package count of each detected family,
// read from one scan of index.
//
// DHF-REQ: keel/requirement-66
func detectGoFamilies(index *goPackageIndex) (map[string]int, error) {
	packages, err := index.load(index.root)
	if err != nil {
		return nil, err
	}
	families := map[string]int{}
	for _, pkg := range packages {
		if family := goPackageFamily(pkg.rel); family != "" {
			families[family]++
		}
	}
	return families, nil
}

func sortedFamilies(families map[string]int) []string {
	out := make([]string, 0, len(families))
	for family := range families {
		out = append(out, family)
	}
	sort.Strings(out)
	return out
}

func goPackageFamily(pkg string) string {
	if pkg == "." || pkg == "" {
		return "root"
	}
	return strings.Split(filepath.ToSlash(pkg), "/")[0]
}

func detectedFamilyLaneID(family string) string {
	return "go-" + family
}

func detectedFamilyLaneLabel(family string) string {
	return family
}

func detectedFamilyLaneMember(family string) laneMember {
	if family == "root" {
		return laneMember{Go: "./"}
	}
	return laneMember{Go: "./" + family + "/..."}
}

func sortedKeys(values map[string]bool) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func orderedResources(values map[string]bool) []string {
	order := []string{"go-toolchain", "keel-module-root", "stub-binaries", "pnpm", "node", "xvfb-run"}
	var out []string
	for _, resource := range order {
		if values[resource] {
			out = append(out, resource)
			delete(values, resource)
		}
	}
	extra := sortedKeys(values)
	return append(out, extra...)
}

func StableIDSegment(value string) string {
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

type discoveredGoPackage struct {
	rel   string
	files []discoveredGoFile
}

type discoveredGoFile struct {
	rel         string
	packageRel  string
	packageName string
	tests       []discoveredGoTest
	parseErr    error
}

type discoveredGoTest struct {
	name  string
	rng   vscode.Range
	order int
}

// goTestItems projects scanned Go test packages onto the Go framework tree.
//
// DHF-REQ: keel/requirement-49
// DHF-REQ: keel/requirement-43, keel/requirement-46
// DHF-REQ: keel/requirement-85
func goTestItems(packages []discoveredGoPackage) []vscode.TestItem {
	items := []vscode.TestItem{{
		ID:                "go::root",
		ParentID:          vscodeGroupFrameworks,
		Label:             "Go",
		Kind:              vscode.TestItemKindRoot,
		Framework:         "go",
		Runner:            "go-test",
		RunnerLabel:       "Go test",
		Runnable:          len(packages) > 0,
		Profiles:          []string{"run"},
		RequiredResources: []string{"go-toolchain", "keel-module-root"},
	}}
	for _, pkg := range packages {
		pkgID := "go::pkg::" + filepath.ToSlash(pkg.rel)
		items = append(items, vscode.TestItem{
			ID:                pkgID,
			ParentID:          "go::root",
			Label:             pkg.rel,
			Kind:              vscode.TestItemKindPackage,
			Framework:         "go",
			Runner:            "go-test",
			RunnerLabel:       "Go test",
			Runnable:          true,
			Profiles:          []string{"run"},
			RequiredResources: []string{"go-toolchain", "keel-module-root"},
		})
		for _, file := range pkg.files {
			fileID := "go::file::" + filepath.ToSlash(file.rel)
			item := vscode.TestItem{
				ID:                fileID,
				ParentID:          pkgID,
				Label:             filepath.Base(file.rel),
				Kind:              vscode.TestItemKindFile,
				Framework:         "go",
				Runner:            "go-test",
				RunnerLabel:       "Go test",
				URI:               filepath.ToSlash(file.rel),
				Runnable:          file.parseErr == nil,
				Profiles:          []string{"run"},
				RequiredResources: []string{"go-toolchain", "keel-module-root"},
			}
			if file.parseErr != nil {
				item.Profiles = []string{}
				// A file that will not parse is a discovery-time condition,
				// not prose about the file: it has no run behind it and it
				// stands until the source is fixed (keel/ac-557).
				// DHF-REQ: keel/requirement-140
				item.Conditions = []vscode.Condition{{Kind: vscode.ConditionKindParseError, Message: file.parseErr.Error()}}
			}
			items = append(items, item)
			for _, test := range file.tests {
				testName := test.name
				rng := test.rng
				items = append(items, vscode.TestItem{
					ID:                "go::test::" + filepath.ToSlash(pkg.rel) + "::" + testName,
					ParentID:          fileID,
					Label:             testName,
					Kind:              vscode.TestItemKindTest,
					Framework:         "go",
					Runner:            "go-test",
					RunnerLabel:       "Go test",
					URI:               filepath.ToSlash(file.rel),
					Range:             &rng,
					Runnable:          true,
					Profiles:          []string{"run"},
					RequiredResources: []string{"go-toolchain", "keel-module-root"},
				})
			}
		}
	}
	return items
}

// goPackageIndex is one invocation's selection of the module's tracked Go test
// packages. The selection runs on first use and its result (packages or error) is served to every
// later consumer, so a bridge invocation walks the module at most once
// (keel/ac-800). It is never package-global: each invocation, and each
// standalone lanes load, owns its own index, so a later invocation sees file
// changes.
//
// DHF-REQ: keel/requirement-66
type goPackageIndex struct {
	root     string
	ctx      context.Context
	logger   *slog.Logger
	once     sync.Once
	packages []discoveredGoPackage
	err      error
}

func newGoPackageIndex(ctx context.Context, logger *slog.Logger, root string) *goPackageIndex {
	if ctx == nil {
		ctx = context.Background()
	}
	if logger == nil {
		logger = logging.Discard()
	}
	return &goPackageIndex{root: root, ctx: ctx, logger: logger}
}

// load returns the index's packages. A nil index has no memory: it scans root
// on every call, which keeps a zero lanesState usable.
func (x *goPackageIndex) load(root string) ([]discoveredGoPackage, error) {
	if x == nil {
		return parseGoTestPackages(context.Background(), logging.Discard(), root)
	}
	x.once.Do(func() {
		x.packages, x.err = parseGoTestPackages(x.ctx, x.logger, x.root)
	})
	return x.packages, x.err
}

// goPackageIndexFor returns the invocation's index when it covers root, and a
// fresh index otherwise (a run request may name a root other than the
// invocation's).
func goPackageIndexFor(ctx context.Context, logger *slog.Logger, root string) *goPackageIndex {
	if index := stateFrom(ctx).packages; index != nil && filepath.Clean(index.root) == filepath.Clean(root) {
		return index
	}
	return newGoPackageIndex(ctx, logger, root)
}

// goTestPackageScans counts parseGoTestPackages selections per root. It is the
// observation seam for keel/ac-800: one bridge invocation scans at most once.
var goTestPackageScans = struct {
	sync.Mutex
	byRoot map[string]int
}{byRoot: map[string]int{}}

func countGoTestPackageScan(root string) {
	goTestPackageScans.Lock()
	defer goTestPackageScans.Unlock()
	goTestPackageScans.byRoot[root]++
}

// DHF-REQ: keel/requirement-85
func parseGoTestPackages(ctx context.Context, logger *slog.Logger, root string) ([]discoveredGoPackage, error) {
	countGoTestPackageScan(root)
	cfg, err := loadKeelDevConfig(root)
	if err != nil {
		return nil, err
	}
	files, err := trackedFilesWithExt(ctx, logger, root, cfg.Gate.Excludes, ".go")
	if err != nil {
		return nil, err
	}
	return parseGoTestPackagesFromFiles(root, files), nil
}

func parseGoTestPackagesFromFiles(root string, files []string) []discoveredGoPackage {
	byPackage := map[string]*discoveredGoPackage{}
	for _, rel := range files {
		rel = filepath.ToSlash(rel)
		if !strings.HasSuffix(path.Base(rel), "_test.go") || !goDiscoveryTrackedDir(root, path.Dir(rel)) {
			continue
		}
		match, err := goTestFileMatchesBuild(root, rel)
		if err != nil {
			file := discoveredGoFile{
				rel:        rel,
				packageRel: goPackageRelFromFile(rel),
				parseErr:   fmt.Errorf("%s: %w", rel, err),
			}
			pkg := byPackage[file.packageRel]
			if pkg == nil {
				pkg = &discoveredGoPackage{rel: file.packageRel}
			}
			byPackage[file.packageRel] = pkg
			pkg.files = append(pkg.files, file)
			continue
		}
		if !match {
			continue
		}
		file := parseGoTestFile(filepath.Join(root, filepath.FromSlash(rel)), rel)
		pkg := byPackage[file.packageRel]
		if pkg == nil {
			pkg = &discoveredGoPackage{rel: file.packageRel}
			byPackage[file.packageRel] = pkg
		}
		if len(file.tests) > 0 || file.parseErr != nil {
			pkg.files = append(pkg.files, file)
		}
	}

	packages := make([]discoveredGoPackage, 0, len(byPackage))
	for _, pkg := range byPackage {
		if err := goPackageBuildDiagnostic(root, pkg.rel); err != nil {
			for i := range pkg.files {
				if pkg.files[i].parseErr == nil {
					pkg.files[i].parseErr = fmt.Errorf("%s: package has invalid Go files: %w", pkg.files[i].rel, err)
					pkg.files[i].tests = nil
				}
			}
		}
		sort.Slice(pkg.files, func(i, j int) bool { return pkg.files[i].rel < pkg.files[j].rel })
		packages = append(packages, *pkg)
	}
	sort.Slice(packages, func(i, j int) bool { return packages[i].rel < packages[j].rel })
	return packages
}

// DHF-REQ: keel/requirement-54
func discoverVSIXTestItems(root string) ([]vscode.TestItem, error) {
	base := filepath.Join(root, "vsix", "src", "test")
	if _, err := os.Stat(base); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	items := []vscode.TestItem{{
		ID:                "vsix::root",
		ParentID:          vscodeGroupFrameworks,
		Label:             "Mocha (vsix)",
		Kind:              vscode.TestItemKindRoot,
		Framework:         "vsix",
		Runner:            "mocha",
		RunnerLabel:       "Mocha",
		Runnable:          true,
		Profiles:          []string{"run"},
		RequiredResources: []string{"pnpm"},
	}}
	var files []string
	err := filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".test.ts") || strings.HasSuffix(name, ".spec.ts") || strings.HasSuffix(name, ".test.tsx") || strings.HasSuffix(name, ".spec.tsx") {
			rel, err := filepath.Rel(filepath.Join(root, "vsix"), path)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	for _, rel := range files {
		items = append(items, vscode.TestItem{
			ID:                "vsix::file::" + rel,
			ParentID:          "vsix::root",
			Label:             filepath.Base(rel),
			Kind:              vscode.TestItemKindFile,
			Framework:         "vsix",
			Runner:            "mocha",
			RunnerLabel:       "Mocha",
			URI:               filepath.ToSlash(filepath.Join("vsix", rel)),
			Runnable:          true,
			Profiles:          []string{"run"},
			RequiredResources: []string{"pnpm"},
		})
		// Per-test children from a hermetic static scan (requirement-94):
		// no node/pnpm at discovery time, mirroring the Go file→test nesting.
		// The id tail is the title's stable segment — the wire schema forbids
		// spaces in id segments — while the label carries the verbatim title.
		for _, entry := range vsixFileTestEntries(filepath.Join(root, "vsix", filepath.FromSlash(rel))) {
			items = append(items, vscode.TestItem{
				ID:          vsixTestID(rel, entry.slug),
				ParentID:    "vsix::file::" + rel,
				Label:       entry.title,
				Kind:        vscode.TestItemKindTest,
				Framework:   "vsix",
				Runner:      "mocha",
				RunnerLabel: "Mocha",
				URI:         filepath.ToSlash(filepath.Join("vsix", rel)),
				Runnable:    false,
				Profiles:    []string{},
			})
		}
	}
	return items, nil
}

// vsixTestTitlePattern statically matches Mocha test declarations whose title
// is a plain string literal. Template literals, computed titles, and anything
// else the scan cannot resolve are omitted from discovery (fail-closed,
// CR-120 decision); the run stream still surfaces such cases if the Mocha
// JSONL carries them under a resolvable title.
var vsixTestTitlePattern = regexp.MustCompile(`(?m)^\s*test(?:\.only|\.skip)?\(\s*(?:'((?:\\.|[^'\\])*)'|"((?:\\.|[^"\\])*)")`)

// vsixTestEntry is one statically-resolved Mocha case: the verbatim title
// (label + JSONL match key) and its schema-safe id segment.
type vsixTestEntry struct {
	title string
	slug  string
}

func vsixTestID(rel, slug string) string {
	return "vsix::test::" + rel + "::" + slug
}

// vsixFileTestEntries returns the ordered, statically-resolvable Mocha test()
// cases of one vsix test file. A title whose stable id segment collides with
// another title's in the same file is ambiguous as a stable id and is dropped
// entirely (fail-closed).
//
// DHF-REQ: keel/requirement-94
func vsixFileTestEntries(path string) []vsixTestEntry {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	slugCounts := map[string]int{}
	var ordered []vsixTestEntry
	for _, match := range vsixTestTitlePattern.FindAllSubmatch(data, -1) {
		title := string(match[1])
		if title == "" {
			title = string(match[2])
		}
		if title == "" {
			continue
		}
		entry := vsixTestEntry{title: title, slug: StableIDSegment(title)}
		if slugCounts[entry.slug] == 0 {
			ordered = append(ordered, entry)
		}
		slugCounts[entry.slug]++
	}
	entries := ordered[:0]
	for _, entry := range ordered {
		if slugCounts[entry.slug] == 1 {
			entries = append(entries, entry)
		}
	}
	return entries
}

func goDiscoveryTrackedDir(root, dir string) bool {
	if !toolchainPackageDir(dir) {
		return false
	}
	for _, segment := range strings.Split(dir, "/") {
		if segment == "vendor" {
			return false
		}
	}
	for current := dir; current != "."; current = path.Dir(current) {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(current), "go.mod")); err == nil {
			return false
		}
	}
	return true
}

func goTestFileMatchesBuild(root, rel string) (bool, error) {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return false, fmt.Errorf("invalid module-relative Go file %q", rel)
	}
	dir := filepath.Join(root, filepath.Dir(clean))
	return build.Default.MatchFile(dir, filepath.Base(clean))
}

func goPackageBuildDiagnostic(root, rel string) error {
	dir := root
	if rel != "." {
		dir = filepath.Join(root, filepath.FromSlash(rel))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var packageName string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		match, err := build.Default.MatchFile(dir, name)
		if err != nil {
			return err
		}
		if !match {
			continue
		}
		src, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, 0)
		if err != nil {
			return err
		}
		if src.Name == nil {
			continue
		}
		if packageName == "" {
			packageName = src.Name.Name
			continue
		}
		if src.Name.Name != packageName {
			return fmt.Errorf("found packages %s and %s in %s", packageName, src.Name.Name, dir)
		}
	}
	return nil
}

func parseGoTestFile(path, rel string) discoveredGoFile {
	fset := token.NewFileSet()
	src, err := parser.ParseFile(fset, path, nil, 0)
	file := discoveredGoFile{
		rel:        rel,
		packageRel: goPackageRelFromFile(rel),
	}
	if src != nil && src.Name != nil {
		file.packageName = src.Name.Name
	}
	if err != nil {
		file.parseErr = fmt.Errorf("%s: %w", rel, err)
		return file
	}
	testingName, testingDot := testingImportBinding(src)
	aliases := fileTypeAliases(src)
	for _, decl := range src.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name == nil || !isGoTestName(fn.Name.Name) {
			continue
		}
		if !isGoTestFunc(fn, testingName, testingDot, aliases) {
			continue
		}
		file.tests = append(file.tests, discoveredGoTest{
			name:  fn.Name.Name,
			rng:   goRange(fset, fn.Pos(), fn.End()),
			order: len(file.tests) + 1,
		})
	}
	return file
}

func isGoTestName(name string) bool {
	if !strings.HasPrefix(name, "Test") {
		return false
	}
	if len(name) == len("Test") {
		return true
	}
	r, _ := utf8.DecodeRuneInString(name[len("Test"):])
	return !unicode.IsLower(r)
}

func goPackageRelFromFile(rel string) string {
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		return "."
	}
	return dir
}

// testingImportBinding reports how the standard "testing" package is bound in
// src: its local selector name (default "testing", or the import alias) and
// whether it is dot-imported. When testing is absent or blank-imported, name is
// "" and dot is false, so no function can qualify as a runnable go test — this
// keeps discovery from advertising `func TestX(t *fake.T)` or a local
// `type T struct{}` receiver that `go test` would reject.
func testingImportBinding(src *ast.File) (name string, dot bool) {
	const testingImportPath = `"testing"`
	for _, imp := range src.Imports {
		if imp.Path == nil || imp.Path.Value != testingImportPath {
			continue
		}
		switch {
		case imp.Name == nil:
			return "testing", false
		case imp.Name.Name == ".":
			return "", true
		case imp.Name.Name == "_":
			return "", false
		default:
			return imp.Name.Name, false
		}
	}
	return "", false
}

// fileTypeAliases collects same-file type aliases (`type X = Y`) so a test
// parameter written against a package-local alias of testing.T (e.g.
// `type T = testing.T; func TestX(t *T)`, which go test accepts) still resolves.
// Non-alias definitions (`type T struct{}`) are deliberately excluded.
func fileTypeAliases(src *ast.File) map[string]ast.Expr {
	var aliases map[string]ast.Expr
	for _, decl := range src.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || !ts.Assign.IsValid() || ts.Name == nil {
				continue
			}
			if aliases == nil {
				aliases = map[string]ast.Expr{}
			}
			aliases[ts.Name.Name] = ts.Type
		}
	}
	return aliases
}

func isGoTestFunc(fn *ast.FuncDecl, testingName string, testingDot bool, aliases map[string]ast.Expr) bool {
	if fn.Type == nil || fn.Type.TypeParams != nil && len(fn.Type.TypeParams.List) > 0 || fn.Type.Results != nil && len(fn.Type.Results.List) > 0 || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) > 1 {
		return false
	}
	star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	return typeDenotesTestingT(star.X, testingName, testingDot, aliases, 0)
}

// typeDenotesTestingT reports whether a type expression names testing.T: the
// bound testing selector (`testing.T` / `alias.T`), a dot-imported bare `T`, or
// a same-file alias chain that resolves to one of those. Anything else — a
// foreign `fake.T` selector or a local `type T struct{}` — is rejected, so
// discovery only advertises functions go test would actually run.
func typeDenotesTestingT(expr ast.Expr, testingName string, testingDot bool, aliases map[string]ast.Expr, depth int) bool {
	if depth > 8 {
		return false
	}
	switch x := expr.(type) {
	case *ast.SelectorExpr:
		id, ok := x.X.(*ast.Ident)
		return ok && testingName != "" && id.Name == testingName && x.Sel != nil && x.Sel.Name == "T"
	case *ast.Ident:
		if testingDot && x.Name == "T" {
			return true
		}
		if target, ok := aliases[x.Name]; ok {
			return typeDenotesTestingT(target, testingName, testingDot, aliases, depth+1)
		}
		return false
	default:
		return false
	}
}

func goRange(fset *token.FileSet, start, end token.Pos) vscode.Range {
	startPos := fset.Position(start)
	endPos := fset.Position(end)
	return vscode.Range{
		StartLine:   max(startPos.Line-1, 0),
		StartColumn: max(startPos.Column-1, 0),
		EndLine:     max(endPos.Line-1, 0),
		EndColumn:   max(endPos.Column-1, 0),
	}
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// DHF-REQ: keel/requirement-48
func runVSCodeLane(ctx context.Context, logger *slog.Logger, root, laneID, runID string, maxOutputBytes int, writer vscode.RunEventSink) (int, error) {
	if strings.HasPrefix(laneID, testbridge.MaintenanceGroupID+"::") {
		return 2, cli.NewUsageError("bridge maintenance id %q must be run through test-bridge", laneID)
	}
	// DHF-REQ: keel/requirement-43
	if selection, ok := vscode.ParseGoItemID(laneID); ok {
		if logger == nil {
			logger = vscodeDiscardLogger()
		}
		if err := runVSCodeGoSelection(ctx, logger, root, laneID, selection, maxOutputBytes, writer); err != nil {
			return gateExitCode(err), err
		}
		return 0, nil
	}
	// DHF-REQ: keel/requirement-91
	if selection, ok := vscode.ParseVSIXItemID(laneID); ok {
		if logger == nil {
			logger = vscodeDiscardLogger()
		}
		if err := runVSCodeVSIXSelection(ctx, logger, root, laneID, selection, maxOutputBytes, writer); err != nil {
			return gateExitCode(err), err
		}
		return 0, nil
	}
	if strings.HasPrefix(laneID, "keel::lane::") && !knownVSCodeLaneID(laneID) {
		if logger == nil {
			logger = vscodeDiscardLogger()
		}
		if err := runVSCodeFileLane(ctx, logger, root, laneID, runID, maxOutputBytes, writer); err != nil {
			return gateExitCode(err), err
		}
		return 0, nil
	}
	switch laneID {
	case vscodeLaneLint:
		if logger == nil {
			logger = vscodeDiscardLogger()
		}
		cfg, err := loadKeelDevConfig(root)
		if err != nil {
			return 1, err
		}
		files, err := trackedLintFiles(ctx, logger, root, cfg.Gate.Excludes)
		if err != nil {
			return 1, err
		}
		if err := runLint(root, files); err != nil {
			return 1, err
		}
	// DHF-REQ: keel/requirement-85 (keel/ac-876, keel/ac-877, keel/ac-879)
	case vscodeLaneTestFast:
		if logger == nil {
			logger = vscodeDiscardLogger()
		}
		packages, err := trackedGoPackages(ctx, logger, root)
		if err != nil {
			return 1, err
		}
		if err := runStep(ctx, logger, root, step{name: "vscode:test-fast", program: "go", args: append([]string{"test"}, packages...), maxOutputBytes: maxOutputBytes}); err != nil {
			return gateExitCode(err), err
		}
	case vscodeLaneTestCoverage:
		if logger == nil {
			logger = vscodeDiscardLogger()
		}
		if err := runVSCodeTestCoverage(ctx, logger, root, runID, maxOutputBytes, writer); err != nil {
			return 1, err
		}
	case vscodeLaneVSIXGate:
		if logger == nil {
			logger = vscodeDiscardLogger()
		}
		if err := runVSIXGate(ctx, logger, root); err != nil {
			return gateExitCode(err), err
		}
	case vscodeLaneCI:
		if logger == nil {
			logger = vscodeDiscardLogger()
		}
		if err := runCI(ctx, logger, root); err != nil {
			return gateExitCode(err), err
		}
	default:
		return 2, cli.NewUsageError("unknown vscode lane id %q", laneID)
	}
	return 0, nil
}

// DHF-REQ: keel/requirement-51
func runVSCodeFileLane(ctx context.Context, logger *slog.Logger, root, laneID, runID string, maxOutputBytes int, writer vscode.RunEventSink) error {
	lanes, err := loadLanesStateWith(root, goPackageIndexFor(ctx, logger, root))
	if err != nil {
		return err
	}
	shortID := strings.TrimPrefix(laneID, "keel::lane::")
	eff, ok := lanes.effective[shortID]
	if !ok {
		for _, item := range lanes.diagnostics {
			if strings.Contains(item.ID, StableIDSegment(shortID)) {
				return fmt.Errorf("vscode lane %s invalid: %s", laneID, item.Description)
			}
		}
		return cli.NewUsageError("unknown vscode lane id %q", laneID)
	}
	for _, systemLane := range eff.systemLanes {
		exit, err := runVSCodeLane(ctx, logger, root, systemLane, runID, maxOutputBytes, writer)
		if err != nil {
			return vscodeRunError{exitCode: exit, msg: err.Error()}
		}
	}
	if len(eff.goPackages) > 0 {
		args := []string{"test", "-json"}
		for _, pkg := range eff.goPackages {
			args = append(args, vscode.GoPackageArg(pkg))
		}
		lines := newLineFuncWriter(func(line []byte) {
			emitLaneGoPackageLine(line, modulePath, writer)
		})
		stderr, err := streamWithMaxOutput(ctx, logger, root, maxOutputBytes, lines, "go", args...)
		lines.Flush()
		if err != nil {
			return fmt.Errorf("go test %s: %w: %s", strings.Join(args[1:], " "), err, strings.TrimSpace(stderr))
		}
	}
	if len(eff.vsixFiles) > 0 {
		if err := runVSIXFileSelection(ctx, logger, root, eff.vsixFiles, maxOutputBytes, writer); err != nil {
			return err
		}
	}
	return nil
}

// vsixMochaResultsRel is where the vsix test:headless:json script's Mocha
// JSONL reporter writes per-test results, relative to the vsix directory
// (KEEL_VSCODE_MOCHA_JSONL default pinned in vsix/package.json).
const vsixMochaResultsRel = ".vscode-test/results.jsonl"

// runVSIXFileSelection runs the vsix Mocha suite through the JSONL-reporter
// script and replays the per-test results as run events (requirement-94).
// The Mocha JSONL is the single source of per-test run truth; it is parsed
// even when the suite exits red so the failing case's id is stamped.
//
// DHF-REQ: keel/requirement-54, keel/requirement-94
func runVSIXFileSelection(ctx context.Context, logger *slog.Logger, root string, files []string, maxOutputBytes int, writer vscode.RunEventSink) error {
	if _, err := exec.LookPath("pnpm"); err != nil {
		return fmt.Errorf("vscode run vsix files: required tool %q not found on PATH", "pnpm")
	}
	resultsPath := filepath.Join(root, "vsix", filepath.FromSlash(vsixMochaResultsRel))
	if err := os.Remove(resultsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("vscode run vsix files: clear stale mocha results: %w", err)
	}
	args := []string{"--dir", filepath.Join(root, "vsix"), "run", "test:headless:json", "--"}
	args = append(args, files...)
	// The index comes from a static source scan, so it is built before the
	// child starts and stays valid for the whole run.
	var tail *vsixMochaResultsTail
	if writer != nil {
		tail = startVSIXMochaResultsTail(resultsPath, vsixMochaTailInterval, buildVSIXTestIndex(root), writer)
	}
	runErr := runStep(ctx, logger, root, step{name: "vscode:vsix-files", program: "pnpm", args: args, maxOutputBytes: maxOutputBytes})
	if tail != nil {
		tail.stopAndDrain(logger)
	}
	return runErr
}

// vsixMochaTailInterval is how often the results tail looks for newly appended
// rows while the suite child runs. It bounds only how long a row waits, never
// whether it is delivered: the drain after the child exits reads whatever the
// last tick missed.
const vsixMochaTailInterval = 25 * time.Millisecond

// vsixMochaResultsTail follows the Mocha reporter's JSONL results file while
// the suite child is still running, so each per-test row reaches the run-event
// writer at the time the reporter appends it instead of as a post-exit burst
// (keel/ac-511). The reporter holds one open stream and appends complete rows
// from its per-test handlers, so the tail reads forward from a monotonic file
// offset: no row is read twice, and a row that is only half-written when a
// read lands is carried in the line writer's remainder until its newline
// arrives.
//
// One goroutine reads while the child runs and it has exited before the drain
// reads, so exactly one goroutine ever enters the writer — the protocol stream
// stays single-writer and ordered as the producer wrote the rows.
//
// DHF-REQ: keel/requirement-131
type vsixMochaResultsTail struct {
	path    string
	lines   *lineFuncWriter
	file    *os.File
	readErr error
	stopCh  chan struct{}
	doneCh  chan struct{}
}

// startVSIXMochaResultsTail begins following path in the background. The file
// need not exist yet; the reporter creates it when the suite starts.
func startVSIXMochaResultsTail(path string, interval time.Duration, index vsixTestIndex, writer vscode.RunEventSink) *vsixMochaResultsTail {
	tail := &vsixMochaResultsTail{
		path:   path,
		lines:  newLineFuncWriter(func(line []byte) { emitMochaJSONLLine(line, index, writer) }),
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	go tail.follow(interval)
	return tail
}

func (t *vsixMochaResultsTail) follow(interval time.Duration) {
	defer close(t.doneCh)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-t.stopCh:
			return
		case <-ticker.C:
			t.read()
		}
	}
}

// read hands the line writer every byte appended since the previous read. A
// missing file is the ordinary pre-suite state and is not an error; any other
// failure is kept for the drain to report, so a broken tail is visible in the
// log rather than silently emitting nothing.
func (t *vsixMochaResultsTail) read() {
	if t.file == nil {
		file, err := os.Open(t.path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) && t.readErr == nil {
				t.readErr = err
			}
			return
		}
		t.file = file
	}
	if _, err := io.Copy(t.lines, t.file); err != nil && t.readErr == nil {
		t.readErr = err
	}
}

// stopAndDrain halts the follow goroutine, waits for it to exit, and then
// reads the rows the reporter appended between the last tick and the child's
// exit. Without this drain the tail's termination condition would silently
// drop the run's final terminals.
func (t *vsixMochaResultsTail) stopAndDrain(logger *slog.Logger) {
	close(t.stopCh)
	<-t.doneCh
	t.read()
	t.lines.Flush()
	if t.file != nil {
		if err := t.file.Close(); err != nil && t.readErr == nil {
			t.readErr = err
		}
	}
	if t.readErr != nil && logger != nil {
		logger.Warn("tail mocha results", "path", t.path, "error", t.readErr.Error())
	}
}

// mochaJSONLEvent is one line of the vsix Mocha JSONL reporter stream
// (vsix/test-jsonl-reporter.cjs).
type mochaJSONLEvent struct {
	Event      string `json:"event"`
	Title      string `json:"title"`
	File       string `json:"file"`
	DurationMS int64  `json:"duration_ms"`
	Message    string `json:"message"`
}

// vsixTestIndex resolves a Mocha JSONL event to its discovered vsix::test id.
type vsixTestIndex struct {
	byFileTitle map[string]map[string]string
	byTitle     map[string][]string
}

// buildVSIXTestIndex derives the id index from the same static scan that
// discovery serves, keyed by the verbatim Mocha title, so run events resolve
// to exactly the discovered ids.
func buildVSIXTestIndex(root string) vsixTestIndex {
	index := vsixTestIndex{byFileTitle: map[string]map[string]string{}, byTitle: map[string][]string{}}
	items, err := discoverVSIXTestItems(root)
	if err != nil {
		return index
	}
	for _, item := range items {
		if !strings.HasPrefix(item.ID, "vsix::test::") {
			continue
		}
		rel, ok := strings.CutPrefix(item.ParentID, "vsix::file::")
		if !ok {
			continue
		}
		if index.byFileTitle[rel] == nil {
			index.byFileTitle[rel] = map[string]string{}
		}
		index.byFileTitle[rel][item.Label] = item.ID
		index.byTitle[item.Label] = append(index.byTitle[item.Label], item.ID)
	}
	return index
}

// resolve maps a reporter event to a discovered vsix::test id. The compiled
// out/**.js file path is mapped back to its src/**.ts source; when that
// fails, a globally-unique title still resolves. Anything else is dropped
// (fail-closed) — the raw line remains visible in the child output log.
func (index vsixTestIndex) resolve(event mochaJSONLEvent) string {
	if event.Title == "" {
		return ""
	}
	if rel := vsixSourceRelFromCompiled(event.File); rel != "" {
		if id, ok := index.byFileTitle[rel][event.Title]; ok {
			return id
		}
	}
	if ids := index.byTitle[event.Title]; len(ids) == 1 {
		return ids[0]
	}
	return ""
}

// vsixSourceRelFromCompiled maps a compiled Mocha file path
// (…/vsix/out/test/**.test.js) to its vsix-relative TypeScript source
// (src/test/**.test.ts). Returns "" when the shape is not recognized.
func vsixSourceRelFromCompiled(file string) string {
	if file == "" {
		return ""
	}
	slash := filepath.ToSlash(file)
	_, rest, ok := strings.Cut(slash, "/out/")
	if !ok {
		rest, ok = strings.CutPrefix(slash, "out/")
		if !ok {
			return ""
		}
	}
	if !strings.HasSuffix(rest, ".js") {
		return ""
	}
	return "src/" + strings.TrimSuffix(rest, ".js") + ".ts"
}

// emitMochaJSONLEvents replays the per-test Mocha JSONL stream as run events
// keyed to vsix::test ids — symmetric to emitLaneGoPackageEvents for Go.
// The reporter's own run_started/run_finished envelope lines are skipped;
// the bridge writes its own run envelope.
//
// DHF-REQ: keel/requirement-94
func emitMochaJSONLEvents(raw []byte, index vsixTestIndex, writer vscode.RunEventSink) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		emitMochaJSONLLine(scanner.Bytes(), index, writer)
	}
}

// emitMochaJSONLLine turns one reporter row into at most one run event. It is
// the whole of the per-row discipline, so the streaming tail and the batch
// replay above cannot drift apart: a malformed row, an envelope row, or a row
// whose title resolves to no discovered id is skipped, exactly as it was when
// the finished file was the only input.
//
// DHF-REQ: keel/requirement-94, keel/requirement-131
func emitMochaJSONLLine(line []byte, index vsixTestIndex, writer vscode.RunEventSink) {
	var event mochaJSONLEvent
	if err := json.Unmarshal(line, &event); err != nil {
		return
	}
	switch event.Event {
	case "test_started", "passed", "failed", "skipped":
	default:
		return
	}
	id := index.resolve(event)
	if id == "" {
		return
	}
	writer(vscode.RunEvent{
		Event:      vscode.RunEventKind(event.Event),
		TestID:     id,
		DurationMS: event.DurationMS,
		Message:    event.Message,
	})
}

// DHF-REQ: keel/requirement-91
func runVSCodeVSIXSelection(ctx context.Context, logger *slog.Logger, root, selectedID string, selection vscode.VSIXSelection, maxOutputBytes int, writer vscode.RunEventSink) error {
	files, err := vsixSelectionFiles(root, selection)
	if err != nil {
		return err
	}
	if writer != nil {
		writer(vscode.RunEvent{Event: vscode.RunEventKindTestStarted, TestID: selectedID})
	}
	if err := runVSIXFileSelection(ctx, logger, root, files, maxOutputBytes, writer); err != nil {
		if writer != nil {
			writer(vscode.RunEvent{Event: vscode.RunEventKindFailed, TestID: selectedID, Message: err.Error()})
		}
		return err
	}
	return nil
}

func vsixSelectionFiles(root string, selection vscode.VSIXSelection) ([]string, error) {
	switch selection.Kind {
	case "root":
		items, err := discoverVSIXTestItems(root)
		if err != nil {
			return nil, err
		}
		var files []string
		for _, item := range items {
			if item.ParentID == "vsix::root" && strings.HasPrefix(item.ID, "vsix::file::") {
				files = append(files, strings.TrimPrefix(item.ID, "vsix::file::"))
			}
		}
		return files, nil
	case "file":
		return []string{selection.File}, nil
	default:
		return nil, fmt.Errorf("vscode run vsix selection: unknown selection kind %q", selection.Kind)
	}
}

// emitLaneGoPackageLine replays one line of a lane's `go test -json` stream as
// a run event. A package-level result and a per-test result each settle under
// their own id: the former keys go::pkg::<rel>, the latter keys
// go::test::<pkg>::<name> through vscode.GoRunEventTestID — the same id shape
// the direct selection path emits, so the two paths cannot drift.
//
// Only terminal actions are replayed. The stream's per-test "run" records are
// deliberately not turned into test_started events: the lane path emits no
// test_started for its package rows either, and the consumer already enqueues
// the run's execution scope (keel/ac-430), so a started leg here would add a
// second, redundant source for the same rows.
//
// It takes one line at a time rather than a finished buffer, so the caller can
// hand it each line as `go test -json` reports it and the event reaches the
// writer while the child is still running (keel/ac-507). A line that does not
// parse is skipped, which is also what a line truncated by the output ceiling
// does.
//
// DHF-REQ: keel/requirement-71, keel/requirement-131
func emitLaneGoPackageLine(line []byte, modulePath string, writer vscode.RunEventSink) {
	var event vscode.GoTestJSONEvent
	if err := json.Unmarshal(line, &event); err != nil || event.Package == "" {
		return
	}
	switch event.Action {
	case "pass", "fail", "skip":
		pkg := vscode.GoEventPackageRel(event.Package, modulePath)
		if pkg == "" {
			return
		}
		testID := "go::pkg::" + filepath.ToSlash(pkg)
		if event.Test != "" {
			testID = vscode.GoRunEventTestID(vscode.GoSelection{}, event, testID, modulePath)
		}
		writer(vscode.RunEvent{
			Event:      vscode.StatusEventName(event.Action),
			TestID:     testID,
			DurationMS: vscode.GoElapsedMS(event.Elapsed, time.Now()),
		})
	}
}

func clearVSCodeDevtoolsState(root string) error {
	devtoolsDir := filepath.Join(root, ".devtools")
	entries, err := os.ReadDir(devtoolsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.Name() == "vscode-runs" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(devtoolsDir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// DHF-REQ: keel/requirement-50
// DHF-REQ: keel/requirement-85 (keel/ac-880)
func runVSCodeGoSelection(ctx context.Context, logger *slog.Logger, root, selectedID string, selection vscode.GoSelection, maxOutputBytes int, writer vscode.RunEventSink) error {
	if selection.Kind == "file" {
		names, err := goTestNamesInFile(root, selection.File)
		if err != nil {
			return err
		}
		selection.TestNames = names
	}
	args := []string{"test"}
	if selection.Kind == "root" {
		packages, err := goPackageIndexFor(ctx, logger, root).load(root)
		if err != nil {
			return err
		}
		if len(packages) == 0 {
			return fmt.Errorf("vscode run go root: no tracked test packages")
		}
		for _, pkg := range packages {
			args = append(args, vscode.GoPackageArg(pkg.rel))
		}
	} else {
		args = append(args, vscode.GoPackageArg(selection.Pkg))
	}
	args = append(args, "-json")
	if selection.TestName != "" {
		args = append(args, "-run="+vscode.GoTestNamePattern([]string{selection.TestName}))
	} else if len(selection.TestNames) > 0 {
		args = append(args, "-run="+vscode.GoTestNamePattern(selection.TestNames))
	}
	emitter := newGoTestJSONEmitter(selection, selectedID, modulePath, writer)
	lines := newLineFuncWriter(emitter.line)
	stderr, err := streamWithMaxOutput(ctx, logger, root, maxOutputBytes, lines, "go", args...)
	lines.Flush()
	if err != nil {
		return fmt.Errorf("go test %s: %w: %s", strings.Join(args[1:], " "), err, strings.TrimSpace(stderr))
	}
	return nil
}

func goTestNamesInFile(root, rel string) ([]string, error) {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if rel == "" || filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("vscode run go file: invalid file selection %q", rel)
	}
	slashRel := filepath.ToSlash(clean)
	if !strings.HasSuffix(slashRel, "_test.go") {
		return nil, fmt.Errorf("vscode run go file %s: not a *_test.go file", slashRel)
	}
	if goFileRelHasIgnoredDir(slashRel) {
		return nil, fmt.Errorf("vscode run go file %s: file is outside the active Go package set", slashRel)
	}
	if goFileRelInNestedModule(root, slashRel) {
		return nil, fmt.Errorf("vscode run go file %s: file is in a nested Go module", slashRel)
	}
	match, err := goTestFileMatchesBuild(root, slashRel)
	if err != nil {
		return nil, fmt.Errorf("vscode run go file %s build constraints: %w", slashRel, err)
	}
	if !match {
		return nil, fmt.Errorf("vscode run go file %s: file is excluded by build constraints or GOOS/GOARCH", slashRel)
	}
	file := parseGoTestFile(filepath.Join(root, clean), slashRel)
	if file.parseErr != nil {
		return nil, fmt.Errorf("vscode run go file parse %s: %w", slashRel, file.parseErr)
	}
	names := make([]string, 0, len(file.tests))
	for _, test := range file.tests {
		names = append(names, test.name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("vscode run go file %s: no top-level Test functions found", slashRel)
	}
	return names, nil
}

func goFileRelHasIgnoredDir(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, part := range parts[:len(parts)-1] {
		if part == "vendor" || part == "testdata" || part == "node_modules" || strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
			return true
		}
	}
	return false
}

func goFileRelInNestedModule(root, rel string) bool {
	dir := filepath.Dir(filepath.Clean(filepath.FromSlash(rel)))
	for dir != "." && dir != string(filepath.Separator) {
		if _, err := os.Stat(filepath.Join(root, dir, "go.mod")); err == nil {
			return true
		}
		next := filepath.Dir(dir)
		if next == dir {
			break
		}
		dir = next
	}
	return false
}

// goTestJSONEmitter replays a direct Go selection's `go test -json` stream as
// run events, one line at a time, so an event reaches the writer while the
// child is still running (keel/ac-510). It is stateful across the stream: a
// package's build output accumulates until its build-fail settles the id, and a
// settled id must not settle twice.
//
// One emitter serves one child stream and is driven from the single-writer
// lineFuncWriter, so its maps need no lock and the events it produces keep the
// producer's line order (keel/ac-508).
//
// DHF-REQ: keel/requirement-116, keel/requirement-131
type goTestJSONEmitter struct {
	selection       vscode.GoSelection
	selectedID      string
	modulePath      string
	writer          vscode.RunEventSink
	buildOutputByID map[string]*strings.Builder
	erroredIDs      map[string]struct{}
}

func newGoTestJSONEmitter(selection vscode.GoSelection, selectedID, modulePath string, writer vscode.RunEventSink) *goTestJSONEmitter {
	return &goTestJSONEmitter{
		selection:       selection,
		selectedID:      selectedID,
		modulePath:      modulePath,
		writer:          writer,
		buildOutputByID: map[string]*strings.Builder{},
		erroredIDs:      map[string]struct{}{},
	}
}

// line replays one `go test -json` line. A line that does not parse is skipped,
// which is also what a line truncated by the output ceiling does.
func (e *goTestJSONEmitter) line(line []byte) {
	var event vscode.GoTestJSONEvent
	if err := json.Unmarshal(line, &event); err != nil {
		return
	}
	if event.Action == "build-output" || event.Action == "build-fail" {
		event.Package = vscode.GoBuildEventPackage(event)
	}
	testID := vscode.GoRunEventTestID(e.selection, event, e.selectedID, e.modulePath)
	switch event.Action {
	case "run":
		if event.Test != "" && vscode.GoOutputBelongsToSelection(e.selection, event) {
			e.writer(vscode.RunEvent{Event: vscode.RunEventKindTestStarted, TestID: testID})
		}
	case "pass", "fail", "skip":
		if _, errored := e.erroredIDs[testID]; errored {
			// The package already settled as errored from its build
			// failure. go test reports the package `fail` right after
			// build-fail, and emitting it too would both contradict
			// ac-425 and give one id two terminal events
			// (requirement-71 AC 6).
			return
		}
		if vscode.GoResultBelongsToSelection(e.selection, event) {
			e.writer(vscode.RunEvent{
				Event:      vscode.StatusEventName(event.Action),
				TestID:     testID,
				DurationMS: vscode.GoElapsedMS(event.Elapsed, time.Now()),
			})
		}
	case "output":
		if vscode.GoOutputBelongsToSelection(e.selection, event) {
			e.writer(vscode.RunEvent{Event: vscode.RunEventKindOutput, TestID: testID, Message: event.Output})
		}
	case "build-output":
		if vscode.GoResultBelongsToSelection(e.selection, event) {
			if e.buildOutputByID[testID] == nil {
				e.buildOutputByID[testID] = &strings.Builder{}
			}
			e.buildOutputByID[testID].WriteString(event.Output)
		}
	case "build-fail":
		if vscode.GoResultBelongsToSelection(e.selection, event) {
			message := ""
			if b := e.buildOutputByID[testID]; b != nil {
				message = b.String()
			}
			e.erroredIDs[testID] = struct{}{}
			e.writer(vscode.RunEvent{Event: vscode.RunEventKindErrored, TestID: testID, Message: message})
		}
	}
}

func vscodeDiscardLogger() *slog.Logger {
	return logging.Discard()
}

func parseVSCodeIDs(args []string, allowEmpty bool) ([]string, error) {
	ids := make([]string, 0)
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--format":
			if i+1 >= len(args) || args[i+1] != "json" {
				return nil, cli.NewUsageError("--format supports only json")
			}
			i++
		case "--id":
			if i+1 >= len(args) {
				return nil, cli.NewUsageError("--id requires a test id")
			}
			i++
			ids = append(ids, args[i])
		default:
			return nil, cli.NewUsageError("unknown vscode tests argument %q", args[i])
		}
	}
	if !allowEmpty && len(ids) == 0 {
		return nil, cli.NewUsageError("--id is required")
	}
	return ids, nil
}

func rejectUnsupportedFormat(args []string) error {
	_, err := parseVSCodeIDs(args, true)
	return err
}

type keelWorkspaceProfile struct {
	root string
}

// DHF-REQ: keel/requirement-37, keel/requirement-48
func newKeelWorkspaceProfile(root string) keelWorkspaceProfile {
	return keelWorkspaceProfile{root: root}
}

func (p keelWorkspaceProfile) RepoRoot() string   { return p.root }
func (p keelWorkspaceProfile) ModulePath() string { return modulePath }
func (p keelWorkspaceProfile) LogDir() string     { return filepath.Join(p.root, ".logs") }

// DHF-REQ: keel/requirement-81
func (p keelWorkspaceProfile) MaxOutputBytes() int { return procexec.DefaultCaptureBytes }
func (p keelWorkspaceProfile) RemediationHint() string {
	return "Run `go run ./cmd/keel-dev ci` from the keel module root and fix the blocked prerequisite."
}
func (p keelWorkspaceProfile) ConsumerID() string { return "keel-dev" }
func (p keelWorkspaceProfile) Node() string       { return workspaceNode(p.root) }

// DHF-REQ: keel/requirement-90
// DHF-REQ: keel/requirement-159
func (p keelWorkspaceProfile) PrepareLane(ctx context.Context, laneID string) vscode.LaneReadiness {
	if _, err := exec.LookPath("go"); err != nil {
		return vscode.LaneReadiness{Blocked: []vscode.BlockedPrereq{{Resource: "go-toolchain", Detail: err.Error()}}}
	}
	if laneID == vscodeLaneVSIXGate {
		for _, resource := range vsixCIToolResources {
			if _, err := exec.LookPath(resource); err != nil {
				return vscode.LaneReadiness{Blocked: []vscode.BlockedPrereq{{Resource: resource, Detail: err.Error()}}}
			}
		}
		if blocked := blockedVSIXRuntimeSharedLibraries(ctx, vscodeLoggerFromContext(ctx)); len(blocked) > 0 {
			return vscode.LaneReadiness{Blocked: blocked}
		}
	}
	if _, err := os.Stat(filepath.Join(p.root, "go.mod")); err != nil {
		return vscode.LaneReadiness{Blocked: []vscode.BlockedPrereq{{Resource: "keel-module-root", Detail: err.Error()}}}
	}
	return vscode.LaneReadiness{}
}

func vscodeLoggerFromContext(ctx context.Context) *slog.Logger {
	if state := stateFrom(ctx); state.logger != nil {
		return state.logger
	}
	if rt, ok := testbridge.RuntimeFrom(ctx); ok && rt.Logger != nil {
		return rt.Logger
	}
	return vscodeDiscardLogger()
}

func knownVSCodeLaneID(laneID string) bool {
	for _, known := range vscodeLaneIDs {
		if laneID == known {
			return true
		}
	}
	return false
}

type vscodeRunError struct {
	exitCode int
	msg      string
}

func (e vscodeRunError) Error() string { return e.msg }

func newVSCodeRunID() string {
	return time.Now().UTC().Format("20060102T150405.000000000Z")
}

func statusWord(ok bool) string {
	if ok {
		return "ready"
	}
	return "blocked"
}

func workspaceNode(root string) string {
	if root == "" {
		return "unknown"
	}
	return filepath.Base(root)
}

func buildCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return "unknown"
}

func buildTime() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.time" {
			return setting.Value
		}
	}
	return "unknown"
}
