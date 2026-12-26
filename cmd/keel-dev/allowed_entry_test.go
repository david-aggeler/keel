package main

import (
	"fmt"
	"strings"
	"testing"
)

// allowedEntryPackage returns the tracked-set pattern of the keel package an
// allowed entry names. An entry is a package import path, optionally followed
// by "." and a member, so the package path ends at the first "." after its
// last "/": "./secret" for "github.com/david-aggeler/keel/secret.Value.Use"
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
// reports without failing itself. It relies on the check reporting through
// Errorf only; any other failing method reaches the embedded testing.TB.
type errorRecorder struct {
	testing.TB
	errors []string
}

func (r *errorRecorder) Helper() {}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// TestAllowedEntryPackage maps an allowed entry to its tracked-set pattern,
// including an entry in the module root package, and rejects an entry outside
// keel's module, so a misspelled module path cannot pass as the root package.
func TestAllowedEntryPackage(t *testing.T) {
	for entry, want := range map[string]string{
		"github.com/david-aggeler/keel/secret.Value.Use": "./secret",
		"github.com/david-aggeler/keel/exec/codex.Run":   "./exec/codex",
		"github.com/david-aggeler/keel.Foo":              ".",
		"github.com/david-aggeler/keel/v.d/sub.F":        "./v.d/sub",
		"github.com/david-aggeler/keel/redact":           "./redact",
		"github.com/david-aggeler/keel":                  ".",
	} {
		got, ok := allowedEntryPackage(entry)
		if !ok || got != want {
			t.Errorf("allowedEntryPackage(%q) = %q, %v, want %q, true", entry, got, ok, want)
		}
	}
	for _, entry := range []string{
		"github.com/other/keel/secret.Value.Use",
		"github.com/david-aggeler/keel-fork/redact.F",
		"example.com/x.F",
		"github.com/david-aggeler/keel/",
	} {
		if got, ok := allowedEntryPackage(entry); ok {
			t.Errorf("allowedEntryPackage(%q) = %q, true, want a rejection: the entry names no keel package member", entry, got)
		}
	}
}
