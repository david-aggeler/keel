package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// installGoTarball is the archive file name scripts/install_go.sh downloads for its pin.
const installGoTarball = "go1.27.5.linux-amd64.tar.gz"

// installGoTools are the external commands scripts/install_go.sh runs. Tests
// expose them on PATH as symlinks next to the stub curl, so no real curl and no
// network is ever reachable.
var installGoTools = []string{"chmod", "gzip", "head", "mktemp", "rm", "sed", "sha256sum", "tar"}

const installGoStubCurl = `#!/bin/bash
set -eu
printf 'curl %s\n' "$*" >>"$STUB_CURL_LOG"
out=""
while [[ $# -gt 0 ]]; do
  if [[ "$1" == "-o" ]]; then out="$2"; shift; fi
  shift
done
cp "$STUB_ARCHIVE" "$out"
`

type installGoHarness struct {
	t        *testing.T
	home     string
	tmpDir   string
	stubDir  string
	archive  string
	digest   string
	curlLog  string
	cacheDir string
}

// newInstallGoHarness builds a HOME, a TMPDIR, a stub PATH and a local Go
// archive that carries go/VERSION=archiveVersion and a stub go/bin/go.
func newInstallGoHarness(t *testing.T, archiveVersion string, omitTools ...string) *installGoHarness {
	t.Helper()
	base := t.TempDir()
	h := &installGoHarness{
		t:        t,
		home:     filepath.Join(base, "home"),
		tmpDir:   filepath.Join(base, "tmp"),
		stubDir:  filepath.Join(base, "stubs"),
		archive:  filepath.Join(base, "archive", installGoTarball),
		curlLog:  filepath.Join(base, "curl.log"),
		cacheDir: filepath.Join(base, "home", ".gopath", "pkg", "mod", "golang.org", "toolchain@v0.0.1-go1.26.0.linux-amd64"),
	}
	for _, dir := range []string{h.home, h.tmpDir, h.stubDir, filepath.Dir(h.archive)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	omitted := map[string]bool{}
	for _, name := range omitTools {
		omitted[name] = true
	}
	for _, name := range installGoTools {
		if omitted[name] {
			continue
		}
		realPath, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realPath, filepath.Join(h.stubDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// The stub curl uses cp; it is not a tool of the script under test.
	cpPath, err := exec.LookPath("cp")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cpPath, filepath.Join(h.stubDir, "cp")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.stubDir, "curl"), []byte(installGoStubCurl), 0o755); err != nil {
		t.Fatal(err)
	}
	data := buildGoArchive(t, archiveVersion)
	if err := os.WriteFile(h.archive, data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	h.digest = hex.EncodeToString(sum[:])
	return h
}

func buildGoArchive(t *testing.T, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	entries := []struct {
		name, body string
		mode       int64
	}{
		{"go/VERSION", version + "\ntime 2026-01-01T00:00:00Z\n", 0o644},
		{"go/bin/go", "#!/bin/sh\necho \"go version " + version + " linux/amd64\"\n", 0o755},
	}
	for _, dir := range []string{"go/", "go/bin/"} {
		if err := tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range entries {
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

// seedPriorGo writes a prior toolchain under $HOME/go and a toolchain cache dir.
func (h *installGoHarness) seedPriorGo(version string) {
	h.t.Helper()
	goRoot := filepath.Join(h.home, "go")
	for path, body := range map[string]string{
		filepath.Join(goRoot, "VERSION"):      "go" + version + "\n",
		filepath.Join(goRoot, "SENTINEL"):     "prior toolchain\n",
		filepath.Join(goRoot, "bin", "go"):    "#!/bin/sh\necho prior\n",
		filepath.Join(h.cacheDir, "SENTINEL"): "cache\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
}

// snapshot maps every path under $HOME/go to its mode and content.
func (h *installGoHarness) snapshot() map[string]string {
	h.t.Helper()
	out := map[string]string{}
	root := filepath.Join(h.home, "go")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry := info.Mode().String()
		if d.Type().IsRegular() {
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entry += ":" + string(body)
		}
		rel, _ := filepath.Rel(root, path)
		out[rel] = entry
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		h.t.Fatal(err)
	}
	return out
}

// scriptWithDigest writes a temp copy of scripts/install_go.sh in which only
// the GO_SHA256 literal is replaced.
func (h *installGoHarness) scriptWithDigest(digest string) string {
	h.t.Helper()
	body := readInstallGoScript(h.t)
	re := regexp.MustCompile(`(?m)^GO_SHA256="[^"]*"$`)
	if n := len(re.FindAllString(body, -1)); n != 1 {
		h.t.Fatalf("install_go.sh: want exactly one GO_SHA256=\"...\" line, found %d", n)
	}
	body = re.ReplaceAllLiteralString(body, `GO_SHA256="`+digest+`"`)
	path := filepath.Join(filepath.Dir(h.archive), "install_go.sh")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func readInstallGoScript(t *testing.T) string {
	t.Helper()
	root, err := findModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(root, "scripts", "install_go.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func committedInstallGoScript(t *testing.T) string {
	t.Helper()
	root, err := findModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "scripts", "install_go.sh")
}

// run executes script with a closed environment: no inherited GOPATH, PATH or
// TMPDIR can reach the host.
func (h *installGoHarness) run(script string) (stdout, stderr string, err error) {
	h.t.Helper()
	cmd := exec.Command("/bin/bash", script)
	cmd.Dir = h.home
	cmd.Env = []string{
		"HOME=" + h.home,
		"PATH=" + h.stubDir,
		"TMPDIR=" + h.tmpDir,
		"GOPATH=" + filepath.Join(h.home, ".gopath"),
		"STUB_ARCHIVE=" + h.archive,
		"STUB_CURL_LOG=" + h.curlLog,
	}
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return out.String(), errBuf.String(), err
}

func (h *installGoHarness) curlCalls() int {
	h.t.Helper()
	body, err := os.ReadFile(h.curlLog)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return strings.Count(string(body), "\n")
}

func (h *installGoHarness) assertTmpEmpty() {
	h.t.Helper()
	entries, err := os.ReadDir(h.tmpDir)
	if err != nil {
		h.t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		h.t.Errorf("downloaded archive left in TMPDIR: %v", names)
	}
}

func assertSnapshotEqual(t *testing.T, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Errorf("$HOME/go changed: before %d paths, after %d paths\nbefore=%v\nafter=%v", len(before), len(after), before, after)
		return
	}
	for path, want := range before {
		if got, ok := after[path]; !ok || got != want {
			t.Errorf("$HOME/go/%s changed: before %q, after %q (present=%v)", path, want, got, ok)
		}
	}
}

// DHF-TEST: keel/requirement-221 (keel/ac-1040)
func TestInstallGoInstallsArchiveWhoseDigestMatches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prior string
	}{{"fresh_home", ""}, {"replaces_other_version", "1.26.0"}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newInstallGoHarness(t, "go1.27.5")
			if tc.prior != "" {
				h.seedPriorGo(tc.prior)
			}
			stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
			if err != nil {
				t.Fatalf("install_go.sh: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
			}
			if !strings.Contains(stdout, "verified") || !strings.Contains(stdout, h.digest) {
				t.Errorf("stdout does not state the verified digest %s:\n%s", h.digest, stdout)
			}
			version, err := os.ReadFile(filepath.Join(h.home, "go", "VERSION"))
			if err != nil {
				t.Fatal(err)
			}
			if first := strings.SplitN(string(version), "\n", 2)[0]; first != "go1.27.5" {
				t.Errorf("$HOME/go/VERSION first line = %q, want go1.27.5", first)
			}
			if _, err := os.Stat(filepath.Join(h.home, "go", "SENTINEL")); !os.IsNotExist(err) {
				t.Errorf("prior toolchain file survived the replace: %v", err)
			}
			if got := h.curlCalls(); got != 1 {
				t.Errorf("curl calls = %d, want 1", got)
			}
			h.assertTmpEmpty()
		})
	}
}

// DHF-TEST: keel/requirement-221 (keel/ac-1046)
func TestInstallGoDigestMismatchLeavesGorootUnchanged(t *testing.T) {
	// The committed script runs unmodified: its committed digest is the
	// published one for the real archive, never the stub archive's digest.
	h := newInstallGoHarness(t, "go1.27.5")
	h.seedPriorGo("1.26.0")
	before := h.snapshot()
	stdout, stderr, err := h.run(committedInstallGoScript(t))
	if err == nil {
		t.Fatalf("install_go.sh exited 0 on a digest mismatch\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	expected := regexp.MustCompile(`(?m)^GO_SHA256="([0-9a-f]{64})"$`).FindStringSubmatch(readInstallGoScript(t))
	if expected == nil {
		t.Fatal("install_go.sh has no committed GO_SHA256 literal")
	}
	for _, want := range []string{installGoTarball, expected[1], h.digest} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	assertSnapshotEqual(t, before, h.snapshot())
	if _, err := os.Stat(h.cacheDir); err != nil {
		t.Errorf("toolchain cache dir was pruned on a refused install: %v", err)
	}
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-221 (keel/ac-1048)
func TestInstallGoRefusesMissingOrMalformedDigest(t *testing.T) {
	for _, tc := range []struct{ name, digest string }{
		{"empty", ""},
		{"uppercase", strings.Repeat("A", 64)},
		{"short", strings.Repeat("a", 63)},
		{"long", strings.Repeat("a", 65)},
		{"non_hex", strings.Repeat("g", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newInstallGoHarness(t, "go1.27.5")
			h.seedPriorGo("1.26.0")
			before := h.snapshot()
			stdout, stderr, err := h.run(h.scriptWithDigest(tc.digest))
			if err == nil {
				t.Fatalf("install_go.sh exited 0 with GO_SHA256=%q\nstdout:\n%s\nstderr:\n%s", tc.digest, stdout, stderr)
			}
			if !strings.Contains(stderr, "GO_SHA256") || !strings.Contains(stderr, `"`+tc.digest+`"`) {
				t.Errorf("stderr does not name GO_SHA256 and show the value %q:\n%s", tc.digest, stderr)
			}
			assertSnapshotEqual(t, before, h.snapshot())
			h.assertTmpEmpty()
		})
	}
}

// DHF-TEST: keel/requirement-221 (keel/ac-1050)
func TestInstallGoRefusesWithoutSha256sum(t *testing.T) {
	h := newInstallGoHarness(t, "go1.27.5", "sha256sum")
	h.seedPriorGo("1.26.0")
	before := h.snapshot()
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	if err == nil {
		t.Fatalf("install_go.sh exited 0 without sha256sum\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	if !strings.Contains(stderr, "sha256sum") {
		t.Errorf("stderr does not name sha256sum:\n%s", stderr)
	}
	assertSnapshotEqual(t, before, h.snapshot())
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-221 (keel/ac-1052)
func TestInstallGoAlreadyPinnedSkipsDownload(t *testing.T) {
	h := newInstallGoHarness(t, "go1.27.5")
	h.seedPriorGo("1.27.5")
	before := h.snapshot()
	stdout, stderr, err := h.run(committedInstallGoScript(t))
	if err != nil {
		t.Fatalf("install_go.sh: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if got := h.curlCalls(); got != 0 {
		t.Errorf("curl calls = %d, want 0", got)
	}
	assertSnapshotEqual(t, before, h.snapshot())
	h.assertTmpEmpty()
}
