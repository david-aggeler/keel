package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"
)

// probeMethodName is the method no keel code may call: the one model call of
// keel/exec/agent.InferenceProber. Only a consumer calls it.
const probeMethodName = "ProbeInference"

// scanNoProbeInferenceCall reports every reference to a method named
// ProbeInference in non-test keel Go files, outside testdata/
// (keel/requirement-236, keel/ac-1145). A call expression and a method value
// both count: either makes keel spend model tokens on its own.
//
// The scan is two-staged so a clean module costs no type check: the AST
// selects the packages that name ProbeInference in a selector at all; go/types
// then classifies each such selector. A method selection (MethodVal or
// MethodExpr) is a violation; a struct field of that name is not a method and
// is skipped. A selector go/types cannot resolve is reported too: an
// unresolved callee cannot be proved harmless.
//
// DHF-REQ: keel/requirement-236 (keel/ac-1145)
func scanNoProbeInferenceCall(root string, files []string) ([]string, error) {
	type source struct {
		path string
		file *ast.File
	}
	var inputs []string
	for _, file := range files {
		if !hasTestdataSegment(file) {
			inputs = append(inputs, file)
		}
	}
	candidates := map[string]bool{}
	err := visitGoFiles(root, inputs, func(path string, file *ast.File, _ *token.FileSet) {
		ast.Inspect(file, func(n ast.Node) bool {
			if se, ok := n.(*ast.SelectorExpr); ok && se.Sel.Name == probeMethodName {
				candidates[filepath.Dir(path)+"/"+file.Name.Name] = true
			}
			return true
		})
	})
	if err != nil || len(candidates) == 0 {
		return nil, err
	}
	// Type-check each candidate package with every non-test file of its
	// directory, so method sets declared in sibling files resolve.
	byKey := map[string][]source{}
	var fset *token.FileSet
	err = visitGoFiles(root, inputs, func(path string, file *ast.File, fs *token.FileSet) {
		key := filepath.Dir(path) + "/" + file.Name.Name
		if candidates[key] {
			fset = fs
			byKey[key] = append(byKey[key], source{path, file})
		}
	})
	if err != nil {
		return nil, err
	}
	loader := redactSourceImporter(root, files)
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var violations []string
	for _, key := range keys {
		pkgSources := byKey[key]
		parsed := make([]*ast.File, len(pkgSources))
		for i, s := range pkgSources {
			parsed[i] = s.file
		}
		info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}, Uses: map[*ast.Ident]types.Object{}}
		// Type errors are the compiler's to report; an unresolved selector
		// below is reported as a violation instead of being dropped.
		config := types.Config{Importer: loader, Error: func(error) {}}
		_, _ = config.Check(key, fset, parsed, info)
		for _, s := range pkgSources {
			ast.Inspect(s.file, func(n ast.Node) bool {
				se, ok := n.(*ast.SelectorExpr)
				if !ok || se.Sel.Name != probeMethodName {
					return true
				}
				line := fset.Position(se.Sel.Pos()).Line
				sel := info.Selections[se]
				switch {
				case sel != nil && sel.Kind() == types.FieldVal:
					return true
				case sel != nil:
					violations = append(violations, fmt.Sprintf(
						"  no-probe-inference-call: %s:%d uses method %s.%s (a call or a method value) — keel must never spend model tokens itself; only a consumer calls ProbeInference (keel/requirement-236, keel/ac-1145)",
						s.path, line, types.TypeString(sel.Recv(), nil), probeMethodName))
				case info.Uses[se.Sel] != nil:
					// A qualified identifier (pkg.ProbeInference): a function
					// or variable, not a method.
					return true
				default:
					violations = append(violations, fmt.Sprintf(
						"  no-probe-inference-call: %s:%d references %s and go/types cannot resolve its receiver — an unresolved callee cannot be proved harmless (keel/requirement-236, keel/ac-1145)",
						s.path, line, probeMethodName))
				}
				return true
			})
		}
	}
	return violations, nil
}

// hasTestdataSegment reports whether the slash-separated path has a testdata
// directory segment; the go tool ignores those trees.
func hasTestdataSegment(file string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(file), "/") {
		if seg == "testdata" {
			return true
		}
	}
	return false
}
