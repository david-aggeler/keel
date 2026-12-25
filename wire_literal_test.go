package keel_test

import (
	"errors"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// wireVocabularyTypes are the closed vocabularies of ac-1079: the eight
// keel/vscode wire types and exec.KillReason, keyed by package path.
var wireVocabularyTypes = map[string][]string{
	"github.com/david-aggeler/keel/vscode": {"RunEventKind", "RunEventSource", "FindingSeverity", "ConditionKind", "DesiredStateStatus", "DesiredStateAction", "ReconcileState", "TestItemKind"},
	"github.com/david-aggeler/keel/exec":   {"KillReason"},
}

// DHF-TEST: keel/requirement-33, keel/ac-1079
func TestNoWireFieldAssignedFromStringLiteral(t *testing.T) {
	dirs := nonTestPackageDirs(t)
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "source", nil)
	var findings []string
	for _, dir := range dirs {
		findings = append(findings, wireLiteralFindings(t, fset, imp, dir)...)
	}
	sort.Strings(findings)
	for _, f := range findings {
		t.Errorf("%s assigns a wire vocabulary field from a string literal; use the typed constant", f)
	}
}

func nonTestPackageDirs(t *testing.T) []string {
	t.Helper()
	seen := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != "." && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vsix" || name == "node_modules" || name == "scratchpad") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			seen[filepath.Dir(path)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for dir := range seen {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}

func wireLiteralFindings(t *testing.T, fset *token.FileSet, imp types.Importer, dir string) []string {
	t.Helper()
	bp, err := build.Default.ImportDir(dir, 0)
	if err != nil {
		var noGo *build.NoGoError
		if errors.As(err, &noGo) {
			return nil
		}
		t.Fatalf("import %s: %v", dir, err)
	}
	var findings []string
	{
		var files []*ast.File
		for _, name := range append(append([]string{}, bp.GoFiles...), bp.CgoFiles...) {
			f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
		conf := types.Config{Importer: imp, Error: func(error) {}}
		importPath := "github.com/david-aggeler/keel"
		if dir != "." {
			importPath += "/" + filepath.ToSlash(dir)
		}
		if _, err := conf.Check(importPath, fset, files, info); err != nil {
			t.Fatalf("type-check %s: %v", dir, err)
		}
		report := func(value ast.Expr, target types.Type) {
			lit, ok := ast.Unparen(value).(*ast.BasicLit)
			if ok && lit.Kind == token.STRING && isWireVocabulary(target) {
				findings = append(findings, fset.Position(lit.Pos()).String())
			}
		}
		for _, f := range files {
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CompositeLit:
					st, ok := info.Types[n].Type.Underlying().(*types.Struct)
					if !ok {
						return true
					}
					for _, elt := range n.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						for i := 0; i < st.NumFields(); i++ {
							if st.Field(i).Name() == key.Name {
								report(kv.Value, st.Field(i).Type())
							}
						}
					}
				case *ast.AssignStmt:
					if len(n.Lhs) != len(n.Rhs) {
						return true
					}
					for i, lhs := range n.Lhs {
						sel, ok := lhs.(*ast.SelectorExpr)
						if !ok {
							continue
						}
						if s := info.Selections[sel]; s != nil && s.Kind() == types.FieldVal {
							report(n.Rhs[i], s.Type())
						}
					}
				}
				return true
			})
		}
	}
	return findings
}

func isWireVocabulary(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	for _, name := range wireVocabularyTypes[named.Obj().Pkg().Path()] {
		if named.Obj().Name() == name {
			return true
		}
	}
	return false
}
