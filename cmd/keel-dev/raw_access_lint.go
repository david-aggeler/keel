package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// redactcheckImportPath is the package whose module-wide entry the
// no-module-wide-raw-access-check policy rejects in keel's own tests.
const redactcheckImportPath = modulePath + "/redact/redactcheck"

// scanNoModuleWideRawAccessCheck reports a tracked _test.go file outside any
// testdata/ directory that references redactcheck.RawAccess.
//
// RawAccess checks every package of the module with ./..., which includes
// gitignored scratchpad/ and worktrees/ packages; keel/issue-310 is what that
// cost. That is the right contract for a consumer, so the function stays, but
// keel's gate must evaluate the tracked package set only (keel/requirement-85).
// keel's own tests therefore call RawAccessIn with trackedGoPackages. A fixture
// module under testdata/ plays a consumer and is not flagged.
//
// The policy follows the import, not the spelling: an aliased or dot import
// and a function value taken without a call are all reported. Residual: inside
// package redactcheck itself, a bare RawAccess call is not resolved, and a
// local identifier that shadows the import name is not told apart from it. A
// direct `go list ./...` in a test is out of scope (keel/ac-1065 Context).
//
// DHF-REQ: keel/requirement-85 (keel/ac-1065)
func scanNoModuleWideRawAccessCheck(root string, files []string) ([]string, error) {
	var violations []string
	fset := token.NewFileSet()
	for _, file := range files {
		if !strings.HasSuffix(file, "_test.go") || inTestdata(file) {
			continue
		}
		rel := filepath.FromSlash(file)
		parsed, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("lint: parse %s: %w", rel, err)
		}
		name, ok := redactcheckImportName(parsed)
		if !ok {
			continue
		}
		report := func(pos token.Pos) {
			violations = append(violations, fmt.Sprintf(
				"  no-module-wide-raw-access-check: %s:%d calls redactcheck.RawAccess, which checks every package of the module with ./... and so evaluates gitignored scratchpad/ and worktrees/ packages; call redactcheck.RawAccessIn with the tracked package set (trackedGoPackages) instead (keel/requirement-85, keel/ac-1065)",
				rel, fset.Position(pos).Line))
		}
		// A selector's Sel is visited after the selector itself, so it is known
		// here before the bare-identifier case below would see it.
		selected := map[*ast.Ident]bool{}
		ast.Inspect(parsed, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.SelectorExpr:
				selected[e.Sel] = true
				if x, ok := e.X.(*ast.Ident); ok && name != "." && x.Name == name && e.Sel.Name == "RawAccess" {
					report(e.Pos())
				}
			case *ast.Ident:
				if name == "." && e.Name == "RawAccess" && !selected[e] {
					report(e.Pos())
				}
			}
			return true
		})
	}
	return violations, nil
}

// redactcheckImportName returns the name under which a file imports
// keel/redact/redactcheck: its alias, "." for a dot import, or the package
// name. A blank import or no import reports false.
func redactcheckImportName(file *ast.File) (string, bool) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != redactcheckImportPath {
			continue
		}
		if spec.Name == nil {
			return path.Base(importPath), true
		}
		if spec.Name.Name == "_" {
			return "", false
		}
		return spec.Name.Name, true
	}
	return "", false
}

// inTestdata reports whether a repo-relative slash path lies under a testdata
// directory, which the Go toolchain never treats as part of the module.
func inTestdata(file string) bool {
	for _, segment := range strings.Split(path.Dir(file), "/") {
		if segment == "testdata" {
			return true
		}
	}
	return false
}
