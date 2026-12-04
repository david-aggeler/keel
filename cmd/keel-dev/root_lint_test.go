package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/cli"
	logging "github.com/david-aggeler/keel/log"
)

func TestFindModuleRoot(t *testing.T) {
	// From a subdirectory of a keel-shaped module, the root is found.
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")
	sub := filepath.Join(root, "cmd", "keel-dev")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := findModuleRoot(sub)
	if err != nil {
		t.Fatalf("findModuleRoot(%s) = %v", sub, err)
	}
	if got != root {
		t.Fatalf("findModuleRoot = %q, want %q", got, root)
	}

	// A foreign module is refused, not silently gated.
	foreign := t.TempDir()
	writeFile(t, foreign, "go.mod", "module example.com/other\n\ngo 1.25\n")
	if _, err := findModuleRoot(foreign); err == nil {
		t.Fatal("foreign module should be refused, got nil")
	}
}

// DHF-TEST: keel/requirement-11, keel/requirement-57, keel/requirement-164 (keel/ac-697)
func TestRunDirectVersionHelpAndNoCommandBranches(t *testing.T) {
	wantVersion := rootVersionSemver(t)

	stdout, stderr := captureProcessStreams(t, func() {
		if code := run([]string{"--version"}); code != 0 {
			t.Fatalf("run --version exit = %d, want 0", code)
		}
	})
	if got := strings.TrimSpace(stdout); !strings.HasPrefix(got, wantVersion) || stderr != "" {
		t.Fatalf("run --version stdout=%q stderr=%q, want version prefix %q and empty stderr", stdout, stderr, wantVersion)
	}

	stdout, stderr = captureProcessStreams(t, func() {
		if code := run([]string{"--help-all"}); code != 0 {
			t.Fatalf("run --help-all exit = %d, want 0", code)
		}
	})
	if stderr != "" || !strings.Contains(stdout, "test-bridge run") {
		t.Fatalf("run --help-all stdout=%q stderr=%q, want help on stdout and empty stderr", stdout, stderr)
	}

	stdout, stderr = captureProcessStreams(t, func() {
		if code := run(nil); code != 2 {
			t.Fatalf("run nil exit = %d, want 2", code)
		}
	})
	if stdout != "" || !strings.Contains(stderr, "Usage:") {
		t.Fatalf("run nil stdout=%q stderr=%q, want usage on stderr", stdout, stderr)
	}
}

// DHF-TEST: keel/requirement-100
func TestRunHelpJSONEmitsFullInventoryToStdoutPathAndModeIndependent(t *testing.T) {
	// Bare --help-json: full inventory on stdout, exit 0.
	bareStdout, bareStderr := captureProcessStreams(t, func() {
		if code := run([]string{"--help-json"}); code != 0 {
			t.Fatalf("run --help-json exit != 0")
		}
	})
	if bareStderr != "" {
		t.Fatalf("run --help-json wrote to stderr: %q", bareStderr)
	}
	var bare []map[string]any
	if err := json.Unmarshal([]byte(bareStdout), &bare); err != nil {
		t.Fatalf("run --help-json stdout is not a JSON array: %v\n%s", err, bareStdout)
	}
	if len(bare) == 0 {
		t.Fatalf("run --help-json emitted an empty inventory")
	}

	// Trailing command path plus machine --mode: identical inventory count,
	// still on stdout, still exit 0.
	scopedStdout, _ := captureProcessStreams(t, func() {
		if code := run([]string{"--help-json", "ci", "--mode", "ai"}); code != 0 {
			t.Fatalf("run --help-json ci --mode ai exit != 0")
		}
	})
	var scoped []map[string]any
	if err := json.Unmarshal([]byte(scopedStdout), &scoped); err != nil {
		t.Fatalf("run --help-json ci --mode ai stdout is not a JSON array: %v\n%s", err, scopedStdout)
	}
	if len(scoped) != len(bare) {
		t.Fatalf("path/mode-scoped inventory count = %d, want %d (full inventory)", len(scoped), len(bare))
	}
}

// DHF-TEST: keel/requirement-154 (keel/ac-636)
func TestVSIXCommandHelpTopicAndInventoryPath(t *testing.T) {
	stdout, stderr := captureProcessStreams(t, func() {
		if code := run([]string{"--help-json"}); code != 0 {
			t.Fatalf("run --help-json exit = %d, want 0", code)
		}
	})
	if stderr != "" {
		t.Fatalf("run --help-json wrote to stderr: %q", stderr)
	}
	var inventory []struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(stdout), &inventory); err != nil {
		t.Fatalf("parse --help-json: %v\n%s", err, stdout)
	}
	if !inventoryHasPath(inventory, "vsix ci") {
		t.Fatalf("--help-json inventory has no path %q: %+v", "vsix ci", inventory)
	}

	for _, argv := range [][]string{
		{"vsix", "ci", "--help"},
		{"help", "vsix", "ci"},
	} {
		stdout, stderr := captureProcessStreams(t, func() {
			if code := run(argv); code != 0 {
				t.Fatalf("run %v exit = %d, want 0", argv, code)
			}
		})
		if stderr != "" {
			t.Fatalf("run %v stderr = %q, want empty", argv, stderr)
		}
		for _, want := range []string{"vsix ci:", "Run Keel Test Bridge VSIX checks.", "Usage:", "keel-dev vsix ci"} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("run %v help missing %q:\n%s", argv, want, stdout)
			}
		}
		for _, forbidden := range []string{"unknown help topic", "keel-dev is keel's development CLI."} {
			if strings.Contains(stdout, forbidden) {
				t.Fatalf("run %v help included %q:\n%s", argv, forbidden, stdout)
			}
		}
	}
}

// DHF-TEST: keel/requirement-155 (keel/ac-639)
func TestKeelDevHelpWordMatchesHelpFlagForEveryCommandNode(t *testing.T) {
	for _, pair := range []struct {
		name string
		help []string
		flag []string
	}{
		{name: "root", help: []string{"help"}, flag: []string{"--help"}},
	} {
		assertKeelDevHelpParity(t, pair.name, pair.help, pair.flag)
	}

	for _, path := range commandInventoryPaths(t) {
		parts := strings.Fields(path)
		assertKeelDevHelpParity(t, path, append([]string{"help"}, parts...), append(append([]string{}, parts...), "--help"))
	}
}

// DHF-TEST: keel/requirement-155 (keel/ac-640)
func TestKeelDevUnknownHelpTopicFallsBackToNearestNodeAndExitsUsage(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		want      []string
		forbidden []string
	}{
		{
			name: "unknown suffix",
			args: []string{"help", "vsix", "bogus"},
			want: []string{
				`unknown help topic "vsix bogus"`,
				"vsix commands:",
				"keel-dev vsix ci",
			},
			forbidden: []string{
				"keel-dev is keel's development CLI.",
			},
		},
		{
			name: "unknown first token",
			args: []string{"help", "bogus"},
			want: []string{
				`unknown help topic "bogus"`,
				"keel-dev is keel's development CLI.",
				"Commands:",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := captureProcessStreams(t, func() {
				if code := run(tc.args); code != 2 {
					t.Fatalf("run(%v) exit = %d, want 2", tc.args, code)
				}
			})
			if stdout != "" {
				t.Fatalf("run(%v) stdout = %q, want empty", tc.args, stdout)
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr, want) {
					t.Fatalf("run(%v) stderr missing %q:\n%s", tc.args, want, stderr)
				}
			}
			for _, forbidden := range tc.forbidden {
				if strings.Contains(stderr, forbidden) {
					t.Fatalf("run(%v) stderr included %q:\n%s", tc.args, forbidden, stderr)
				}
			}
		})
	}
}

func assertKeelDevHelpParity(t *testing.T, name string, helpArgs, flagArgs []string) {
	t.Helper()
	helpStdout, helpStderr := captureProcessStreams(t, func() {
		if code := run(helpArgs); code != 0 {
			t.Fatalf("%s: run(%v) exit = %d, want 0", name, helpArgs, code)
		}
	})
	flagStdout, flagStderr := captureProcessStreams(t, func() {
		if code := run(flagArgs); code != 0 {
			t.Fatalf("%s: run(%v) exit = %d, want 0", name, flagArgs, code)
		}
	})
	if helpStdout != flagStdout || helpStderr != flagStderr {
		t.Fatalf("%s help mismatch\nhelp stdout:\n%s\nhelp stderr:\n%s\nflag stdout:\n%s\nflag stderr:\n%s",
			name, helpStdout, helpStderr, flagStdout, flagStderr)
	}
}

func commandInventoryPaths(t *testing.T) []string {
	t.Helper()
	encoded, _ := captureProcessStreams(t, func() {
		if code := run([]string{"--help-json"}); code != 0 {
			t.Fatalf("keel-dev --help-json exit = %d, want 0", code)
		}
	})
	var inventory []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(encoded), &inventory); err != nil {
		t.Fatalf("parse command inventory: %v\n%s", err, encoded)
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

// DHF-TEST: keel/requirement-154 (keel/ac-637)
func TestVSIXUnknownVerbIsRejectedByCommandTree(t *testing.T) {
	root := moduleFixture(t)
	t.Chdir(root)

	stdout, stderr := captureProcessStreams(t, func() {
		if code := run([]string{"vsix", "bogus"}); code != 2 {
			t.Fatalf("run vsix bogus exit = %d, want 2", code)
		}
	})
	combined := stdout + stderr
	if strings.Contains(combined, "unknown vsix command") {
		t.Fatalf("vsix bogus was rejected by handler-level verb parsing:\n%s", combined)
	}
	if !strings.Contains(combined, "usage: keel-dev vsix ci") {
		t.Fatalf("vsix bogus output missing namespace usage:\n%s", combined)
	}
}

func inventoryHasPath(inventory []struct {
	Path string `json:"path"`
}, path string) bool {
	for _, cmd := range inventory {
		if cmd.Path == path {
			return true
		}
	}
	return false
}

// DHF-TEST: keel/requirement-100
func TestRunHelpJSONReportsWriteFailure(t *testing.T) {
	// A closed stdout makes the JSON encode write fail; run must surface it as
	// exit 1 rather than a silent success.
	closed, err := os.CreateTemp(t.TempDir(), "closed-stdout")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	if err := closed.Close(); err != nil {
		t.Fatalf("close temp file: %v", err)
	}
	oldStdout, oldStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = closed, closed
	defer func() { os.Stdout, os.Stderr = oldStdout, oldStderr }()

	if code := run([]string{"--help-json"}); code != 1 {
		t.Fatalf("run --help-json with closed stdout exit = %d, want 1", code)
	}
}

// TestRunDirectCIDispatchesThroughLoggerAndGate also pins the inverted
// default: ci declares no payload, so its run output is diagnostics on stderr
// and stdout stays empty (keel/impact_assessment-3 finding S2).
//
// DHF-TEST: keel/requirement-11, keel/requirement-164
func TestRunDirectCIDispatchesThroughLoggerAndGate(t *testing.T) {
	callsFile := stubTools(t, false, false)
	root := moduleFixture(t)
	alignFixtureVersions(t, root)
	t.Chdir(root)

	stdout, stderr := captureProcessStreams(t, func() {
		if code := run([]string{"--no-header", "ci"}); code != 0 {
			t.Fatalf("run ci exit = %d, want 0\ncalls:\n%s", code, calls(t, callsFile))
		}
	})
	if !strings.Contains(stderr, "ci gate green") {
		t.Fatalf("run ci stderr missing success log:\n%s", stderr)
	}
	if stdout != "" {
		t.Fatalf("run ci stdout = %q, want empty: ci declares no payload", stdout)
	}
	got := calls(t, callsFile)
	for _, want := range []string{"go build .", "go test . -coverprofile=", "go tool cover"} {
		if !strings.Contains(got, want) {
			t.Fatalf("run ci calls missing %q:\n%s", want, got)
		}
	}
}

func TestLintNoStdlibLog(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")
	writeFile(t, dir, "bad.go", "package p\n\nimport \"log\"\n\nvar _ = log.Default\n")
	err := runLint(dir, lintFixtureFiles(t, dir))
	if err == nil || !strings.Contains(err.Error(), "no-stdlib-log") {
		t.Fatalf("stdlib log import should fail lint, got %v", err)
	}

	// log/slog is allowed.
	writeFile(t, dir, "bad.go", "package p\n\nimport \"log/slog\"\n\nvar _ = slog.Default\n")
	if err := runLint(dir, lintFixtureFiles(t, dir)); err != nil {
		t.Fatalf("log/slog should pass lint, got %v", err)
	}
}

// DHF-TEST: keel/requirement-85 (keel/ac-453, keel/ac-454, keel/ac-455)
func TestCILintUsesTrackedNonExcludedFiles(t *testing.T) {
	stubTools(t, false, false)
	root := moduleFixture(t)
	alignFixtureVersions(t, root)
	t.Chdir(root)

	if err := os.MkdirAll(filepath.Join(root, "scratchpad", "openbrain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs", "handoffs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, filepath.Join("scratchpad", "openbrain", "go.mod"), "module example.com/scratch\n\ngo 1.25\n")
	writeFile(t, root, filepath.Join("scratchpad", "openbrain", "bad.go"), "package scratch\n\nimport \"log\"\n\nvar _ = log.Default\n")
	writeFile(t, root, filepath.Join("docs", "handoffs", "bad.go"), "package handoffs\n\nimport \"log\"\n\nvar _ = log.Default\n")
	writeFile(t, root, ".stub-git-ls-files", strings.Join([]string{
		"go.mod",
		"VERSION",
		"p.go",
		filepath.ToSlash(filepath.Join("docs", "handoffs", "bad.go")),
		filepath.ToSlash(filepath.Join("vsix", "package.json")),
	}, "\x00")+"\x00")

	stdout, stderr := captureProcessStreams(t, func() {
		if code := run([]string{"--no-header", "ci"}); code != 0 {
			t.Fatalf("ci with untracked and excluded lint offenders exit = %d, want 0", code)
		}
	})
	if !strings.Contains(stderr, "ci gate green") || stdout != "" {
		t.Fatalf("ci with untracked and excluded lint offenders stdout=%q stderr=%q, want green log on stderr and empty stdout", stdout, stderr)
	}

	writeFile(t, root, "tracked_bad.go", "package p\n\nimport \"log\"\n\nvar _ = log.Default\n")
	writeFile(t, root, ".stub-git-ls-files", strings.Join([]string{
		"go.mod",
		"VERSION",
		"p.go",
		"tracked_bad.go",
		filepath.ToSlash(filepath.Join("vsix", "package.json")),
	}, "\x00")+"\x00")

	stdout, stderr = captureProcessStreams(t, func() {
		if code := run([]string{"--no-header", "ci"}); code == 0 {
			t.Fatal("ci with tracked lint offender exit = 0, want non-zero")
		}
	})
	if !strings.Contains(stdout+stderr, "no-stdlib-log") || !strings.Contains(stdout+stderr, "tracked_bad.go") {
		t.Fatalf("tracked lint offender should fail with no-stdlib-log, stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestLintNoRawFmtOutput(t *testing.T) {
	dir := t.TempDir()
	keeldev := filepath.Join(dir, "cmd", "keel-dev")
	if err := os.MkdirAll(keeldev, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")
	writeFile(t, keeldev, "out.go",
		"package main\n\nimport \"fmt\"\n\nfunc x() { fmt.Println(\"run output\") }\n")
	err := runLint(dir, lintFixtureFiles(t, dir))
	if err == nil || !strings.Contains(err.Error(), "no-raw-fmt-output") {
		t.Fatalf("raw fmt output in keel-dev should fail lint, got %v", err)
	}

	// fmt.Sprintf constructs a value — allowed.
	writeFile(t, keeldev, "out.go",
		"package main\n\nimport \"fmt\"\n\nvar _ = fmt.Sprintf(\"x\")\n")
	if err := runLint(dir, lintFixtureFiles(t, dir)); err != nil {
		t.Fatalf("fmt.Sprintf should pass lint, got %v", err)
	}
}

// DHF-TEST: keel/requirement-15
func TestLintNoRawFmtOutputScansLibrarySurface(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")
	for _, sub := range []string{"log", "exec"} {
		pkgDir := filepath.Join(dir, sub)
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, pkgDir, "out.go",
			"package "+strings.ReplaceAll(sub, "-", "")+"\n\nimport \"fmt\"\n\nfunc x() { fmt.Println(\"diagnostic bypass\") }\n")
		err := runLint(dir, lintFixtureFiles(t, dir))
		if err == nil || !strings.Contains(err.Error(), "no-raw-fmt-output") || !strings.Contains(err.Error(), sub+"/out.go") {
			t.Fatalf("raw fmt output in %s should fail lint with package path, got %v", sub, err)
		}
		writeFile(t, pkgDir, "out.go", "package "+strings.ReplaceAll(sub, "-", "")+"\n\nfunc x() {}\n")
	}
}

// TestLintNoRawStdoutStream proves the ac-36 policy flags os.Stdout/os.Stderr
// references outside the main.go allowlist and names the offending function.
func TestLintNoRawStdoutStream(t *testing.T) {
	dir := t.TempDir()
	keeldev := filepath.Join(dir, "cmd", "keel-dev")
	if err := os.MkdirAll(keeldev, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")
	writeFile(t, keeldev, "stream.go",
		"package main\n\nimport (\n\t\"io\"\n\t\"os\"\n)\n\nfunc handOff() io.Writer { return os.Stdout }\n")
	err := runLint(dir, lintFixtureFiles(t, dir))
	if err == nil || !strings.Contains(err.Error(), "no-raw-stdout-stream") || !strings.Contains(err.Error(), "handOff") {
		t.Fatalf("raw stdout handoff should fail lint naming the function, got %v", err)
	}

	// The same reference inside an allowlisted main.go function passes.
	writeFile(t, keeldev, "stream.go",
		"package main\n\nimport \"io\"\n\nvar _ io.Writer\n")
	writeFile(t, keeldev, "main.go",
		"package main\n\nimport (\n\t\"io\"\n\t\"os\"\n)\n\nfunc newPayloadStream() io.Writer { return os.Stdout }\n")
	if err := runLint(dir, lintFixtureFiles(t, dir)); err != nil {
		t.Fatalf("allowlisted os.Stdout in newPayloadStream should pass, got %v", err)
	}
}

// DHF-TEST: keel/requirement-77
func TestLintRejectsRetiredDesiredStateVocabulary(t *testing.T) {
	dir := t.TempDir()
	keeldev := filepath.Join(dir, "cmd", "keel-dev")
	if err := os.MkdirAll(keeldev, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")
	retiredType := string([]byte{83, 101, 116, 117, 112, 80, 108, 97, 110})
	writeFile(t, keeldev, "desired_state.go", "package main\n\ntype "+retiredType+" struct{}\n")

	err := runLint(dir, lintFixtureFiles(t, dir))
	if err == nil || !strings.Contains(err.Error(), "no-retired-desired-state-vocabulary") || !strings.Contains(err.Error(), filepath.Join("cmd", "keel-dev", "desired_state.go")) {
		t.Fatalf("retired desired-state vocabulary should fail lint naming the file, got %v", err)
	}
}

// DHF-TEST: keel/requirement-77
func TestLintRejectsRetiredDesiredStateVocabularyInVSIXJavaScript(t *testing.T) {
	dir := t.TempDir()
	fixtures := filepath.Join(dir, "vsix", "src", "test", "fixtures")
	if err := os.MkdirAll(fixtures, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")
	retiredWireLabel := string([]byte{115, 101, 116, 117, 112, 45, 112, 108, 97, 110})
	writeFile(t, fixtures, "fake-adapter.js", "const documentType = '"+retiredWireLabel+"';\n")

	err := runLint(dir, lintFixtureFiles(t, dir))
	if err == nil || !strings.Contains(err.Error(), "no-retired-desired-state-vocabulary") || !strings.Contains(err.Error(), filepath.Join("vsix", "src", "test", "fixtures", "fake-adapter.js")) {
		t.Fatalf("retired desired-state vocabulary in VSIX JavaScript should fail lint naming the file, got %v", err)
	}
}

// DHF-TEST: keel/requirement-77
func TestLintRejectsRetiredDesiredStateVocabularyInVSIXTypeScriptTests(t *testing.T) {
	dir := t.TempDir()
	suite := filepath.Join(dir, "vsix", "src", "test", "suite")
	if err := os.MkdirAll(suite, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")
	retiredType := string([]byte{83, 101, 116, 117, 112, 80, 108, 97, 110})
	writeFile(t, suite, "extension.test.ts", "const doc = { kind: '"+retiredType+"' };\n")

	err := runLint(dir, lintFixtureFiles(t, dir))
	if err == nil || !strings.Contains(err.Error(), "no-retired-desired-state-vocabulary") || !strings.Contains(err.Error(), filepath.Join("vsix", "src", "test", "suite", "extension.test.ts")) {
		t.Fatalf("retired desired-state vocabulary in VSIX TypeScript test file should fail lint naming the file, got %v", err)
	}
}

// TestLintBoundsDesiredStateGroupLabelOccurrences proves the ac-479 policy:
// keel/testbridge may not mention the display label at all, and a consumer
// surface may state it once — a second occurrence is the duplication that leaves
// a rename with no single correct site.
//
// DHF-TEST: keel/requirement-126
func TestLintBoundsDesiredStateGroupLabelOccurrences(t *testing.T) {
	// Built from bytes: this file sits inside a budgeted surface, so a literal
	// here would be an occurrence of the very string under test.
	label := string([]byte{66, 32, 45, 32, 68, 101, 115, 105, 114, 101, 100, 32, 83, 116, 97, 116, 101})
	dir := t.TempDir()
	bridge := filepath.Join(dir, "testbridge")
	keeldev := filepath.Join(dir, "cmd", "keel-dev")
	for _, sub := range []string{bridge, keeldev} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, dir, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")

	// One emit site in a consumer surface is within budget.
	writeFile(t, keeldev, "vscode.go", "package main\n\nconst groupLabel = \""+label+"\"\n")
	if err := runLint(dir, lintFixtureFiles(t, dir)); err != nil {
		t.Fatalf("a single consumer emit site should pass, got %v", err)
	}

	// Derivation may not name it at all.
	writeFile(t, bridge, "testbridge.go", "package testbridge\n\nfunc match(l string) bool { return l == \""+label+"\" }\n")
	err := runLint(dir, lintFixtureFiles(t, dir))
	if err == nil || !strings.Contains(err.Error(), "no-desired-state-label-coupling") || !strings.Contains(err.Error(), filepath.Join("testbridge", "testbridge.go")) {
		t.Fatalf("the label in derivation should fail lint naming the file, got %v", err)
	}

	// A second consumer occurrence is over budget and names both sites.
	writeFile(t, bridge, "testbridge.go", "package testbridge\n\nfunc match(string) bool { return false }\n")
	writeFile(t, keeldev, "vscode_test.go", "package main\n\nconst wantLabel = \""+label+"\"\n")
	err = runLint(dir, lintFixtureFiles(t, dir))
	if err == nil || !strings.Contains(err.Error(), "no-desired-state-label-coupling") ||
		!strings.Contains(err.Error(), filepath.Join("cmd", "keel-dev", "vscode.go")) ||
		!strings.Contains(err.Error(), filepath.Join("cmd", "keel-dev", "vscode_test.go")) {
		t.Fatalf("a duplicated consumer label should fail lint naming both sites, got %v", err)
	}
}

// TestCoverageFloorFails proves the ac-37 gate rejects a total below the floor.
func TestCoverageFloorFails(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "go", `
case "$1 $2" in
  "tool cover") echo "total:	(statements)	10.0%" ;;
esac
exit 0`)
	stubTrackedGoFiles(t, bin, callsFile, "p.go")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	err := runTestWithCoverage(context.Background(), discardLogger(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "below the 90.0% floor") {
		t.Fatalf("want coverage-floor failure, got %v", err)
	}
}

// TestCoverageUsesAllPackageDenominator proves every tracked package — root,
// nested, and test-only — is both under test and in the -coverpkg denominator,
// while excluded and toolchain-skipped directories are in neither.
//
// DHF-TEST: keel/requirement-12, keel/requirement-85 (keel/ac-666)
func TestCoverageUsesAllPackageDenominator(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "go", `
case "$1 $2" in
  "tool cover") echo "total:	(statements)	92.0%" ;;
esac
exit 0`)
	stubTrackedGoFiles(t, bin, callsFile,
		"go.mod", "root.go", "a/a.go", "a/b/b.go", "only/only_test.go",
		"docs/handoffs/h.go", "a/testdata/fixture.go", "_skip/s.go", ".hidden/h.go", "README.md")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if err := runTestWithCoverage(context.Background(), discardLogger(), t.TempDir()); err != nil {
		t.Fatalf("coverage run failed: %v", err)
	}
	got := calls(t, callsFile)
	if !strings.Contains(got, "go test . ./a ./a/b ./only -coverprofile=") || !strings.Contains(got, "-coverpkg=.,./a,./a/b,./only\n") {
		t.Fatalf("coverage gate must test and cover exactly the tracked packages; calls:\n%s", got)
	}
}

// DHF-TEST: keel/requirement-85 (keel/ac-666)
func TestCoverageRefusesACheckoutWithNoTrackedGoPackage(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "go", "exit 0")
	stubTrackedGoFiles(t, bin, callsFile, "README.md")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	err := runTestWithCoverage(context.Background(), discardLogger(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no git-tracked Go package") {
		t.Fatalf("empty tracked package set err = %v, want refusal", err)
	}
	if strings.Contains(calls(t, callsFile), "go test") {
		t.Fatalf("no go test may run on an empty package set; calls:\n%s", calls(t, callsFile))
	}
}

func TestParseCoverageTotal(t *testing.T) {
	if _, err := parseCoverageTotal("garbage\n"); err == nil {
		t.Error("missing total line should error")
	}
	if _, err := parseCoverageTotal("total:\t(statements)\tnot-a-number%\n"); err == nil {
		t.Error("unparseable percentage should error")
	}
	got, err := parseCoverageTotal("foo 1%\ntotal:\t(statements)\t88.7%\n")
	if err != nil || got != 88.7 {
		t.Errorf("parse = %v, %v; want 88.7, nil", got, err)
	}
}

// DHF-TEST: keel/requirement-22, keel/requirement-118 (keel/ac-452)
func TestLogCoreDependencyQuarantineRejectsOpenTelemetryReachability(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "go", `
case "$1 $2 $3" in
  "list -deps ./log") printf '%s\n' "errors" "log/slog" "`+modulePath+`/log" "go.opentelemetry.io/otel/sdk/log" ;;
esac
exit 0`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "log"), 0o755); err != nil {
		t.Fatal(err)
	}

	err := runLogCoreDependencyQuarantine(context.Background(), discardLogger(), dir)
	if err == nil || !strings.Contains(err.Error(), "core dependency quarantine failed") || !strings.Contains(err.Error(), "go.opentelemetry.io/otel/sdk/log") {
		t.Fatalf("want OTel dependency quarantine failure, got %v", err)
	}
}

// DHF-TEST: keel/requirement-118 (keel/ac-452)
func TestCoreDependencyQuarantineRejectsYAMLReachability(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "go", `
case "$1 $2 $3" in
  "list -deps ./log") printf '%s\n' "errors" "log/slog" "`+modulePath+`/log" ;;
  "list -deps ./exec") printf '%s\n' "errors" "log/slog" "`+modulePath+`/exec" "gopkg.in/yaml.v3" ;;
esac
exit 0`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "exec"), 0o755); err != nil {
		t.Fatal(err)
	}

	err := runLogCoreDependencyQuarantine(context.Background(), discardLogger(), dir)
	if err == nil || !strings.Contains(err.Error(), "./exec") || !strings.Contains(err.Error(), "YAML package") {
		t.Fatalf("want YAML dependency quarantine failure for ./exec, got %v", err)
	}
}

// DHF-TEST: keel/requirement-22, keel/requirement-118 (keel/ac-452)
func TestLogCoreDependencyQuarantineAllowsStdlibAndOwnModule(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "go", `
case "$1 $2 $3" in
  "list -deps ./log") printf '%s\n' "errors" "log/slog" "`+modulePath+`/log" ;;
  "list -deps ./exec") printf '%s\n' "errors" "log/slog" "`+modulePath+`/exec" ;;
esac
exit 0`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "exec"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := runLogCoreDependencyQuarantine(context.Background(), discardLogger(), dir); err != nil {
		t.Fatalf("stdlib and own-module deps should pass, got %v", err)
	}
}

// TestLintSelf holds keel's own tree to its own lint policies.
func TestLintSelf(t *testing.T) {
	root, err := findModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadKeelDevConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	files, err := trackedLintFiles(context.Background(), discardLogger(), root, cfg.Gate.Excludes)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("tracked lint file set is empty")
	}
	if err := runLint(root, files); err != nil {
		t.Fatalf("keel fails its own lint:\n%v", err)
	}
}

// DHF-TEST: keel/requirement-27
func TestBuildToolingCoversAdmittedBinaries(t *testing.T) {
	root, err := findModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}

	justfile, err := os.ReadFile(filepath.Join(root, "Justfile"))
	if err != nil {
		t.Fatal(err)
	}
	setupRepo, err := os.ReadFile(filepath.Join(root, "scripts", "setup_repo.sh"))
	if err != nil {
		t.Fatal(err)
	}

	for _, src := range []struct {
		name string
		body string
	}{
		{name: "Justfile", body: string(justfile)},
		{name: "scripts/setup_repo.sh", body: string(setupRepo)},
	} {
		for _, want := range []string{
			"-o bin/keel-dev ./cmd/keel-dev",
			"-o bin/keel-demo ./cmd/keel-demo",
			"-o bin/keel-demo-dev ./cmd/keel-demo-dev",
		} {
			if !strings.Contains(src.body, want) {
				t.Fatalf("%s missing admitted binary build command %q", src.name, want)
			}
		}
		// DHF-REQ: keel/requirement-110 (keel/ac-690) — every artifact build path
		// stamps the commit-count build number so --version renders 4-part.
		for _, want := range []string{
			"-X github.com/david-aggeler/keel.BuildNumber=",
			"git rev-list --count HEAD",
		} {
			if !strings.Contains(src.body, want) {
				t.Fatalf("%s missing build-number stamp %q", src.name, want)
			}
		}
	}
	for _, want := range []string{"./bin/keel-dev", "./bin/keel-demo", "./bin/keel-demo-dev"} {
		if !strings.Contains(string(setupRepo), want) {
			t.Fatalf("scripts/setup_repo.sh completion message missing %s", want)
		}
	}
}

func TestRunRejectsUnknownFlagAndExtraArgs(t *testing.T) {
	if code := run([]string{"ci", "--jsn"}); code != 2 {
		t.Fatalf("unknown flag should exit 2, got %d", code)
	}
	if code := run([]string{"ci", "--mode", "bogus"}); code != 2 {
		t.Fatalf("unknown mode should exit 2, got %d", code)
	}
	if code := run([]string{"ci", "extra"}); code != 2 {
		t.Fatalf("ci with an argument should exit 2, got %d", code)
	}
}

// TestRunDispatch covers the verb dispatch and exit-code contract end to end
// (help, missing verb, unknown verb, arg-count refusals, and a verify run
// against the stub toolchain — flags accepted after the verb per ac-34).
func TestRunDispatch(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want int
	}{
		{"no args", nil, 2},
		{"help verb", []string{"help"}, 0},
		{"help flag", []string{"--help"}, 0},
		{"unknown verb", []string{"frobnicate"}, 2},
		{"release missing arg", []string{"release"}, 2},
		{"release two args", []string{"release", "v1.0.0", "v2.0.0"}, 2},
		{"verify missing arg", []string{"verify"}, 2},
		{"verify bad version", []string{"verify", "not-semver"}, 1},
	}
	for _, c := range cases {
		if got := run(c.argv); got != c.want {
			t.Errorf("%s: run(%v) = %d, want %d", c.name, c.argv, got, c.want)
		}
	}
}

// DHF-TEST: keel/requirement-21
func TestKeelDevUsesGeneratedCommandTreeHelp(t *testing.T) {
	tree := commandTree()

	for _, path := range [][]string{
		{"ci"},
		{"release"},
		{"verify"},
	} {
		got, _ := captureProcessStreams(t, func() {
			if code := run(append([]string{"help"}, path...)); code != 0 {
				t.Fatalf("keel-dev help %s exit = %d, want 0", strings.Join(path, " "), code)
			}
		})
		node, _, ok := tree.Find(path)
		if !ok {
			t.Fatalf("topic %v not found in the command tree", path)
		}
		heading := strings.Join(path, " ") + ":"
		if len(node.Subcommands) > 0 {
			heading = strings.Join(path, " ") + " commands:"
		}
		if !strings.Contains(got, heading) {
			t.Fatalf("topic %v missing generated heading %q:\n%s", path, heading, got)
		}
		if !strings.Contains(got, "keel-dev "+strings.Join(path, " ")) {
			t.Fatalf("topic %v missing generated usage:\n%s", path, got)
		}
	}

	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"const usage", "switch verb"} {
		if strings.Contains(string(src), forbidden) {
			t.Fatalf("keel-dev migrated help/dispatch must not contain %q", forbidden)
		}
	}
}

// DHF-TEST: keel/requirement-155 (keel/ac-639)
func TestFirstPartyMainsDoNotRouteHelpTopicsByHand(t *testing.T) {
	for _, path := range []string{
		"main.go",
		filepath.Join("..", "keel-demo", "main.go"),
		filepath.Join("..", "keel-demo-dev", "main.go"),
	} {
		t.Run(path, func(t *testing.T) {
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			for _, forbidden := range []string{
				`words[0] == "help"`,
				`RenderTopicHelp(os.Stderr`,
			} {
				if strings.Contains(string(src), forbidden) {
					t.Fatalf("%s still contains consumer-side help routing %q", path, forbidden)
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-57
func TestKeelDevHelpAllRendersFullCommandTreeAndExitsZero(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "keel-dev")
	build := exec.Command("go", "build", "-o", exe, ".")
	var buildOut bytes.Buffer
	build.Stdout = &buildOut
	build.Stderr = &buildOut
	if err := build.Run(); err != nil {
		t.Fatalf("go build failed: %v\noutput:\n%s", err, buildOut.String())
	}

	cmd := exec.Command(exe, "--help-all")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("keel-dev --help-all failed: %v\noutput:\n%s", err, out.String())
	}

	got := out.String()
	assertCompositeHelpHeader(t, "keel-dev", got)
	for _, want := range []string{
		"keel-dev is keel's development CLI.",
		"--help-all",
		"\nkeel-dev ci\n",
		"\nkeel-dev release\n",
		"\nkeel-dev test-bridge\n",
		"\nkeel-dev vsix\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("keel-dev --help-all missing %q\noutput:\n%s", want, got)
		}
	}
	if strings.Contains(got, "keel-dev ci\n\nkeel-dev ci") {
		t.Fatalf("keel-dev --help-all appears to duplicate ci help\noutput:\n%s", got)
	}
}

// assertCompositeHelpHeader checks keel/ac-722 on a built binary's --help-all
// dump: the Header help edition frames "<program> v<version>" on lines 1-3 and
// the identity line occurs exactly once.
func assertCompositeHelpHeader(t *testing.T, program, got string) {
	t.Helper()
	lines := strings.Split(got, "\n")
	rule := strings.Repeat("=", logging.BannerWidth)
	if len(lines) < 3 || lines[0] != rule || !strings.HasPrefix(lines[1], program+" v") || lines[2] != rule {
		t.Fatalf("%s --help-all does not open with the Header help edition\noutput:\n%s", program, got)
	}
	n := 0
	for _, line := range lines {
		if line == lines[1] {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%s --help-all identity line %q occurs %d times, want 1\noutput:\n%s", program, lines[1], n, got)
	}
}

// DHF-TEST: keel/requirement-110
func TestVersionStringUsesRootVersionFile(t *testing.T) {
	want := rootVersionSemver(t)
	if got := versionString(); !strings.HasPrefix(got, want) {
		t.Fatalf("versionString() = %q, want prefix %q", got, want)
	}
}

// DHF-TEST: keel/requirement-18
func TestExitForMapsUsageChildAndGenericErrors(t *testing.T) {
	if got := exitFor(discardLogger(), cli.NewUsageError("bad args")); got != 2 {
		t.Fatalf("usage error exit = %d, want 2", got)
	}

	err := exec.Command("sh", "-c", "exit 7").Run()
	if err == nil {
		t.Fatal("stub command succeeded; want exit error")
	}
	if got := exitFor(discardLogger(), err); got != 7 {
		t.Fatalf("child exit error exit = %d, want 7", got)
	}

	if got := exitFor(discardLogger(), os.ErrInvalid); got != 1 {
		t.Fatalf("generic error exit = %d, want 1", got)
	}
}

// TestRunVerifyVerbHappyPath drives the whole CLI surface (flag after verb,
// three-sink logger, module root resolution) with a stub go on PATH.
func TestRunVerifyVerbHappyPath(t *testing.T) {
	stubTools(t, false, false)
	if code := run([]string{"verify", "v9.9.9", "--mode", "json"}); code != 0 {
		t.Fatalf("verify verb = %d, want 0", code)
	}
}
