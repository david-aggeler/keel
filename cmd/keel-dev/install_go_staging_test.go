package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Hermetic tests for the staged swap of scripts/install_go.sh
// (keel/requirement-222). Each run uses the CR-363 harness: a closed
// environment, a stub curl that serves a local archive, and a script copy
// whose GO_SHA256 is the digest of that archive, so the digest check passes
// and the staging path is what the test exercises.

func goVersionBody(version string) string {
	return "#!/bin/sh\necho \"go version " + version + " linux/amd64\"\n"
}

// setArchive replaces the served archive and its expected digest.
func (h *installGoHarness) setArchive(data []byte) {
	h.t.Helper()
	if err := os.WriteFile(h.archive, data, 0o644); err != nil {
		h.t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	h.digest = hex.EncodeToString(sum[:])
}

// seedRunnablePriorGo seeds $HOME/go at version with an executable bin/go.
func (h *installGoHarness) seedRunnablePriorGo(version string) {
	h.t.Helper()
	h.seedPriorGo(version)
	if err := os.Chmod(filepath.Join(h.home, "go", "bin", "go"), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

// homeEntries lists the names directly under $HOME, sorted.
func (h *installGoHarness) homeEntries() []string {
	h.t.Helper()
	entries, err := os.ReadDir(h.home)
	if err != nil {
		h.t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func assertEntries(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("entries under $HOME = %q, want %q", got, want)
	}
}

func withEntry(names []string, name string) []string {
	out := append(append([]string{}, names...), name)
	sort.Strings(out)
	return out
}

// assertFailedStep checks a non-zero exit whose output names step and holds
// no sign of a missing tool, so an incomplete stub PATH never passes as the
// failure under test.
func assertFailedStep(t *testing.T, err error, stdout, stderr, step string, extra ...string) {
	t.Helper()
	out := stdout + stderr
	if err == nil {
		t.Fatalf("install_go.sh exited 0, want non-zero at the %s step\nstdout:\n%s\nstderr:\n%s", step, stdout, stderr)
	}
	if strings.Contains(out, "command not found") {
		t.Fatalf("a tool is missing from the stub PATH:\n%s", out)
	}
	for _, want := range append([]string{step + " step"}, extra...) {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not contain %q:\nstdout:\n%s\nstderr:\n%s", want, stdout, stderr)
		}
	}
}

func assertGoVersionFile(t *testing.T, h *installGoHarness) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(h.home, "go", "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	if first := strings.SplitN(string(body), "\n", 2)[0]; first != "go"+h.pin {
		t.Errorf("$HOME/go/VERSION first line = %q, want go%s", first, h.pin)
	}
}

// DHF-TEST: keel/requirement-222 (keel/ac-1042)
func TestInstallGoKeepsPriorGorootWhenExtractFails(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive([]byte("garbage, not a gzip tar archive\n"))
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertFailedStep(t, err, stdout, stderr, "extract")
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-222 (keel/ac-1043)
func TestInstallGoKeepsPriorGorootWhenStagedVersionMismatches(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(buildGoArchive(t, "go0.0.1", goVersionBody("go0.0.1")))
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertFailedStep(t, err, stdout, stderr, "validate", `expected "go`+h.pin+`"`, `"go0.0.1"`)
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-222 (keel/ac-1045)
func TestInstallGoKeepsPriorGorootWhenStagedGoFails(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(buildGoArchive(t, "go"+h.pin, "#!/bin/sh\nexit 1\n"))
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertFailedStep(t, err, stdout, stderr, "validate")
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-222 (keel/ac-1062)
func TestInstallGoKeepsPriorGorootWhenStagedGoReportsWrongVersion(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(buildGoArchive(t, "go"+h.pin, goVersionBody("go0.0.1")))
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertFailedStep(t, err, stdout, stderr, "validate", "exited 0", "go version go0.0.1", `expected "go`+h.pin+`"`)
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}

// goRootSensitiveBody fails like a real go binary does when the caller
// exports GOROOT as a directory that does not exist; otherwise it reports
// version.
func goRootSensitiveBody(version string) string {
	return "#!/bin/sh\n" +
		"if [ -n \"${GOROOT:-}\" ] && [ ! -d \"$GOROOT\" ]; then echo \"go: cannot find GOROOT directory: $GOROOT\" >&2; exit 2; fi\n" +
		"echo \"go version " + version + " linux/amd64\"\n"
}

// DHF-TEST: keel/requirement-222 (keel/ac-1051)
func TestInstallGoFirstInstallIgnoresCallerGoroot(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.setArchive(buildGoArchive(t, "go"+h.pin, goRootSensitiveBody("go"+h.pin)))
	// A re-provisioned host whose profile still exports GOROOT=$HOME/go.
	h.env = append(h.env, "GOROOT="+filepath.Join(h.home, "go"))
	entries := h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	if err != nil {
		t.Fatalf("install_go.sh with GOROOT exported: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	assertGoVersionFile(t, h)
	assertEntries(t, h.homeEntries(), withEntry(entries, "go"))
	h.assertTmpEmpty()
}

// installGoStubMv wraps the host mv ($STUB_REAL_MV). STUB_MV_MODE selects
// the injected fault; the stub touches $STUB_MV_MARKER when it injects one.
//
//	fail-backup        the move of $HOME/go to the backup fails
//	fail-staged        the move of the staged tree onto $HOME/go fails
//	fail-restore       every move onto $HOME/go fails (staged and restore)
//	term-after-backup  the backup move succeeds, then SIGTERM goes to the script
const installGoStubMv = `#!/bin/bash
args=("$@")
n=${#args[@]}
src="${args[n-2]}"
dst="${args[n-1]}"
inject() { : >>"$STUB_MV_MARKER"; echo "stub mv: injected $STUB_MV_MODE for $src -> $dst" >&2; }
case "$STUB_MV_MODE" in
  fail-backup)
    if [[ "$src" == "$HOME/go" ]]; then inject; exit 1; fi ;;
  fail-staged)
    if [[ "$dst" == "$HOME/go" && "$src" != */go.prior ]]; then inject; exit 1; fi ;;
  fail-restore)
    if [[ "$dst" == "$HOME/go" ]]; then inject; exit 1; fi ;;
  term-after-backup)
    if [[ "$src" == "$HOME/go" ]]; then
      "$STUB_REAL_MV" "$@" || exit
      inject
      kill -TERM "$PPID"
      exit 0
    fi ;;
esac
exec "$STUB_REAL_MV" "$@"
`

// useStubMv replaces the mv symlink with installGoStubMv in mode and returns
// the marker path the stub touches when it injects the fault.
func (h *installGoHarness) useStubMv(mode string) string {
	h.t.Helper()
	realMv, err := exec.LookPath("mv")
	if err != nil {
		h.t.Fatalf("host prerequisite mv not found: %v", err)
	}
	stub := filepath.Join(h.stubDir, "mv")
	if err := os.Remove(stub); err != nil {
		h.t.Fatalf("remove mv symlink before writing the stub: %v", err)
	}
	if err := os.WriteFile(stub, []byte(installGoStubMv), 0o755); err != nil {
		h.t.Fatal(err)
	}
	marker := filepath.Join(filepath.Dir(h.curlLog), "mv.marker")
	h.env = append(h.env, "STUB_REAL_MV="+realMv, "STUB_MV_MODE="+mode, "STUB_MV_MARKER="+marker)
	return marker
}

func assertInjected(t *testing.T, marker, stdout, stderr string) {
	t.Helper()
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("stub mv never injected its fault: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
}

// DHF-TEST: keel/requirement-222 (keel/ac-1047)
func TestInstallGoRestoresPriorGorootWhenSwapFails(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(buildGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
	marker := h.useStubMv("fail-staged")
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertInjected(t, marker, stdout, stderr)
	assertFailedStep(t, err, stdout, stderr, "swap", "prior GOROOT restored")
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-222 (keel/ac-1063)
func TestInstallGoRestoresPriorGorootWhenInterruptedBetweenRenames(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(buildGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
	marker := h.useStubMv("term-after-backup")
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertInjected(t, marker, stdout, stderr)
	if err == nil {
		t.Fatalf("install_go.sh exited 0 after SIGTERM\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	for _, want := range []string{"interrupted by SIGTERM", "prior GOROOT restored"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not contain %q:\n%s", want, stderr)
		}
	}
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-222
func TestInstallGoKeepsGorootWhenBackupMoveFails(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(buildGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
	marker := h.useStubMv("fail-backup")
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertInjected(t, marker, stdout, stderr)
	assertFailedStep(t, err, stdout, stderr, "swap", "unchanged")
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-222
func TestInstallGoKeepsBackupWhenRestoreFails(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(buildGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
	marker := h.useStubMv("fail-restore")
	before := h.snapshot()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertInjected(t, marker, stdout, stderr)
	assertFailedStep(t, err, stdout, stderr, "swap", "cannot restore the prior GOROOT")
	stages, globErr := filepath.Glob(filepath.Join(h.home, ".go-install.*"))
	if globErr != nil || len(stages) != 1 {
		t.Fatalf("staging directories under $HOME = %v (%v), want exactly one kept", stages, globErr)
	}
	backup := filepath.Join(stages[0], "go.prior")
	if !strings.Contains(stderr, "kept at "+backup) {
		t.Errorf("stderr does not name the backup path %s:\n%s", backup, stderr)
	}
	kept := &installGoHarness{t: t, home: t.TempDir()}
	if err := os.Rename(backup, filepath.Join(kept.home, "go")); err != nil {
		t.Fatalf("backup not at the reported path: %v", err)
	}
	assertSnapshotEqual(t, before, kept.snapshot())
}

// DHF-TEST: keel/requirement-222
func TestInstallGoStageFailureLeavesGorootUnchanged(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory write permission; the stage failure cannot be injected")
	}
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(buildGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
	before, entries := h.snapshot(), h.homeEntries()
	if err := os.Chmod(h.home, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(h.home, 0o755) })
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertFailedStep(t, err, stdout, stderr, "stage")
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-222
func TestInstallGoWarnsAboutLeftoverStagingDirectories(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedPriorGo(h.pin)
	withPrior := filepath.Join(h.home, ".go-install.aaaaaa")
	if err := os.MkdirAll(filepath.Join(withPrior, "go.prior"), 0o755); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(h.home, ".go-install.bbbbbb")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := h.run(committedInstallGoScript(t))
	if err != nil {
		t.Fatalf("install_go.sh: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	for _, want := range []string{
		"leftover staging directory " + withPrior + " holds a prior GOROOT at " + filepath.Join(withPrior, "go.prior"),
		"leftover staging directory " + empty + "; remove it by hand",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not contain %q:\n%s", want, stderr)
		}
	}
}

// DHF-TEST: keel/requirement-222 (keel/ac-1049)
func TestInstallGoReplacesOlderGorootWithoutLeftovers(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(buildGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
	entries := h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	if err != nil {
		t.Fatalf("install_go.sh: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	assertGoVersionFile(t, h)
	if _, err := os.Stat(filepath.Join(h.home, "go", "SENTINEL")); !os.IsNotExist(err) {
		t.Errorf("prior toolchain file survived the swap: %v", err)
	}
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-222 (keel/ac-1051)
func TestInstallGoFirstInstallCreatesGoroot(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.setArchive(buildGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
	entries := h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	if err != nil {
		t.Fatalf("install_go.sh: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	assertGoVersionFile(t, h)
	assertEntries(t, h.homeEntries(), withEntry(entries, "go"))
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-222 (keel/ac-1053)
func TestInstallGoFailedFirstInstallLeavesNoGoroot(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.setArchive([]byte("garbage, not a gzip tar archive\n"))
	entries := h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertFailedStep(t, err, stdout, stderr, "extract")
	if _, err := os.Lstat(filepath.Join(h.home, "go")); !os.IsNotExist(err) {
		t.Errorf("$HOME/go exists after a failed first install: %v", err)
	}
	assertEntries(t, h.homeEntries(), entries)
	h.assertTmpEmpty()
}
