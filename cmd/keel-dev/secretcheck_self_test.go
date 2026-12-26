package main

import (
	"strings"
	"testing"

	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/secret/secretcheck"
)

// keelCleartextAccessAllowed is the written list of keel functions that may
// reference Use, Cleartext, ApplyBearer or ApplyBasic of a keel/secret carrier
// (keel/ac-1023). It holds no package entry. A new use outside it, or an entry
// whose function is still declared but no longer has a use, fails
// TestKeelCleartextAccessOnTrackedPackages. An entry for a renamed or removed
// function names no declared place and is not reported; remove it by hand.
var keelCleartextAccessAllowed = []string{
	// The builder reads each item's cleartext to assemble a composite value.
	"github.com/david-aggeler/keel/secret.checkBuildItems",
	"github.com/david-aggeler/keel/secret.assemble",
	// The key's cleartext derives the masked authority alias.
	"github.com/david-aggeler/keel/secret.URL.WithMaskedAuthority",
	// keel/redact registers values and derives pseudonyms (keel/requirement-208,
	// keel/requirement-209, keel/requirement-214).
	"github.com/david-aggeler/keel/redact.cleartextOf",
	"github.com/david-aggeler/keel/redact.Builder.AddSecretURL",
	"github.com/david-aggeler/keel/redact.configWalk.leaf",
	"github.com/david-aggeler/keel/redact.Pseudonym",
	// keel/exec hands secrets to a child and masks them in the run
	// (keel/requirement-211).
	"github.com/david-aggeler/keel/exec.envValue.cleartext",
	"github.com/david-aggeler/keel/exec.Env.SetGitCredential",
	"github.com/david-aggeler/keel/exec.Env.gitPipes",
	"github.com/david-aggeler/keel/exec.environmentLogger",
	"github.com/david-aggeler/keel/exec.newSecretStdin",
}

// cleartextAccessOnTrackedPackages runs secretcheck over the gate's tracked
// package set, never over ./..., so gitignored scratch content is not
// evaluated (keel/requirement-85).
func cleartextAccessOnTrackedPackages(t testing.TB, root string, allowed ...string) {
	t.Helper()
	packages, err := trackedGoPackages(t.Context(), logging.Discard(), root)
	if err != nil {
		t.Errorf("select tracked packages: %v", err)
		return
	}
	t.Logf("cleartext-access self-check: %d tracked packages", len(packages))
	secretcheck.NoCleartextAccessIn(t, packages, allowed...)
}

// TestKeelCleartextAccessOnTrackedPackages runs the keel/secret cleartext
// access check on keel itself, over the tracked package set and the written
// allowed list.
//
// DHF-TEST: keel/requirement-219 (keel/ac-1023), keel/requirement-85 (keel/ac-501)
func TestKeelCleartextAccessOnTrackedPackages(t *testing.T) {
	root := repoRootForTest(t)
	// NoCleartextAccessIn ignores allowed entries for unlisted packages, so a
	// package that drops out of the tracked set would hide its stale entries.
	packages, err := trackedGoPackages(t.Context(), logging.Discard(), root)
	if err != nil {
		t.Fatalf("select tracked packages: %v", err)
	}
	tracked := map[string]bool{}
	for _, p := range packages {
		tracked[p] = true
	}
	for _, entry := range keelCleartextAccessAllowed {
		pkg, ok := allowedEntryPackage(entry)
		switch {
		case !ok:
			t.Errorf("allowed entry %s names no member of a package in module %s", entry, modulePath)
		case !tracked[pkg]:
			t.Errorf("allowed entry %s names package %s, which is not in the tracked set %v", entry, pkg, packages)
		case entry == packageImportPath(pkg):
			t.Errorf("allowed entry %s is a package entry; the list holds functions only (keel/ac-1023)", entry)
		}
	}
	cleartextAccessOnTrackedPackages(t, root, keelCleartextAccessAllowed...)
}

// TestCleartextAccessSelfCheckIgnoresGitignoredPackages proves the
// self-check's call path does not see a broken Go package under a gitignored
// directory. The "./..." run is the positive control.
//
// DHF-TEST: keel/requirement-85 (keel/ac-501), keel/requirement-219 (keel/ac-1023)
func TestCleartextAccessSelfCheckIgnoresGitignoredPackages(t *testing.T) {
	root := ignoredPackageFixture(t)
	mkdirAllFixture(t, root, "scratchpad/broken")
	writeFile(t, root, "scratchpad/broken/broken.go", "package broken\n\nvar x int = \"wrong\"\n")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	t.Chdir(root)

	all := &errorRecorder{TB: t}
	secretcheck.NoCleartextAccessIn(all, []string{"./..."})
	if !strings.Contains(strings.Join(all.errors, "\n"), "cannot check example.com/fixture/scratchpad/broken:") {
		t.Fatalf("positive control: ./... must report the gitignored broken package, got %q", all.errors)
	}

	tracked := &errorRecorder{TB: t}
	cleartextAccessOnTrackedPackages(tracked, root)
	if len(tracked.errors) != 0 {
		t.Fatalf("the tracked-set self-check must not see gitignored packages, got %q", tracked.errors)
	}
}

// packageImportPath returns the import path of a tracked-set pattern: "./x"
// is modulePath/x and "." is modulePath.
func packageImportPath(pattern string) string {
	if pattern == "." {
		return modulePath
	}
	return modulePath + "/" + strings.TrimPrefix(pattern, "./")
}

// TestPackageImportPath pins the pattern-to-import-path mapping that the
// package-entry guard of the self-check relies on.
func TestPackageImportPath(t *testing.T) {
	for pattern, want := range map[string]string{
		".":            modulePath,
		"./secret":     modulePath + "/secret",
		"./exec/codex": modulePath + "/exec/codex",
	} {
		if got := packageImportPath(pattern); got != want {
			t.Errorf("packageImportPath(%q) = %q, want %q", pattern, got, want)
		}
	}
}
