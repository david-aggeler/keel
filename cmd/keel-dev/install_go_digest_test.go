package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// installGoTools are the external commands scripts/install_go.sh runs. Tests
// expose them on PATH as symlinks next to the stub curl, so no real curl and no
// network is ever reachable.
var installGoTools = []string{"chmod", "gzip", "head", "mktemp", "mv", "rm", "sed", "sha256sum", "tar"}

const installGoStubCurl = `#!/bin/bash
set -eu
printf 'curl %s\n' "$*" >>"$STUB_CURL_LOG"
out=""
url=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o) out="$2"; shift ;;
    -*) ;;
    *) url="$1" ;;
  esac
  shift
done
if [[ "$url" != "$STUB_WANT_URL" ]]; then
  echo "stub curl: URL $url, want $STUB_WANT_URL" >&2
  exit 22
fi
# The script resolves TMPDIR physically (pwd -P); accept either form.
tmp_real="$(cd -P -- "$TMPDIR" && pwd -P)"
case "$out" in
  "$TMPDIR"/* | "$tmp_real"/*) ;;
  *) echo "stub curl: -o $out is not under TMPDIR $TMPDIR ($tmp_real)" >&2; exit 23 ;;
esac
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
	// pin is the GO_VERSION literal of the committed script; tarball its archive name.
	pin     string
	tarball string
	// env holds extra NAME=value entries for the script's environment.
	env []string
}

// installGoPin parses GO_VERSION and ARCH from the committed script, so a pin
// bump never needs a test edit.
func installGoPin(t *testing.T) (version, tarball string) {
	t.Helper()
	body := readInstallGoScript(t)
	v := regexp.MustCompile(`(?m)^GO_VERSION="([^"]+)"$`).FindStringSubmatch(body)
	a := regexp.MustCompile(`(?m)^ARCH="([^"]+)"$`).FindStringSubmatch(body)
	if v == nil || a == nil {
		t.Fatal("install_go.sh: no GO_VERSION=\"...\" or ARCH=\"...\" literal")
	}
	return v[1], fmt.Sprintf("go%s.linux-%s.tar.gz", v[1], a[1])
}

// newInstallGoHarness builds a HOME, a TMPDIR, a stub PATH and a local Go
// archive that carries go/VERSION=archiveVersion and a stub go/bin/go.
// An empty archiveVersion means the committed pin.
func newInstallGoHarness(t *testing.T, archiveVersion string, omitTools ...string) *installGoHarness {
	t.Helper()
	pin, tarball := installGoPin(t)
	if archiveVersion == "" {
		archiveVersion = "go" + pin
	}
	base := t.TempDir()
	h := &installGoHarness{
		t:        t,
		home:     filepath.Join(base, "home"),
		tmpDir:   filepath.Join(base, "tmp"),
		stubDir:  filepath.Join(base, "stubs"),
		archive:  filepath.Join(base, "archive", tarball),
		curlLog:  filepath.Join(base, "curl.log"),
		cacheDir: filepath.Join(base, "home", ".gopath", "pkg", "mod", "golang.org", "toolchain@v0.0.1-go1.26.0.linux-amd64"),
		pin:      pin,
		tarball:  tarball,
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
	var tools []string
	for _, name := range installGoTools {
		if !omitted[name] {
			tools = append(tools, name)
		}
	}
	// The stub curl uses cp; it is not a tool of the script under test.
	linkHostTools(t, h.stubDir, append(tools, "cp")...)
	if err := os.WriteFile(filepath.Join(h.stubDir, "curl"), []byte(installGoStubCurl), 0o755); err != nil {
		t.Fatal(err)
	}
	data := buildGoArchive(t, archiveVersion, goVersionBody(archiveVersion))
	if err := os.WriteFile(h.archive, data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	h.digest = hex.EncodeToString(sum[:])
	return h
}

// buildGoArchive builds a gzip tar of go/VERSION (first line version) and
// go/bin/go with the given shell body.
func buildGoArchive(t *testing.T, version, goBody string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	entries := []struct {
		name, body string
		mode       int64
	}{
		{"go/VERSION", version + "\ntime 2026-01-01T00:00:00Z\n", 0o644},
		{"go/bin/go", goBody, 0o755},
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
	body, err := os.ReadFile(committedInstallGoScript(t))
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
		"STUB_WANT_URL=https://dl.google.com/go/" + h.tarball,
		"STUB_CHMOD_MARKER=" + h.chmodMarker(),
	}
	cmd.Env = append(cmd.Env, h.env...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return out.String(), errBuf.String(), err
}

// chmodMarker is the file the stub chmod touches each time it runs.
func (h *installGoHarness) chmodMarker() string {
	return filepath.Join(filepath.Dir(h.curlLog), "chmod.marker")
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
	if os.IsNotExist(err) {
		return
	}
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

// assertRefusedBeforeDownload checks a refusal happened before curl ran and
// before the toolchain cache prune.
func (h *installGoHarness) assertRefusedBeforeDownload() {
	h.t.Helper()
	if got := h.curlCalls(); got != 0 {
		h.t.Errorf("curl calls = %d, want 0 (refusal must precede the download)", got)
	}
	if _, err := os.Stat(h.cacheDir); err != nil {
		h.t.Errorf("toolchain cache dir was pruned on a refused install: %v", err)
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
			h := newInstallGoHarness(t, "")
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
			if first := strings.SplitN(string(version), "\n", 2)[0]; first != "go"+h.pin {
				t.Errorf("$HOME/go/VERSION first line = %q, want go%s", first, h.pin)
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
	h := newInstallGoHarness(t, "")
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
	for _, want := range []string{h.tarball, expected[1], h.digest} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	assertSnapshotEqual(t, before, h.snapshot())
	if _, err := os.Stat(h.cacheDir); err != nil {
		t.Errorf("toolchain cache dir was pruned on a refused install: %v", err)
	}
	if got := h.curlCalls(); got != 1 {
		t.Errorf("curl calls = %d, want 1", got)
	}
	if strings.Contains(stdout, "verified") {
		t.Errorf("stdout claims verification on a mismatch:\n%s", stdout)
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
			h := newInstallGoHarness(t, "")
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
			h.assertRefusedBeforeDownload()
			h.assertTmpEmpty()
		})
	}
}

// DHF-TEST: keel/requirement-221 (keel/ac-1050)
func TestInstallGoRefusesWithoutSha256sum(t *testing.T) {
	h := newInstallGoHarness(t, "", "sha256sum")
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
	h.assertRefusedBeforeDownload()
	h.assertTmpEmpty()
}

// DHF-TEST: keel/requirement-221 (keel/ac-1052)
func TestInstallGoAlreadyPinnedSkipsDownload(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedPriorGo(h.pin)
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

// A TMPDIR whose path holds a backslash must not corrupt the computed digest:
// a genuine archive installs.
// DHF-TEST: keel/requirement-221 (keel/ac-1040)
func TestInstallGoVerifiesArchiveUnderBackslashTmpdir(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.tmpDir = filepath.Join(filepath.Dir(h.tmpDir), `tmp\dir`)
	if err := os.MkdirAll(h.tmpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	h.seedPriorGo("1.26.0")
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	if err != nil {
		t.Fatalf("install_go.sh refused a matching archive under TMPDIR=%q: %v\nstdout:\n%s\nstderr:\n%s", h.tmpDir, err, stdout, stderr)
	}
	if !strings.Contains(stdout, "verified for "+h.tarball+": "+h.digest) {
		t.Errorf("stdout does not state the verified digest %s:\n%s", h.digest, stdout)
	}
	h.assertTmpEmpty()
}

// A TMPDIR inside $HOME/go would put the verified archive under the tree the
// replace deletes; the script refuses before any download or GOROOT change.
// DHF-TEST: keel/requirement-221 (keel/ac-1046)
func TestInstallGoRefusesTmpdirInsideGoroot(t *testing.T) {
	for _, tc := range []struct{ name, rel string }{
		{"subdir", filepath.Join("go", "tmp")},
		{"goroot_itself", "go"},
		{"via_symlink", "link"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newInstallGoHarness(t, "")
			h.seedPriorGo("1.26.0")
			if err := os.MkdirAll(filepath.Join(h.home, "go", "tmp"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(h.home, "go", "tmp"), filepath.Join(h.home, "link")); err != nil {
				t.Fatal(err)
			}
			h.tmpDir = filepath.Join(h.home, tc.rel)
			before := h.snapshot()
			stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
			if err == nil {
				t.Fatalf("install_go.sh exited 0 with TMPDIR=%q inside $HOME/go\nstdout:\n%s\nstderr:\n%s", h.tmpDir, stdout, stderr)
			}
			if !strings.Contains(stderr, "TMPDIR") || !strings.Contains(stderr, filepath.Join(h.home, "go")) {
				t.Errorf("stderr does not name TMPDIR and $HOME/go:\n%s", stderr)
			}
			assertSnapshotEqual(t, before, h.snapshot())
			h.assertRefusedBeforeDownload()
		})
	}
}

// installGoStubChmod deletes every file under $TMPDIR, then runs the host chmod.
// install_go.sh runs chmod between the digest check and the replace, so this
// stands in for any path alias (bind mount, hard link, concurrent cleaner) that
// removes the archive after it was verified.
const installGoStubChmod = `#!/bin/bash
rm -f -- "$TMPDIR"/* "$TMPDIR"/.[!.]*
: >>"$STUB_CHMOD_MARKER"
exec %q "$@"
`

// The extract reads the archive that was verified, not whatever the archive
// path names afterwards: an unlink between the check and tar must not leave
// the host without Go.
// DHF-TEST: keel/requirement-221 (keel/ac-1040)
func TestInstallGoExtractsVerifiedArchiveAfterUnlink(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedPriorGo("1.26.0")
	realChmod, err := exec.LookPath("chmod")
	if err != nil {
		t.Fatalf("host prerequisite chmod not found: %v", err)
	}
	stub := filepath.Join(h.stubDir, "chmod")
	if err := os.Remove(stub); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stub, []byte(fmt.Sprintf(installGoStubChmod, realChmod)), 0o755); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	if err != nil {
		t.Fatalf("install_go.sh lost the verified archive: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if _, err := os.Stat(h.chmodMarker()); err != nil {
		t.Fatalf("stub chmod never ran, so the unlink path was not exercised: %v", err)
	}
	version, err := os.ReadFile(filepath.Join(h.home, "go", "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	if first := strings.SplitN(string(version), "\n", 2)[0]; first != "go"+h.pin {
		t.Errorf("$HOME/go/VERSION first line = %q, want go%s", first, h.pin)
	}
	h.assertTmpEmpty()
}

// A TMPDIR that is missing or not a directory refuses before the download,
// with stderr naming the cause.
// DHF-TEST: keel/requirement-221 (keel/ac-1046)
func TestInstallGoRefusesInaccessibleTmpdir(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(path string) error
	}{
		{"missing", func(string) error { return nil }},
		{"regular_file", func(path string) error { return os.WriteFile(path, []byte("x"), 0o644) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newInstallGoHarness(t, "")
			h.seedPriorGo("1.26.0")
			h.tmpDir = filepath.Join(filepath.Dir(h.tmpDir), "tmp-"+tc.name)
			if err := tc.make(h.tmpDir); err != nil {
				t.Fatal(err)
			}
			before := h.snapshot()
			stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
			if err == nil {
				t.Fatalf("install_go.sh exited 0 with TMPDIR=%q\nstdout:\n%s\nstderr:\n%s", h.tmpDir, stdout, stderr)
			}
			if !strings.Contains(stderr, "TMPDIR") || !strings.Contains(stderr, "not an accessible directory") {
				t.Errorf("stderr does not name the TMPDIR cause:\n%s", stderr)
			}
			assertSnapshotEqual(t, before, h.snapshot())
			h.assertRefusedBeforeDownload()
		})
	}
}

// A TMPDIR reached through a symlink is valid: the script hands curl the
// physical path, and a matching archive installs.
// DHF-TEST: keel/requirement-221 (keel/ac-1040)
func TestInstallGoInstallsUnderSymlinkedTmpdir(t *testing.T) {
	h := newInstallGoHarness(t, "")
	h.seedPriorGo("1.26.0")
	link := filepath.Join(filepath.Dir(h.tmpDir), "tmp-link")
	if err := os.Symlink(h.tmpDir, link); err != nil {
		t.Fatal(err)
	}
	h.tmpDir = link
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	if err != nil {
		t.Fatalf("install_go.sh refused a matching archive under TMPDIR=%q: %v\nstdout:\n%s\nstderr:\n%s", h.tmpDir, err, stdout, stderr)
	}
	if !strings.Contains(stdout, "verified for "+h.tarball+": "+h.digest) {
		t.Errorf("stdout does not state the verified digest %s:\n%s", h.digest, stdout)
	}
	if got := h.curlCalls(); got != 1 {
		t.Errorf("curl calls = %d, want 1", got)
	}
	h.assertTmpEmpty()
}

// A $HOME/go that exists but cannot be entered refuses before the download,
// with stderr naming the cause.
// DHF-TEST: keel/requirement-221 (keel/ac-1046)
func TestInstallGoRefusesInaccessibleGoroot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions; mode 000 does not block cd")
	}
	h := newInstallGoHarness(t, "")
	h.seedPriorGo("1.26.0")
	goRoot := filepath.Join(h.home, "go")
	before := h.snapshot()
	if err := os.Chmod(goRoot, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(goRoot, 0o755) })
	stdout, stderr, err := h.run(h.scriptWithDigest(h.digest))
	if err == nil {
		t.Fatalf("install_go.sh exited 0 with an inaccessible $HOME/go\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	if !strings.Contains(stderr, goRoot) || !strings.Contains(stderr, "not an accessible directory") {
		t.Errorf("stderr does not name $HOME/go and the cause:\n%s", stderr)
	}
	if err := os.Chmod(goRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	assertSnapshotEqual(t, before, h.snapshot())
	h.assertRefusedBeforeDownload()
	h.assertTmpEmpty()
}
