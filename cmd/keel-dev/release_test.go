package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func withVSIXRuntimeLibraryResolver(t *testing.T, resolver func(context.Context, *slog.Logger, string) bool) {
	t.Helper()
	original := vsixRuntimeLibraryResolved
	vsixRuntimeLibraryResolved = resolver
	t.Cleanup(func() {
		vsixRuntimeLibraryResolved = original
	})
}

// stubTools builds a bin directory of fake git/gh/go/gofmt executables and
// prepends it to PATH for the test. Each stub appends its argv to calls.log and
// obeys per-command behavior baked into the script, so the whole release loop
// runs hermetically — no network, no real tags, no gh.
func stubTools(t *testing.T, dirtyTree bool, tagExists bool) (callsFile string) {
	t.Helper()
	bin := t.TempDir()
	callsFile = filepath.Join(bin, "calls.log")

	gitStatus := ""
	if dirtyTree {
		gitStatus = ` M dirty.go`
	}
	gitTagList := ""
	if tagExists {
		gitTagList = "v9.9.9"
	}

	stub(t, bin, callsFile, "git", `
case "$*" in
  "ls-files -z") if [ -f .stub-git-ls-files ]; then cat .stub-git-ls-files; fi ;;
  "status --porcelain") printf '%s' '`+gitStatus+`' ;;
  "status --porcelain -- vsix/package.json") printf '%s' ' M vsix/package.json' ;;
  "tag --list"*) printf '%s' '`+gitTagList+`' ;;
esac
exit 0`)
	stub(t, bin, callsFile, "gh", "exit 0")
	stub(t, bin, callsFile, "gofmt", "exit 0")
	stub(t, bin, callsFile, "go", `
case "$1 $2" in
  "list -deps") echo "errors"; echo "log/slog"; echo "`+modulePath+`/log" ;;
  "tool cover") echo "total:	(statements)	92.0%" ;;
esac
exit 0`)

	// Static-tool battery stubs: the version gate (keel/ac-42) probes each
	// tool's --version, so the stubs must echo the pinned version substring and
	// otherwise exit 0. deadcode is presence-only (no --version probe).
	stub(t, bin, callsFile, "golangci-lint", `
case "$1" in
  --version) echo "golangci-lint has version 2.16.0" ;;
esac
exit 0`)
	stub(t, bin, callsFile, "govulncheck", `
case "$1" in
  --version) echo "Scanner: govulncheck@v1.11.0" ;;
esac
exit 0`)
	stub(t, bin, callsFile, "cspell", `
case "$1" in
  --version) echo "10.7.0" ;;
esac
exit 0`)
	stub(t, bin, callsFile, "deadcode", "exit 0")
	// gitleaks is presence-only (no --version probe); a clean scan exits 0.
	stub(t, bin, callsFile, "gitleaks", "exit 0")
	stub(t, bin, callsFile, "node", `
case "$1" in
  --version) echo "v22.0.0" ;;
esac
exit 0`)
	stub(t, bin, callsFile, "pnpm", `
case "$*" in
  "--dir "*" run ci")
    package_dir=$2
    mkdir -p "$package_dir/.vscode-test/coverage"
    cat > "$package_dir/.vscode-test/coverage/coverage-summary.json" <<'JSON'
{"total":{"statements":{"total":100,"covered":91,"skipped":0,"pct":91.0}},"/tmp/keel/vsix/src/extension.ts":{"statements":{"total":100,"covered":91,"skipped":0,"pct":91.0}}}
JSON
    ;;
  "--dir "*" run package:vsix")
    package_dir=$2
    version=$(sed -n 's/.*"version": "\([^"]*\)".*/\1/p' "$package_dir/package.json" | head -1)
    mkdir -p "$package_dir/../bin"
    touch "$package_dir/../bin/keel-test-bridge-$version.vsix"
    ;;
esac
exit 0`)
	stub(t, bin, callsFile, "xvfb-run", "exit 0")

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	seedStubToolCache(t, bin)
	withVSIXRuntimeLibraryResolver(t, func(context.Context, *slog.Logger, string) bool { return true })
	return callsFile
}

// seedStubToolCache points the version-keyed gate-tool cache at a temp dir and
// fills it with the same stub binaries the PATH stubs use. Gate tools resolve
// from that cache rather than PATH (keel/ac-465), so a stubbed gate run must
// stub the cache entries too — otherwise the run would try to install the real
// tools and stop being hermetic.
func seedStubToolCache(t *testing.T, bin string) {
	t.Helper()
	cache := t.TempDir()
	t.Setenv(toolCacheEnv, cache)
	for name, pin := range defaultKeelDevConfig().toolPins() {
		if pin.install.method != toolInstallGo {
			continue
		}
		script, err := os.ReadFile(filepath.Join(bin, name))
		if err != nil {
			continue // this fixture does not stub that tool
		}
		dir := filepath.Join(cache, name, pin.install.version)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), script, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func stub(t *testing.T, bin, callsFile, name, body string) {
	t.Helper()
	script := "#!/bin/sh\necho \"" + name + " $*\" >> " + callsFile + "\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func calls(t *testing.T, callsFile string) string {
	t.Helper()
	data, err := os.ReadFile(callsFile)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// moduleFixture writes a minimal keel-shaped module that passes the in-process
// gate steps (lint scans, coverage parse is stubbed via the fake go).
func moduleFixture(t *testing.T) string {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module "+modulePath+"\n\ngo 1.25\n")
	writeFile(t, dir, "VERSION", "9.9.9\n")
	// One is anchored so the fixture passes no-unconsumed-export (keel/ac-1106).
	writeFile(t, dir, "p.go", "package p\n\n// One returns 1.\n// DHF-REQ: keel/requirement-1\nfunc One() int {\n\treturn 1\n}\n")
	writeFile(t, dir, ".stub-git-ls-files", "go.mod\x00VERSION\x00p.go\x00vsix/package.json\x00vsix/SUPPORTED_VSCODE.md\x00")
	if err := os.MkdirAll(filepath.Join(dir, "vsix", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The VSIX gate pins protocol.ts to the embedded schemas, so the fixture
	// carries the committed declarations rather than a stub of them.
	writeFile(t, dir, filepath.Join("vsix", "src", "protocol.ts"), committedProtocolSource(t))
	writeFile(t, dir, filepath.Join("vsix", "package.json"),
		"{\n  \"name\": \"keel-test-bridge\",\n  \"version\": \"0.0.0\",\n  \"engines\": {\n    \"vscode\": \"^1.125.0\"\n  },\n  \"scripts\": {\n    \"package:vsix\": \"true\",\n    \"ci\": \"true\",\n    \"test:coverage\": \"true\"\n  },\n  \"devDependencies\": {\n    \"@types/node\": \"^22.20.1\",\n    \"@types/vscode\": \"1.102.0\",\n    \"typescript\": \"^5.9.3\"\n  }\n}\n")
	writeFile(t, dir, filepath.Join("vsix", "SUPPORTED_VSCODE.md"),
		"# Keel Test Bridge Supported VS Code\n\nMinimum supported VS Code: ^1.125.0\nVS Code runtime Node major: 24\nVS Code runtime Node major source: VS Code 1.125.0 ships Electron 42.3.0 with Node.js 24.15.0 — https://github.com/ewanharris/vscode-versions\n\nReason: fixture\n\nDependency hold notes:\n\n- `@types/vscode` is held at `1.102.0` (current: `1.150.0`).\n  Reason: it must not describe APIs above the declared VS Code engine floor.\n  Release condition: `keel/change_request-180` raises it to the declared floor.\n- `@types/node` is held at `22.20.1` (current: `26.6.12`).\n  Reason: it must not describe a Node runtime above the VS Code release named by the declared floor.\n  Release condition: `keel/change_request-180` completes the coupled VSIX toolchain update.\n- `typescript` is held at `5.9.3` (current: `7.0.2`).\n  Reason: TypeScript 7 cannot compile this workspace against the old Node type line.\n  Release condition: `keel/change_request-180` moves the type packages and TypeScript together.\n")
	return dir
}

// TestRunReleaseHappyPath drives the full release loop against stubs: preflight
// -> annotated tag -> push -> gh release -> anonymous-fetch verification, and
// asserts the mutating commands ran in order after the preflight (keel/ac-22).
func TestRunReleaseHappyPath(t *testing.T) {
	callsFile := stubTools(t, false, false)
	dir := moduleFixture(t)

	if err := runRelease(context.Background(), discardLogger(), dir, "v9.9.9"); err != nil {
		t.Fatalf("happy-path release failed: %v", err)
	}

	got := calls(t, callsFile)
	for _, want := range []string{
		"git status --porcelain",
		"git tag --list v9.9.9",
		"pnpm --dir " + filepath.Join(dir, "vsix") + " run ci",
		"pnpm --dir " + filepath.Join(dir, "vsix") + " run package:vsix",
		"git tag -a v9.9.9 -m keel v9.9.9",
		"git push origin v9.9.9",
		"git push origin HEAD",
		"gh release create v9.9.9 --title keel v9.9.9 --generate-notes " + filepath.Join(dir, "bin", "keel-test-bridge-9.9.9.vsix"),
		"go get github.com/david-aggeler/keel@v9.9.9",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected call %q; calls:\n%s", want, got)
		}
	}
	if strings.Index(got, "git tag -a") < strings.Index(got, "git status --porcelain") {
		t.Error("tag created before preflight")
	}
	if strings.Index(got, "git tag -a") < strings.Index(got, "pnpm --dir") {
		t.Error("tag created before VSIX preflight/package")
	}
	pkg, err := os.ReadFile(filepath.Join(dir, "vsix", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pkg), `"version": "9.9.9"`) {
		t.Fatalf("release did not stamp vsix package version:\n%s", pkg)
	}
}

// TestRunReleaseCommitsVSIXStampBeforeTag pins the one-version invariant: the
// stamped vsix/package.json is committed before the annotated tag is created,
// so the tag's tree carries the same version as the built release asset. A
// stamp left dirty in the worktree would let the tag point at the previous
// committed version while the GitHub asset says X.Y.Z.
//
// DHF-TEST: keel/requirement-40
func TestRunReleaseCommitsVSIXStampBeforeTag(t *testing.T) {
	callsFile := stubTools(t, false, false)
	dir := moduleFixture(t)

	if err := runRelease(context.Background(), discardLogger(), dir, "v9.9.9"); err != nil {
		t.Fatalf("happy-path release failed: %v", err)
	}

	got := calls(t, callsFile)
	add := strings.Index(got, "git add -- "+filepath.Join("vsix", "package.json"))
	commit := strings.Index(got, "git commit -m keel v9.9.9: stamp VSIX version")
	tag := strings.Index(got, "git tag -a v9.9.9")
	if add == -1 {
		t.Fatalf("stamped vsix/package.json was never staged; calls:\n%s", got)
	}
	if commit == -1 {
		t.Fatalf("stamped vsix/package.json was never committed; calls:\n%s", got)
	}
	if tag == -1 {
		t.Fatalf("no annotated tag created; calls:\n%s", got)
	}
	if !(add < commit && commit < tag) {
		t.Fatalf("one-version invariant broken: want add < commit < tag, got add=%d commit=%d tag=%d; calls:\n%s",
			add, commit, tag, got)
	}
}

// TestRunReleaseStampsVSIXVersionBeforeGates proves the release path validates
// the same stamped tree it will tag: a VERSION-bumped checkout with an old
// vsix/package.json must still reach the VSIX gate with the manifest already
// stamped to X.Y.Z.
//
// DHF-TEST: keel/requirement-112, keel/requirement-9
func TestRunReleaseStampsVSIXVersionBeforeGates(t *testing.T) {
	callsFile := stubTools(t, false, false)
	bin := filepath.Dir(callsFile)
	stub(t, bin, callsFile, "pnpm", `
case "$*" in
  "--dir "*" run ci")
    package_dir=$2
    version=$(sed -n 's/.*"version": "\([^"]*\)".*/\1/p' "$package_dir/package.json" | head -1)
    if [ "$version" != "9.9.9" ]; then
      printf 'VSIX gate saw unstamped manifest version %s\n' "$version" >&2
      exit 8
    fi
    mkdir -p "$package_dir/.vscode-test/coverage"
    cat > "$package_dir/.vscode-test/coverage/coverage-summary.json" <<'JSON'
{"total":{"statements":{"total":100,"covered":91,"skipped":0,"pct":91.0}},"/tmp/keel/vsix/src/extension.ts":{"statements":{"total":100,"covered":91,"skipped":0,"pct":91.0}}}
JSON
    ;;
  "--dir "*" run package:vsix")
    package_dir=$2
    version=$(sed -n 's/.*"version": "\([^"]*\)".*/\1/p' "$package_dir/package.json" | head -1)
    mkdir -p "$package_dir/../bin"
    touch "$package_dir/../bin/keel-test-bridge-$version.vsix"
    ;;
esac
exit 0`)
	dir := moduleFixture(t)

	if err := runRelease(context.Background(), discardLogger(), dir, "v9.9.9"); err != nil {
		t.Fatalf("release with unstamped starting VSIX manifest failed: %v\ncalls:\n%s", err, calls(t, callsFile))
	}
	got := calls(t, callsFile)
	commit := strings.Index(got, "git commit -m keel v9.9.9: stamp VSIX version")
	vsixGate := strings.Index(got, "pnpm --dir "+filepath.Join(dir, "vsix")+" run ci")
	if commit == -1 || vsixGate == -1 || commit > vsixGate {
		t.Fatalf("VSIX stamp commit must happen before VSIX gate, got commit=%d gate=%d; calls:\n%s", commit, vsixGate, got)
	}
}

// TestCommitVSIXStampSkipsWhenAlreadyCommitted pins the no-op branch: when the
// committed manifest already carries the target version (re-run after a
// mid-release failure), commitVSIXStamp neither stages nor commits.
//
// DHF-TEST: keel/requirement-40
func TestCommitVSIXStampSkipsWhenAlreadyCommitted(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "git", "exit 0") // path-scoped status prints nothing: clean
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if err := commitVSIXStamp(context.Background(), discardLogger(), t.TempDir(), "v9.9.9"); err != nil {
		t.Fatalf("commitVSIXStamp no-op path failed: %v", err)
	}
	got := calls(t, callsFile)
	if strings.Contains(got, "git add") || strings.Contains(got, "git commit") {
		t.Fatalf("already-committed stamp still staged/committed:\n%s", got)
	}
}

// DHF-TEST: keel/requirement-76, keel/requirement-119 (keel/ac-749)
func TestRunVSIXGateIncludesPackagedE2ELane(t *testing.T) {
	callsFile := stubTools(t, false, false)
	dir := moduleFixture(t)

	if err := runVSIXGate(context.Background(), discardLogger(), dir); err != nil {
		t.Fatalf("vsix gate failed: %v", err)
	}

	got := calls(t, callsFile)
	for _, want := range []string{
		"pnpm --dir " + filepath.Join(dir, "vsix") + " install --frozen-lockfile",
		"pnpm --dir " + filepath.Join(dir, "vsix") + " run ci",
		"pnpm --dir " + filepath.Join(dir, "vsix") + " run test:e2e:packaged",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("vsix gate missing call %q; calls:\n%s", want, got)
		}
	}
	if strings.Index(got, " install --frozen-lockfile") > strings.Index(got, " run ci") {
		t.Fatalf("frozen install must run before VSIX tests; calls:\n%s", got)
	}
}

// DHF-TEST: keel/requirement-119 (keel/ac-749)
func TestRunVSIXGateStopsWhenFrozenLockfileInstallFails(t *testing.T) {
	callsFile := stubTools(t, false, false)
	bin := filepath.Dir(callsFile)
	stub(t, bin, callsFile, "pnpm", `
case "$*" in
  "--dir "*" install --frozen-lockfile") exit 7 ;;
  "--dir "*" run "*)
    printf 'pnpm run must not start after frozen install failure\n' >&2
    exit 8
    ;;
esac
exit 0`)
	dir := moduleFixture(t)

	err := runVSIXGate(context.Background(), discardLogger(), dir)
	if err == nil || !strings.Contains(err.Error(), "install --frozen-lockfile") || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("runVSIXGate err = %v, want frozen install failure", err)
	}
	got := calls(t, callsFile)
	install := "pnpm --dir " + filepath.Join(dir, "vsix") + " install --frozen-lockfile"
	if !strings.Contains(got, install) {
		t.Fatalf("vsix gate missing frozen install %q; calls:\n%s", install, got)
	}
	if strings.Contains(got, " run ") {
		t.Fatalf("vsix gate started a pnpm run step after frozen install failure; calls:\n%s", got)
	}
}

// DHF-TEST: keel/requirement-90
func TestRunVSIXGateRequiresNodeAndXVFBRunBeforePNPM(t *testing.T) {
	for _, tc := range []struct {
		name        string
		present     []string
		wantMissing string
	}{
		{
			name:        "node absent",
			present:     []string{"pnpm", "xvfb-run"},
			wantMissing: "node",
		},
		{
			name:        "xvfb-run absent",
			present:     []string{"node", "pnpm"},
			wantMissing: "xvfb-run",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			callsFile := filepath.Join(bin, "calls.log")
			for _, tool := range tc.present {
				body := "exit 0"
				if tool == "pnpm" {
					body = "printf 'unexpected pnpm invocation\\n' >&2\nexit 2"
				}
				stub(t, bin, callsFile, tool, body)
			}
			t.Setenv("PATH", bin)

			err := runVSIXGate(context.Background(), discardLogger(), moduleFixture(t))
			if err == nil || !strings.Contains(err.Error(), tc.wantMissing) {
				t.Fatalf("runVSIXGate err = %v, want missing %s", err, tc.wantMissing)
			}
			if strings.Contains(calls(t, callsFile), "pnpm ") {
				t.Fatalf("vsix gate should not start pnpm when %s is absent; calls:\n%s", tc.wantMissing, calls(t, callsFile))
			}
		})
	}
}

// DHF-TEST: keel/requirement-159 (keel/ac-667, keel/ac-668)
func TestRunVSIXGateRequiresRuntimeSharedLibrariesBeforePNPM(t *testing.T) {
	callsFile := stubTools(t, false, false)
	bin := filepath.Dir(callsFile)
	stub(t, bin, callsFile, "pnpm", "printf 'pnpm must not run before runtime library preflight passes\\n' >&2\nexit 7")
	withVSIXRuntimeLibraryResolver(t, func(_ context.Context, _ *slog.Logger, soname string) bool {
		return soname != "libgtk-3.so.0"
	})
	dir := moduleFixture(t)

	err := runVSIXGate(context.Background(), discardLogger(), dir)
	if err == nil {
		t.Fatal("vsix gate succeeded with missing runtime shared library; want prerequisite failure")
	}
	for _, want := range []string{"libgtk-3.so.0", "libgtk-3-0t64"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("runtime library error = %v, want %q", err, want)
		}
	}
	if strings.Contains(calls(t, callsFile), "pnpm ") {
		t.Fatalf("vsix gate should not start pnpm when runtime libraries are absent; calls:\n%s", calls(t, callsFile))
	}
	if entries, err := filepath.Glob(filepath.Join(dir, "vsix", ".vscode-test", "vscode-linux-*")); err != nil {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Fatalf("runtime library block should happen before VS Code runtime download, found %+v", entries)
	}
}

// DHF-TEST: keel/requirement-159 (keel/ac-667, keel/ac-669)
func TestVSIXRuntimeLibraryResourcesDeclarePinnedRuntimeHostClosure(t *testing.T) {
	want := []vsixRuntimeLibraryResource{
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

	if len(vsixCIRuntimeLibraryResources) != len(want) {
		t.Fatalf("declared runtime library resources = %d, want %d: %+v", len(vsixCIRuntimeLibraryResources), len(want), vsixCIRuntimeLibraryResources)
	}
	for i, wantResource := range want {
		if vsixCIRuntimeLibraryResources[i] != wantResource {
			t.Fatalf("runtime library resource[%d] = %+v, want %+v", i, vsixCIRuntimeLibraryResources[i], wantResource)
		}
	}
}

// DHF-TEST: keel/requirement-159 (keel/ac-667)
func TestVSIXRuntimeLibraryResolverRunsLdconfigThroughKeelExec(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "ldconfig", `printf '%s\n' '	libgtk-3.so.0 (libc6,x86-64) => /lib/libgtk-3.so.0'`)
	t.Setenv("PATH", bin)

	logger, cap := testLogger("keel-dev")
	if !defaultVSIXRuntimeLibraryResolved(context.Background(), logger, "libgtk-3.so.0") {
		t.Fatal("runtime library resolver returned false; want fake ldconfig cache hit")
	}
	if got := strings.TrimSpace(calls(t, callsFile)); got != "ldconfig -p" {
		t.Fatalf("ldconfig calls = %q, want %q", got, "ldconfig -p")
	}

	var sawStart, sawEnd bool
	for _, rec := range cap.Records() {
		commandLine, _ := rec["command_line"].(string)
		if rec["event_type"] == "process_start" && strings.Contains(commandLine, "ldconfig -p") {
			sawStart = true
		}
		if rec["event_type"] == "process_end" {
			sawEnd = true
		}
	}
	if !sawStart || !sawEnd {
		t.Fatalf("ldconfig probe lifecycle logs: start=%v end=%v records=%+v", sawStart, sawEnd, cap.Records())
	}
}

// DHF-TEST: keel/requirement-79
func TestVSIXGateScriptRunsCoverageWithExcludedFixtures(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "vsix", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(body, &pkg); err != nil {
		t.Fatal(err)
	}

	ci := pkg.Scripts["ci"]
	if !strings.Contains(ci, "pnpm run test:coverage") {
		t.Fatalf("vsix ci script = %q, want it to run coverage", ci)
	}
	coverage := pkg.Scripts["test:coverage"]
	for _, want := range []string{
		"vscode-test --coverage",
		"--coverage-reporter text",
		"--coverage-reporter json-summary",
		"--coverage-output .vscode-test/coverage",
	} {
		if !strings.Contains(coverage, want) {
			t.Fatalf("test:coverage script = %q, missing %q", coverage, want)
		}
	}
	config, err := os.ReadFile(filepath.Join("..", "..", "vsix", ".vscode-test.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"coverage:", "**/src/test/**", "**/out/test/**"} {
		if !strings.Contains(string(config), want) {
			t.Fatalf(".vscode-test.mjs does not exclude test fixtures from coverage, missing %q:\n%s", want, config)
		}
	}
}

// DHF-TEST: keel/requirement-79
func TestRunVSIXGateRejectsBelowFloorCoverage(t *testing.T) {
	callsFile := stubTools(t, false, false)
	bin := filepath.Dir(callsFile)
	stub(t, bin, callsFile, "pnpm", `
case "$*" in
  "--dir "*" run ci")
    package_dir=$2
    mkdir -p "$package_dir/.vscode-test/coverage"
    cat > "$package_dir/.vscode-test/coverage/coverage-summary.json" <<'JSON'
{"total":{"statements":{"total":100,"covered":40,"skipped":0,"pct":40.0}},"/tmp/keel/vsix/src/extension.ts":{"statements":{"total":100,"covered":40,"skipped":0,"pct":40.0}}}
JSON
    ;;
esac
exit 0`)
	dir := moduleFixture(t)

	err := runVSIXGate(context.Background(), discardLogger(), dir)
	if err == nil {
		t.Fatal("vsix gate succeeded below coverage floor; want red gate")
	}
	if !strings.Contains(err.Error(), "total statement coverage 40.0%") || !strings.Contains(err.Error(), "floor") {
		t.Fatalf("coverage floor error = %v, want measured value and floor", err)
	}
	got := calls(t, callsFile)
	if strings.Contains(got, "run test:e2e:packaged") {
		t.Fatalf("vsix gate continued to packaged e2e after below-floor coverage:\n%s", got)
	}
}

// DHF-TEST: keel/requirement-76
func TestRunReleaseRefusesWhenPackagedE2ELaneFails(t *testing.T) {
	callsFile := stubTools(t, false, false)
	bin := filepath.Dir(callsFile)
	stub(t, bin, callsFile, "pnpm", `
case "$*" in
  "--dir "*" run ci")
    package_dir=$2
    mkdir -p "$package_dir/.vscode-test/coverage"
    cat > "$package_dir/.vscode-test/coverage/coverage-summary.json" <<'JSON'
{"total":{"statements":{"total":100,"covered":91,"skipped":0,"pct":91.0}},"/tmp/keel/vsix/src/extension.ts":{"statements":{"total":100,"covered":91,"skipped":0,"pct":91.0}}}
JSON
    ;;
  "--dir "*" run test:e2e:packaged") exit 7 ;;
esac
exit 0`)
	dir := moduleFixture(t)

	err := runRelease(context.Background(), discardLogger(), dir, "v9.9.9")
	if err == nil {
		t.Fatal("release succeeded with red packaged e2e lane; want refusal")
	}
	if !strings.Contains(err.Error(), "release preflight") || !strings.Contains(err.Error(), "run test:e2e:packaged") {
		t.Fatalf("release error = %v, want preflight packaged e2e failure", err)
	}
	got := calls(t, callsFile)
	if strings.Contains(got, "git tag -a") || strings.Contains(got, "gh release create") {
		t.Fatalf("release mutated after red e2e lane; calls:\n%s", got)
	}
}

// TestStampVSIXPackageVersionPreservesManifestShape pins that the stamp is a
// one-line version bump: key order, unrelated lines, and && in script values
// survive byte-for-byte.
//
// DHF-TEST: keel/requirement-40
func TestStampVSIXPackageVersionPreservesManifestShape(t *testing.T) {
	dir := t.TempDir()
	manifest := "{\n  \"name\": \"keel-test-bridge\",\n  \"version\": \"0.0.0\",\n  \"scripts\": {\n    \"ci\": \"a && b\"\n  },\n  \"engines\": {\n    \"vscode\": \"^1.100.0\"\n  }\n}\n"
	path := filepath.Join(dir, "package.json")
	if err := os.WriteFile(path, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := stampVSIXPackageVersion(path, "9.9.9"); err != nil {
		t.Fatalf("stamp: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(manifest, `"version": "0.0.0"`, `"version": "9.9.9"`, 1)
	if string(got) != want {
		t.Fatalf("stamp was not a one-line bump:\n--- want ---\n%s\n--- got ---\n%s", want, got)
	}
}

// DHF-TEST: keel/requirement-25
func TestRunReleaseSectionNamesPhaseOnly(t *testing.T) {
	logger, cap := testLogger("keel-dev")
	err := runRelease(context.Background(), logger, t.TempDir(), "not-semver")
	if err == nil {
		t.Fatal("bad version should fail after emitting the release section")
	}

	rec := cap.LastRecord()
	if rec["banner"] != "section" {
		t.Fatalf("last record banner = %#v, want section; record=%#v", rec["banner"], rec)
	}
	if rec["msg"] != "release not-semver" {
		t.Fatalf("release section = %#v, want phase-only section", rec["msg"])
	}
}

// TestRunReleaseRefusesDirtyTree proves preflight aborts before any tag when
// the tree is dirty (keel/ac-21).
func TestRunReleaseRefusesDirtyTree(t *testing.T) {
	callsFile := stubTools(t, true, false)
	dir := moduleFixture(t)

	err := runRelease(context.Background(), discardLogger(), dir, "v9.9.9")
	if err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("want dirty-tree refusal, got %v", err)
	}
	if got := calls(t, callsFile); strings.Contains(got, "git tag -a") || strings.Contains(got, "gh release") {
		t.Fatalf("mutating call after failed preflight:\n%s", got)
	}
}

// TestRunReleaseRefusesExistingTag proves an already-existing tag aborts the
// release before any mutation.
func TestRunReleaseRefusesExistingTag(t *testing.T) {
	callsFile := stubTools(t, false, true)
	dir := moduleFixture(t)

	err := runRelease(context.Background(), discardLogger(), dir, "v9.9.9")
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("want existing-tag refusal, got %v", err)
	}
	if got := calls(t, callsFile); strings.Contains(got, "git tag -a") {
		t.Fatalf("tag created despite existing tag:\n%s", got)
	}
}

// DHF-TEST: keel/requirement-112
func TestRunReleaseRefusesVersionArgumentMismatch(t *testing.T) {
	callsFile := stubTools(t, false, false)
	dir := moduleFixture(t)
	writeFile(t, dir, "VERSION", "0.6.0\n")

	err := runRelease(context.Background(), discardLogger(), dir, "v0.7.0")
	if err == nil {
		t.Fatal("release succeeded with VERSION/release argument mismatch; want refusal")
	}
	if !strings.Contains(err.Error(), "VERSION") || !strings.Contains(err.Error(), "0.6.0") || !strings.Contains(err.Error(), "v0.7.0") {
		t.Fatalf("mismatch error = %v, want VERSION and both versions", err)
	}
	if got := calls(t, callsFile); strings.Contains(got, "git tag -a") || strings.Contains(got, "gh release create") {
		t.Fatalf("release mutated after VERSION mismatch:\n%s", got)
	}
}

// DHF-TEST: keel/requirement-112 (keel/ac-395)
func TestPublishSkillSyncsGoldProductVersionViaGoldAdminTools(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", ".claude", "skills", "publish", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, want := range []string{
		"admin_list_product_versions",
		"admin_update_product_version",
		"admin_advance_product_version_status",
		"admin_create_product_version",
		"product_version",
		"product `keel`",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("publish skill missing %q:\n%s", want, text)
		}
	}
	// The export/import round-trip is retired (keel/change_request-268); the
	// sync must not prescribe it, and never lives inside keel-dev.
	for _, banned := range []string{
		"records export",
		"records import",
		"keel-dev product_version",
	} {
		if strings.Contains(text, banned) {
			t.Fatalf("publish skill still prescribes %q:\n%s", banned, text)
		}
	}
}

// productVersionSyncProblems lists what a product_version sync text is missing
// against keel/ac-807: the deprecate step for an unused row, the permanence
// rule, the case-B create, and the absence of any rename instruction.
func productVersionSyncProblems(text string) []string {
	var problems []string
	for _, want := range []string{
		"product_version name is permanent",
		"**Case B**",
		"`deprecated`",
		"Do not change the row's version name",
	} {
		if !strings.Contains(text, want) {
			problems = append(problems, "missing "+strconv.Quote(want))
		}
	}
	for _, banned := range []string{
		"new_version",
		"rename the row",
		"rename it",
	} {
		if strings.Contains(text, banned) {
			problems = append(problems, "prescribes "+strconv.Quote(banned))
		}
	}
	return append(problems, caseBOrderProblems(text)...)
}

// caseBOrderProblems checks that case B deprecates the unused row before it
// creates the release row: gold allows one in_development row, so the reverse
// order fails with in_development_exists (keel/issue-273).
func caseBOrderProblems(text string) []string {
	start := strings.Index(text, "**Case B**")
	if start < 0 {
		return nil // reported as missing by the caller
	}
	segment := text[start:]
	if end := strings.Index(segment, "\n2. "); end >= 0 {
		segment = segment[:end]
	}
	deprecate := strings.Index(segment, "`deprecated`")
	create := strings.Index(segment, "admin_create_product_version")
	if deprecate < 0 || create < 0 || deprecate > create {
		return []string{"case B must deprecate the unused row before admin_create_product_version"}
	}
	return nil
}

// DHF-TEST: keel/requirement-112 (keel/ac-807; keel/issue-273)
func TestProductVersionSyncNeverRenamesAndDeprecatesUnusedRow(t *testing.T) {
	// Positive control: the pre-issue-271 step 4 wording must fail the check,
	// so a pass below proves the rewrite and not a check that matches nothing.
	old := "4. Ensure exactly one later row is `in_development` for follow-up work —\n" +
		"   create it with `admin_create_product_version` when opening the next line.\n"
	if len(productVersionSyncProblems(old)) == 0 {
		t.Fatal("check accepts the old step 4 wording; it proves nothing")
	}
	if len(productVersionSyncProblems(old+"admin_update_product_version new_version=0.13.0")) == 0 {
		t.Fatal("check accepts a rename instruction")
	}
	// Positive control for keel/issue-273: the v0.13.0 case B created first and
	// deprecated in step 3.
	createFirst := "   - **Case B** — the open row is a different version. Create the `X.Y.Z` row with\n" +
		"     `admin_create_product_version` and use it. The open row is now unused.\n" +
		"2. `admin_update_product_version` — write the evidence.\n" +
		"3. In case B, also set the unused row to `deprecated`.\n"
	if len(caseBOrderProblems(createFirst)) == 0 {
		t.Fatal("order check accepts create-before-deprecate")
	}
	for _, path := range []string{
		filepath.Join("..", "..", "docs", "release.md"),
		filepath.Join("..", "..", ".claude", "skills", "publish", "SKILL.md"),
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if problems := productVersionSyncProblems(string(body)); len(problems) > 0 {
			t.Errorf("%s product_version sync: %s", path, strings.Join(problems, "; "))
		}
	}
}

// TestRunVerifySucceeds covers the tag-CI entrypoint against the stub go.
func TestRunVerifySucceeds(t *testing.T) {
	stubTools(t, false, false)
	if err := runVerify(context.Background(), discardLogger(), "v9.9.9"); err != nil {
		t.Fatalf("verify failed: %v", err)
	}
}

// DHF-TEST: keel/requirement-8, keel/requirement-9
func TestRunVerifyScrubsAmbientCredentialSources(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "go", `
printf 'NETRC=%s\n' "$NETRC" >> `+callsFile+`
printf 'HOME=%s\n' "$HOME" >> `+callsFile+`
printf 'GOAUTH=%s\n' "$GOAUTH" >> `+callsFile+`
printf 'GOPRIVATE=%s\n' "$GOPRIVATE" >> `+callsFile+`
exit 0`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("NETRC", filepath.Join(t.TempDir(), ".netrc"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GOAUTH", "netrc")
	t.Setenv("GOPRIVATE", "github.com/david-aggeler/*")

	if err := runVerify(context.Background(), discardLogger(), "v9.9.9"); err != nil {
		t.Fatalf("verify failed: %v", err)
	}

	got := calls(t, callsFile)
	for _, want := range []string{
		"NETRC=/dev/null",
		"GOAUTH=off",
		"GOPRIVATE=",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("anonymous fetch did not scrub %q; calls:\n%s", want, got)
		}
	}
	for _, forbidden := range []string{
		"HOME=" + os.Getenv("HOME"),
		"GOAUTH=netrc",
		"GOPRIVATE=github.com/david-aggeler/*",
	} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("anonymous fetch leaked ambient credential source %q; calls:\n%s", forbidden, got)
		}
	}
}

// TestRunVerifyRetriesThenFails exercises the retry loop with a failing go stub
// and short delays.
func TestRunVerifyRetriesThenFails(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "go", "exit 1")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	oldAttempts, oldDelay := fetchAttempts, fetchDelay
	fetchAttempts, fetchDelay = 2, 0
	defer func() { fetchAttempts, fetchDelay = oldAttempts, oldDelay }()

	err := runVerify(context.Background(), discardLogger(), "v9.9.9")
	if err == nil {
		t.Fatal("verify should fail when go get keeps failing")
	}
	if n := strings.Count(calls(t, callsFile), "go get "); n != 2 {
		t.Fatalf("want 2 fetch attempts, got %d", n)
	}
}

// TestRunCmdRoutesChildOutputThroughLogger is the ac-35 proof: child stdout
// arrives as keel/log records (redacted), not raw passthrough.
func TestRunCmdRoutesChildOutputThroughLogger(t *testing.T) {
	bin := t.TempDir()
	callsFile := filepath.Join(bin, "calls.log")
	stub(t, bin, callsFile, "chatty", `echo "hello from child"
echo "dsn postgres://user:hunter2@db/x"`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	logger, cap := testLogger("keel-dev")
	if err := runCmd(context.Background(), logger, ".", "chatty"); err != nil {
		t.Fatalf("runCmd: %v", err)
	}

	var sawHello, sawRedacted, sawSecret bool
	for _, rec := range cap.Records() {
		msg, _ := rec["msg"].(string)
		if msg == "hello from child" {
			sawHello = true
		}
		if strings.Contains(msg, "postgres://user:***@db/x") {
			sawRedacted = true
		}
		if strings.Contains(msg, "hunter2") {
			sawSecret = true
		}
	}
	if !sawHello {
		t.Error("child stdout line not surfaced as a log record")
	}
	if !sawRedacted || sawSecret {
		t.Errorf("redaction not applied to child output: redacted=%v secretLeaked=%v", sawRedacted, sawSecret)
	}
}

// TestLineLogWriterFlushAndCR covers the unterminated-line and CRLF paths.
//
// DHF-TEST: keel/requirement-20
func TestLineLogWriterFlushAndCR(t *testing.T) {
	logger, cap := testLogger("keel-dev")
	w := newLineLogWriter(logger, "step", "stdout")
	if _, err := w.Write([]byte("one\r\npartial")); err != nil {
		t.Fatal(err)
	}
	w.Flush()
	w.Flush() // second flush is a no-op

	var msgs []string
	for _, rec := range cap.Records() {
		if m, ok := rec["msg"].(string); ok {
			msgs = append(msgs, m)
		}
	}
	if len(msgs) != 2 || msgs[0] != "one" || msgs[1] != "partial" {
		t.Fatalf("want [one partial], got %v", msgs)
	}
	for _, rec := range cap.Records() {
		if level, _ := rec["level"].(string); level != "DEBUG" {
			t.Fatalf("stdout child output level = %#v, want DEBUG", rec["level"])
		}
		if event, _ := rec["event_type"].(string); event != "process_output" {
			t.Fatalf("stdout child output event_type = %#v, want process_output", rec["event_type"])
		}
	}
}

// DHF-TEST: keel/requirement-17, keel/requirement-24
func TestLineLogWriterKeepsStderrAtTheChildOutputLevel(t *testing.T) {
	logger, cap := testLogger("keel-dev")
	w := newLineLogWriter(logger, "step", "stderr")
	if _, err := w.Write([]byte("failure detail\n")); err != nil {
		t.Fatal(err)
	}

	rec := cap.LastRecord()
	if msg, _ := rec["msg"].(string); msg != "failure detail" {
		t.Fatalf("stderr child output msg = %#v, want failure detail", rec["msg"])
	}
	if level, _ := rec["level"].(string); level != "DEBUG" {
		t.Fatalf("stderr child output level = %#v, want DEBUG (same as stdout)", rec["level"])
	}
	if event, _ := rec["event_type"].(string); event != "process_output" {
		t.Fatalf("stderr child output event_type = %#v, want process_output", rec["event_type"])
	}
}
