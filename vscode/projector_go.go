package vscode

import "path/filepath"

// GoTestJSONEvent is one decoded line of `go test -json` output.
// DHF-REQ: keel/requirement-23
type GoTestJSONEvent struct {
	// Action is the `go test -json` event action (for example "run", "output",
	// "pass", "fail", "skip", "build-output", or "build-fail"). An empty
	// string means the JSON line did not declare an action.
	Action string `json:"Action"`
	// Package is the Go import path of the package under test. It is empty on
	// build events such as "build-fail", where GoBuildEventPackage falls back
	// to ImportPath.
	Package string `json:"Package"`
	// ImportPath is the package path reported on build events, optionally
	// followed by a bracketed test-binary suffix. An empty string means no
	// build import path was reported.
	ImportPath string `json:"ImportPath"`
	// Test is the Go test function or nested test name for per-test events. An
	// empty string indicates a package-level or build-level event.
	Test string `json:"Test"`
	// Output is a single text chunk emitted by the Go test or build process.
	// An empty string carries no output text.
	Output string `json:"Output"`
	// Elapsed is the reported test or package duration in seconds. Zero or
	// negative values cause GoElapsedMS to fall back to wall-clock elapsed
	// time.
	Elapsed float64 `json:"Elapsed"`
}

// GoRunEventTestID resolves the VS Code test item id a `go test -json` event
// belongs to, given the selection it was produced for and the module path.
//
// DHF-REQ: keel/requirement-23
func GoRunEventTestID(selection GoSelection, event GoTestJSONEvent, selectedID, modulePath string) string {
	if event.Test != "" {
		pkg := GoEventPackageRel(event.Package, modulePath)
		if pkg == "" {
			pkg = selection.Pkg
		}
		return "go::test::" + filepath.ToSlash(pkg) + "::" + event.Test
	}
	if selection.TestName == "" && event.Package != "" {
		pkg := GoEventPackageRel(event.Package, modulePath)
		if pkg != "" && (selection.Kind == "package" || selection.Kind == "root") {
			return "go::pkg::" + filepath.ToSlash(pkg)
		}
	}
	return selectedID
}

// GoOutputBelongsToSelection reports whether a `go test -json` output line
// should be surfaced for the given selection.
//
// DHF-REQ: keel/requirement-23
func GoOutputBelongsToSelection(selection GoSelection, event GoTestJSONEvent) bool {
	if selection.Kind == "file" && event.Test != "" {
		return stringInSlice(selection.TestNames, event.Test)
	}
	return selection.TestName == "" || event.Test == "" || event.Test == selection.TestName
}

// GoResultBelongsToSelection reports whether a `go test -json` result event
// counts toward the given selection. Root and package selections own every
// result their run produced — package-level and per-test alike — so that each
// started descendant settles under its own id (requirement-71 AC 6).
//
// DHF-REQ: keel/requirement-23, keel/requirement-71
func GoResultBelongsToSelection(selection GoSelection, event GoTestJSONEvent) bool {
	if selection.Kind == "root" || selection.Kind == "package" {
		return true
	}
	if selection.Kind == "file" {
		return event.Test != "" && stringInSlice(selection.TestNames, event.Test)
	}
	if selection.TestName != "" {
		return event.Test == selection.TestName
	}
	return event.Test == ""
}
