package vscode

import (
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// GoSelection is the parsed shape of a Go test item id selected in VS Code.
type GoSelection struct {
	// Kind identifies the selection granularity: "root", "package", "file",
	// or "test". An empty string means no parsed selection.
	Kind string
	// Pkg is the module-relative Go package path, or "..." for a root
	// selection. An empty string means no package was resolved.
	Pkg string
	// File is the module-relative Go test file path when Kind is "file". An
	// empty string means the selection is not scoped to a single file.
	File string
	// TestName is the exact Go test function name when Kind is "test". An
	// empty string matches all tests in the selected scope.
	TestName string
	// TestNames lists the Go test function names belonging to a "file"
	// selection. When empty, GoOutputBelongsToSelection and
	// GoResultBelongsToSelection match no per-test events for a "file"
	// selection.
	TestNames []string
}

// VSIXSelection is the parsed shape of a VS Code VSIX test item id selected in
// VS Code.
type VSIXSelection struct {
	// Kind identifies the selection granularity: "root" or "file". An empty
	// string means no parsed selection.
	Kind string
	// File is the clean, forward-slashed relative path to a VSIX test file
	// when Kind is "file". An empty string means the selection targets the
	// root.
	File string
}

// ParseGoItemID decodes a VS Code Go test item id into a GoSelection.
//
// DHF-REQ: keel/requirement-23
func ParseGoItemID(id string) (GoSelection, bool) {
	switch {
	case id == "go::root":
		return GoSelection{Kind: "root", Pkg: "..."}, true
	case strings.HasPrefix(id, "go::pkg::"):
		return GoSelection{Kind: "package", Pkg: strings.TrimPrefix(id, "go::pkg::")}, true
	case strings.HasPrefix(id, "go::file::"):
		rel := strings.TrimPrefix(id, "go::file::")
		if rel == "" {
			return GoSelection{}, false
		}
		pkg := filepath.ToSlash(filepath.Dir(rel))
		return GoSelection{Kind: "file", Pkg: pkg, File: rel}, true
	case strings.HasPrefix(id, "go::test::"):
		rest := strings.TrimPrefix(id, "go::test::")
		pkg, testName, ok := strings.Cut(rest, "::")
		if !ok || pkg == "" || testName == "" {
			return GoSelection{}, false
		}
		return GoSelection{Kind: "test", Pkg: pkg, TestName: testName}, true
	default:
		return GoSelection{}, false
	}
}

// ParseVSIXItemID decodes a VS Code VSIX test item id into a VSIXSelection.
//
// DHF-REQ: keel/requirement-91
func ParseVSIXItemID(id string) (VSIXSelection, bool) {
	switch {
	case id == "vsix::root":
		return VSIXSelection{Kind: "root"}, true
	case strings.HasPrefix(id, "vsix::file::"):
		rel := strings.TrimPrefix(id, "vsix::file::")
		clean := filepath.Clean(filepath.FromSlash(rel))
		slashRel := filepath.ToSlash(clean)
		if rel == "" || filepath.IsAbs(clean) || slashRel == "." || slashRel == ".." || strings.HasPrefix(slashRel, "../") || rel != slashRel || !isVSIXTestFileRel(slashRel) {
			return VSIXSelection{}, false
		}
		return VSIXSelection{Kind: "file", File: slashRel}, true
	default:
		return VSIXSelection{}, false
	}
}

func isVSIXTestFileRel(rel string) bool {
	for _, suffix := range []string{".test.ts", ".spec.ts", ".test.tsx", ".spec.tsx"} {
		if strings.HasSuffix(rel, suffix) {
			return true
		}
	}
	return false
}

// GoEventPackageRel resolves a go test -json package path to a module-relative
// path, or "" when it is outside the module.
//
// DHF-REQ: keel/requirement-23
func GoEventPackageRel(pkg, modulePath string) string {
	switch {
	case pkg == "":
		return ""
	case modulePath != "" && pkg == modulePath:
		return "."
	case modulePath != "" && strings.HasPrefix(pkg, modulePath+"/"):
		return strings.TrimPrefix(pkg, modulePath+"/")
	default:
		return ""
	}
}

// GoBuildEventPackage resolves the package path a `go test -json` build event
// belongs to. The toolchain reports build-output and build-fail under
// ImportPath — "example.com/m/pkg [example.com/m/pkg.test]" — and omits Package
// on those lines entirely, so the package identity is only available there.
//
// DHF-REQ: keel/requirement-116
func GoBuildEventPackage(event GoTestJSONEvent) string {
	if event.Package != "" {
		return event.Package
	}
	path := event.ImportPath
	if idx := strings.Index(path, " ["); idx >= 0 {
		path = path[:idx]
	}
	return path
}

// GoPackageArg turns a module-relative package path into a `go` command
// package argument.
//
// DHF-REQ: keel/requirement-23
func GoPackageArg(pkg string) string {
	if pkg == "." {
		return "."
	}
	if pkg == "..." {
		return "./..."
	}
	return "./" + filepath.ToSlash(pkg)
}

// GoTestNamePattern builds a `-run` regexp matching exactly the given test
// names.
//
// DHF-REQ: keel/requirement-23
func GoTestNamePattern(names []string) string {
	escaped := make([]string, 0, len(names))
	for _, name := range names {
		escaped = append(escaped, regexp.QuoteMeta(name))
	}
	return "^(" + strings.Join(escaped, "|") + ")$"
}

// MergeGoAggregateResult folds a per-test run event into a running aggregate,
// keeping the most severe outcome and summing durations.
//
// DHF-REQ: keel/requirement-23
func MergeGoAggregateResult(current, next RunEvent) RunEvent {
	if current.Event == "" {
		return next
	}
	current.DurationMS += next.DurationMS
	if next.Event == RunEventKindFailed || next.Event == RunEventKindErrored {
		current.Event = next.Event
		current.Message = next.Message
	} else if next.Event == RunEventKindSkipped && current.Event == RunEventKindPassed {
		current.Event = RunEventKindSkipped
		current.Message = next.Message
	}
	return current
}

// GoElapsedMS converts a go test -json Elapsed value (seconds) to
// milliseconds, falling back to wall-clock elapsed when Elapsed is absent.
//
// DHF-REQ: keel/requirement-23
func GoElapsedMS(elapsed float64, start time.Time) int64 {
	if elapsed > 0 {
		return int64(elapsed * 1000)
	}
	return time.Since(start).Milliseconds()
}

// ParseVitestItemID extracts the file path from a VS Code vitest test item id.
//
// DHF-REQ: keel/requirement-23
func ParseVitestItemID(id string) (string, bool) {
	if id == "vitest::root" {
		return "", true
	}
	for _, prefix := range []string{"vitest::file::", "vitest::suite::", "vitest::test::"} {
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		rest := strings.TrimPrefix(id, prefix)
		file, _, _ := strings.Cut(rest, "::")
		if file == "" {
			return "", false
		}
		return file, true
	}
	return "", false
}

// PlaywrightSelection is the parsed shape of a Playwright test item id selected
// in VS Code.
// DHF-REQ: keel/requirement-23
type PlaywrightSelection struct {
	// Project is the Playwright project name parsed from the item identifier.
	// An empty string means no project was parsed.
	Project string
	// File is the Playwright spec file path parsed from a file or test item
	// identifier. An empty string means the selection targets the whole
	// project.
	File string
}

// ParsePlaywrightItemID decodes a VS Code Playwright test item id into a
// PlaywrightSelection.
//
// DHF-REQ: keel/requirement-23
func ParsePlaywrightItemID(id string) (PlaywrightSelection, bool) {
	switch {
	case strings.HasPrefix(id, "playwright::project::"):
		project := strings.TrimPrefix(id, "playwright::project::")
		return PlaywrightSelection{Project: project}, project != ""
	case strings.HasPrefix(id, "playwright::file::"):
		rest := strings.TrimPrefix(id, "playwright::file::")
		project, file, ok := strings.Cut(rest, "::")
		return PlaywrightSelection{Project: project, File: file}, ok && project != "" && file != ""
	case strings.HasPrefix(id, "playwright::test::"):
		rest := strings.TrimPrefix(id, "playwright::test::")
		project, remaining, ok := strings.Cut(rest, "::")
		if !ok {
			return PlaywrightSelection{}, false
		}
		file, _, ok := strings.Cut(remaining, "::")
		return PlaywrightSelection{Project: project, File: file}, ok && project != "" && file != ""
	default:
		return PlaywrightSelection{}, false
	}
}

// ParsePlaywrightListDurationMS parses a Playwright list-reporter duration
// token (e.g. "1.2s", "340ms", "2m") into milliseconds.
//
// DHF-REQ: keel/requirement-23
func ParsePlaywrightListDurationMS(raw string) (int64, bool) {
	value := strings.TrimSpace(raw)
	multiplier := float64(1)
	switch {
	case strings.HasSuffix(value, "ms"):
		value = strings.TrimSpace(strings.TrimSuffix(value, "ms"))
	case strings.HasSuffix(value, "s"):
		value = strings.TrimSpace(strings.TrimSuffix(value, "s"))
		multiplier = 1000
	case strings.HasSuffix(value, "m"):
		value = strings.TrimSpace(strings.TrimSuffix(value, "m"))
		multiplier = 60 * 1000
	default:
		return 0, false
	}
	amount, err := strconv.ParseFloat(value, 64)
	if err != nil || amount < 0 {
		return 0, false
	}
	return int64(math.Round(amount * multiplier)), true
}
