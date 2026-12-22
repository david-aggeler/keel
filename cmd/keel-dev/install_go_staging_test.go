package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

// stagingGoArchive builds a gzip tar of go/VERSION (first line version) and
// go/bin/go with the given shell body.
func stagingGoArchive(t *testing.T, version, goBody string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, dir := range []string{"go/", "go/bin/"} {
		if err := tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []struct {
		name, body string
		mode       int64
	}{
		{"go/VERSION", version + "\ntime 2026-01-01T00:00:00Z\n", 0o644},
		{"go/bin/go", goBody, 0o755},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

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
	h.setArchive(stagingGoArchive(t, "go0.0.1", goVersionBody("go0.0.1")))
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertFailedStep(t, err, stdout, stderr, "validate", "go"+h.pin, "go0.0.1")
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
}

// DHF-TEST: keel/requirement-222 (keel/ac-1045)
func TestInstallGoKeepsPriorGorootWhenStagedGoFails(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(stagingGoArchive(t, "go"+h.pin, "#!/bin/sh\nexit 1\n"))
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	assertFailedStep(t, err, stdout, stderr, "validate")
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
}

// installGoStubMv fails a move onto $HOME/go when the source tree is the
// pinned version (the staged tree); every other move runs the host mv.
const installGoStubMv = `#!/bin/bash
args=("$@")
n=${#args[@]}
src="${args[n-2]}"
dst="${args[n-1]}"
if [[ "$dst" == "$HOME/go" && -r "$src/VERSION" ]]; then
  read -r first <"$src/VERSION"
  if [[ "$first" == "$STUB_MV_FAIL_VERSION" ]]; then
    : >>"$STUB_MV_MARKER"
    echo "stub mv: injected failure for $src -> $dst" >&2
    exit 1
  fi
fi
exec %q "$@"
`

// DHF-TEST: keel/requirement-222 (keel/ac-1047)
func TestInstallGoRestoresPriorGorootWhenSwapFails(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(stagingGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
	realMv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatalf("host prerequisite mv not found: %v", err)
	}
	stub := filepath.Join(h.stubDir, "mv")
	_ = os.Remove(stub)
	if err := os.WriteFile(stub, []byte(fmt.Sprintf(installGoStubMv, realMv)), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(filepath.Dir(h.curlLog), "mv.marker")
	script := h.scriptWithDigest(h.digest)
	// The stub reads its trigger from the environment; wrap the script so the
	// harness's closed environment carries it.
	wrapper := filepath.Join(filepath.Dir(h.archive), "run_with_mv_stub.sh")
	body := fmt.Sprintf("#!/bin/bash\nexport STUB_MV_FAIL_VERSION=%q STUB_MV_MARKER=%q\nexec /bin/bash %q\n", "go"+h.pin, marker, script)
	if err := os.WriteFile(wrapper, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	before, entries := h.snapshot(), h.homeEntries()
	stdout, stderr, err := h.run(wrapper)
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("stub mv never injected the swap failure: %v\nstdout:\n%s\nstderr:\n%s", statErr, stdout, stderr)
	}
	assertFailedStep(t, err, stdout, stderr, "swap")
	assertSnapshotEqual(t, before, h.snapshot())
	assertEntries(t, h.homeEntries(), entries)
}

// DHF-TEST: keel/requirement-222 (keel/ac-1049)
func TestInstallGoReplacesOlderGorootWithoutLeftovers(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedRunnablePriorGo("1.0.0")
	h.setArchive(stagingGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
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
	h.setArchive(stagingGoArchive(t, "go"+h.pin, goVersionBody("go"+h.pin)))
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
