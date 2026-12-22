package redact_test

import (
	"bytes"
	"github.com/david-aggeler/keel/internal/redactdata"
	"os"
	"path/filepath"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-216 keel/ac-1005
func TestCommittedSourcesContainNoDefaultMatches(t *testing.T) {
	paths, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	kit, err := filepath.Glob("redacttest/*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	paths = append(paths, kit...)
	paths = append(paths, "../internal/redactdata/testdata/templates.txt")
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := redact.Default().Check(data); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1005
func TestSourceCheckPositiveControls(t *testing.T) {
	d, err := redactdata.Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range d.ChildLines {
		if line.Rule == "" {
			continue
		}
		if redact.Default().Check(bytes.Join(line.Writes, nil)) == nil {
			t.Errorf("missed %s", line.Rule)
		}
	}
}
