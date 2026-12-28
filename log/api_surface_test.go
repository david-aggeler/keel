package log_test

import (
	logging "github.com/david-aggeler/keel/log"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-33, keel/ac-100, keel/ac-101
func TestPublicAPISurfaceMatchesMinimalLoggerContract(t *testing.T) {
	pkg := parseLogPackage(t)

	rejectedExports := []string{
		"RedactString", "RedactErr",
		"NewHumanFileHandler",
		"NewJSONFileHandler",
		"HumanLogPath",
		"JSONLogPath",
		"PerRunJSONLogPath",
		"RecentBuffer",
		"RecentEntry",
		"NewRecentBuffer",
		"TeeRecent",
		"RecordCapture",
		"DefaultRecentCapacity",
		"LogBuildIdentity",
		"Metric",
		"MetricKind",
		"EventToolCall",
		"Header",
		"Section",
		"Field",
		"Fields",
		"Emit",
	}
	for _, name := range rejectedExports {
		if pkg.exports[name] {
			t.Errorf("%s is still exported from keel/log", name)
		}
	}

	for _, field := range []string{"HumanFileHandler", "JSONFileHandler"} {
		if pkg.configFields[field] {
			t.Errorf("Config.%s is still exported; public construction should use TextDir/JSONLDir", field)
		}
	}
	for _, field := range []string{"TextDir", "JSONLDir", "ConsoleLevel", "FileLevel"} {
		if !pkg.configFields[field] {
			t.Errorf("Config.%s is missing from the public file-sink configuration", field)
		}
	}
	if pkg.configFields["Level"] {
		t.Error("Config.Level is still exported; use Config.ConsoleLevel and Config.FileLevel")
	}

	// Discard moved from rejected to required under keel/requirement-122
	// (keel/ac-470): it is no longer a speculative export — keel/exec's
	// nil-Logger fallback is its in-repo consumer.
	requiredExports := []string{
		"ParseLevel",
		"Discard",
		"FromContext",
		"FormatLevel",
		"ResolveGitCommit",
		"WithLogger",
	}
	for _, name := range requiredExports {
		if !pkg.exports[name] {
			t.Errorf("%s is not exported from keel/log", name)
		}
	}

	requiredLoggerMethods := []string{
		"Header",
		"BuildIdentity",
		"Section",
		"Field",
		"Fields",
		"Metric",
		"StartupBanner",
		"StartDailyBuildIdentity",
		"TextLogPath",
		"RunLogPath",
	}
	for _, name := range requiredLoggerMethods {
		if !pkg.loggerMethods[name] {
			t.Errorf("Logger.%s is not available", name)
		}
	}
}

type logPackageSurface struct {
	exports       map[string]bool
	configFields  map[string]bool
	loggerMethods map[string]bool
}

func parseLogPackage(t *testing.T) logPackageSurface {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(thisFile)
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatalf("glob log package: %v", err)
	}

	fset := token.NewFileSet()
	surface := logPackageSurface{
		exports:       map[string]bool{},
		configFields:  map[string]bool{},
		loggerMethods: map[string]bool{},
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						if ast.IsExported(spec.Name.Name) {
							surface.exports[spec.Name.Name] = true
						}
						if spec.Name.Name == "Config" {
							fields, ok := spec.Type.(*ast.StructType)
							if !ok {
								t.Fatalf("Config is %T, want struct", spec.Type)
							}
							for _, field := range fields.Fields.List {
								for _, name := range field.Names {
									if ast.IsExported(name.Name) {
										surface.configFields[name.Name] = true
									}
								}
							}
						}
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							if ast.IsExported(name.Name) {
								surface.exports[name.Name] = true
							}
						}
					}
				}
			case *ast.FuncDecl:
				if decl.Recv == nil {
					if ast.IsExported(decl.Name.Name) {
						surface.exports[decl.Name.Name] = true
					}
					continue
				}
				if receiverName(decl.Recv.List[0].Type) == "Logger" && ast.IsExported(decl.Name.Name) {
					surface.loggerMethods[decl.Name.Name] = true
				}
			}
		}
	}
	return surface
}

func receiverName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.StarExpr:
		return receiverName(expr.X)
	default:
		return ""
	}
}

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1014
func TestOperationalErrorAPISurface(t *testing.T) {
	typ := reflect.TypeFor[logging.OperationalError]()
	var fields []string
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.IsExported() {
			fields = append(fields, f.Name)
		}
	}
	want := []string{"Code", "CorrelationID", "Public", "Op", "Detail", "Task", "LogFile", "StartLine", "ExitStatus", "Hint", "Metadata"}
	if !slices.Equal(fields, want) {
		t.Fatalf("fields=%v", fields)
	}
	for _, name := range []string{"Format", "MarshalText", "MarshalJSON"} {
		if _, ok := typ.MethodByName(name); !ok {
			t.Errorf("missing value method %s", name)
		}
	}
	for _, name := range []string{"Error", "Unwrap", "LogValue"} {
		if _, ok := typ.MethodByName(name); ok {
			t.Errorf("%s must use pointer receiver", name)
		}
		if _, ok := reflect.PointerTo(typ).MethodByName(name); !ok {
			t.Errorf("missing %s", name)
		}
	}
}

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1014
func TestOnlyOperationalErrorExported(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	for _, pkg := range []string{"log", "redact"} {
		dir := filepath.Join(filepath.Dir(file), "..", pkg)
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("package files: %v %v", files, err)
		}
		errors, causes := map[string]bool{}, map[string]bool{}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range parsed.Decls {
				method, ok := decl.(*ast.FuncDecl)
				if !ok || method.Recv == nil || (method.Name.Name != "Error" && method.Name.Name != "Unwrap") {
					continue
				}
				name := receiverName(method.Recv.List[0].Type)
				if method.Name.Name == "Error" && method.Type.Params.NumFields() == 0 && method.Type.Results.NumFields() == 1 {
					if result, ok := method.Type.Results.List[0].Type.(*ast.Ident); ok && result.Name == "string" {
						errors[name] = true
					}
				}
				if method.Name.Name == "Unwrap" {
					causes[name] = true
				}
			}
		}
		for name := range errors {
			if ast.IsExported(name) && causes[name] && !(pkg == "log" && name == "OperationalError") {
				t.Errorf("second exported error with public text and private cause: %s.%s", pkg, name)
			}
		}
	}
}

// DHF-TEST: keel/requirement-242, keel/ac-1201
func TestRedactedErrorCanonical(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Join(filepath.Dir(file), "..")
	methods := map[string]map[string]bool{}
	var functions []*ast.FuncDecl
	for _, pkg := range []string{"redact", "exec", "exec/internal/adapterenv"} {
		files, err := filepath.Glob(filepath.Join(root, pkg, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("package %s: %v", pkg, err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(n ast.Node) bool {
				if typ, ok := n.(*ast.TypeSpec); ok && ((pkg == "exec" && typ.Name.Name == "maskedStartError") || (pkg == "exec/internal/adapterenv" && typ.Name.Name == "maskedError")) {
					t.Errorf("internal wrapper remains: %s", typ.Name)
				}
				return true
			})
			for _, decl := range parsed.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				if pkg == "exec/internal/adapterenv" && fn.Recv == nil && fn.Name.Name == "RedactError" {
					t.Error("adapterenv.RedactError remains")
				}
				if pkg != "redact" {
					continue
				}
				functions = append(functions, fn)
				if fn.Recv == nil || fn.Type.Params.NumFields() != 0 || fn.Type.Results.NumFields() != 1 {
					continue
				}
				result, ok := fn.Type.Results.List[0].Type.(*ast.Ident)
				if !ok || !((fn.Name.Name == "Error" && result.Name == "string") || (fn.Name.Name == "Unwrap" && result.Name == "error")) {
					continue
				}
				name := receiverName(fn.Recv.List[0].Type)
				if methods[name] == nil {
					methods[name] = map[string]bool{}
				}
				methods[name][fn.Name.Name] = true
			}
		}
	}
	var wrappers []string
	for name, m := range methods {
		if m["Error"] && m["Unwrap"] {
			wrappers = append(wrappers, name)
		}
	}
	if len(wrappers) != 1 {
		t.Fatalf("Error+Unwrap types = %v; want exactly one", wrappers)
	}
	name := wrappers[0]
	if ast.IsExported(name) {
		t.Errorf("wrapper %s is exported", name)
	}
	constructors := 0
	for _, fn := range functions {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok || id.Name != name {
				return true
			}
			if fn.Recv == nil || receiverName(fn.Recv.List[0].Type) != "Engine" || fn.Name.Name != "RedactError" {
				t.Errorf("%s references wrapper type outside Engine.RedactError", fn.Name)
			}
			constructors++
			return true
		})
	}
	if constructors == 0 {
		t.Error("wrapper has no constructor")
	}
}
