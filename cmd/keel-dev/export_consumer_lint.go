package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	procexec "github.com/david-aggeler/keel/exec"
)

// gateStageLong carries the long help of a gate stage command, where a stage
// states a contract beyond its one-line summary.
var gateStageLong = map[string]string{
	"lint": exportConsumerHelp,
}

// exportConsumerHelp is the operator-facing definition of the
// no-unconsumed-export policy; scanNoUnconsumedExports implements exactly it.
//
// DHF-REQ: keel/requirement-33
// DHF-REQ: keel/ac-1106
const exportConsumerHelp = `The lint stage runs keel's in-process lint policies. One of them, no-unconsumed-export, fails on every exported symbol of a public package that has no non-test caller outside its own package in the keel module and no DHF-REQ line naming a keel requirement (keel/ac-1106). All findings are reported together.

Scope: the keel module only; a go.mod naming another module path yields no findings.

Public package: not under cmd/, no internal or testdata path element, not package main.

Loaded: the non-test files of the module's packages that the host build context selects (go list). Imports outside the module, standard library and dependencies alike, resolve from go list export data, so their interfaces count. A type or import error fails the stage.

Exported symbol: a package-level exported type, function, constant or variable; an exported method of an exported type, including the methods of an exported interface; an exported field declared directly in an exported struct type. Embedded fields are not checked.

Counted as used:
- an identifier in a non-test file of another keel package resolves to it;
- a method that implements a method of an interface its type satisfies (error, fmt.Stringer, io.Writer, yaml.Marshaler, a keel interface, ...);
- Unwrap, Is or As with the errors-package signature on an error type;
- an interface, or its method, when a type in another keel package implements the interface;
- a field with a json or yaml tag other than "-", when its type is used.

Anchored: the declaration's doc or line comment holds "DHF-REQ: keel/requirement-N". A field or method also takes its type's anchor; a grouped const, var or type takes its group's anchor.

Remedy: use the symbol, anchor it to the requirement that covers it, or unexport it.`

// runLintStage runs the lint stage: the per-file lint policies of runLint and
// the module-wide no-unconsumed-export policy. Both reports are returned.
//
// DHF-REQ: keel/requirement-33
// DHF-REQ: keel/ac-1106
func runLintStage(ctx context.Context, logger *slog.Logger, dir string, files []string) error {
	lintErr := runLint(dir, files)
	violations, err := scanNoUnconsumedExports(ctx, logger, dir, files)
	if err != nil {
		return errors.Join(lintErr, err)
	}
	if len(violations) > 0 {
		err = fmt.Errorf("lint: %d %s violation(s):\n%s", len(violations), exportConsumerPolicy, strings.Join(violations, "\n"))
	}
	return errors.Join(lintErr, err)
}

// exportConsumerPolicy is the policy name the no-unconsumed-export findings carry.
const exportConsumerPolicy = "no-unconsumed-export"

// exportAnchorPattern matches a DHF-REQ trace line that names a keel
// requirement. A line that names only an ac, an issue or another product's
// requirement is not an anchor.
var exportAnchorPattern = regexp.MustCompile(`DHF-REQ:(?:[^\n]*[\s,(])?keel/requirement-[0-9]+\b`)

// scanNoUnconsumedExports reports every exported symbol of a public package of
// the module rooted at root that has neither a non-test reference from another
// package of the module nor a DHF-REQ line naming a keel requirement
// (keel/ac-1106). Every finding is accumulated into one report.
//
// The policy applies to the keel module only; a go.mod naming any other module
// path yields no findings.
//
// Public package: a package whose directory is not under cmd/, has no internal
// or testdata path element, and is not package main.
//
// Exported symbol:
//
//   - a package-level exported type, function, constant or variable;
//   - an exported method of an exported named type, including the explicit
//     methods of an exported interface;
//   - an exported field declared directly in the struct of an exported named
//     type. Embedded fields are composition, not surface of their own, and are
//     not checked.
//
// Used: an identifier in a non-test .go file of another package of the module
// (cmd/ binaries and internal packages included) resolves to the symbol. These
// count as used as well:
//
//   - a method whose name and signature implement a method of an interface
//     that the method's type, or a pointer to it, satisfies — the method is
//     reached through that interface (error.Error, fmt.Stringer.String,
//     io.Writer.Write, a keel interface, …). The interfaces considered are
//     those declared by the module's packages and every package they import,
//     plus the built-in error;
//   - an interface method, when a named type declared in another package of
//     the module implements the interface;
//   - a struct field with a json or yaml struct tag other than "-", when its
//     owning type is used: encoding reads it by reflection.
//
// Anchored: the doc or line comment of the declaration holds a DHF-REQ line
// naming keel/requirement-N. A field or method also takes the anchor of its
// owning type's declaration. A grouped declaration takes the anchor of its
// group's doc comment.
//
// Test files never count as callers, and _test.go and testdata files are never
// loaded; nor is a file the build constraints of the host build context
// exclude. The packages are type-checked from source; imports outside the
// module, standard library and module dependencies alike, resolve from the
// export data of `go list -deps -export`, run through keel/exec. A type or
// import error fails the policy.
//
// DHF-REQ: keel/requirement-33
// DHF-REQ: keel/ac-1106
func scanNoUnconsumedExports(ctx context.Context, logger *slog.Logger, root string, files []string) ([]string, error) {
	manifest, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, fmt.Errorf("lint: %s: read go.mod: %w", exportConsumerPolicy, err)
	}
	module := modfile.ModulePath(manifest)
	if module == "" {
		return nil, fmt.Errorf("lint: %s: go.mod declares no module path", exportConsumerPolicy)
	}
	if module != modulePath {
		// The criterion measures keel's own public API. A foreign module — a
		// gate test's throwaway fixture — has no keel requirements to anchor to.
		logger.Info("lint policy skipped", "policy", exportConsumerPolicy, "go_module", module, "reason", "not the keel module")
		return nil, nil
	}
	world, err := loadExportWorld(ctx, logger, root, module, files)
	if err != nil {
		return nil, err
	}
	return world.findings(), nil
}

// exportPackage is one type-checked package of the module.
type exportPackage struct {
	path  string // import path
	dir   string // module-root-relative directory, slash-separated
	files []*ast.File
	paths []string // module-root-relative file path per entry of files
	pkg   *types.Package
	info  *types.Info
}

// exportWorld holds every type-checked non-test package of the module.
type exportWorld struct {
	module   string
	fset     *token.FileSet
	packages map[string]*exportPackage // by import path
}

// exportListedPackage is the part of one `go list -json` record the loader reads.
type exportListedPackage struct {
	ImportPath string
	Dir        string
	Export     string
	GoFiles    []string
	Module     *struct{ Path string }
	Error      *struct{ Err string }
}

// listExportPackages runs `go list -deps -export -json` over the module through
// keel/exec. It returns every package of the build graph: the module's own
// packages with the files the build context selects, and export data for every
// package, the standard library and module dependencies included.
func listExportPackages(ctx context.Context, logger *slog.Logger, root string) ([]exportListedPackage, error) {
	// -e keeps the listing going past a package that fails to compile: a module
	// package's error is reported by the type check with positions, an error in
	// any other package fails here.
	args := []string{"list", "-e", "-deps", "-export", "-json=ImportPath,Dir,Export,GoFiles,Module,Error", "./..."}
	stdout := procexec.NewCapture(procexec.DefaultCaptureBytes)
	stderr := procexec.NewCapture(procexec.DefaultCaptureBytes)
	proc, err := procexec.Start(ctx, procexec.Request{
		Stdout:  stdout,
		Stderr:  stderr,
		Program: "go",
		Args:    args,
		Dir:     root,
		Logger:  logger,
	})
	if err != nil {
		return nil, fmt.Errorf("lint: %s: go %s: %w", exportConsumerPolicy, strings.Join(args, " "), err)
	}
	res, err := proc.Wait()
	if err != nil {
		return nil, fmt.Errorf("lint: %s: go %s: %w", exportConsumerPolicy, strings.Join(args, " "), err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("lint: %s: go %s exited %d:\n%s", exportConsumerPolicy, strings.Join(args, " "), res.ExitCode, strings.TrimSpace(stderr.String()))
	}
	var listed []exportListedPackage
	decoder := json.NewDecoder(strings.NewReader(stdout.String()))
	for decoder.More() {
		var p exportListedPackage
		if err := decoder.Decode(&p); err != nil {
			return nil, fmt.Errorf("lint: %s: decode go list output: %w", exportConsumerPolicy, err)
		}
		listed = append(listed, p)
	}
	return listed, nil
}

// loadExportWorld type-checks every non-test package of the module from
// source. The module's packages and their files come from go list, so build
// constraints apply and nested modules are not module packages; a file must
// also be in files (the tracked set). Every other import resolves from the
// export data go list produced, through one shared importer, so the interfaces
// of the standard library and of module dependencies are both visible.
//
// A type or import error fails the policy: a package that does not type-check
// cannot be measured. The errors are logged per package before the failure.
func loadExportWorld(ctx context.Context, logger *slog.Logger, root, module string, files []string) (*exportWorld, error) {
	world := &exportWorld{module: module, fset: token.NewFileSet(), packages: map[string]*exportPackage{}}
	listed, err := listExportPackages(ctx, logger, root)
	if err != nil {
		return nil, err
	}
	tracked := map[string]bool{}
	for _, file := range files {
		tracked[filepath.ToSlash(file)] = true
	}
	exportFiles := map[string]string{}
	parsed := map[string]*exportPackage{}
	for _, p := range listed {
		if p.Module == nil || p.Module.Path != module {
			if p.Error != nil {
				return nil, fmt.Errorf("lint: %s: go list: %s: %s", exportConsumerPolicy, p.ImportPath, strings.TrimSpace(p.Error.Err))
			}
			if p.Export != "" {
				exportFiles[p.ImportPath] = p.Export
			}
			continue
		}
		rel, err := filepath.Rel(root, p.Dir)
		if err != nil {
			return nil, fmt.Errorf("lint: %s: package %s: %w", exportConsumerPolicy, p.ImportPath, err)
		}
		ep := &exportPackage{dir: filepath.ToSlash(rel), path: p.ImportPath}
		var inputs []string
		for _, name := range p.GoFiles {
			file := name
			if ep.dir != "." {
				file = ep.dir + "/" + name
			}
			if tracked[file] && !hasPathElement(file, "testdata") {
				inputs = append(inputs, file)
			}
		}
		if len(inputs) == 0 {
			continue
		}
		sort.Strings(inputs)
		err = visitGoFilesIn(world.fset, root, inputs, func(path string, file *ast.File) {
			ep.files = append(ep.files, file)
			ep.paths = append(ep.paths, path)
		})
		if err != nil {
			return nil, err
		}
		parsed[ep.path] = ep
	}

	fallback := importer.ForCompiler(world.fset, "gc", func(path string) (io.ReadCloser, error) {
		file, ok := exportFiles[path]
		if !ok {
			return nil, fmt.Errorf("lint: %s: no export data for %s", exportConsumerPolicy, path)
		}
		return os.Open(file)
	})
	var typeErrs []error
	loading := map[string]bool{}
	var load func(path string) (*types.Package, error)
	load = func(path string) (*types.Package, error) {
		ep, ok := parsed[path]
		if !ok {
			return fallback.Import(path)
		}
		if ep.pkg != nil {
			return ep.pkg, nil
		}
		if loading[path] {
			return nil, fmt.Errorf("lint: %s: import cycle at %s", exportConsumerPolicy, path)
		}
		loading[path] = true
		defer delete(loading, path)
		ep.info = &types.Info{
			Defs: map[*ast.Ident]types.Object{},
			Uses: map[*ast.Ident]types.Object{},
		}
		var errs []string
		config := types.Config{Importer: exportImporterFunc(load), Error: func(err error) {
			msg := err.Error()
			if te, ok := err.(types.Error); ok {
				pos := te.Fset.Position(te.Pos)
				if rel, ok := world.relative(ep, pos.Filename); ok {
					pos.Filename = rel
				}
				msg = fmt.Sprintf("%s: %s", pos, te.Msg)
			}
			errs = append(errs, msg)
		}}
		pkg, _ := config.Check(path, world.fset, ep.files, ep.info)
		ep.pkg = pkg
		world.packages[path] = ep
		if len(errs) > 0 {
			logger.Warn("lint policy type errors", "policy", exportConsumerPolicy, "package", path, "count", len(errs), "first", errs[0])
			typeErrs = append(typeErrs, fmt.Errorf("%s", strings.Join(errs, "\n")))
		}
		return pkg, nil
	}
	paths := make([]string, 0, len(parsed))
	for path := range parsed {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if _, err := load(path); err != nil {
			return nil, err
		}
	}
	if len(typeErrs) > 0 {
		return nil, fmt.Errorf("lint: %s: the module does not type-check, so it cannot be measured:\n%w", exportConsumerPolicy, errors.Join(typeErrs...))
	}
	logger.Debug("lint policy loaded", "policy", exportConsumerPolicy, "packages", len(world.packages), "export_data", len(exportFiles))
	return world, nil
}

// exportImporterFunc adapts the recursive source loader to go/types.
type exportImporterFunc func(string) (*types.Package, error)

func (load exportImporterFunc) Import(path string) (*types.Package, error) {
	return load(path)
}

// visitGoFilesIn parses the listed files into one shared file set, so objects
// of every package resolve to positions of the same set.
func visitGoFilesIn(fset *token.FileSet, root string, files []string, visit func(path string, file *ast.File)) error {
	for _, file := range files {
		path := filepath.Join(root, filepath.FromSlash(file))
		parsed, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return fmt.Errorf("lint: parse %s: %w", path, err)
		}
		visit(file, parsed)
	}
	return nil
}

func hasPathElement(file, element string) bool {
	for _, part := range strings.Split(filepath.ToSlash(file), "/") {
		if part == element {
			return true
		}
	}
	return false
}

// public reports whether the package is part of the module's public API.
func (ep *exportPackage) public() bool {
	if ep.pkg == nil || ep.pkg.Name() == "main" {
		return false
	}
	if ep.dir == "cmd" || strings.HasPrefix(ep.dir, "cmd/") {
		return false
	}
	return !hasPathElement(ep.dir, "internal") && !hasPathElement(ep.dir, "testdata")
}

// exportCandidate is one exported symbol under check.
type exportCandidate struct {
	obj      types.Object
	owner    *types.TypeName // owning type of a field or method; nil for package-level symbols
	anchored bool
	tagged   bool // field with a json or yaml tag other than "-"
	pos      token.Position
	label    string
}

func (w *exportWorld) findings() []string {
	used := w.outsideUses()
	interfaceTypes := w.interfaces()
	implementedOutside := w.interfacesImplementedOutside(interfaceTypes)

	var violations []string
	for _, path := range w.sortedPaths() {
		ep := w.packages[path]
		if !ep.public() {
			continue
		}
		for _, c := range w.candidates(ep) {
			if c.anchored || used[c.obj] {
				continue
			}
			if c.tagged && c.owner != nil && used[c.owner] {
				continue
			}
			if fn, ok := c.obj.(*types.Func); ok && w.reachedThroughInterface(fn, c.owner, interfaceTypes, implementedOutside) {
				continue
			}
			if tn, ok := c.obj.(*types.TypeName); ok && c.owner == nil {
				if named, ok := tn.Type().(*types.Named); ok && implementedOutside[named] {
					continue
				}
			}
			violations = append(violations, fmt.Sprintf("  %s: %s:%d %s has no non-test caller outside its package in %s and no DHF-REQ line naming a keel requirement — use it, anchor it, or unexport it (keel/ac-1106)",
				exportConsumerPolicy, c.pos.Filename, c.pos.Line, c.label, w.module))
		}
	}
	sort.Strings(violations)
	return violations
}

func (w *exportWorld) sortedPaths() []string {
	paths := make([]string, 0, len(w.packages))
	for path := range w.packages {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// outsideUses collects every module object that a non-test file of another
// package references. Instantiated generic members resolve to their origin.
func (w *exportWorld) outsideUses() map[types.Object]bool {
	used := map[types.Object]bool{}
	for _, ep := range w.packages {
		for _, obj := range ep.info.Uses {
			if obj == nil || obj.Pkg() == nil || obj.Pkg() == ep.pkg {
				continue
			}
			used[exportOrigin(obj)] = true
		}
	}
	return used
}

func exportOrigin(obj types.Object) types.Object {
	switch o := obj.(type) {
	case *types.Func:
		return o.Origin()
	case *types.Var:
		return o.Origin()
	}
	return obj
}

// interfaces collects the named interface types declared by the module's
// packages and every package they import, plus the built-in error.
func (w *exportWorld) interfaces() []*types.Named {
	seen := map[*types.Package]bool{}
	var out []*types.Named
	var walk func(pkg *types.Package)
	walk = func(pkg *types.Package) {
		if pkg == nil || seen[pkg] {
			return
		}
		seen[pkg] = true
		scope := pkg.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			if named, ok := tn.Type().(*types.Named); ok && types.IsInterface(named) && named.TypeParams().Len() == 0 {
				out = append(out, named)
			}
		}
		for _, imp := range pkg.Imports() {
			walk(imp)
		}
	}
	for _, path := range w.sortedPaths() {
		walk(w.packages[path].pkg)
	}
	if named, ok := types.Universe.Lookup("error").Type().(*types.Named); ok {
		out = append(out, named)
	}
	return out
}

// interfacesImplementedOutside maps each module interface to whether a named
// type declared in another package of the module implements it.
func (w *exportWorld) interfacesImplementedOutside(interfaceTypes []*types.Named) map[*types.Named]bool {
	var named []*types.Named
	for _, ep := range w.packages {
		if ep.pkg == nil {
			continue
		}
		scope := ep.pkg.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			if n, ok := tn.Type().(*types.Named); ok && !types.IsInterface(n) && n.TypeParams().Len() == 0 {
				named = append(named, n)
			}
		}
	}
	out := map[*types.Named]bool{}
	for _, iface := range interfaceTypes {
		pkg := iface.Obj().Pkg()
		if pkg == nil || w.packages[pkg.Path()] == nil {
			continue
		}
		underlying, ok := iface.Underlying().(*types.Interface)
		if !ok || underlying.NumMethods() == 0 {
			continue
		}
		for _, n := range named {
			if n.Obj().Pkg() == pkg {
				continue
			}
			if types.Implements(n, underlying) || types.Implements(types.NewPointer(n), underlying) {
				out[iface] = true
				break
			}
		}
	}
	return out
}

// reachedThroughInterface reports whether method fn counts as used through an
// interface: a concrete method that implements a method of an interface its
// type satisfies, or an interface method that another package implements.
func (w *exportWorld) reachedThroughInterface(fn *types.Func, owner *types.TypeName, interfaceTypes []*types.Named, implementedOutside map[*types.Named]bool) bool {
	if owner == nil {
		return false
	}
	named, ok := owner.Type().(*types.Named)
	if !ok {
		return false
	}
	if types.IsInterface(named) {
		return implementedOutside[named]
	}
	if errorChainMethod(fn, named) {
		return true
	}
	for _, iface := range interfaceTypes {
		underlying, ok := iface.Underlying().(*types.Interface)
		if !ok {
			continue
		}
		if !hasInterfaceMethod(underlying, fn.Name()) {
			continue
		}
		if types.Implements(named, underlying) || types.Implements(types.NewPointer(named), underlying) {
			return true
		}
	}
	return false
}

// errorChainMethod reports whether fn is one of the methods errors.Is,
// errors.As and errors.Unwrap reach through unnamed interfaces: Unwrap() error,
// Unwrap() []error, Is(error) bool or As(any) bool on a type that implements
// error.
func errorChainMethod(fn *types.Func, named *types.Named) bool {
	errorType := types.Universe.Lookup("error").Type()
	errorIface := errorType.Underlying().(*types.Interface)
	if !types.Implements(named, errorIface) && !types.Implements(types.NewPointer(named), errorIface) {
		return false
	}
	sig := fn.Type().(*types.Signature)
	params, results := sig.Params(), sig.Results()
	if results.Len() != 1 {
		return false
	}
	result := results.At(0).Type()
	switch fn.Name() {
	case "Unwrap":
		if params.Len() != 0 {
			return false
		}
		if types.Identical(result, errorType) {
			return true
		}
		slice, ok := result.(*types.Slice)
		return ok && types.Identical(slice.Elem(), errorType)
	case "Is":
		return params.Len() == 1 && types.Identical(params.At(0).Type(), errorType) && types.Identical(result, types.Typ[types.Bool])
	case "As":
		return params.Len() == 1 && types.Identical(params.At(0).Type(), types.Universe.Lookup("any").Type()) && types.Identical(result, types.Typ[types.Bool])
	}
	return false
}

func hasInterfaceMethod(iface *types.Interface, name string) bool {
	for i := 0; i < iface.NumMethods(); i++ {
		if iface.Method(i).Name() == name {
			return true
		}
	}
	return false
}

// candidates lists the exported symbols the package declares, with their
// anchor state.
func (w *exportWorld) candidates(ep *exportPackage) []exportCandidate {
	var out []exportCandidate
	typeAnchor := map[string]bool{}
	add := func(obj types.Object, owner *types.TypeName, anchored, tagged bool, label string) {
		if obj == nil {
			return
		}
		pos := w.fset.Position(obj.Pos())
		if rel, ok := w.relative(ep, pos.Filename); ok {
			pos.Filename = rel
		}
		out = append(out, exportCandidate{obj: obj, owner: owner, anchored: anchored, tagged: tagged, pos: pos, label: label})
	}
	prefix := ep.path
	// Types first, so methods declared in any file see their type's anchor.
	for _, file := range ep.files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts := spec.(*ast.TypeSpec)
				if ts.Name.IsExported() {
					typeAnchor[ts.Name.Name] = exportAnchored(gen.Doc) || exportAnchored(ts.Doc) || exportAnchored(ts.Comment)
				}
			}
		}
	}
	for _, file := range ep.files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if !d.Name.IsExported() {
					continue
				}
				obj := ep.info.Defs[d.Name]
				anchored := exportAnchored(d.Doc)
				if d.Recv == nil {
					add(obj, nil, anchored, false, "func "+prefix+"."+d.Name.Name)
					continue
				}
				recv := receiverBaseType(d.Recv)
				if recv == nil || !recv.IsExported() {
					continue
				}
				owner, _ := ep.pkg.Scope().Lookup(recv.Name).(*types.TypeName)
				add(obj, owner, anchored || typeAnchor[recv.Name], false, "method "+prefix+"."+recv.Name+"."+d.Name.Name)
			case *ast.GenDecl:
				groupAnchor := exportAnchored(d.Doc)
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.ValueSpec:
						kind := "var"
						if d.Tok == token.CONST {
							kind = "const"
						}
						anchored := groupAnchor || exportAnchored(s.Doc) || exportAnchored(s.Comment)
						for _, name := range s.Names {
							if name.IsExported() {
								add(ep.info.Defs[name], nil, anchored, false, kind+" "+prefix+"."+name.Name)
							}
						}
					case *ast.TypeSpec:
						if !s.Name.IsExported() {
							continue
						}
						owner, _ := ep.info.Defs[s.Name].(*types.TypeName)
						anchored := typeAnchor[s.Name.Name]
						add(owner, nil, anchored, false, "type "+prefix+"."+s.Name.Name)
						w.memberCandidates(s, owner, anchored, prefix, ep, add)
					}
				}
			}
		}
	}
	return out
}

// memberCandidates adds the exported fields of a struct type and the explicit
// methods of an interface type.
func (w *exportWorld) memberCandidates(s *ast.TypeSpec, owner *types.TypeName, typeAnchored bool, prefix string, ep *exportPackage, add func(types.Object, *types.TypeName, bool, bool, string)) {
	var list *ast.FieldList
	member := "field"
	switch t := s.Type.(type) {
	case *ast.StructType:
		list = t.Fields
	case *ast.InterfaceType:
		list = t.Methods
		member = "method"
	default:
		return
	}
	for _, field := range list.List {
		anchored := typeAnchored || exportAnchored(field.Doc) || exportAnchored(field.Comment)
		tagged := member == "field" && exportWireTagged(field.Tag)
		for _, name := range field.Names {
			if name.IsExported() {
				add(ep.info.Defs[name], owner, anchored, tagged, member+" "+prefix+"."+s.Name.Name+"."+name.Name)
			}
		}
	}
}

func exportAnchored(cg *ast.CommentGroup) bool {
	return cg != nil && exportAnchorPattern.MatchString(commentGroupRaw(cg))
}

// commentGroupRaw keeps directive-shaped lines that CommentGroup.Text drops.
func commentGroupRaw(cg *ast.CommentGroup) string {
	var b strings.Builder
	for _, c := range cg.List {
		b.WriteString(c.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

// exportWireTagged reports whether a struct tag names a json or yaml key, so
// encoding reads the field by reflection.
func exportWireTagged(tag *ast.BasicLit) bool {
	if tag == nil {
		return false
	}
	raw, err := strconv.Unquote(tag.Value)
	if err != nil {
		return false
	}
	st := reflect.StructTag(raw)
	for _, key := range []string{"json", "yaml"} {
		value, ok := st.Lookup(key)
		if ok && value != "-" {
			return true
		}
	}
	return false
}

func (w *exportWorld) relative(ep *exportPackage, filename string) (string, bool) {
	for i, file := range ep.files {
		if w.fset.File(file.Pos()).Name() == filename {
			return filepath.FromSlash(ep.paths[i]), true
		}
	}
	return "", false
}
