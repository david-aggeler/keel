package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const rawAccessLintPolicy = "no-module-wide-raw-access-check"

// TestLintRejectsModuleWideRawAccessInATest proves the ac-1065 policy fails the
// gate on the shape keel/issue-310 measured: a tracked test that checks raw
// secret access through secretcheck.NoCleartextAccess, whose ./... reaches gitignored
// scratchpad/ packages. The fixture is the call TestKeel made at d42dc47.
//
// DHF-TEST: keel/requirement-85 (keel/ac-1065)
func TestLintRejectsModuleWideRawAccessInATest(t *testing.T) {
	dir := treeWalkFixture(t, "check_test.go", `package sample_test

import (
	"testing"

	"github.com/david-aggeler/keel/secret/secretcheck"
)

func TestKeel(t *testing.T) {
	secretcheck.NoCleartextAccess(t,
		"github.com/david-aggeler/keel/secret.checkBuildItems",
	)
}
`)
	err := runLint(dir, lintFixtureFiles(t, dir))
	if err == nil {
		t.Fatal("a tracked test calling secretcheck.NoCleartextAccess should fail lint, got nil")
	}
	got := err.Error()
	for _, want := range []string{rawAccessLintPolicy, filepath.Join("sample", "check_test.go") + ":10", "secretcheck.NoCleartextAccessIn", "tracked package set", "keel/requirement-85"} {
		if !strings.Contains(got, want) {
			t.Fatalf("raw-access violation missing %q:\n%s", want, got)
		}
	}
}

// TestLintRejectsModuleWideRawAccessShapes proves the policy follows the import
// rather than the spelling: an aliased import, a dot import, an alias that
// follows a blank import of the same path, and a function value taken without
// a call all reach the same ./... enumeration.
//
// DHF-TEST: keel/requirement-85 (keel/ac-1065)
func TestLintRejectsModuleWideRawAccessShapes(t *testing.T) {
	cases := []struct{ name, src string }{
		{"aliased import", `package sample_test

import (
	"testing"

	rc "github.com/david-aggeler/keel/secret/secretcheck"
)

func TestKeel(t *testing.T) { rc.NoCleartextAccess(t) }
`},
		{"dot import", `package sample_test

import (
	"testing"

	. "github.com/david-aggeler/keel/secret/secretcheck"
)

func TestKeel(t *testing.T) { NoCleartextAccess(t) }
`},
		{"blank import before an alias", `package sample_test

import (
	"testing"

	_ "github.com/david-aggeler/keel/secret/secretcheck"
	rc "github.com/david-aggeler/keel/secret/secretcheck"
)

func TestKeel(t *testing.T) { rc.NoCleartextAccess(t) }
`},
		{"function value", `package sample_test

import (
	"testing"

	"github.com/david-aggeler/keel/secret/secretcheck"
)

func TestKeel(t *testing.T) {
	check := secretcheck.NoCleartextAccess
	check(t)
}
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := treeWalkFixture(t, "check_test.go", tc.src)
			err := runLint(dir, lintFixtureFiles(t, dir))
			if err == nil || !strings.Contains(err.Error(), rawAccessLintPolicy) {
				t.Fatalf("%s should trip the raw-access policy, got %v", tc.name, err)
			}
		})
	}
}

// TestLintAllowsRawAccessInAndFixtures is the negative control: the same test
// through NoCleartextAccessIn passes, a NoCleartextAccess call in a fixture module under
// testdata/ is a consumer's call and is not flagged, a NoCleartextAccess call in a
// non-test file is outside the policy, and a NoCleartextAccess identifier from another
// package is not the secretcheck entry.
//
// DHF-TEST: keel/requirement-85 (keel/ac-1065)
func TestLintAllowsRawAccessInAndFixtures(t *testing.T) {
	t.Run("NoCleartextAccessIn", func(t *testing.T) {
		dir := treeWalkFixture(t, "check_test.go", `package sample_test

import (
	"testing"

	"github.com/david-aggeler/keel/secret/secretcheck"
)

func TestKeel(t *testing.T) { secretcheck.NoCleartextAccessIn(t, []string{"./sample"}) }
`)
		assertNoRawAccessViolation(t, dir)
	})
	t.Run("testdata fixture module", func(t *testing.T) {
		dir := treeWalkFixture(t, "doc.go", "// Package sample is a fixture.\npackage sample\n")
		fixture := filepath.Join(dir, "sample", "testdata", "consumer")
		if err := os.MkdirAll(fixture, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, fixture, "check_test.go", `package consumer

import (
	"testing"

	"github.com/david-aggeler/keel/secret/secretcheck"
)

func TestCheck(t *testing.T) { secretcheck.NoCleartextAccess(t) }
`)
		assertNoRawAccessViolation(t, dir)
	})
	t.Run("underscore directory the toolchain skips", func(t *testing.T) {
		dir := treeWalkFixture(t, "doc.go", "// Package sample is a fixture.\npackage sample\n")
		skipped := filepath.Join(dir, "sample", "_old")
		if err := os.MkdirAll(skipped, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, skipped, "check_test.go", `package old

import (
	"testing"

	"github.com/david-aggeler/keel/secret/secretcheck"
)

func TestCheck(t *testing.T) { secretcheck.NoCleartextAccess(t) }
`)
		assertNoRawAccessViolation(t, dir)
	})
	t.Run("non-test file", func(t *testing.T) {
		dir := treeWalkFixture(t, "check.go", `// Package sample is a fixture.
package sample

import (
	"testing"

	"github.com/david-aggeler/keel/secret/secretcheck"
)

// Check runs the module-wide check.
func Check(t *testing.T) { secretcheck.NoCleartextAccess(t) }
`)
		assertNoRawAccessViolation(t, dir)
	})
	t.Run("other package", func(t *testing.T) {
		dir := treeWalkFixture(t, "check_test.go", `package sample_test

import (
	"testing"

	"example.com/other/secretcheck"
)

func TestKeel(t *testing.T) { secretcheck.NoCleartextAccess(t) }
`)
		assertNoRawAccessViolation(t, dir)
	})
}

func assertNoRawAccessViolation(t *testing.T, dir string) {
	t.Helper()
	if err := runLint(dir, lintFixtureFiles(t, dir)); err != nil {
		t.Fatalf("the fixture must pass every lint policy, got:\n%v", err)
	}
}
