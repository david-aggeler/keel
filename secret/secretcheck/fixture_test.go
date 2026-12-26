package secretcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixtureReplace is the replace directive every testdata fixture module
// carries: it points keel at the repository root, four levels up.
const fixtureReplace = "replace github.com/david-aggeler/keel => ../../../.."

// copyFixture copies the fixture module testdata/<name> into a fresh
// t.TempDir() and points its keel replace at the absolute repository root.
// Tests run go with GOFLAGS=-mod=mod, which may write go.sum next to go.mod;
// in the copy that write lands in the temp dir, never in the tracked tree.
// It must be called before the test changes its working directory.
func copyFixture(t testing.TB, name string) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("keel/secret/secretcheck: copy fixture %s: %v", name, err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", name))); err != nil {
		t.Fatalf("keel/secret/secretcheck: copy fixture %s: %v", name, err)
	}
	gomod := filepath.Join(dir, "go.mod")
	data, err := os.ReadFile(gomod)
	if err != nil {
		t.Fatalf("keel/secret/secretcheck: copy fixture %s: %v", name, err)
	}
	if n := strings.Count(string(data), fixtureReplace); n != 1 {
		t.Fatalf("keel/secret/secretcheck: copy fixture %s: go.mod has %d lines %q, want 1", name, n, fixtureReplace)
	}
	data = []byte(strings.Replace(string(data), fixtureReplace, "replace github.com/david-aggeler/keel => "+root, 1))
	if err := os.WriteFile(gomod, data, 0o600); err != nil {
		t.Fatalf("keel/secret/secretcheck: copy fixture %s: %v", name, err)
	}
	return dir
}

// CopyFixture exposes copyFixture to the external secretcheck_test package.
var CopyFixture = copyFixture
