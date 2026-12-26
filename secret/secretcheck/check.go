// Package secretcheck checks typed cleartext access to keel/secret carriers
// in a consumer module.
//
// A consumer calls NoCleartextAccess (whole module) or NoCleartextAccessIn
// (named package patterns) from one of its own tests. The check loads the
// module's non-test files with type information and reports every reference
// to a method that releases cleartext: Use and Cleartext of Value and URL,
// and ApplyBearer and ApplyBasic of Value, except a header application that
// the check can trust. A reference is allowed only inside a place that the
// allowed arguments name: a package, function, method or variable. An
// allowed place that names a package, function, method or variable of the
// checked packages but has no such reference is reported as stale. An
// allowed place that names nothing in the checked packages, such as a typo,
// is accepted without a report.
//
// The check is static. It does not see a read through an interface or
// through reflection. It runs "go env GOMOD" in the test's working directory
// to find the module root, then runs "go list" from that root, so the go
// command must be on PATH, and it forwards the test binary's
// -tags, -race, -msan and -asan settings so it checks the same file set.
// Every finding and every setup failure is a t.Errorf on the given
// testing.TB; the functions return nothing. Setup failures carry the
// "keel/secret/secretcheck:" prefix.
package secretcheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"testing"
)

type listedPackage struct {
	ImportPath, Dir, Export string
	CompiledGoFiles         []string
	Match                   []string
	DepOnly                 bool
	Error                   *struct{ Err string }
}

// cleanPattern returns pattern in the form go list writes to a package's
// Match field. It copies cmd/go/internal/search.CleanPatterns (go1.27.5):
// a non-absolute pattern has "\" rewritten to "/" on every OS, then its path
// is cleaned with a leading "./" kept. So "./c/", ".//c", "./c/../c", "./c\"
// and ".\c" all become "./c". After a toolchain bump, compare this copy with
// CleanPatterns; TestCleanPatternMatchesGoList checks it against go list.
func cleanPattern(pattern string) string {
	if filepath.IsAbs(pattern) {
		return filepath.Clean(pattern)
	}
	p, version := pattern, ""
	if !strings.HasPrefix(p, "./") && !strings.HasPrefix(p, "../") && p != "." && p != ".." {
		if i := strings.IndexByte(p, '@'); i >= 0 {
			p, version = p[:i], p[i:]
		}
	}
	p = strings.ReplaceAll(p, `\`, "/")
	if strings.HasPrefix(p, "./") {
		p = "./" + path.Clean(p)
		if p == "./." {
			p = "."
		}
	} else {
		p = path.Clean(p)
	}
	return p + version
}

// NoCleartextAccess checks the non-test files in the module containing the working
// directory. Allowed entries name a package, function, method, or variable.
// Declared entries with no cleartext access are errors; excluded declarations are ignored.
// Interface and reflection reads are outside the check's scope. A package-level
// initializer belongs to the variables it initializes; every blank variable
// "_" of a package shares the one place <package>._.
//
// DHF-REQ: keel/requirement-219
func NoCleartextAccess(t testing.TB, allowed ...string) {
	t.Helper()
	NoCleartextAccessIn(t, []string{"./..."}, allowed...)
}

// NoCleartextAccessIn runs the NoCleartextAccess check over exactly the given package patterns
// of the module containing the working directory. Patterns are resolved from
// the module root, as go list takes them (for example "./cmd/tool" or
// "./..."). A cleartext access or a package error in an unlisted package is not
// reported. An empty package list fails the test, and so does each pattern
// that matches no package, also next to a pattern that matches one. Allowed
// entries are checked for staleness only in the listed packages; an entry for
// an unlisted package is ignored. Use it when the caller owns its package set,
// for example a gate that checks only tracked packages.
//
// DHF-REQ: keel/requirement-219 (keel/ac-1064)
func NoCleartextAccessIn(t testing.TB, patterns []string, allowed ...string) {
	t.Helper()
	if len(patterns) == 0 {
		t.Errorf("keel/secret/secretcheck: cannot check: the package list is empty")
		return
	}
	// Only stdout holds the go.mod path: go env may exit 0 with a warning on
	// stderr, which is kept for the error message.
	cmd := exec.Command("go", "env", "GOMOD")
	var envStderr bytes.Buffer
	cmd.Stderr = &envStderr
	mod, err := cmd.Output()
	if err != nil {
		t.Errorf("keel/secret/secretcheck: cannot check module: %s: %v", envStderr.String(), err)
		return
	}
	root := filepath.Dir(string(bytes.TrimSpace(mod)))
	if _, err := os.ReadFile(filepath.Join(root, "go.mod")); err != nil {
		t.Errorf("keel/secret/secretcheck: cannot check module: %v", err)
		return
	}
	args := []string{"list", "-e", "-deps", "-export", "-compiled", "-json"}
	// The build settings that select files or build tags are forwarded, so
	// go list sees the file set of the test binary: -tags, and -race, -msan
	// and -asan, which set the race, msan and asan build tags.
	if build, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range build.Settings {
			switch setting.Key {
			case "-tags":
				args = append(args, "-tags="+setting.Value)
			case "-race", "-msan", "-asan":
				if setting.Value == "true" {
					args = append(args, setting.Key)
				}
			}
		}
	}
	args = append(args, patterns...)
	cmd = exec.Command("go", args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		t.Errorf("keel/secret/secretcheck: cannot check module: %s: %v", stderr.String(), err)
		return
	}
	var packages []listedPackage
	exports := map[string]string{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		var p listedPackage
		err := decoder.Decode(&p)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Errorf("keel/secret/secretcheck: cannot check module: %v", err)
			return
		}
		packages = append(packages, p)
		exports[p.ImportPath] = p.Export
	}
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(exports[path]) })
	declared, used := map[string]bool{}, map[string]bool{}
	allow := map[string]bool{}
	for _, a := range allowed {
		allow[a] = true
	}
	// go list only warns on a pattern that matches no package and exits 0, so
	// each pattern must be named in the Match field of a listed package. Match
	// holds the cleaned pattern, so the lookup cleans the caller's spelling.
	matched := map[string]bool{}
	for _, p := range packages {
		if !p.DepOnly {
			for _, m := range p.Match {
				matched[m] = true
			}
		}
	}
	var unmatched []string
	reported := map[string]bool{}
	for _, pattern := range patterns {
		clean := cleanPattern(pattern)
		if !matched[clean] && !reported[clean] {
			reported[clean] = true
			unmatched = append(unmatched, pattern)
		}
	}
	if len(unmatched) > 0 {
		msg := fmt.Sprintf("keel/secret/secretcheck: cannot check: patterns %v matched no package", unmatched)
		if warn := bytes.TrimSpace(stderr.Bytes()); len(warn) > 0 {
			msg += ": " + string(warn)
		}
		t.Errorf("%s", msg)
		return
	}
	for _, p := range packages {
		if p.DepOnly {
			continue
		}
		if p.Error != nil {
			t.Errorf("keel/secret/secretcheck: cannot check %s: %s", p.ImportPath, p.Error.Err)
			continue
		}
		var files []*ast.File
		failed := false
		// Compiled files include cgo translations with original source line directives.
		for _, name := range p.CompiledGoFiles {
			if !filepath.IsAbs(name) {
				name = filepath.Join(p.Dir, name)
			}
			f, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Errorf("keel/secret/secretcheck: cannot check %s: %v", p.ImportPath, err)
				failed = true
				continue
			}
			files = append(files, f)
		}
		if failed {
			continue
		}
		info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}, Defs: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}}
		conf := types.Config{Importer: imp, Sizes: types.SizesFor(runtime.Compiler, runtime.GOARCH)}
		if _, err := conf.Check(p.ImportPath, fset, files, info); err != nil {
			t.Errorf("keel/secret/secretcheck: cannot check %s: %v", p.ImportPath, err)
			continue
		}
		declared[p.ImportPath] = true
		for _, f := range files {
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					place := p.ImportPath + "." + d.Name.Name
					if obj, ok := info.Defs[d.Name].(*types.Func); ok {
						sig := obj.Type().(*types.Signature)
						if sig.Recv() != nil {
							place = p.ImportPath + "." + receiverName(sig.Recv().Type()) + "." + d.Name.Name
						}
					}
					declared[place] = true
					if d.Body != nil {
						inspect(t, fset, d.Body, info, []string{place}, p.ImportPath, allow, used)
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						v, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						var names []string
						for _, name := range v.Names {
							names = append(names, p.ImportPath+"."+name.Name)
							declared[p.ImportPath+"."+name.Name] = true
						}
						for i, value := range v.Values {
							// One value per name belongs to that name; a
							// multi-value initializer belongs to every name.
							places := names
							if len(v.Values) == len(v.Names) {
								places = names[i : i+1]
							}
							inspect(t, fset, value, info, places, p.ImportPath, allow, used)
						}
					}
				}
			}
		}
	}
	keys := make([]string, 0, len(allow))
	for a := range allow {
		keys = append(keys, a)
	}
	sort.Strings(keys)
	for _, a := range keys {
		if declared[a] && !used[a] {
			t.Errorf("unused allowed place %s", a)
		}
	}
}

func receiverName(typ types.Type) string {
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	if n, ok := types.Unalias(typ).(*types.Named); ok {
		return n.Obj().Name()
	}
	return ""
}

// inspect reports the cleartext accesses in node. places are the declarations
// node belongs to: an access counts as a use of every place, and an allowed
// entry for any of them, or for pkg, permits it. A finding names places[0].
func inspect(t testing.TB, fset *token.FileSet, node ast.Node, info *types.Info, places []string, pkg string, allow, used map[string]bool) {
	if node == nil {
		return
	}
	// Only a direct call can qualify for the standard-library setter exemption.
	trusted := map[*ast.SelectorExpr]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun := call.Fun
		for {
			p, ok := fun.(*ast.ParenExpr)
			if !ok {
				break
			}
			fun = p.X
		}
		sel, ok := fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		selection := info.Selections[sel]
		if selection == nil {
			return true
		}
		i := 0
		if selection.Kind() == types.MethodExpr {
			i = 1
		}
		if i < len(call.Args) {
			typ := info.TypeOf(call.Args[i])
			if typ != nil {
				if named, ok := types.Unalias(typ).(*types.Named); ok {
					obj := named.Obj()
					trusted[sel] = obj.Pkg() != nil && obj.Pkg().Path() == "net/http" && obj.Name() == "Header"
				}
			}
		}
		return true
	})
	ast.Inspect(node, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		selection := info.Selections[sel]
		if selection == nil {
			return true
		}
		fn, ok := selection.Obj().(*types.Func)
		if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "github.com/david-aggeler/keel/secret" {
			return true
		}
		sig := fn.Type().(*types.Signature)
		receiver := receiverName(sig.Recv().Type())
		if !((receiver == "Value" || receiver == "URL") && (fn.Name() == "Use" || fn.Name() == "Cleartext") || receiver == "Value" && (fn.Name() == "ApplyBearer" || fn.Name() == "ApplyBasic")) {
			return true
		}
		if (fn.Name() == "ApplyBearer" || fn.Name() == "ApplyBasic") && trusted[sel] {
			return true
		}
		used[pkg] = true
		permitted := allow[pkg]
		for _, place := range places {
			used[place] = true
			permitted = permitted || allow[place]
		}
		if !permitted {
			t.Errorf("%s: %s references %s.%s outside the allowed places", fset.Position(sel.Pos()), places[0], receiver, fn.Name())
		}
		return true
	})
}
