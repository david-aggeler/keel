package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/vscode"
)

// stubTrackedGoFiles puts a git stub in bin whose `ls-files` reports exactly
// files, so a stubbed-go coverage test gets a deterministic package selection
// without a real repository. It uses only the shell builtin printf, so it works
// on a PATH that holds nothing but bin.
func stubTrackedGoFiles(t *testing.T, bin, callsFile string, files ...string) {
	t.Helper()
	stub(t, bin, callsFile, "git", `
case "$*" in
  "ls-files -z") printf '%s\0' `+shellQuoteAll(files)+` ;;
esac
exit 0`)
}

// ignoredPackageFixture builds a real git checkout with one tracked, fully
// covered package and two gitignored packages under scratchpad/: a probe with
// untested statements (the keel/issue-246 shape, which would pull the total
// below the floor) and a test-only package whose test fails (the keel/ac-666
// shape). A test stage that enumerates the working tree fails on either one; a
// stage scoped to tracked packages does not see them.
func ignoredPackageFixture(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/fixture\n\ngo 1.25\n")
	writeFile(t, root, ".gitignore", "scratchpad/\n")
	for _, dir := range []string{"p", "scratchpad/probe", "scratchpad/failing"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, root, "p/p.go", "package p\n\nfunc One() int { return 1 }\n")
	writeFile(t, root, "p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {\n\tif One() != 1 {\n\t\tt.Fatal(\"One\")\n\t}\n}\n")
	var probe strings.Builder
	probe.WriteString("package main\n\nfunc main() {\n\tx := 0\n")
	for i := 0; i < 50; i++ {
		probe.WriteString("\tx++\n")
	}
	probe.WriteString("\t_ = x\n}\n")
	writeFile(t, root, "scratchpad/probe/main.go", probe.String())
	writeFile(t, root, "scratchpad/failing/probe_test.go", "package probe_test\n\nimport \"testing\"\n\nfunc TestGitignoredProbe(t *testing.T) { t.Fatal(\"gitignored package reached the test stage\") }\n")
	mustRun(t, root, "git", "init", "-q")
	mustRun(t, root, "git", "add", ".")
	return root
}

// DHF-TEST: keel/requirement-85 (keel/ac-666), keel/requirement-11 (keel/ac-37)
func TestTestStageIgnoresGitignoredPackages(t *testing.T) {
	root := ignoredPackageFixture(t)
	if err := runTestWithCoverage(context.Background(), logging.Discard(), root); err != nil {
		t.Fatalf("ci test stage must ignore gitignored packages, got: %v", err)
	}
}

// DHF-TEST: keel/requirement-85 (keel/ac-666), keel/requirement-39
func TestVSCodeCoverageLaneIgnoresGitignoredPackages(t *testing.T) {
	root := ignoredPackageFixture(t)
	var events []vscode.RunEvent
	err := runVSCodeTestCoverage(context.Background(), logging.Discard(), root, "run-scope", 1<<20, func(event vscode.RunEvent) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatalf("VS Code coverage lane must ignore gitignored packages, got: %v", err)
	}
	for _, event := range events {
		if strings.Contains(event.TestID, "scratchpad") {
			t.Fatalf("gitignored package reached the coverage lane: %+v", event)
		}
	}
}

// DHF-TEST: keel/requirement-85 (keel/ac-876)
func TestVSCodeTestFastLaneIgnoresGitignoredPackages(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	mkdirAllFixture(t, root, "tracked", "scratchpad/broken")
	writeFile(t, root, "go.mod", "module example.com/fixture\n\ngo 1.25\n")
	writeFile(t, root, ".gitignore", "scratchpad/\n")
	writeFile(t, root, "tracked/tracked.go", "package tracked\n\nfunc One() int { return 1 }\n")
	writeFile(t, root, "tracked/tracked_test.go", "package tracked\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) { if One() != 1 { t.Fatal(\"One\") } }\n")
	mustRun(t, root, "git", "init", "-q")
	mustRun(t, root, "git", "add", ".")
	mustRun(t, root, "git", "-c", "user.name=Keel Test", "-c", "user.email=keel-test@example.invalid", "commit", "-qm", "fixture")
	logger, capture := testLogger("keel-dev")
	baselineCode, baselineErr := runVSCodeLane(context.Background(), logger, root, vscodeLaneTestFast, "run-baseline", 1<<20, nil)
	if baselineErr != nil || baselineCode != 0 {
		t.Fatalf("test-fast baseline = code %d err %v", baselineCode, baselineErr)
	}

	writeFile(t, root, "scratchpad/broken/broken.go", "package broken\n\nfunc Broken(\n")
	status := exec.Command("git", "status", "--porcelain")
	status.Dir = root
	statusOut, err := status.CombinedOutput()
	if err != nil || len(statusOut) != 0 {
		t.Fatalf("fixture tracked tree is not clean after adding ignored package: err=%v output=%s", err, statusOut)
	}
	code, err := runVSCodeLane(context.Background(), logger, root, vscodeLaneTestFast, "run-ignored", 1<<20, nil)
	if code != baselineCode || (err != nil) != (baselineErr != nil) {
		t.Fatalf("test-fast with ignored broken package = code %d err %v, want baseline code %d err %v", code, err, baselineCode, baselineErr)
	}
	if output := capture.buf.String(); strings.Contains(output, "scratchpad/broken") || strings.Contains(output, "example.com/fixture/scratchpad/broken") {
		t.Fatalf("test-fast output names ignored package: %s", output)
	}
}

// DHF-TEST: keel/requirement-85 (keel/ac-877, keel/ac-879)
func TestVSCodeTestFastLaneUsesTrackedNonExcludedPackages(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/fixture\n\ngo 1.25\n")
	mkdirAllFixture(t, root, "alpha", "tracked", "excluded")
	writeFile(t, root, keelDevConfigFile, "gate:\n  excludes:\n    - excluded/**\n")
	writeFile(t, root, "alpha/alpha.go", "package alpha\n")
	writeFile(t, root, "tracked/tracked.go", "package tracked\n")
	writeFile(t, root, "excluded/excluded.go", "package excluded\n")
	mustRun(t, root, "git", "init", "-q")
	mustRun(t, root, "git", "add", ".")
	mustRun(t, root, "git", "-c", "user.name=Keel Test", "-c", "user.email=keel-test@example.invalid", "commit", "-qm", "fixture")

	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "go", "exit 0")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if code, err := runVSCodeLane(context.Background(), logging.Discard(), root, vscodeLaneTestFast, "run-scope", 1<<20, nil); err != nil || code != 0 {
		t.Fatalf("test-fast lane = code %d err %v, want success", code, err)
	}
	got := calls(t, callsFile)
	if want := "go test ./alpha ./tracked\n"; got != want {
		t.Fatalf("test-fast lane calls = %q, want complete argv %q", got, want)
	}
}

// DHF-TEST: keel/requirement-85 (keel/ac-877)
func TestVSCodeTestFastLaneFailsWithoutRecursiveFallbackWhenPackageSelectionFails(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/fixture\n\ngo 1.25\n")
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "git", "exit 23")
	stub(t, bin, callsFile, "go", "exit 0")
	t.Setenv("PATH", bin)

	code, err := runVSCodeLane(context.Background(), logging.Discard(), root, vscodeLaneTestFast, "run-selection-error", 1<<20, nil)
	if err == nil || code != 1 {
		t.Fatalf("test-fast package selection failure = code %d err %v, want code 1 and error", code, err)
	}
	if got := calls(t, callsFile); strings.Contains(got, "go test") || strings.Contains(got, "./...") {
		t.Fatalf("test-fast package selection failure fell back to recursive go test: %s", got)
	}
}

// TestTrackedGoPackagesMatchesToolchainEnumerationOnTheRealTree guards the
// opposite failure: a selector that silently drops tracked packages shrinks
// the coverage denominator and raises the total. On the real checkout the
// tracked set must equal `go list ./...` minus gitignored directories.
//
// DHF-TEST: keel/requirement-85 (keel/ac-666), keel/requirement-11 (keel/ac-37)
func TestTrackedGoPackagesMatchesToolchainEnumerationOnTheRealTree(t *testing.T) {
	root := repoRootForTest(t)
	got, err := trackedGoPackages(context.Background(), logging.Discard(), root)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "list", "-f", "{{.Dir}}", "./...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list ./...: %v", err)
	}
	var want []string
	for _, dir := range strings.Fields(string(out)) {
		ignored := exec.Command("git", "check-ignore", "-q", dir)
		ignored.Dir = root
		if ignored.Run() == nil {
			continue
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			t.Fatal(err)
		}
		if rel == "." {
			want = append(want, ".")
			continue
		}
		want = append(want, "./"+filepath.ToSlash(rel))
	}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tracked packages differ from go list ./... minus ignored dirs\n got: %v\nwant: %v", got, want)
	}
}

// mkdirAllFixture creates fixture directories under root; writeFile does not
// create parents.
func mkdirAllFixture(t *testing.T, root string, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}
