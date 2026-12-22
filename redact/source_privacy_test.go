package redact_test

import (
	"github.com/david-aggeler/keel/internal/redactdata"
	"os"
	"path/filepath"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-216 keel/ac-1005
func TestCommittedSourcesContainNoDefaultMatches(t *testing.T) {
	if matches := checkSourceTree(t, "."); len(matches) != 0 {
		t.Fatalf("default matches in committed inputs: %v", matches)
	}
}

func checkSourceTree(t *testing.T, root string) []string {
	t.Helper()
	var matches []string
	for _, pattern := range []string{"*_test.go", "redacttest/*_test.go", "../internal/redactdata/testdata/templates.txt"} {
		paths, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) == 0 {
			t.Fatalf("no inputs for %s", pattern)
		}
		for _, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if redact.Default().Check(data) != nil {
				matches = append(matches, path)
			}
		}
	}
	return matches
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
		for _, target := range []string{"control_test.go", "redacttest/control_test.go", "../internal/redactdata/testdata/templates.txt"} {
			t.Run(line.Rule+"/"+target, func(t *testing.T) {
				root := filepath.Join(t.TempDir(), "redact")
				for _, pattern := range []string{"*_test.go", "redacttest/*_test.go", "../internal/redactdata/testdata/templates.txt"} {
					paths, err := filepath.Glob(pattern)
					if err != nil {
						t.Fatal(err)
					}
					for _, path := range paths {
						data, err := os.ReadFile(path)
						if err != nil {
							t.Fatal(err)
						}
						dest := filepath.Join(root, path)
						if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(dest, data, 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				if len(checkSourceTree(t, root)) != 0 {
					t.Fatal("clean copy contains match")
				}
				dest := filepath.Join(root, target)
				f, err := os.OpenFile(dest, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
				if err != nil {
					t.Fatal(err)
				}
				for _, part := range line.Writes {
					if _, err := f.Write(part); err != nil {
						t.Fatal(err)
					}
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
				matches := checkSourceTree(t, root)
				if len(matches) != 1 || matches[0] != dest {
					t.Fatalf("copied input control missing for %s: %v", line.Rule, matches)
				}
			})
		}
	}
}
