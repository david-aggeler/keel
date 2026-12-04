package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/testbridge"
	"github.com/david-aggeler/keel/vscode"
)

// DHF-TEST: keel/requirement-85 (keel/ac-880, keel/ac-881, keel/ac-882, keel/ac-883)
func TestBridgeGoDiscoveryUsesTrackedNonExcludedFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/discovery-fixture\n\ngo 1.25\n")
	writeFile(t, root, ".gitignore", "scratchpad/\n")
	writeFile(t, root, keelDevConfigFile, "gate:\n  excludes:\n    - excluded/**\n")
	for _, dir := range []string{"tracked", "excluded", "nested", filepath.Join("vendor", "vendored"), filepath.Join("tracked", "testdata"), "scratchpad", ".vscode"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, root, filepath.Join("tracked", "tracked_test.go"), "package tracked\n\nimport \"testing\"\n\nfunc TestTracked(t *testing.T) {}\n")
	writeFile(t, root, filepath.Join("excluded", "excluded_test.go"), "package excluded\n\nimport \"testing\"\n\nfunc TestExcluded(t *testing.T) {}\n")
	writeFile(t, root, filepath.Join("nested", "go.mod"), "module example.com/nested\n\ngo 1.25\n")
	writeFile(t, root, filepath.Join("nested", "nested_test.go"), "package nested\n\nimport \"testing\"\n\nfunc TestNested(t *testing.T) {}\n")
	writeFile(t, root, filepath.Join("vendor", "vendored", "vendored_test.go"), "package vendored\n\nimport \"testing\"\n\nfunc TestVendored(t *testing.T) {}\n")
	writeFile(t, root, filepath.Join("tracked", "testdata", "data_test.go"), "package testdata\n\nimport \"testing\"\n\nfunc TestData(t *testing.T) {}\n")
	writeFile(t, root, filepath.Join(".vscode", "test-lanes.json"), `{
  "version": 1,
  "lanes": [{"id": "tracked", "label": "tracked", "members": [{"go": "./tracked"}]}]
}
`)
	mustRun(t, root, "git", "init", "-q")
	mustRun(t, root, "git", "add", ".")
	mustRun(t, root, "git", "-c", "user.name=Keel Test", "-c", "user.email=keel-test@example.invalid", "commit", "-qm", "fixture")
	writeFile(t, root, filepath.Join("scratchpad", "broken_test.go"), "package scratchpad\n\nimport \"testing\"\n\nfunc TestIgnored(t *testing.T) { t.Fatal(\"ignored test ran\") }\n")

	logger, capture := testLogger("keel-dev")
	ctx := withRunStateProtocol(context.Background(), logger, nil, root, io.Discard)
	doc, err := (keelTestBridge{}).Discover(ctx)
	if err != nil {
		t.Fatalf("discover tracked fixture: %v", err)
	}
	var goTestIDs []string
	for _, item := range doc.Items {
		if item.Framework == "go" && item.Kind == "test" {
			goTestIDs = append(goTestIDs, item.ID)
		}
		for _, forbidden := range []string{"scratchpad", "excluded", "nested", "vendor", "testdata"} {
			if strings.Contains(item.ID, forbidden) || strings.Contains(item.URI, forbidden) {
				t.Errorf("discovery contains forbidden %s item: %+v", forbidden, item)
			}
		}
	}
	if len(goTestIDs) != 1 || goTestIDs[0] != "go::test::tracked::TestTracked" {
		t.Fatalf("discovered Go tests = %v, want only tracked TestTracked", goTestIDs)
	}

	ids := append([]string{"keel::lane::tracked"}, goTestIDs...)
	for _, id := range ids {
		code, err := (keelTestBridge{}).Run(ctx, testbridge.RunRequest{Root: root, IDs: []string{id}, RunID: "tracked-discovery"}, func(vscode.RunEvent) {})
		if err != nil || code != 0 {
			t.Fatalf("run %s = code %d err %v", id, code, err)
		}
	}
	if got := capture.buf.String(); goProcessLogContains(got, "scratchpad") || goProcessLogContains(got, "excluded") {
		t.Fatalf("excluded package reached go process logging:\n%s", got)
	}
}

func goProcessLogContains(logs, value string) bool {
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, `"program":"go"`) && strings.Contains(line, value) {
			return true
		}
	}
	return false
}

// DHF-TEST: keel/requirement-85 (keel/ac-884)
func TestBridgeGoDiscoveryFailsWhenTrackedFileQueryFails(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/not-a-git-repo\n\ngo 1.25\n")
	writeFile(t, root, "walked_test.go", "package fixture\n\nimport \"testing\"\n\nfunc TestWalkFallback(t *testing.T) {}\n")

	ctx := withRunStateProtocol(context.Background(), logging.Discard(), nil, root, io.Discard)
	doc, err := (keelTestBridge{}).Discover(ctx)
	if err == nil || !strings.Contains(err.Error(), "list git-tracked files") {
		t.Fatalf("discover error = %v, want named git tracked-file query failure", err)
	}
	for _, item := range doc.Items {
		if item.Framework == "go" {
			t.Fatalf("failed tracked-file query fell back to filesystem item: %+v", item)
		}
	}
}
