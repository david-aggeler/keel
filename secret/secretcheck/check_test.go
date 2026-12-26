package secretcheck_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/secret/secretcheck"
)

// offline sets the environment every fixture run uses: no workspace, no
// network, and a module graph resolved from the fixture's own go.mod with its
// replace of keel (keel/ac-1020).
func offline(t *testing.T) {
	t.Helper()
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
}

// goTest runs go test in the working directory and returns its output.
func goTest(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command("go", append(append([]string{"test", "-count=1"}, args...), ".")...).CombinedOutput()
	return string(out), err
}

var findingPattern = regexp.MustCompile(`[A-Za-z0-9_]+\.go:\d+:\d+: \S+ references \S+ outside the allowed places`)

// findings returns the use findings in out, as <base file>:<line>:<column>:
// <place> references <method>, sorted.
func findings(out string) []string {
	got := findingPattern.FindAllString(out, -1)
	slices.Sort(got)
	return got
}

// assertFindings requires exactly the use findings want and no other checker
// line: a "cannot check" or "unused allowed place" line also fails it.
func assertFindings(t *testing.T, out string, err error, want []string) {
	t.Helper()
	slices.Sort(want)
	if got := findings(out); !slices.Equal(got, want) {
		t.Fatalf("findings:\n got  %q\n want %q\nerr=%v output:\n%s", got, want, err, out)
	}
	if strings.Contains(out, "keel/secret/secretcheck:") || strings.Contains(out, "unused allowed place") {
		t.Fatalf("output has a checker line other than the use findings: %s", out)
	}
	if len(want) > 0 && err == nil {
		t.Fatalf("the fixture test must fail with %d findings, it passed: %s", len(want), out)
	}
}

// usesFindings are the nine uses of the uses fixture (keel/ac-1020).
var usesFindings = []string{
	"uses.go:15:15: example.test/m.initial references Value.Use outside the allowed places",
	"uses.go:32:6: example.test/m.Uses references Value.Use outside the allowed places",
	"uses.go:33:6: example.test/m.Uses references URL.Use outside the allowed places",
	"uses.go:34:15: example.test/m.Uses references Value.Cleartext outside the allowed places",
	"uses.go:35:6: example.test/m.Uses references URL.Cleartext outside the allowed places",
	"uses.go:36:6: example.test/m.Uses references Value.Use outside the allowed places",
	"uses.go:37:6: example.test/m.Uses references Value.Use outside the allowed places",
	"uses.go:38:6: example.test/m.Uses references Value.Use outside the allowed places",
	"uses.go:39:6: example.test/m.Uses references Value.ApplyBearer outside the allowed places",
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1020
func TestUses(t *testing.T) {
	offline(t)
	t.Chdir(secretcheck.CopyFixture(t, "uses"))
	out, err := goTest(t)
	assertFindings(t, out, err, usesFindings)
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1020
func TestNested(t *testing.T) {
	offline(t)
	t.Chdir(filepath.Join(secretcheck.CopyFixture(t, "uses"), "nested", "deeper"))
	out, err := goTest(t)
	assertFindings(t, out, err, usesFindings)
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1104
func TestSetterTypes(t *testing.T) {
	offline(t)
	t.Chdir(secretcheck.CopyFixture(t, "setters"))
	out, err := goTest(t)
	assertFindings(t, out, err, []string{
		"setters.go:39:6: example.test/setters.Defined references Value.ApplyBearer outside the allowed places",
		"setters.go:44:6: example.test/setters.Embedded references Value.ApplyBearer outside the allowed places",
		"setters.go:55:6: example.test/setters.Interface references Value.ApplyBearer outside the allowed places",
		"setters.go:60:6: example.test/setters.Custom references Value.ApplyBearer outside the allowed places",
		"setters.go:65:6: example.test/setters.MethodValue references Value.ApplyBasic outside the allowed places",
		"setters.go:70:6: example.test/setters.MethodExpression references Value.ApplyBearer outside the allowed places",
	})
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1021
func TestAllowedMatrix(t *testing.T) {
	offline(t)
	t.Chdir(secretcheck.CopyFixture(t, "allowed"))
	base := "example.test/m/db.Open,example.test/m/db.Pool.Connect,example.test/m/db.dsn,example.test/m/mail"
	for _, tc := range []struct{ name, allowed, tags, want string }{
		{"all", base, "", ""},
		{"missing", strings.TrimPrefix(base, "example.test/m/db.Open,"), "", "example.test/m/db.Open references Value.Cleartext outside the allowed places"},
		{"stale", base + ",example.test/m/db.Close", "", "unused allowed place example.test/m/db.Close"},
		{"excluded", base + ",example.test/m/db.Sync", "", ""},
		{"included", base, "special", "example.test/m/db.Sync references Value.Cleartext outside the allowed places"},
		{"includedAllowed", base + ",example.test/m/db.Sync", "special", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALLOWED", tc.allowed)
			var args []string
			if tc.tags != "" {
				args = []string{"-tags", tc.tags}
			}
			out, err := goTest(t, args...)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				return
			}
			n := strings.Count(out, "outside the allowed places") + strings.Count(out, "unused allowed place")
			if err == nil || !strings.Contains(out, tc.want) || n != 1 {
				t.Fatalf("want exactly one finding %q, got %d: %v: %s", tc.want, n, err, out)
			}
		})
	}
}

// writeModule writes files into a fresh temporary module whose go.mod
// resolves keel to this checkout, and returns its directory.
func writeModule(t *testing.T, module string, files map[string]string) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files["go.mod"] = "module " + module + "\n\ngo 1.27.5\n\nrequire github.com/david-aggeler/keel v0.0.0\n\nreplace github.com/david-aggeler/keel => " + root + "\n"
	for name, data := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1022
func TestBrokenPackage(t *testing.T) {
	offline(t)
	t.Chdir(writeModule(t, "broken.test/m", map[string]string{
		"check_test.go": "package m\nimport (\"testing\"; \"github.com/david-aggeler/keel/secret/secretcheck\")\nfunc TestCheck(t *testing.T) { secretcheck.NoCleartextAccess(t) }\n",
		"bad/bad.go":    "package bad\nvar x int = \"wrong\"\n",
	}))
	out, err := goTest(t)
	if err == nil || !strings.Contains(out, "keel/secret/secretcheck: cannot check broken.test/m/bad:") || len(findings(out)) != 0 {
		t.Fatalf("%v: %s", err, out)
	}
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1022
func TestInvalidModule(t *testing.T) {
	if os.Getenv("SECRETCHECK_INVALID_HELPER") == "1" {
		// The helper runs in a temporary module with an invalid go.mod. It
		// passes "./..." to NoCleartextAccessIn, the call path NoCleartextAccess
		// delegates to, because keel's tests may not run a module-wide check
		// (keel/ac-1065).
		secretcheck.NoCleartextAccessIn(t, []string{"./..."})
		return
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("invalid go.mod"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SECRETCHECK_INVALID_HELPER", "1")
	t.Setenv("GOWORK", "off")
	cmd := exec.Command(os.Args[0], "-test.run=^TestInvalidModule$")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Count(string(out), "keel/secret/secretcheck: cannot check module:") != 1 || !strings.Contains(string(out), "go.mod") || strings.Count(string(out), "keel/secret/secretcheck:") != 1 {
		t.Fatalf("%v: %s", err, out)
	}
}

// TestPackageSubset proves NoCleartextAccessIn checks exactly the listed
// patterns. The fixture module holds package a with a cleartext use, package b
// that does not compile, and a clean package c whose test calls the check. The
// "./..." case is the positive control: it shows a and b are visible to the
// check, so their absence from the "./c" output is not an artefact of the
// fixture. An empty list fails, and so does each pattern that matches no
// package, also when another pattern matches one.
//
// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1064
func TestPackageSubset(t *testing.T) {
	offline(t)
	t.Chdir(filepath.Join(secretcheck.CopyFixture(t, "subset"), "c"))
	run := func(packages string) (string, error) {
		t.Helper()
		t.Setenv("PACKAGES", packages)
		return goTest(t)
	}

	out, err := run("./...")
	if err == nil ||
		!strings.Contains(out, "example.test/subset/a.Read references Value.Cleartext") ||
		!strings.Contains(out, "keel/secret/secretcheck: cannot check example.test/subset/b:") {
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
	if err == nil || !strings.Contains(out, "keel/secret/secretcheck: cannot check: the package list is empty") {
		t.Fatalf("an empty package list must fail: %v: %s", err, out)
	}

	// go list only warns on a pattern that matches no package and exits 0.
	out, err = run("./nomatch/...")
	if err == nil || !strings.Contains(out, "keel/secret/secretcheck: cannot check: patterns [./nomatch/...] matched no package") {
		t.Fatalf("a pattern that matches no package must fail: %v: %s", err, out)
	}

	out, err = run("./c,./nomatch/...")
	if err == nil || !strings.Contains(out, "keel/secret/secretcheck: cannot check: patterns [./nomatch/...] matched no package") {
		t.Fatalf("a zero-match pattern next to a matching one must fail: %v: %s", err, out)
	}
	if strings.Contains(out, "[./c") {
		t.Errorf("the matching pattern ./c must not be reported: %s", out)
	}

	out, err = run("./nomatch/...,./nomatch/.../")
	if err == nil || !strings.Contains(out, "keel/secret/secretcheck: cannot check: patterns [./nomatch/...] matched no package") {
		t.Fatalf("two spellings of one zero-match pattern must be reported once: %v: %s", err, out)
	}

	for _, spelling := range []string{"./c/", ".//c", "./c/../c", `./c\`, `.\c`} {
		out, err = run(spelling)
		if err != nil || strings.Contains(out, "matched no package") {
			t.Errorf("%s matches package c and must pass: %v: %s", spelling, err, out)
		}
	}
}

// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1023
// DHF-TEST: keel/ac-1104
func TestDependencies(t *testing.T) {
	t.Setenv("GOWORK", "off")
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", "github.com/david-aggeler/keel/secret/secretcheck").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, "go/types") {
		t.Fatalf("positive control: the dependency list must hold go/types: %s", out)
	}
	for _, dep := range deps {
		first, _, _ := strings.Cut(dep, "/")
		keel := dep == "github.com/david-aggeler/keel" || strings.HasPrefix(dep, "github.com/david-aggeler/keel/")
		if dep == "net/http" || (strings.Contains(first, ".") && !keel) {
			t.Errorf("dependency %s is neither a standard library package nor a keel package, or is net/http", dep)
		}
	}
}

// DHF-TEST: keel/requirement-219
func TestCgo(t *testing.T) {
	offline(t)
	t.Setenv("CGO_ENABLED", "1")
	requireGoProgram(t, "cgo compiler and execution", "package main\nimport \"C\"\nfunc main() {}\n")
	t.Chdir(writeModule(t, "cgo.test/m", map[string]string{
		"use.go": `package m
/* typedef int number; */
import "C"
import "github.com/david-aggeler/keel/secret"
var number C.number
func Read() secret.Cleartext { number = 1; return secret.New("fixture").Cleartext() }
`,
		"check_test.go": `package m
import ("testing"; "os"; "github.com/david-aggeler/keel/secret/secretcheck")
func TestCheck(t *testing.T) { if os.Getenv("ALLOW_CGO") == "1" { secretcheck.NoCleartextAccess(t, "cgo.test/m.Read") } else { secretcheck.NoCleartextAccess(t) } }
`,
	}))
	t.Setenv("ALLOW_CGO", "1")
	if out, err := goTest(t); err != nil {
		t.Fatalf("valid cgo package: %v: %s", err, out)
	}
	t.Setenv("ALLOW_CGO", "0")
	out, err := goTest(t)
	if err == nil || strings.Contains(out, "cannot check") || strings.Count(out, "cgo.test/m.Read references Value.Cleartext") != 1 || !strings.Contains(out, "use.go:6:") {
		t.Fatalf("want original-source use: %v: %s", err, out)
	}
}

// DHF-TEST: keel/requirement-219
func TestTargetSizes(t *testing.T) {
	offline(t)
	t.Setenv("GOARCH", "386")
	t.Setenv("CGO_ENABLED", "0")
	requireGoProgram(t, "386 execution", "package main\nfunc main() {}\n")
	t.Chdir(writeModule(t, "sizes.test/m", map[string]string{
		"use.go": `package m
import ("unsafe"; "github.com/david-aggeler/keel/secret")
var _ [4-unsafe.Sizeof(uintptr(0))]byte
func Read() secret.Cleartext { return secret.New("fixture").Cleartext() }
`,
		"check_test.go": `package m
import ("testing"; "github.com/david-aggeler/keel/secret/secretcheck")
func TestCheck(t *testing.T) { secretcheck.NoCleartextAccess(t) }
`,
	}))
	out, err := goTest(t)
	if err == nil || strings.Contains(out, "cannot check") || strings.Count(out, "sizes.test/m.Read references Value.Cleartext") != 1 {
		t.Fatalf("want a use finding on 386: %v: %s", err, out)
	}
}

// TestRaceBuild proves the check reads the file set of a -race test binary:
// a use in a //go:build race file is reported under go test -race. The run
// without -race is the positive control that the file is race-only.
//
// DHF-TEST: keel/requirement-219
func TestRaceBuild(t *testing.T) {
	offline(t)
	requireGoProgram(t, "race detector", "package main\nfunc main() {}\n", "-race")
	t.Chdir(writeModule(t, "race.test/m", map[string]string{
		"m.go": "package m\n",
		"race.go": `//go:build race

package m

import "github.com/david-aggeler/keel/secret"

func none([]byte) error { return nil }

func RaceOnly() { _ = secret.New("fixture").Use(none) }
`,
		"check_test.go": "package m\nimport (\"testing\"; \"github.com/david-aggeler/keel/secret/secretcheck\")\nfunc TestCheck(t *testing.T) { secretcheck.NoCleartextAccess(t) }\n",
	}))
	if out, err := goTest(t); err != nil {
		t.Fatalf("positive control: without -race the race file is not compiled: %v: %s", err, out)
	}
	out, err := goTest(t, "-race")
	assertFindings(t, out, err, []string{"race.go:9:23: race.test/m.RaceOnly references Value.Use outside the allowed places"})
}

// TestMultiNameInitializer proves a multi-value package-level initializer
// belongs to every name it initializes: an allowed entry for either name
// permits the use, and the entry is not reported as unused.
//
// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1021
func TestMultiNameInitializer(t *testing.T) {
	offline(t)
	t.Chdir(writeModule(t, "multi.test/m", map[string]string{
		"m.go": `package m

import "github.com/david-aggeler/keel/secret"

func none([]byte) error { return nil }

var first, second = func() (error, error) { return nil, secret.New("fixture").Use(none) }()
`,
		"check_test.go": "package m\nimport (\"os\"; \"strings\"; \"testing\"; \"github.com/david-aggeler/keel/secret/secretcheck\")\nfunc TestCheck(t *testing.T) { secretcheck.NoCleartextAccess(t, strings.Split(os.Getenv(\"ALLOWED\"), \",\")...) }\n",
	}))
	for _, allowed := range []string{"multi.test/m.first", "multi.test/m.second", "multi.test/m.first,multi.test/m.second"} {
		t.Setenv("ALLOWED", allowed)
		if out, err := goTest(t); err != nil {
			t.Errorf("allowed %s must permit the initializer: %v: %s", allowed, err, out)
		}
	}
	t.Setenv("ALLOWED", "")
	out, err := goTest(t)
	if err == nil || strings.Count(out, "outside the allowed places") != 1 || !strings.Contains(out, "multi.test/m.first references Value.Use") {
		t.Fatalf("without an entry the initializer must give one finding: %v: %s", err, out)
	}
}

// TestGoEnvWarning proves a warning that go env writes on stderr does not
// become part of the module root. With GOPATH equal to GOROOT, go env GOMOD
// exits 0, prints the go.mod path on stdout and a warning on stderr.
//
// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1022
func TestGoEnvWarning(t *testing.T) {
	if os.Getenv("SECRETCHECK_WARNING_HELPER") == "1" {
		secretcheck.NoCleartextAccessIn(t, []string{"./..."})
		return
	}
	offline(t)
	query := func(name string) string {
		t.Helper()
		out, err := exec.Command("go", "env", name).Output()
		if err != nil {
			t.Fatalf("go env %s: %v", name, err)
		}
		return strings.TrimSpace(string(out))
	}
	goroot, moduleCache := query("GOROOT"), query("GOMODCACHE")
	dir := writeModule(t, "warning.test/m", map[string]string{
		"m.go": "package m\nimport \"github.com/david-aggeler/keel/secret\"\nfunc Read() secret.Cleartext { return secret.New(\"fixture\").Cleartext() }\n",
	})
	t.Setenv("GOMODCACHE", moduleCache)
	t.Setenv("GOPATH", goroot)
	probe := exec.Command("go", "env", "GOMOD")
	probe.Dir = dir
	var stderr strings.Builder
	probe.Stderr = &stderr
	if _, err := probe.Output(); err != nil || !strings.Contains(stderr.String(), "warning:") {
		t.Fatalf("positive control: go env GOMOD must exit 0 with a warning on stderr: %v: %q", err, stderr.String())
	}
	t.Setenv("SECRETCHECK_WARNING_HELPER", "1")
	cmd := exec.Command(os.Args[0], "-test.run=^TestGoEnvWarning$")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(out), "cannot check") || strings.Count(string(out), "warning.test/m.Read references Value.Cleartext outside the allowed places") != 1 {
		t.Fatalf("want exactly the use finding and no cannot check: %v: %s", err, out)
	}
}

// requireGoProgram checks optional host prerequisites independently of the
// fixture, so a checker failure cannot be mistaken for an unavailable
// prerequisite. flags go to go run before the source file.
func requireGoProgram(t *testing.T, prerequisite, source string, flags ...string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", append(append([]string{"run"}, flags...), path)...).CombinedOutput(); err != nil {
		t.Skipf("%s unavailable: %v: %s", prerequisite, err, out)
	}
}
