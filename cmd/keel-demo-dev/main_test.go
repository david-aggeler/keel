package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/testbridge"
	"github.com/david-aggeler/keel/vscode"
)

// DHF-TEST: keel/requirement-11, keel/requirement-62, keel/requirement-100
func TestRunDirectVersionHelpConfigAndUsageBranches(t *testing.T) {
	wantVersion := rootVersionSemver(t)
	versionOut, code := captureDemoDevOutput(t, func() int { return run([]string{"--version"}) })
	if got := strings.TrimSpace(versionOut); code != 0 || !strings.HasPrefix(got, wantVersion) {
		t.Fatalf("run --version = code %d out %q, want version prefix %q", code, versionOut, wantVersion)
	}
	helpOut, code := captureDemoDevOutput(t, func() int { return run([]string{"--help-all"}) })
	if code != 0 || !strings.Contains(helpOut, "\nkeel-demo-dev test-bridge run\n") {
		t.Fatalf("run --help-all = code %d out %q, want command tree", code, helpOut)
	}
	if identity := "keel-demo-dev v" + wantVersion; !strings.HasPrefix(helpOut, strings.Repeat("=", logging.BannerWidth)+"\n"+identity) || strings.Count(helpOut, "\n"+identity) != 1 {
		t.Fatalf("run --help-all does not carry %q once inside the Header help edition:\n%s", identity, helpOut)
	}
	helpJSONOut, code := captureDemoDevOutput(t, func() int {
		return run([]string{"--help-json", "test-bridge", "run", "--mode", "ai"})
	})
	helpJSONCount := assertHelpJSONInventory(t, helpJSONOut)
	if code != 0 || helpJSONCount == 0 {
		t.Fatalf("run --help-json test-bridge run --mode ai = code %d out %q, want JSON inventory", code, helpJSONOut)
	}
	topicOut, code := captureDemoDevOutput(t, func() int { return run([]string{"help", "test-bridge"}) })
	if code != 0 || !strings.Contains(topicOut, "test-bridge commands:") {
		t.Fatalf("run help test-bridge = code %d out %q, want topic help", code, topicOut)
	}
	badOut, code := captureDemoDevOutput(t, func() int { return run([]string{"--bad"}) })
	if code != 2 || !strings.Contains(badOut, `unknown flag "--bad"`) {
		t.Fatalf("run --bad = code %d out %q, want usage error", code, badOut)
	}

	root := t.TempDir()
	t.Chdir(root)
	configOut, code := captureDemoDevOutput(t, func() int { return run([]string{"test-bridge", "config-init"}) })
	if code != 0 {
		t.Fatalf("run config init = code %d out %q, want success", code, configOut)
	}
	data, err := os.ReadFile(filepath.Join(root, ".vscode", "test-bridge.json"))
	if err != nil {
		t.Fatalf("read direct initialized config: %v", err)
	}
	if !strings.Contains(string(data), "Keel Demo Dev") {
		t.Fatalf("direct initialized config = %s", data)
	}
}

// DHF-TEST: keel/requirement-155 (keel/ac-639)
func TestKeelDemoDevHelpWordMatchesHelpFlagForEveryCommandNode(t *testing.T) {
	assertDemoDevHelpParity(t, "root", []string{"help"}, []string{"--help"})
	for _, path := range demoDevCommandInventoryPaths(t) {
		parts := strings.Fields(path)
		assertDemoDevHelpParity(t, path, append([]string{"help"}, parts...), append(append([]string{}, parts...), "--help"))
	}
}

func assertDemoDevHelpParity(t *testing.T, name string, helpArgs, flagArgs []string) {
	t.Helper()
	helpOut, helpCode := captureDemoDevOutput(t, func() int { return run(helpArgs) })
	flagOut, flagCode := captureDemoDevOutput(t, func() int { return run(flagArgs) })
	if helpCode != 0 || flagCode != 0 {
		t.Fatalf("%s exit codes: help=%d flag=%d\nhelp output:\n%s\nflag output:\n%s", name, helpCode, flagCode, helpOut, flagOut)
	}
	if helpOut != flagOut {
		t.Fatalf("%s help mismatch\nhelp output:\n%s\nflag output:\n%s", name, helpOut, flagOut)
	}
}

func demoDevCommandInventoryPaths(t *testing.T) []string {
	t.Helper()
	out, code := captureDemoDevOutput(t, func() int { return run([]string{"--help-json"}) })
	if code != 0 {
		t.Fatalf("run --help-json exit = %d\n%s", code, out)
	}
	var inventory []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(out), &inventory); err != nil {
		t.Fatalf("parse --help-json inventory: %v\n%s", err, out)
	}
	paths := make([]string, 0, len(inventory))
	for _, command := range inventory {
		// The root element names the program itself; the caller covers the
		// root separately.
		if command.Kind == "root" {
			continue
		}
		paths = append(paths, command.Path)
	}
	return paths
}

// DHF-TEST: keel/requirement-108
func TestKeelDemoDevUsesSharedCLICommandTreeValidationAndBindings(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	if !strings.Contains(string(source), ".ValidateTree()") {
		t.Fatal("keel-demo-dev run path does not validate its keel/cli command tree")
	}

	// Validate the tree run() validates — the decorated one. testbridge.CommandSpec
	// returns a Config-less fragment by design; the consumer supplies Config, and
	// keel/requirement-152 makes the root Config.Program part of what ValidateTree
	// checks, so the fragment alone is not a root ValidateTree can accept.
	if err := demoDevCommandTree(demoBridge{}).ValidateTree(); err != nil {
		t.Fatalf("keel-demo-dev command tree failed ValidateTree: %v", err)
	}

	root := t.TempDir()
	if _, err := dispatchDemoBridge(t, root, "test-bridge", "desired-state", "--format", "json", "--id", idLaneFakeSmoke); err != nil {
		t.Fatalf("desired-state with declared --format/--id flags: %v", err)
	}
	if _, err := dispatchDemoBridge(t, root, "test-bridge", "run", "--dry-run", "--id", idDetectLanes); err != nil {
		t.Fatalf("run with declared --dry-run/--id flags: %v", err)
	}
	if _, err := dispatchDemoBridge(t, root, "test-bridge", "run", "--id", idDetectLanes, "extra"); err == nil || !strings.Contains(err.Error(), "invalid positional arity") {
		t.Fatalf("run with extra operand err = %v, want shared CLI positional arity error", err)
	}
}

// DHF-TEST: keel/requirement-62, keel/requirement-74, keel/requirement-75, keel/requirement-76, keel/requirement-83, keel/requirement-87
func TestKeelDemoDevServesReferenceConsumerTestBridge(t *testing.T) {
	exe := buildDemoDev(t)
	root := t.TempDir()

	discoveryOut, code := runDemoDev(t, root, exe, "test-bridge", "discover", "--format", "json")
	if code != 0 {
		t.Fatalf("discover exit = %d, want 0\n%s", code, discoveryOut)
	}
	var discovery vscode.DiscoveryDocument
	decodeJSON(t, discoveryOut, &discovery)
	assertItem(t, discovery.Items, testbridge.MaintenanceGroupID, "group", false)
	assertItem(t, discovery.Items, "keel-demo-dev::desired-state", "group", false)
	assertItem(t, discovery.Items, "keel-demo-dev::lanes", "group", false)
	assertItem(t, discovery.Items, "keel-demo-dev::frameworks", "group", false)
	assertItem(t, discovery.Items, testbridge.MaintenanceDetectLanesID, "maintenance", true)
	clearStateItem := assertItem(t, discovery.Items, testbridge.MaintenanceClearStateID, "maintenance", true)
	if !strings.Contains(clearStateItem.Label, "clear local test state") {
		t.Fatalf("clear-state item label = %q, want clear local test state", clearStateItem.Label)
	}
	assertItem(t, discovery.Items, "keel-demo-dev::maintenance::block-bad-lane", "maintenance", true)
	assertItem(t, discovery.Items, "keel-demo-dev::maintenance::unblock-bad-lane", "maintenance", true)
	if got, want := discovery.Capabilities.ClearStateTestIDs, []string{testbridge.MaintenanceClearStateID}; !stringSlicesEqual(got, want) {
		t.Fatalf("clear_state_test_ids = %v, want %v", got, want)
	}
	if stringSlicesContain(discovery.Capabilities.ClearStateTestIDs, idUnblockBadLane) {
		t.Fatalf("clear_state_test_ids aliases unblock-bad-lane: %v", discovery.Capabilities.ClearStateTestIDs)
	}
	assertMissingItem(t, discovery.Items, "keel-demo-dev::desired-state::group::test-preconditions")
	assertMissingItem(t, discovery.Items, "keel-demo-dev::desired-state::group::app-db-data-set")
	for _, id := range []string{"keel-demo-dev::desired-state::docker-env", "keel-demo-dev::desired-state::dataset::small"} {
		assertMissingItem(t, discovery.Items, id)
	}
	assertMissingItem(t, discovery.Items, "keel-demo-dev::lane::go-pass")

	detectOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", idDetectLanes)
	if code != 0 {
		t.Fatalf("detect-lanes maintenance exit = %d, want 0\n%s", code, detectOut)
	}
	detectEvents := decodeRunEvents(t, detectOut)
	assertRunEvent(t, detectEvents, "output", idDetectLanes, "detected go-pass")
	assertRunEvent(t, detectEvents, "output", idDetectLanes, "detected go-fail")
	assertRunEvent(t, detectEvents, "output", idDetectLanes, "detected fake-smoke")
	assertRunEvent(t, detectEvents, "passed", idDetectLanes, "wrote .vscode/test-lanes.json")
	assertDemoLanesFile(t, root)
	discoveryOut, code = runDemoDev(t, root, exe, "test-bridge", "discover", "--format", "json")
	if code != 0 {
		t.Fatalf("post-detect discover exit = %d, want 0\n%s", code, discoveryOut)
	}
	decodeJSON(t, discoveryOut, &discovery)
	assertItem(t, discovery.Items, "keel-demo-dev::lane::go-pass", "lane", true)
	assertItem(t, discovery.Items, "keel-demo-dev::lane::go-fail", "lane", true)
	assertItem(t, discovery.Items, "keel-demo-dev::lane::fake-smoke", "lane", true)
	assertItem(t, discovery.Items, "go::test::passing::TestReferencePass", "test", true)
	assertItem(t, discovery.Items, "go::test::failing::TestReferenceFailure", "test", true)
	assertItem(t, discovery.Items, "keel-demo-dev::desired-state::group::test-preconditions", "group", true)
	assertNoOrdinalLabels(t, discovery.Items)
	dataSetGroup := assertItem(t, discovery.Items, "keel-demo-dev::desired-state::group::app-db-data-set", "group", false)
	if dataSetGroup.DesiredStateGroup == nil || !dataSetGroup.DesiredStateGroup.MutuallyExclusive {
		t.Fatalf("data-set discovery group = %+v, want exclusivity surfaced", dataSetGroup)
	}
	for _, id := range []string{"keel-demo-dev::desired-state::docker-env", "keel-demo-dev::desired-state::dataset::small"} {
		item := assertItem(t, discovery.Items, id, "group", true)
		if item.ParentID != "keel-demo-dev::desired-state::group::test-preconditions" && item.ParentID != "keel-demo-dev::desired-state::group::app-db-data-set" {
			t.Fatalf("desired-state row %s parent = %q, want derived desired-state group", id, item.ParentID)
		}
	}

	desiredStateOut, code := runDemoDev(t, root, exe, "test-bridge", "desired-state", "--format", "json", "--id", "keel-demo-dev::lane::fake-smoke")
	if code != 0 {
		t.Fatalf("desired-state exit = %d, want 0\n%s", code, desiredStateOut)
	}
	var desiredState vscode.DesiredStateDocument
	decodeJSON(t, desiredStateOut, &desiredState)
	assertDesiredState(t, desiredState.Groups, "docker-env", "ready", "absent", "provision_demo_environment")
	assertDesiredState(t, desiredState.Groups, "postgres", "present+seeded", "missing", "create_and_seed_demo_database")
	assertDesiredState(t, desiredState.Groups, "service-a", "running", "stopped", "start_demo_service")
	assertDesiredState(t, desiredState.Groups, "service-b", "running", "stopped", "start_demo_service")
	assertDesiredState(t, desiredState.Groups, "service-c", "running", "stopped", "start_demo_service")
	assertExclusiveDataSetGroup(t, desiredState.Groups)

	failOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", "keel-demo-dev::lane::go-fail")
	if code == 0 {
		t.Fatalf("go-fail lane exit = 0, want non-zero\n%s", failOut)
	}
	events := decodeRunEvents(t, failOut)
	assertRunEvent(t, events, "failed", "keel-demo-dev::lane::go-fail", "real Go test failed")
	assertRunFinished(t, events, 1)

	blockOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", "keel-demo-dev::maintenance::block-bad-lane")
	if code != 0 {
		t.Fatalf("block maintenance exit = %d, want 0\n%s", code, blockOut)
	}
	blockedOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", "keel-demo-dev::lane::go-fail")
	if code == 0 {
		t.Fatalf("blocked go-fail lane exit = 0, want non-zero\n%s", blockedOut)
	}
	events = decodeRunEvents(t, blockedOut)
	// keel/ac-558: a blocked lane never executes, so its run errors rather
	// than reporting an outcome it never had.
	assertRunEvent(t, events, "errored", "keel-demo-dev::lane::go-fail", "lane blocked")

	clearStateOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", testbridge.MaintenanceClearStateID)
	if code != 0 {
		t.Fatalf("clear-state maintenance exit = %d, want 0\n%s", code, clearStateOut)
	}
	clearStateEvents := decodeRunEvents(t, clearStateOut)
	assertRunEvent(t, clearStateEvents, "passed", testbridge.MaintenanceClearStateID, "")
	assertRunFinished(t, clearStateEvents, 0)
	if blocked, err := blockedLane(root); err != nil || blocked != "" {
		t.Fatalf("clear-state blocked lane = %q err=%v, want empty", blocked, err)
	}
	unblockedFailOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", "keel-demo-dev::lane::go-fail")
	if code == 0 {
		t.Fatalf("post-clear go-fail lane exit = 0, want non-zero\n%s", unblockedFailOut)
	}
	assertRunEvent(t, decodeRunEvents(t, unblockedFailOut), "failed", "keel-demo-dev::lane::go-fail", "real Go test failed")

	unblockOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", "keel-demo-dev::maintenance::unblock-bad-lane")
	if code != 0 {
		t.Fatalf("unblock maintenance exit = %d, want 0\n%s", code, unblockOut)
	}

	configOut, code := runDemoDev(t, root, exe, "test-bridge", "config-init")
	if code != 0 {
		t.Fatalf("config init exit = %d, want 0\n%s", code, configOut)
	}
	cfgData, err := os.ReadFile(filepath.Join(root, ".vscode", "test-bridge.json"))
	if err != nil {
		t.Fatalf("read initialized config: %v", err)
	}
	if !strings.Contains(string(cfgData), "keel-demo-dev") {
		t.Fatalf("initialized config does not point at keel-demo-dev:\n%s", cfgData)
	}
}

// DHF-TEST: keel/requirement-62, keel/requirement-75, keel/requirement-76, keel/requirement-84
func TestKeelDemoDevDesiredStateRowsAreRunnable(t *testing.T) {
	exe := buildDemoDev(t)
	root := t.TempDir()
	detectOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", idDetectLanes)
	if code != 0 {
		t.Fatalf("detect-lanes maintenance exit = %d, want 0\n%s", code, detectOut)
	}

	cases := []struct {
		id      string
		code    int
		event   string
		message string
	}{
		{id: "keel-demo-dev::desired-state::docker-env", code: 0, event: "passed", message: "provision_demo_environment"},
		{id: "keel-demo-dev::desired-state::dataset::small", code: 0, event: "passed", message: "reuse_small_data_set"},
		{id: "keel-demo-dev::desired-state::dataset::empty", code: 0, event: "passed", message: "select_empty_stopped_data_set"},
	}
	selectedStateOut, code := runDemoDev(t, root, exe, "test-bridge", "desired-state", "--format", "json", "--id", idDataSetSmall)
	if code != 0 {
		t.Fatalf("selected data-set desired-state exit = %d, want 0\n%s", code, selectedStateOut)
	}
	var selectedState vscode.DesiredStateDocument
	decodeJSON(t, selectedStateOut, &selectedState)
	assertExclusiveDataSetGroupActive(t, selectedState.Groups, "Unknown State")

	for _, tc := range cases {
		out, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", tc.id)
		if code != tc.code {
			t.Fatalf("desired-state row %s exit = %d, want %d\n%s", tc.id, code, tc.code, out)
		}
		events := decodeRunEvents(t, out)
		assertRunEvent(t, events, tc.event, tc.id, tc.message)
		if tc.id == idDataSetSmall {
			assertRunEvent(t, events, "cleared", idDataSetEmpty, "deactivated by exclusive desired-state selection")
			assertRunEvent(t, events, "cleared", idDataSetFull, "deactivated by exclusive desired-state selection")
			selectedStateOut, code = runDemoDev(t, root, exe, "test-bridge", "desired-state", "--format", "json", "--id", idDataSetSmall)
			if code != 0 {
				t.Fatalf("post-run selected data-set desired-state exit = %d, want 0\n%s", code, selectedStateOut)
			}
			decodeJSON(t, selectedStateOut, &selectedState)
			assertExclusiveDataSetGroupActive(t, selectedState.Groups, "app-db-small")
		}
	}

	out, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", "keel-demo-dev::desired-state::dataset::small")
	if code != 0 {
		t.Fatalf("reset data-set small exit = %d, want 0\n%s", code, out)
	}

	out, code = runDemoDev(t, root, exe,
		"test-bridge", "run",
		"--id", "keel-demo-dev::desired-state::docker-env",
		"--id", "keel-demo-dev::desired-state::dataset::small",
	)
	if code != 0 {
		t.Fatalf("multi desired-state row exit = %d, want 0\n%s", code, out)
	}
	events := decodeRunEvents(t, out)
	assertRunEvent(t, events, "passed", "keel-demo-dev::desired-state::docker-env", "provision_demo_environment")
	assertRunEvent(t, events, "passed", "keel-demo-dev::desired-state::dataset::small", "reuse_small_data_set")

	if _, err := os.ReadFile(demoDataSetPath(root)); err != nil {
		t.Fatalf("read selected data set before Unknown reset: %v", err)
	}
	unknownID := exclusiveUnknownID(t, root)
	out, code = runDemoDev(t, root, exe, "test-bridge", "run", "--id", unknownID)
	if code != 0 {
		t.Fatalf("Unknown reset row exit = %d, want 0\n%s", code, out)
	}
	// DHF-REQ: keel/requirement-98 — the Unknown run performs a REAL reset:
	// the consumer hook clears the active data set...
	assertRunEvent(t, decodeRunEvents(t, out), "passed", unknownID, "reset exclusive group")
	if _, err := os.Stat(demoDataSetPath(root)); !os.IsNotExist(err) {
		t.Fatalf("Unknown reset must remove the active data-set state, stat err = %v", err)
	}
	// ...and the derivation-level guard: after the reset, Unknown State is the
	// sole active member of the app-db group (the assertion whose absence let
	// the cosmetic reset ship — keel/issue-90).
	resetStateOut, code := runDemoDev(t, root, exe, "test-bridge", "desired-state", "--format", "json")
	if code != 0 {
		t.Fatalf("post-reset desired-state exit = %d, want 0\n%s", code, resetStateOut)
	}
	var afterResetState vscode.DesiredStateDocument
	decodeJSON(t, resetStateOut, &afterResetState)
	assertExclusiveDataSetGroupActive(t, afterResetState.Groups, "Unknown State")
	out, code = runDemoDev(t, root, exe, "test-bridge", "run", "--id", "keel-demo-dev::desired-state::dataset::small")
	if code != 0 {
		t.Fatalf("re-activate small after Unknown reset exit = %d, want 0\n%s", code, out)
	}

	// Running the whole Test Preconditions group is asserted by
	// TestDemoPreconditionsGroupRunHoldsExactlyOneRowInFlight instead. The group
	// holds the demo's slow row, and the gate never runs that row at its shipped
	// five seconds (keel/ac-580), so the group run is exercised in process where
	// the fake work time can be shortened.

	if err := os.Remove(demoReadyPath(root, "docker-env")); err != nil {
		t.Fatal(err)
	}
	out, code = runDemoDev(t, root, exe, "test-bridge", "run", "--id", "keel-demo-dev::desired-state::docker-env")
	if code != 0 {
		t.Fatalf("broken docker-env row exit = %d, want repaired success\n%s", code, out)
	}
	assertRunEvent(t, decodeRunEvents(t, out), "passed", "keel-demo-dev::desired-state::docker-env", "provision_demo_environment")
}

// DHF-TEST: keel/requirement-62
func TestKeelDemoDevPreconditionRowReconcilesItselfWithoutDetectLanes(t *testing.T) {
	exe := buildDemoDev(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(demoLanesPath(root)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(demoLanesPath(root), []byte(`{"version":1,"lanes":[]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", idDesiredDockerEnv)
	if code != 0 {
		t.Fatalf("unsatisfied docker-env row exit = %d, want 0\n%s", code, out)
	}
	events := decodeRunEvents(t, out)
	assertRunEvent(t, events, "passed", idDesiredDockerEnv, "provision_demo_environment")
	assertRunFinished(t, events, 0)

	desiredStateOut, code := runDemoDev(t, root, exe, "test-bridge", "desired-state", "--format", "json", "--id", idDesiredDockerEnv)
	if code != 0 {
		t.Fatalf("post-run desired-state exit = %d, want 0\n%s", code, desiredStateOut)
	}
	var desiredState vscode.DesiredStateDocument
	decodeJSON(t, desiredStateOut, &desiredState)
	assertDesiredState(t, desiredState.Groups, "docker-env", "ready", "ready", "verified")
}

// DHF-TEST: keel/requirement-62
func TestKeelDemoDevDetectLanesDoesNotWritePreconditionReadyState(t *testing.T) {
	exe := buildDemoDev(t)
	root := t.TempDir()

	detectOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", idDetectLanes)
	if code != 0 {
		t.Fatalf("detect-lanes maintenance exit = %d, want 0\n%s", code, detectOut)
	}
	if _, err := os.Stat(filepath.Join(root, ".devtools", "keel-demo-dev", "ready")); !os.IsNotExist(err) {
		t.Fatalf("detect-lanes wrote precondition ready state, stat err = %v", err)
	}

	desiredStateOut, code := runDemoDev(t, root, exe, "test-bridge", "desired-state", "--format", "json", "--id", idDesiredDockerEnv)
	if code != 0 {
		t.Fatalf("post-detect desired-state exit = %d, want 0\n%s", code, desiredStateOut)
	}
	var desiredState vscode.DesiredStateDocument
	decodeJSON(t, desiredStateOut, &desiredState)
	assertDesiredState(t, desiredState.Groups, "docker-env", "ready", "absent", "provision_demo_environment")
}

// DHF-TEST: keel/requirement-62
func TestKeelDemoDevUnblockMaintenanceIsIdempotent(t *testing.T) {
	exe := buildDemoDev(t)
	root := t.TempDir()

	unblockOut, code := runDemoDev(t, root, exe, "test-bridge", "run", "--id", "keel-demo-dev::maintenance::unblock-bad-lane")
	if code != 0 {
		t.Fatalf("clean-workspace unblock maintenance exit = %d, want 0\n%s", code, unblockOut)
	}
	events := decodeRunEvents(t, unblockOut)
	assertRunEvent(t, events, "passed", "keel-demo-dev::maintenance::unblock-bad-lane", "unblocked demo lanes")
	assertRunFinished(t, events, 0)
}

// DHF-TEST: keel/requirement-62
func TestDemoBridgeCommandSpecCoversProviderAndRunPaths(t *testing.T) {
	root := t.TempDir()

	discoveryOut, err := dispatchDemoBridge(t, root, "test-bridge", "discover", "--format", "json")
	if err != nil {
		t.Fatalf("discover dispatch: %v", err)
	}
	var discovery vscode.DiscoveryDocument
	decodeJSON(t, discoveryOut, &discovery)
	assertMissingItem(t, discovery.Items, idLaneFakeSmoke)

	if _, err := dispatchDemoBridge(t, root, "test-bridge", "run", "--id", idDetectLanes); err != nil {
		t.Fatalf("detect-lanes dispatch: %v", err)
	}
	discoveryOut, err = dispatchDemoBridge(t, root, "test-bridge", "discover", "--format", "json")
	if err != nil {
		t.Fatalf("post-detect discover dispatch: %v", err)
	}
	decodeJSON(t, discoveryOut, &discovery)
	assertItem(t, discovery.Items, idLaneFakeSmoke, "lane", true)

	desiredStateOut, err := dispatchDemoBridge(t, root, "test-bridge", "desired-state", "--format", "json", "--id", idLaneFakeSmoke)
	if err != nil {
		t.Fatalf("desired-state dispatch: %v", err)
	}
	var desiredState vscode.DesiredStateDocument
	decodeJSON(t, desiredStateOut, &desiredState)
	assertDesiredState(t, desiredState.Groups, "postgres", "present+seeded", "missing", "create_and_seed_demo_database")

	defaultDesiredStateOut, err := dispatchDemoBridge(t, root, "test-bridge", "desired-state", "--format", "json")
	if err != nil {
		t.Fatalf("default desired-state dispatch: %v", err)
	}
	var defaultDesiredState vscode.DesiredStateDocument
	decodeJSON(t, defaultDesiredStateOut, &defaultDesiredState)
	if defaultDesiredState.Version != 3 {
		t.Fatalf("default desired-state version = %d, want 3", defaultDesiredState.Version)
	}
	assertDesiredState(t, defaultDesiredState.Groups, "docker-env", "ready", "absent", "provision_demo_environment")
	assertExclusiveDataSetGroup(t, defaultDesiredState.Groups)

	runOut, err := dispatchDemoBridge(t, root, "test-bridge", "run", "--id", idLaneFakeSmoke)
	if err != nil {
		t.Fatalf("fake smoke run dispatch: %v", err)
	}
	assertRunFinished(t, decodeRunEvents(t, runOut), 0)

	runOut, err = dispatchDemoBridge(t, root, "test-bridge", "run", "--id", idLaneGoPass)
	if err != nil {
		t.Fatalf("go pass run dispatch: %v", err)
	}
	assertRunEvent(t, decodeRunEvents(t, runOut), "passed", idLaneGoPass, "real Go test passed")

	if _, err = dispatchDemoBridge(t, root, "test-bridge", "run", "--id", idBlockBadLane); err != nil {
		t.Fatalf("block maintenance dispatch: %v", err)
	}
	runOut, err = dispatchDemoBridge(t, root, "test-bridge", "run", "--id", idLaneGoFail)
	if err == nil {
		t.Fatalf("blocked failing lane dispatch succeeded, want RunError")
	}
	// keel/ac-558: a blocked lane never executes, so its run errors rather
	// than reporting an outcome it never had.
	assertRunEvent(t, decodeRunEvents(t, runOut), "errored", idLaneGoFail, "lane blocked")

	if _, err = dispatchDemoBridge(t, root, "test-bridge", "run", "--id", idUnblockBadLane); err != nil {
		t.Fatalf("unblock maintenance dispatch: %v", err)
	}
	runOut, err = dispatchDemoBridge(t, root, "test-bridge", "run", "--id", idLaneGoFail)
	if err == nil {
		t.Fatalf("failing lane dispatch succeeded, want RunError")
	}
	assertRunEvent(t, decodeRunEvents(t, runOut), "failed", idLaneGoFail, "real Go test failed")
}

// DHF-TEST: keel/requirement-100
func TestRunEntrypointRoutesProtocolHelpVersionAndErrors(t *testing.T) {
	root := t.TempDir()

	stdout, stderr, code := captureRun(t, root, "test-bridge", "discover", "--format", "json")
	if code != 0 {
		t.Fatalf("discover exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	var discovery vscode.DiscoveryDocument
	decodeJSON(t, stdout, &discovery)
	assertItem(t, discovery.Items, idMaintenance, "group", false)

	stdout, _, code = captureRun(t, root, "--version")
	if got, wantVersion := strings.TrimSpace(stdout), rootVersionSemver(t); code != 0 || !strings.HasPrefix(got, wantVersion) {
		t.Fatalf("--version = code %d stdout %q, want version prefix %q", code, stdout, wantVersion)
	}

	stdout, stderr, code = captureRun(t, root, "--help-all")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "test-bridge") {
		t.Fatalf("--help-all = code %d stdout %q stderr %q, want command help on stdout", code, stdout, stderr)
	}

	stdout, stderr, code = captureRun(t, root, "--help-json")
	if code != 0 || stderr != "" {
		t.Fatalf("--help-json = code %d stderr %q, want stdout inventory and no stderr", code, stderr)
	}
	bareCount := assertHelpJSONInventory(t, stdout)
	stdout, stderr, code = captureRun(t, root, "--help-json", "test-bridge", "run", "--mode", "ai")
	if code != 0 || stderr != "" {
		t.Fatalf("--help-json test-bridge run --mode ai = code %d stderr %q, want stdout inventory and no stderr", code, stderr)
	}
	if scopedCount := assertHelpJSONInventory(t, stdout); scopedCount != bareCount {
		t.Fatalf("path/mode-scoped inventory count = %d, want %d", scopedCount, bareCount)
	}

	stdout, stderr, code = captureRun(t, root, "help", "test-bridge")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "test-bridge") {
		t.Fatalf("help test-bridge = code %d stdout %q stderr %q, want topic help on stdout", code, stdout, stderr)
	}

	_, stderr, code = captureRun(t, root, "--bad-flag")
	if code != 2 || !strings.Contains(stderr, "unknown") {
		t.Fatalf("bad flag = code %d stderr %q, want usage error", code, stderr)
	}

	_, stderr, code = captureRun(t, root, "test-bridge", "run", "--id", "keel-demo-dev::lane::missing")
	if code != 1 || !strings.Contains(stderr, "unknown demo test id") {
		t.Fatalf("unknown run id = code %d stderr %q, want runtime error", code, stderr)
	}

	cfg := (demoBridge{}).ConfigTemplate()
	if cfg.Command != filepath.Join("bin", executableName()) || cfg.DisplayName != "Keel Demo Dev" {
		t.Fatalf("config template = %+v", cfg)
	}
}

// DHF-TEST: keel/requirement-11, keel/requirement-87, keel/requirement-98, keel/requirement-146
func TestDemoBridgeDirectMaintenanceMutatesWorkspaceState(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".devtools", "keel-demo-dev", "go-lanes", "stale"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blockStatePath(root), []byte(`{"blocked_lane":"keel-demo-dev::lane::go-fail"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(demoDataSetPath(root), []byte(demoDataSetFull+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var events []vscode.RunEvent
	emit := func(ev vscode.RunEvent) { events = append(events, ev) }
	bridge := demoBridge{}
	code, err := bridge.ClearState(context.Background(), testbridge.RunRequest{Root: root}, emit)
	if err != nil || code != 0 {
		t.Fatalf("ClearState = code %d err %v, want success", code, err)
	}
	for _, path := range []string{
		blockStatePath(root),
		filepath.Join(root, ".devtools", "keel-demo-dev", "go-lanes"),
		demoDataSetPath(root),
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("ClearState left owned state %s present, stat err = %v", path, err)
		}
	}

	code, err = selectDemoDataSet(root, idDataSetFull, demoDataSetFull, "selected full", emit)
	if err != nil || code != 0 {
		t.Fatalf("selectDemoDataSet = code %d err %v, want success", code, err)
	}
	if got := currentDemoDataSet(root); got != demoDataSetFull {
		t.Fatalf("currentDemoDataSet = %q, want %q", got, demoDataSetFull)
	}
	assertEventSeen(t, events, "test_started", idDataSetFull, "")
	assertEventSeen(t, events, "passed", idDataSetFull, "selected full")

	code, err = bridge.ResetExclusiveGroup(context.Background(), testbridge.ExclusiveGroupResetRequest{
		Root:       root,
		RunID:      "reset-row",
		GroupLabel: "app-db data set",
	}, emit)
	if err != nil || code != 0 {
		t.Fatalf("ResetExclusiveGroup = code %d err %v, want success", code, err)
	}
	if got := currentDemoDataSet(root); got != "" {
		t.Fatalf("currentDemoDataSet after reset = %q, want empty", got)
	}
	assertEventSeen(t, events, "output", "reset-row", "cleared active app-db data set")

	var logger nopProcessLogger
	logger.Debug("debug")
	logger.Info("info")
	logger.InfoContext(context.Background(), "info context")
	logger.Error("error")
}

// DHF-TEST: keel/requirement-146
func TestDemoBridgeClearStateKeepsPreconditionsSatisfiedAndRemovesOwnedState(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(demoLanesPath(root)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(demoLanesPath(root), []byte(`{"version":1,"lanes":[]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, decl := range demoPreconditions {
		if err := writeDemoPrereqReady(root, decl.resource); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, ".devtools", "keel-demo-dev", "go-lanes", "stale"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blockStatePath(root), []byte(`{"blocked_lane":"keel-demo-dev::lane::go-fail"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(demoDataSetPath(root), []byte(demoDataSetFull+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := dispatchDemoBridge(t, root, "test-bridge", "run", "--id", testbridge.MaintenanceClearStateID); err != nil {
		t.Fatalf("clear-state dispatch: %v", err)
	}
	out, err := dispatchDemoBridge(t, root, "test-bridge", "desired-state", "--format", "json", "--id", idPreconditionsGroup)
	if err != nil {
		t.Fatalf("desired-state after clear-state: %v", err)
	}
	var doc vscode.DesiredStateDocument
	decodeJSON(t, out, &doc)
	assertAllDemoPreconditionsSatisfied(t, doc.Groups)

	for _, path := range []string{
		blockStatePath(root),
		filepath.Join(root, ".devtools", "keel-demo-dev", "go-lanes"),
		demoDataSetPath(root),
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("ClearState left owned state %s present, stat err = %v", path, err)
		}
	}
}

// DHF-TEST: keel/requirement-11, keel/requirement-62
func TestDemoBridgeRunOneDirectMaintenanceAndFakeBranches(t *testing.T) {
	root := t.TempDir()
	bridge := demoBridge{}
	var events []vscode.RunEvent
	emit := func(event vscode.RunEvent) { events = append(events, event) }

	code, err := bridge.runOne(context.Background(), root, idBlockBadLane, emit)
	if err != nil || code != 0 {
		t.Fatalf("runOne block lane = code %d err %v, want success", code, err)
	}
	if blocked, err := blockedLane(root); err != nil || blocked != idLaneGoFail {
		t.Fatalf("blockedLane = %q err %v, want %q", blocked, err, idLaneGoFail)
	}
	code, err = bridge.runOne(context.Background(), root, idUnblockBadLane, emit)
	if err != nil || code != 0 {
		t.Fatalf("runOne unblock lane = code %d err %v, want success", code, err)
	}
	if blocked, err := blockedLane(root); err != nil || blocked != "" {
		t.Fatalf("blockedLane after unblock = %q err %v, want empty", blocked, err)
	}
	code, err = bridge.runOne(context.Background(), root, idLaneFakeSmoke, emit)
	if err != nil || code != 0 {
		t.Fatalf("runOne fake smoke = code %d err %v, want success", code, err)
	}
	assertEventSeen(t, events, "test_started", idLaneFakeSmoke, "")
	assertEventSeen(t, events, "output", idLaneFakeSmoke, "fake provisioning preview")
	assertEventSeen(t, events, "passed", idLaneFakeSmoke, "fake provisioning preview rendered")

	code, err = bridge.runOne(context.Background(), root, "unknown::id", emit)
	if err == nil || code != 1 || !strings.Contains(err.Error(), "unknown demo test id") {
		t.Fatalf("runOne unknown = code %d err %v, want unknown id error", code, err)
	}
}

// DHF-TEST: keel/requirement-87
func TestDemoBridgeRunOneDoesNotHandleBridgeOwnedMaintenanceIDs(t *testing.T) {
	cases := demoRunOneCaseExprs(t)
	forbidden := map[string]string{
		"testbridge.MaintenanceDetectLanesID":  testbridge.MaintenanceDetectLanesID,
		testbridge.MaintenanceDetectLanesID:    testbridge.MaintenanceDetectLanesID,
		"testbridge.MaintenanceUnlockID":       testbridge.MaintenanceUnlockID,
		testbridge.MaintenanceUnlockID:         testbridge.MaintenanceUnlockID,
		"testbridge.MaintenanceClearResultsID": testbridge.MaintenanceClearResultsID,
		testbridge.MaintenanceClearResultsID:   testbridge.MaintenanceClearResultsID,
		"testbridge.MaintenanceClearStateID":   testbridge.MaintenanceClearStateID,
		testbridge.MaintenanceClearStateID:     testbridge.MaintenanceClearStateID,
	}
	for _, expr := range cases {
		if maintenanceID, ok := forbidden[expr]; ok {
			t.Fatalf("demoBridge.runOne handles bridge-owned maintenance id %q via case %q; cases=%v", maintenanceID, expr, cases)
		}
	}
}

func demoRunOneCaseExprs(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	constAliases := demoConstAliases(t, file)
	var cases []string
	ast.Inspect(file, func(node ast.Node) bool {
		fn, ok := node.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runOne" || fn.Recv == nil {
			return true
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			clause, ok := node.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, expr := range clause.List {
				name := demoCaseExprName(t, expr)
				if resolved, ok := constAliases[name]; ok {
					name = resolved
				}
				cases = append(cases, name)
			}
			return true
		})
		return false
	})
	if len(cases) == 0 {
		t.Fatal("demoBridge.runOne has no switch cases")
	}
	return cases
}

func demoConstAliases(t *testing.T, file *ast.File) map[string]string {
	t.Helper()
	aliases := make(map[string]string)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			valueSpec, ok := spec.(*ast.ValueSpec)
			if !ok || len(valueSpec.Values) == 0 {
				continue
			}
			for i, name := range valueSpec.Names {
				value := valueSpec.Values[0]
				if i < len(valueSpec.Values) {
					value = valueSpec.Values[i]
				}
				// The const table holds more than id strings. A const whose
				// value is not a foldable id (a duration arithmetic expression,
				// say) can never name a run id, so it is skipped rather than
				// failing the parse: the strict fold belongs to the runOne case
				// expressions this helper feeds.
				folded, ok := demoFoldConstExpr(value)
				if !ok {
					continue
				}
				aliases[name.Name] = folded
			}
		}
	}
	return aliases
}

// demoFoldConstExpr folds an id-shaped constant expression, reporting whether
// the expression has an id shape at all.
func demoFoldConstExpr(expr ast.Expr) (string, bool) {
	switch typed := expr.(type) {
	case *ast.Ident:
		return typed.Name, true
	case *ast.SelectorExpr:
		if ident, ok := typed.X.(*ast.Ident); ok {
			return ident.Name + "." + typed.Sel.Name, true
		}
	case *ast.BasicLit:
		if typed.Kind == token.STRING {
			value, err := strconv.Unquote(typed.Value)
			if err != nil {
				return "", false
			}
			return value, true
		}
	case *ast.BinaryExpr:
		if typed.Op != token.ADD {
			return "", false
		}
		left, leftOK := demoFoldConstExpr(typed.X)
		right, rightOK := demoFoldConstExpr(typed.Y)
		if !leftOK || !rightOK {
			return "", false
		}
		return left + right, true
	}
	return "", false
}

func demoCaseExprName(t *testing.T, expr ast.Expr) string {
	t.Helper()
	switch typed := expr.(type) {
	case *ast.Ident:
		return typed.Name
	case *ast.SelectorExpr:
		if ident, ok := typed.X.(*ast.Ident); ok {
			return ident.Name + "." + typed.Sel.Name
		}
	case *ast.BasicLit:
		if typed.Kind == token.STRING {
			value, err := strconv.Unquote(typed.Value)
			if err != nil {
				t.Fatalf("unquote case expression %s: %v", typed.Value, err)
			}
			return value
		}
	case *ast.BinaryExpr:
		// Ids composed from an exported marker (keel/requirement-126) are
		// concatenations. Folding both operands keeps a literal-only
		// concatenation comparable against the forbidden id set.
		if typed.Op == token.ADD {
			return demoCaseExprName(t, typed.X) + demoCaseExprName(t, typed.Y)
		}
	}
	t.Fatalf("unsupported runOne case expression %T", expr)
	return ""
}

func assertEventSeen(t *testing.T, events []vscode.RunEvent, event, testID, message string) {
	t.Helper()
	for _, ev := range events {
		if string(ev.Event) != event || ev.TestID != testID {
			continue
		}
		if message == "" || strings.Contains(ev.Message, message) {
			return
		}
	}
	t.Fatalf("missing event=%q testID=%q message containing %q in %+v", event, testID, message, events)
}

func captureDemoDevOutput(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	oldStdout, oldStderr := os.Stdout, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout, os.Stderr = w, w
	defer func() {
		os.Stdout, os.Stderr = oldStdout, oldStderr
	}()

	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.String()
	}()
	code := fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	out := <-done
	if err := r.Close(); err != nil {
		t.Fatalf("close pipe reader: %v", err)
	}
	return out, code
}

func buildDemoDev(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "keel-demo-dev")
	cmd := exec.Command("go", "build", "-o", exe, ".")
	cmd.Dir = "."
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out.String())
	}
	return exe
}

func runDemoDev(t *testing.T, root, exe string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.Dir = root
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err == nil {
		return out.String(), 0
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return out.String(), exitErr.ExitCode()
	}
	t.Fatalf("keel-demo-dev failed before process exit: %v\n%s", err, out.String())
	return "", -1
}

func dispatchDemoBridge(t *testing.T, root string, args ...string) (string, error) {
	t.Helper()
	var protocol bytes.Buffer
	ctx := testbridge.WithRuntime(context.Background(), testbridge.Runtime{
		Root:     root,
		Protocol: &protocol,
		Now:      func() time.Time { return time.Date(2026, 7, 13, 11, 0, 0, 0, time.UTC) },
		RunID:    func() string { return "run-test" },
	})
	err := testbridge.NewCommandSpec(demoBridge{}).Dispatch(ctx, args)
	return protocol.String(), err
}

func captureRun(t *testing.T, root string, args ...string) (string, string, int) {
	t.Helper()
	oldStdout, oldStderr := os.Stdout, os.Stderr
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	os.Stdout, os.Stderr = stdoutW, stderrW
	if err := os.Chdir(root); err != nil {
		t.Fatalf("chdir root: %v", err)
	}
	code := run(args)
	_ = os.Chdir(oldWD)
	os.Stdout, os.Stderr = oldStdout, oldStderr
	_ = stdoutW.Close()
	_ = stderrW.Close()
	var stdout, stderr bytes.Buffer
	if _, err := stdout.ReadFrom(stdoutR); err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	if _, err := stderr.ReadFrom(stderrR); err != nil {
		t.Fatalf("read stderr: %v", err)
	}
	_ = stdoutR.Close()
	_ = stderrR.Close()
	return stdout.String(), stderr.String(), code
}

func decodeJSON(t *testing.T, raw string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, raw)
	}
}

func assertHelpJSONInventory(t *testing.T, raw string) int {
	t.Helper()
	var inventory []struct {
		Path    string `json:"path"`
		Summary string `json:"summary"`
		Usage   string `json:"usage"`
		Flags   []struct {
			Name        string `json:"name"`
			Value       string `json:"value"`
			Default     string `json:"default"`
			Description string `json:"description"`
		} `json:"flags"`
	}
	decodeJSON(t, raw, &inventory)
	if len(inventory) == 0 {
		t.Fatalf("--help-json emitted an empty inventory")
	}
	for _, command := range inventory {
		if command.Path == "" {
			t.Fatalf("--help-json command has empty path: %+v", command)
		}
		if command.Summary == "" || command.Usage == "" || command.Flags == nil {
			t.Fatalf("--help-json command missing required fields: %+v", command)
		}
	}
	return len(inventory)
}

func assertItem(t *testing.T, items []vscode.TestItem, id, kind string, runnable bool) vscode.TestItem {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			if string(item.Kind) != kind || item.Runnable != runnable {
				t.Fatalf("item %s = kind %q runnable %v, want %q %v", id, item.Kind, item.Runnable, kind, runnable)
			}
			return item
		}
	}
	t.Fatalf("missing discovery item %s in %+v", id, items)
	return vscode.TestItem{}
}

func assertMissingItem(t *testing.T, items []vscode.TestItem, id string) {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			t.Fatalf("discovery item %s present before detect-lanes: %+v", id, items)
		}
	}
}

func stringSlicesEqual(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func stringSlicesContain(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func assertDesiredState(t *testing.T, groups []vscode.DesiredStateGroup, resource, desired, current, action string) {
	t.Helper()
	for _, group := range groups {
		for _, row := range group.Rows {
			if row.Resource == resource {
				wantAction := "reconcile_during_run"
				if current == desired {
					wantAction = "reuse"
				}
				if row.Desired != desired || row.Current != current || string(row.Action) != wantAction || !strings.Contains(row.Message, action) {
					t.Fatalf("desired row %s = %+v, want desired %q current %q action %q message containing %q", resource, row, desired, current, wantAction, action)
				}
				return
			}
		}
	}
	t.Fatalf("missing desired-state row %s in %+v", resource, groups)
}

func assertAllDemoPreconditionsSatisfied(t *testing.T, groups []vscode.DesiredStateGroup) {
	t.Helper()
	for _, group := range groups {
		if group.Label != "Test Preconditions" {
			continue
		}
		if len(group.Rows) != len(demoPreconditions) {
			t.Fatalf("Test Preconditions rows = %d, want %d: %+v", len(group.Rows), len(demoPreconditions), group.Rows)
		}
		for _, row := range group.Rows {
			if row.Current != row.Desired || row.Action != "reuse" || !row.Active {
				t.Fatalf("precondition row after clear-state = %+v, want current=desired, action reuse, active true", row)
			}
		}
		return
	}
	t.Fatalf("missing Test Preconditions group in %+v", groups)
}

func desiredStateRowByResource(t *testing.T, rows []vscode.DesiredStateRow, resource string) vscode.DesiredStateRow {
	t.Helper()
	for _, row := range rows {
		if row.Resource == resource {
			return row
		}
	}
	t.Fatalf("missing desired-state row %s in %+v", resource, rows)
	return vscode.DesiredStateRow{}
}

func assertExclusiveDataSetGroup(t *testing.T, groups []vscode.DesiredStateGroup) {
	t.Helper()
	assertExclusiveDataSetGroupActive(t, groups, "Unknown State")
}

func assertExclusiveDataSetGroupActive(t *testing.T, groups []vscode.DesiredStateGroup, activeResource string) {
	t.Helper()
	for _, group := range groups {
		if group.Label != "app-db data set" {
			continue
		}
		if !group.MutuallyExclusive {
			t.Fatalf("data-set group is not mutually exclusive: %+v", group)
		}
		active := 0
		want := map[string]bool{"app-db-empty-stopped": false, "app-db-small": false, "app-db-full": false, "Unknown State": false}
		for _, row := range group.Rows {
			if _, ok := want[row.Resource]; ok {
				want[row.Resource] = true
			}
			if row.Active {
				active++
			}
			wantAction := "reconcile_during_run"
			if row.Resource == "Unknown State" || row.Resource == activeResource {
				wantAction = "reuse"
			}
			if row.RunID == "" || string(row.Action) != wantAction {
				t.Fatalf("data-set row = %+v, want runnable %s row", row, wantAction)
			}
		}
		if active != 1 {
			t.Fatalf("data-set group active rows = %d, want exactly 1: %+v", active, group.Rows)
		}
		for resource, seen := range want {
			if !seen {
				t.Fatalf("data-set group missing %s: %+v", resource, group.Rows)
			}
		}
		if row := desiredStateRowByResource(t, group.Rows, activeResource); !row.Active {
			t.Fatalf("data-set active row %s inactive: %+v", activeResource, group.Rows)
		}
		return
	}
	t.Fatalf("missing app-db data set group in %+v", groups)
}

func exclusiveUnknownID(t *testing.T, root string) string {
	t.Helper()
	out, err := dispatchDemoBridge(t, root, "test-bridge", "discover", "--format", "json")
	if err != nil {
		t.Fatalf("discover for Unknown ID: %v", err)
	}
	var discovery vscode.DiscoveryDocument
	decodeJSON(t, out, &discovery)
	for _, item := range discovery.Items {
		if item.Label == "Unknown State: unknown" {
			return item.ID
		}
	}
	t.Fatalf("missing Unknown State discovery item in %+v", discovery.Items)
	return ""
}

func assertDemoLanesFile(t *testing.T, root string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".vscode", "test-lanes.json"))
	if err != nil {
		t.Fatalf("read demo lanes file: %v", err)
	}
	text := string(data)
	for _, want := range []string{
		`"id": "go-pass"`,
		`"id": "go-fail"`,
		`"id": "fake-smoke"`,
		`"framework": "keel-demo-dev"`,
		`"root": "go"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("test-lanes.json missing %s:\n%s", want, text)
		}
	}
	// The lane file carries no ordinal at all now: emission order is the
	// ordering fact and nothing parses one back out of a display field
	// (keel/ac-548).
	if strings.Contains(text, `"order"`) {
		t.Fatalf("test-lanes.json still carries an order field:\n%s", text)
	}
	if got := strings.Index(text, `"id": "go-fail"`); got < strings.Index(text, `"id": "go-pass"`) {
		t.Fatalf("test-lanes.json left the emission order:\n%s", text)
	}
}

func decodeRunEvents(t *testing.T, raw string) []vscode.RunEvent {
	t.Helper()
	var events []vscode.RunEvent
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(line), "{") {
			continue
		}
		var event vscode.RunEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("decode run event: %v\nline:%s\noutput:\n%s", err, line, raw)
		}
		events = append(events, event)
	}
	return events
}

func assertRunEvent(t *testing.T, events []vscode.RunEvent, event, testID, message string) {
	t.Helper()
	for _, got := range events {
		if string(got.Event) == event && got.TestID == testID && strings.Contains(got.Message, message) {
			return
		}
	}
	t.Fatalf("missing event=%s testID=%s message containing %q in %+v", event, testID, message, events)
}

func assertRunFinished(t *testing.T, events []vscode.RunEvent, exitCode int) {
	t.Helper()
	for _, event := range events {
		if event.Event == "run_finished" && event.ExitCode != nil && *event.ExitCode == exitCode {
			return
		}
	}
	t.Fatalf("missing run_finished exit_code=%d in %+v", exitCode, events)
}

// ordinalLabelGrammar is the ordinal prefix keel/ac-545 forbids on a label.
var ordinalLabelGrammar = regexp.MustCompile(`(?i)^[a-z]\.[0-9]+ `)

// assertNoOrdinalLabels holds keel/ac-545 for the reference consumer: no label
// it emits is a carrier for the ordering fact.
//
// DHF-TEST: keel/requirement-137
func assertNoOrdinalLabels(t *testing.T, items []vscode.TestItem) {
	t.Helper()
	if len(items) == 0 {
		t.Fatal("discovery document carries no items")
	}
	for _, item := range items {
		if ordinalLabelGrammar.MatchString(item.Label) {
			t.Errorf("item %q label %q matches the ordinal grammar (keel/ac-545)", item.ID, item.Label)
		}
	}
}
