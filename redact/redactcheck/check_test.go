package redactcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact/redactcheck"
)

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1020
func TestUses(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
	t.Chdir("testdata/uses")
	out, err := exec.Command("go", "test", "-count=1", ".").CombinedOutput()
	if err == nil || strings.Count(string(out), "reads a raw secret with") != 7 {
		t.Fatalf("want seven findings, err=%v: %s", err, out)
	}
	for _, want := range []string{
		"uses.go:9:15: example.test/m.initial reads a raw secret with Secret.Expose",
		"uses.go:17:2: example.test/m.Uses reads a raw secret with Secret.Expose",
		"uses.go:18:2: example.test/m.Uses reads a raw secret with SecretURL.Expose",
		"uses.go:19:11: example.test/m.Uses reads a raw secret with Secret.Reader",
		"uses.go:20:6: example.test/m.Uses reads a raw secret with Secret.Expose",
		"uses.go:21:6: example.test/m.Uses reads a raw secret with Secret.Expose",
		"uses.go:22:2: example.test/m.Uses reads a raw secret with Secret.Expose",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %q: %s", want, out)
		}
	}
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1021
func TestAllowed(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
	t.Chdir("testdata/uses")
	t.Setenv("ALLOWED", "example.test/m.Uses,example.test/m.initial")
	out, err := exec.Command("go", "test", "-count=1", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Setenv("ALLOWED", "example.test/m,example.test/m.Close")
	out, err = exec.Command("go", "test", "-count=1", ".").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "allowed place example.test/m.Close reads no raw secret") {
		t.Fatalf("%v: %s", err, out)
	}
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1022
func TestBrokenModule(t *testing.T) {
	dir := t.TempDir()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":        "module broken.test/m\n\ngo 1.27.5\nrequire github.com/david-aggeler/keel v0.0.0\nreplace github.com/david-aggeler/keel => " + root + "\n",
		"check_test.go": "package m\nimport (\"testing\"; \"github.com/david-aggeler/keel/redact/redactcheck\")\nfunc TestCheck(t *testing.T) { redactcheck.RawAccess(t) }\n",
		"bad/bad.go":    "package bad\nvar x int = \"wrong\"\n",
	}
	for name, data := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	out, err := exec.Command("go", "test", "-count=1", ".").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "keel/redact/redactcheck: cannot check broken.test/m/bad:") {
		t.Fatalf("%v: %s", err, out)
	}
}

// TestPackageSubset proves RawAccessIn checks exactly the listed patterns. The
// fixture module holds package a with a raw use, package b that does not
// compile, and a clean package c whose test calls the check. The "./..."
// case is the positive control: it shows a and b are visible to the check, so
// their absence from the "./c" output is not an artefact of the fixture. An
// empty list fails, and so does each pattern that matches no package, also
// when another pattern matches one.
//
// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1064
func TestPackageSubset(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
	t.Chdir(filepath.Join(redactcheck.CopyFixture(t, "subset"), "c"))
	run := func(packages string) (string, error) {
		t.Helper()
		t.Setenv("PACKAGES", packages)
		out, err := exec.Command("go", "test", "-count=1", ".").CombinedOutput()
		return string(out), err
	}

	out, err := run("./...")
	if err == nil ||
		!strings.Contains(out, "example.test/subset/a.Read reads a raw secret with Secret.Expose") ||
		!strings.Contains(out, "keel/redact/redactcheck: cannot check example.test/subset/b:") {
		t.Fatalf("positive control: ./... must report a and b: %v: %s", err, out)
	}

	out, err = run("./c")
	if err != nil {
		t.Fatalf("./c must pass: %v: %s", err, out)
	}
	for _, unlisted := range []string{"example.test/subset/a", "example.test/subset/b"} {
		if strings.Contains(out, unlisted) {
			t.Errorf("./c output names unlisted package %s: %s", unlisted, out)
		}
	}

	out, err = run("")
	if err == nil || !strings.Contains(out, "keel/redact/redactcheck: cannot check: the package list is empty") {
		t.Fatalf("an empty package list must fail: %v: %s", err, out)
	}

	// go list only warns on a pattern that matches no package and exits 0.
	out, err = run("./nomatch/...")
	if err == nil || !strings.Contains(out, "keel/redact/redactcheck: cannot check: patterns [./nomatch/...] matched no package") {
		t.Fatalf("a pattern that matches no package must fail: %v: %s", err, out)
	}

	// Each pattern must match a package: a zero-match pattern next to a
	// matching one is not hidden by the other's match.
	out, err = run("./c,./nomatch/...")
	if err == nil || !strings.Contains(out, "keel/redact/redactcheck: cannot check: patterns [./nomatch/...] matched no package") {
		t.Fatalf("a zero-match pattern next to a matching one must fail: %v: %s", err, out)
	}
	if strings.Contains(out, "[./c") {
		t.Errorf("the matching pattern ./c must not be reported: %s", out)
	}

	// Two spellings of one zero-match pattern are reported once.
	out, err = run("./nomatch/...,./nomatch/.../")
	if err == nil || !strings.Contains(out, "keel/redact/redactcheck: cannot check: patterns [./nomatch/...] matched no package") {
		t.Fatalf("two spellings of one zero-match pattern must be reported once: %v: %s", err, out)
	}

	// go list accepts these spellings of ./c and writes the cleaned form to
	// Match, so a pattern that matches is never reported for its spelling.
	for _, spelling := range []string{"./c/", ".//c", "./c/../c", `./c\`, `.\c`} {
		out, err = run(spelling)
		if err != nil || strings.Contains(out, "matched no package") {
			t.Errorf("%s matches package c and must pass: %v: %s", spelling, err, out)
		}
	}
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1020
func TestNested(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
	t.Chdir("testdata/uses/nested/deeper")
	out, err := exec.Command("go", "test", "-count=1", ".").CombinedOutput()
	if err == nil || strings.Count(string(out), "reads a raw secret with") != 7 {
		t.Fatalf("want seven findings, err=%v: %s", err, out)
	}
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1023
func TestDependencies(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "github.com/david-aggeler/keel/redact/redactcheck").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, dep := range strings.Fields(string(out)) {
		if !strings.HasPrefix(dep, "github.com/david-aggeler/keel/") {
			t.Errorf("external dependency %s", dep)
		}
	}
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1021
func TestAllowedMatrix(t *testing.T) {
	t.Chdir("testdata/allowed")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	base := "example.test/m/db.Open,example.test/m/db.Pool.Connect,example.test/m/db.dsn,example.test/m/mail"
	for _, tc := range []struct{ name, allowed, tags, want string }{
		{"all", base, "", ""},
		{"missing", strings.TrimPrefix(base, "example.test/m/db.Open,"), "", "example.test/m/db.Open reads a raw secret"},
		{"stale", base + ",example.test/m/db.Close", "", "allowed place example.test/m/db.Close reads no raw secret"},
		{"excluded", base + ",example.test/m/db.Sync", "", ""},
		{"included", base, "special", "example.test/m/db.Sync reads a raw secret"},
		{"includedAllowed", base + ",example.test/m/db.Sync", "special", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALLOWED", tc.allowed)
			t.Setenv("GOFLAGS", "-mod=mod")
			args := []string{"test", "-count=1"}
			if tc.tags != "" {
				args = append(args, "-tags", tc.tags)
			}
			args = append(args, ".")
			out, err := exec.Command("go", args...).CombinedOutput()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			} else if err == nil || !strings.Contains(string(out), tc.want) || strings.Count(string(out), "reads ") != 1 {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1022
func TestInvalidModule(t *testing.T) {
	if os.Getenv("REDACTCHECK_INVALID_HELPER") == "1" {
		// The helper runs in a temporary module with an invalid go.mod. It
		// passes "./..." to RawAccessIn, the call path RawAccess delegates to,
		// because keel's tests may not call RawAccess (keel/ac-1065).
		redactcheck.RawAccessIn(t, []string{"./..."})
		return
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("invalid go.mod"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REDACTCHECK_INVALID_HELPER", "1")
	t.Setenv("GOWORK", "off")
	cmd := exec.Command(os.Args[0], "-test.run=^TestInvalidModule$")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Count(string(out), "keel/redact/redactcheck: cannot check module:") != 1 || !strings.Contains(string(out), "go.mod") {
		t.Fatalf("%v: %s", err, out)
	}
}

// DHF-TEST: keel/requirement-219
func TestCgo(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
	t.Setenv("CGO_ENABLED", "1")
	requireGoProgram(t, "cgo compiler and execution", "package main\nimport \"C\"\nfunc main() {}\n")
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module cgo.test/m\n\ngo 1.27.5\nrequire github.com/david-aggeler/keel v0.0.0\nreplace github.com/david-aggeler/keel => " + root + "\n",
		"use.go": `package m
/* typedef int number; */
import "C"
import "github.com/david-aggeler/keel/redact"
var number C.number
func Read() string { number = 1; return redact.NewSecret("fixture").Expose() }
`,
		"check_test.go": `package m
import ("testing"; "os"; "github.com/david-aggeler/keel/redact/redactcheck")
func TestCheck(t *testing.T) { if os.Getenv("ALLOW_CGO") == "1" { redactcheck.RawAccess(t, "cgo.test/m.Read") } else { redactcheck.RawAccess(t) } }
`,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	for _, allowed := range []string{"1", "0"} {
		t.Setenv("ALLOW_CGO", allowed)
		out, err := exec.Command("go", "test", "-count=1", ".").CombinedOutput()
		if allowed == "1" {
			if err != nil {
				t.Fatalf("valid cgo package: %v: %s", err, out)
			}
		} else if err == nil || strings.Contains(string(out), "cannot check") || strings.Count(string(out), "cgo.test/m.Read reads a raw secret with Secret.Expose") != 1 || !strings.Contains(string(out), "use.go:6:") {
			t.Fatalf("want original-source raw use: %v: %s", err, out)
		}
	}
}

// DHF-TEST: keel/requirement-219
func TestTargetSizes(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOARCH", "386")
	t.Setenv("CGO_ENABLED", "0")
	requireGoProgram(t, "386 execution", "package main\nfunc main() {}\n")
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module sizes.test/m\n\ngo 1.27.5\nrequire github.com/david-aggeler/keel v0.0.0\nreplace github.com/david-aggeler/keel => " + root + "\n",
		"use.go": `package m
import ("unsafe"; "github.com/david-aggeler/keel/redact")
var _ [4-unsafe.Sizeof(uintptr(0))]byte
func Read() string { return redact.NewSecret("fixture").Expose() }
`,
		"check_test.go": `package m
import ("testing"; "github.com/david-aggeler/keel/redact/redactcheck")
func TestCheck(t *testing.T) { redactcheck.RawAccess(t) }
`,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	out, err := exec.Command("go", "test", "-count=1", ".").CombinedOutput()
	if err == nil || strings.Contains(string(out), "cannot check") || strings.Count(string(out), "sizes.test/m.Read reads a raw secret with Secret.Expose") != 1 {
		t.Fatalf("want raw-use finding on 386: %v: %s", err, out)
	}
}

// requireGoProgram checks optional host prerequisites independently of the regression
// fixture, so a checker failure cannot be mistaken for an unavailable prerequisite.
func requireGoProgram(t *testing.T, prerequisite, source string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("go", "run", path).CombinedOutput()
	if err != nil {
		t.Skipf("%s unavailable: %v: %s", prerequisite, err, out)
	}
}
