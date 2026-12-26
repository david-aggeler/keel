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

// secretcheckImportPath is the package whose module-wide entry the
// no-module-wide-raw-access-check policy rejects in keel's own tests.
const secretcheckImportPath = modulePath + "/secret/secretcheck"

// scanNoModuleWideRawAccessCheck reports a tracked _test.go file that
// references secretcheck.NoCleartextAccess, in a directory the Go toolchain builds
// (toolchainPackageDir: not under testdata/, nor a "." or "_" segment).
//
// NoCleartextAccess checks every package of the module with ./..., which includes
// gitignored scratchpad/ and worktrees/ packages; keel/issue-310 is what that
// cost. That is the right contract for a consumer, so the function stays, but
// keel's gate must evaluate the tracked package set only (keel/requirement-85).
// keel's own tests therefore call NoCleartextAccessIn with trackedGoPackages. A fixture
// module under testdata/ plays a consumer and is not flagged.
//
// The policy follows the import, not the spelling: an aliased or dot import
// and a function value taken without a call are all reported. Residual: inside
// package secretcheck itself, a bare NoCleartextAccess call is not resolved, and a
// local identifier that shadows the import name is not told apart from it. A
// direct `go list ./...` in a test is out of scope (keel/ac-1065 Context).
//
// DHF-REQ: keel/requirement-85 (keel/ac-1065)
func scanNoModuleWideRawAccessCheck(root string, files []string) ([]string, error) {
	var violations []string
	fset := token.NewFileSet()
	for _, file := range files {
		if !strings.HasSuffix(file, "_test.go") || !toolchainPackageDir(path.Dir(file)) {
			continue
		}
		rel := filepath.FromSlash(file)
		parsed, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("lint: parse %s: %w", rel, err)
		}
		names := secretcheckImportNames(parsed)
		if len(names) == 0 {
			continue
		}
		report := func(pos token.Pos) {
			violations = append(violations, fmt.Sprintf(
				"  no-module-wide-raw-access-check: %s:%d references secretcheck.NoCleartextAccess, which checks every package of the module with ./... and so evaluates gitignored scratchpad/ and worktrees/ packages; call secretcheck.NoCleartextAccessIn with the tracked package set (trackedGoPackages) instead (keel/requirement-85, keel/ac-1065)",
				rel, fset.Position(pos).Line))
		}
		// A selector's Sel is visited after the selector itself, so it is known
		// here before the bare-identifier case below would see it.
		selected := map[*ast.Ident]bool{}
		ast.Inspect(parsed, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.SelectorExpr:
				selected[e.Sel] = true
				if x, ok := e.X.(*ast.Ident); ok && names[x.Name] && e.Sel.Name == "NoCleartextAccess" {
					report(e.Pos())
				}
			case *ast.Ident:
				if names["."] && e.Name == "NoCleartextAccess" && !selected[e] {
					report(e.Pos())
				}
			}
			return true
		})
	}
	return violations, nil
}

// secretcheckImportNames returns every name under which a file imports
// keel/secret/secretcheck: an alias, "." for a dot import, or the package name.
// A blank import adds no name, and the file may import the path more than once.
func secretcheckImportNames(file *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != secretcheckImportPath {
			continue
		}
		switch {
		case spec.Name == nil:
			names[path.Base(importPath)] = true
		case spec.Name.Name != "_":
			names[spec.Name.Name] = true
		}
	}
	return names
}
