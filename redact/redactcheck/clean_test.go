package redactcheck

import (
	"path/filepath"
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
		"./":                      ".",
		".":                       ".",
		"../x/":                   "../x",
		"example.test/subset/c/":  "example.test/subset/c",
		"example.test/m/c@v1.2.3": "example.test/m/c@v1.2.3",
		"example.test//m@latest":  "example.test/m@latest",
		abs + "/":                 abs,
	} {
		if got := cleanPattern(pattern); got != want {
			t.Errorf("cleanPattern(%q) = %q, want %q", pattern, got, want)
		}
	}
}
