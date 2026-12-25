package main

import (
	"fmt"
	"strings"
	"testing"

	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact/redactcheck"
)

// keelRawAccessAllowed is the written list of keel places that may read a raw
// secret (keel/ac-1023). A new raw use outside it, or an entry that no longer
// reads one, fails TestKeelRawAccessOnTrackedPackages.
var keelRawAccessAllowed = []string{
	"github.com/david-aggeler/keel/redact.Secret.Equal",
	"github.com/david-aggeler/keel/redact.Secret.ApplyBearer",
	"github.com/david-aggeler/keel/redact.Secret.ApplyBasic",
	"github.com/david-aggeler/keel/redact.Secret.Reader",
	"github.com/david-aggeler/keel/redact.Pseudonym",
	"github.com/david-aggeler/keel/redact.Builder.AddSecret",
	"github.com/david-aggeler/keel/redact.Builder.AddBasicAuth",
	"github.com/david-aggeler/keel/redact.Builder.AddSecretURL",
	"github.com/david-aggeler/keel/redact.configWalk.walk",
	"github.com/david-aggeler/keel/exec.Env.SetSecret",
	"github.com/david-aggeler/keel/exec.Env.SetSecretURL",
	"github.com/david-aggeler/keel/exec.Env.SetGitCredential",
	"github.com/david-aggeler/keel/exec.Env.gitPipes",
	"github.com/david-aggeler/keel/exec.environmentLogger",
}

// rawAccessOnTrackedPackages is the self-check's one call path: the package set
// comes from the gate's tracked-files selector, never from ./..., so gitignored
// scratch content is not evaluated (keel/requirement-85). The working directory
// must lie inside the module at root, because RawAccessIn resolves the module
// from it.
func rawAccessOnTrackedPackages(t testing.TB, root string, allowed ...string) {
	t.Helper()
	packages, err := trackedGoPackages(t.Context(), logging.Discard(), root)
	if err != nil {
		t.Errorf("select tracked packages: %v", err)
		return
	}
	t.Logf("raw-access self-check: %d tracked packages", len(packages))
	redactcheck.RawAccessIn(t, packages, allowed...)
}

// TestKeelRawAccessOnTrackedPackages runs the raw-secret access check on keel
// itself, over the tracked package set and the written allowed list.
//
// DHF-TEST: keel/requirement-219 (keel/ac-1023), keel/requirement-85 (keel/ac-501)
func TestKeelRawAccessOnTrackedPackages(t *testing.T) {
	root := repoRootForTest(t)
	// RawAccessIn ignores allowed entries for unlisted packages, so a package
	// that drops out of the tracked set would hide its stale entries.
	packages, err := trackedGoPackages(t.Context(), logging.Discard(), root)
	if err != nil {
		t.Fatalf("select tracked packages: %v", err)
	}
	tracked := map[string]bool{}
	for _, p := range packages {
		tracked[p] = true
	}
	for _, entry := range keelRawAccessAllowed {
		pkg, ok := allowedEntryPackage(entry)
		if !ok {
			t.Errorf("allowed entry %s names no member of a package in module %s", entry, modulePath)
		} else if !tracked[pkg] {
			t.Errorf("allowed entry %s names package %s, which is not in the tracked set %v", entry, pkg, packages)
		}
	}
	rawAccessOnTrackedPackages(t, root, keelRawAccessAllowed...)
}

// allowedEntryPackage returns the tracked-set pattern of the keel package an
// allowed entry names. An entry is a package import path, optionally followed
// by "." and a member, so the package path ends at the first "." after its
// last "/": "./redact" for "github.com/david-aggeler/keel/redact.Secret.Expose"
// and "." for an entry in the module root package. An entry outside module
// modulePath returns false, so a misspelled module path is reported and not
// mapped to the always-tracked root package.
func allowedEntryPackage(entry string) (string, bool) {
	rest, ok := strings.CutPrefix(entry, modulePath)
	switch {
	case !ok:
		return "", false
	case rest == "" || (rest[0] == '.' && len(rest) > 1):
		return ".", true
	case rest[0] != '/' || len(rest) == 1:
		return "", false
	}
	rel := rest[1:]
	last := strings.LastIndexByte(rel, '/') + 1
	if i := strings.IndexByte(rel[last:], '.'); i >= 0 {
		rel = rel[:last+i]
	}
	return "./" + rel, true
}

// errorRecorder captures Errorf calls so a test can assert on what the check
// reports without failing itself. It relies on RawAccessIn reporting through
// Errorf only; any other failing method reaches the embedded testing.TB.
type errorRecorder struct {
	testing.TB
	errors []string
}

func (r *errorRecorder) Helper() {}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// TestRawAccessSelfCheckIgnoresGitignoredPackages proves the self-check's call
// path does not see a broken Go package under a gitignored directory. The
// "./..." run is the positive control: it shows the broken package is visible
// to the check, so its absence on the tracked path comes from the selector.
//
// DHF-TEST: keel/requirement-85 (keel/ac-501), keel/requirement-219 (keel/ac-1023)
func TestRawAccessSelfCheckIgnoresGitignoredPackages(t *testing.T) {
	root := ignoredPackageFixture(t)
	mkdirAllFixture(t, root, "scratchpad/broken")
	writeFile(t, root, "scratchpad/broken/broken.go", "package broken\n\nvar x int = \"wrong\"\n")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	t.Chdir(root)

	all := &errorRecorder{TB: t}
	redactcheck.RawAccessIn(all, []string{"./..."})
	if !strings.Contains(strings.Join(all.errors, "\n"), "cannot check example.com/fixture/scratchpad/broken:") {
		t.Fatalf("positive control: ./... must report the gitignored broken package, got %q", all.errors)
	}

	tracked := &errorRecorder{TB: t}
	rawAccessOnTrackedPackages(tracked, root)
	if len(tracked.errors) != 0 {
		t.Fatalf("the tracked-set self-check must not see gitignored packages, got %q", tracked.errors)
	}
}

// TestAllowedEntryPackage maps an allowed entry to its tracked-set pattern,
// including an entry in the module root package, and rejects an entry outside
// keel's module, so a misspelled module path cannot pass as the root package.
func TestAllowedEntryPackage(t *testing.T) {
	for entry, want := range map[string]string{
		"github.com/david-aggeler/keel/redact.Secret.Expose": "./redact",
		"github.com/david-aggeler/keel/exec/codex.Run":       "./exec/codex",
		"github.com/david-aggeler/keel.Foo":                  ".",
		"github.com/david-aggeler/keel/v.d/sub.F":            "./v.d/sub",
		"github.com/david-aggeler/keel/redact":               "./redact",
		"github.com/david-aggeler/keel":                      ".",
	} {
		got, ok := allowedEntryPackage(entry)
		if !ok || got != want {
			t.Errorf("allowedEntryPackage(%q) = %q, %v, want %q, true", entry, got, ok, want)
		}
	}
	for _, entry := range []string{
		"github.com/other/keel/redact.Secret.Expose",
		"github.com/david-aggeler/keel-fork/redact.F",
		"example.com/x.F",
		"github.com/david-aggeler/keel/",
	} {
		if got, ok := allowedEntryPackage(entry); ok {
			t.Errorf("allowedEntryPackage(%q) = %q, true, want a rejection: the entry names no keel package member", entry, got)
		}
	}
}
