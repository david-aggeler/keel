package redactcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// TestCleanPattern pins the go list Match form of each pattern spelling, so
// a pattern that matches a package is never reported for how it is spelled.
//
// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1064
func TestCleanPattern(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "c")
	for pattern, want := range map[string]string{
		"./c":                     "./c",
		"./c/":                    "./c",
		".//c":                    "./c",
		"./c/../c":                "./c",
		"./c/...":                 "./c/...",
		`./c\`:                    "./c",
		`.\c`:                     "./c",
		`.\c\..`:                  ".",
		"./c@v1":                  "./c@v1",
		"./":                      ".",
		".":                       ".",
		"..":                      "..",
		"../x/":                   "../x",
		"./../x":                  "./../x",
		"example.test/subset/c/":  "example.test/subset/c",
		`example.test\subset\c`:   "example.test/subset/c",
		"example.test/m/c@v1.2.3": "example.test/m/c@v1.2.3",
		"example.test//m@latest":  "example.test/m@latest",
		abs + "/":                 abs,
	} {
		if got := cleanPattern(pattern); got != want {
			t.Errorf("cleanPattern(%q) = %q, want %q", pattern, got, want)
		}
	}
}

// TestCleanPatternMatchesGoList checks cleanPattern against the toolchain, not
// against a reading of it: for each local spelling of package c, the form
// cleanPattern returns must be one go list writes to c's Match field.
//
// DHF-TEST: keel/requirement-219
// DHF-TEST: keel/ac-1064
func TestCleanPatternMatchesGoList(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
	fixture := copyFixture(t, "subset")
	for _, pattern := range []string{"./c", "./c/", ".//c", "./c/../c", `./c\`, `.\c`, "./c/..."} {
		cmd := exec.Command("go", "list", "-e", "-json", pattern)
		cmd.Dir = fixture
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list %s: %v: %s", pattern, err, stderr.String())
		}
		var matches []string
		for dec := json.NewDecoder(bytes.NewReader(out)); ; {
			var pkg listedPackage
			if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatalf("decode go list %s: %v", pattern, err)
			}
			if pkg.ImportPath == "example.test/subset/c" {
				matches = pkg.Match
			}
		}
		if matches == nil {
			t.Fatalf("go list %s did not list example.test/subset/c: %s", pattern, out)
		}
		if got := cleanPattern(pattern); !slices.Contains(matches, got) {
			t.Errorf("cleanPattern(%q) = %q, but go list writes Match %v", pattern, got, matches)
		}
	}
}
