package keel_test

import (
	"errors"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	osexec "os/exec"
	"path/filepath"
	"sort"
	"strconv"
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
	dirs := trackedNonTestPackageDirs(t)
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

// TestWireVocabularyListMatchesVocabularyFile pins the vscode entry of
// wireVocabularyTypes to the named string types declared in
// vscode/vocabulary.go, so a vocabulary added there is linted too.
//
// DHF-TEST: keel/requirement-33, keel/ac-1079
func TestWireVocabularyListMatchesVocabularyFile(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("vscode", "vocabulary.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			ts := spec.(*ast.TypeSpec)
			if id, ok := ts.Type.(*ast.Ident); ok && id.Name == "string" {
				declared = append(declared, ts.Name.Name)
			}
		}
	}
	listed := append([]string{}, wireVocabularyTypes["github.com/david-aggeler/keel/vscode"]...)
	sort.Strings(declared)
	sort.Strings(listed)
	if strings.Join(declared, " ") != strings.Join(listed, " ") {
		t.Fatalf("vscode/vocabulary.go declares %v, wireVocabularyTypes lists %v", declared, listed)
	}
}

// TestWireLiteralCheckerReportsPlantedForms is the positive control of
// TestNoWireFieldAssignedFromStringLiteral: every line of the planted fixture
// that ends in a want marker is reported, and no other line is.
//
// DHF-TEST: keel/requirement-33, keel/ac-1079
func TestWireLiteralCheckerReportsPlantedForms(t *testing.T) {
	dir := filepath.Join("testdata", "wire_literal")
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "source", nil)
	got := map[int]bool{}
	for _, f := range wireLiteralFindings(t, fset, imp, dir) {
		pos := strings.Split(f, ":")
		if len(pos) != 3 || pos[0] != filepath.Join(dir, "planted.go") {
			t.Fatalf("finding %q is outside the planted fixture", f)
		}
		line, err := strconv.Atoi(pos[1])
		if err != nil {
			t.Fatal(err)
		}
		got[line] = true
	}
	data, err := os.ReadFile(filepath.Join(dir, "planted.go"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]bool{}
	for i, line := range strings.Split(string(data), "\n") {
		if strings.HasSuffix(line, "// want") {
			want[i+1] = true
		}
	}
	if len(want) != 7 {
		t.Fatalf("fixture plants %d forms, want 7", len(want))
	}
	for line := range want {
		if !got[line] {
			t.Errorf("planted.go:%d not reported", line)
		}
	}
	for line := range got {
		if !want[line] {
			t.Errorf("planted.go:%d reported but not planted", line)
		}
	}
}

// trackedNonTestPackageDirs returns the directories holding a git-tracked
// non-test .go file. The set comes from git ls-files, so gitignored
// worktrees/ and scratchpad/ content is never evaluated (keel/requirement-85,
// keel/ac-501). testdata and directories the go tool ignores are skipped.
func trackedNonTestPackageDirs(t *testing.T) []string {
	t.Helper()
	out, err := osexec.Command("git", "ls-files", "-z", "--", "*.go").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	seen := map[string]bool{}
	for _, path := range strings.Split(string(out), "\x00") {
		if path == "" || strings.HasSuffix(path, "_test.go") || ignoredByGoTool(path) {
			continue
		}
		seen[filepath.Dir(filepath.FromSlash(path))] = true
	}
	if len(seen) == 0 {
		t.Fatal("git ls-files listed no non-test .go file")
	}
	var dirs []string
	for dir := range seen {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}

func ignoredByGoTool(path string) bool {
	segments := strings.Split(path, "/")
	for _, seg := range segments[:len(segments)-1] {
		if seg == "testdata" || strings.HasPrefix(seg, ".") || strings.HasPrefix(seg, "_") {
			return true
		}
	}
	return false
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
					typ := info.Types[n].Type
					if p, ok := typ.(*types.Pointer); ok {
						// An elided element literal of []*T or map[K]*T
						// records its type as *T.
						typ = p.Elem()
					}
					st, ok := typ.Underlying().(*types.Struct)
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
