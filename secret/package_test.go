package secret_test

import (
	"bytes"
	"context"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	osexec "os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/secret"
)

const (
	modulePath = "github.com/david-aggeler/keel"
	selfPath   = modulePath + "/secret"
)

// nonTestFiles parses the non-test Go files of this package.
func nonTestFiles(t *testing.T) []*ast.File {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		t.Fatal("no package files")
	}
	return files
}

// exportedDecls lists the exported package-level functions and types.
func exportedDecls(t *testing.T) (funcs, types []string) {
	t.Helper()
	for _, f := range nonTestFiles(t) {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.IsExported() {
					funcs = append(funcs, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name.IsExported() {
						types = append(types, ts.Name.Name)
					}
				}
			}
		}
	}
	slices.Sort(funcs)
	slices.Sort(types)
	return funcs, types
}

func goTool(t *testing.T, dir string, args ...string) string {
	t.Helper()
	goBin, err := osexec.LookPath("go")
	if err != nil {
		t.Fatalf("go toolchain not on PATH: %v", err)
	}
	cmd := osexec.Command(goBin, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, stderr.String())
	}
	return string(out)
}

// DHF-TEST: keel/requirement-225, keel/ac-1093, keel/ac-984
func TestDependsOnStandardLibraryAndInternalOnly(t *testing.T) {
	out := goTool(t, ".", "list", "-deps", "-f", "{{.ImportPath}}\t{{.Standard}}", ".")
	var deps []string
	sawSelf := false
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		pkg, std, _ := strings.Cut(line, "\t")
		deps = append(deps, pkg)
		switch {
		case pkg == selfPath:
			sawSelf = true
		case std == "true":
		case strings.HasPrefix(pkg, modulePath+"/internal/"):
		default:
			t.Errorf("dependency %q is neither standard library nor keel internal", pkg)
		}
		if pkg == "regexp" || pkg == "net" || pkg == "net/http" {
			t.Errorf("forbidden dependency %q", pkg)
		}
	}
	if !sawSelf {
		t.Fatalf("go list -deps did not report %s; output:\n%s", selfPath, out)
	}
	// Positive control: net/url is a dependency, so the list is real.
	if !slices.Contains(deps, "net/url") {
		t.Error("net/url missing from the dependency list")
	}
	urlDeps := strings.Fields(goTool(t, ".", "list", "-deps", "net/url"))
	for _, pkg := range deps {
		if (pkg == "net" || strings.HasPrefix(pkg, "net/")) && !slices.Contains(urlDeps, pkg) {
			t.Errorf("dependency %q below net is not net/url or one of its imports", pkg)
		}
	}
}

// DHF-TEST: keel/requirement-229, keel/ac-1099
func TestTokenExchangerIsExperimentalWithDeclaredMethodSet(t *testing.T) {
	it := reflect.TypeFor[secret.TokenExchanger]()
	if it.Kind() != reflect.Interface || it.NumMethod() != 1 {
		t.Fatalf("TokenExchanger = %v", it)
	}
	m := it.Method(0)
	if m.Name != "ExchangeToken" || m.Type != reflect.TypeFor[func(context.Context, secret.Value) (secret.Value, error)]() {
		t.Errorf("method %s %v", m.Name, m.Type)
	}
	found := false
	for _, f := range nonTestFiles(t) {
		for _, decl := range f.Decls {
			d, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range d.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name.Name == "TokenExchanger" {
					found = true
					doc := d.Doc
					if ts.Doc != nil {
						doc = ts.Doc
					}
					if doc == nil || !strings.HasPrefix(doc.Text(), "Experimental:") {
						t.Errorf("TokenExchanger doc does not start with Experimental:")
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("TokenExchanger declaration not found")
	}
}

// DHF-TEST: keel/requirement-229, keel/ac-1099
func TestNoKeelTypeImplementsTokenExchanger(t *testing.T) {
	root := strings.TrimSpace(gitOutput(t, "rev-parse", "--show-toplevel"))
	// The package set comes from git ls-files, so gitignored scratch is not
	// type-checked.
	dirs := map[string]bool{}
	for _, f := range strings.Split(gitOutput(t, "-C", root, "ls-files", "-z", "--", "*.go"), "\x00") {
		if f == "" || strings.HasSuffix(f, "_test.go") || slices.Contains(strings.Split(f, "/"), "testdata") {
			continue
		}
		dirs["./"+path.Dir(f)] = true
	}
	patterns := make([]string, 0, len(dirs))
	for d := range dirs {
		patterns = append(patterns, d)
	}
	slices.Sort(patterns)
	args := append([]string{"list", "-e", "-export", "-deps", "-f", "{{.ImportPath}}\t{{.Export}}\t{{if .Module}}{{.Module.Path}}{{end}}\t{{.DepOnly}}"}, patterns...)
	exports := map[string]string{}
	var own []string
	for _, line := range strings.Split(strings.TrimSpace(goTool(t, root, args...)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 4 || f[1] == "" {
			continue
		}
		exports[f[0]] = f[1]
		if f[2] == modulePath && f[3] == "false" {
			own = append(own, f[0])
		}
	}
	imp := importer.ForCompiler(token.NewFileSet(), "gc", func(p string) (io.ReadCloser, error) {
		file, ok := exports[p]
		if !ok {
			return nil, os.ErrNotExist
		}
		return os.Open(file)
	})
	secretPkg, err := imp.Import(selfPath)
	if err != nil {
		t.Fatal(err)
	}
	iface := secretPkg.Scope().Lookup("TokenExchanger").Type().Underlying().(*types.Interface)
	// Positive control: the same machinery sees that Value is a Stringer.
	stringer := types.NewInterfaceType([]*types.Func{types.NewFunc(token.NoPos, nil, "String", types.NewSignatureType(nil, nil, nil, nil, types.NewTuple(types.NewVar(token.NoPos, nil, "", types.Typ[types.String])), false))}, nil).Complete()
	if !types.Implements(secretPkg.Scope().Lookup("Value").Type(), stringer) {
		t.Fatal("positive control failed: Value does not implement String() string")
	}
	if len(own) < 10 {
		t.Fatalf("only %d keel packages type-checked: %v", len(own), own)
	}
	for _, p := range own {
		pkg, err := imp.Import(p)
		if err != nil {
			t.Fatalf("import %s: %v", p, err)
		}
		for _, name := range pkg.Scope().Names() {
			tn, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			named, ok := tn.Type().(*types.Named)
			if !ok || named.TypeParams().Len() > 0 || types.IsInterface(named) {
				continue
			}
			if types.Implements(named, iface) || types.Implements(types.NewPointer(named), iface) {
				t.Errorf("%s.%s implements secret.TokenExchanger", p, name)
			}
		}
	}
}

func gitOutput(t *testing.T, args ...string) string {
	t.Helper()
	out, err := osexec.Command("git", args...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}
