package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-15 keel/ac-1038
func TestLintRedactNoLogging(t *testing.T) {
	forms := []string{
		"fmt.Print", "fmt.Println", "fmt.Printf", "fmt.Fprint", "fmt.Fprintln", "fmt.Fprintf",
		"os.Stdout", "os.Stderr",
		"slog.New", "slog.NewTextHandler", "slog.NewJSONHandler", "slog.Default", "slog.SetDefault",
		"slog.Info", "slog.Warn", "slog.Error", "slog.Debug", "slog.Log", "slog.LogAttrs",
		"slog.InfoContext", "slog.WarnContext", "slog.ErrorContext", "slog.DebugContext",
	}
	for _, sub := range []string{"redact", "redact/nested"} {
		for _, form := range forms {
			t.Run(sub+"/"+form, func(t *testing.T) {
				dir := t.TempDir()
				pkg := filepath.Join(dir, sub)
				if err := os.MkdirAll(pkg, 0o755); err != nil {
					t.Fatal(err)
				}
				expr := form + "()"
				if strings.HasPrefix(form, "os.") {
					expr = "_ = " + form
				}
				writeFile(t, pkg, "bad.go", "package fixture; import (\"fmt\"; \"os\"; \"log/slog\")\nfunc x() {\n"+expr+"\n}\n")
				err := runLint(dir, lintFixtureFiles(t, dir))
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%s/bad.go:3", sub)) {
					t.Fatalf("%s must fail with file and line, got %v", form, err)
				}
				if strings.Count(err.Error(), "bad.go:3") != 1 {
					t.Fatalf("expected one violation, got %v", err)
				}
			})
		}
	}
}

// DHF-TEST: keel/requirement-15 keel/ac-1038
func TestLintRedactAllowsValuesAndTestFiles(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"redact", "redact/nested", "other"} {
		pkg := filepath.Join(dir, sub)
		if err := os.MkdirAll(pkg, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, pkg, "value.go", "package fixture\nimport \"log/slog\"\ntype value string\nfunc (v value) LogValue() slog.Value { return slog.StringValue(string(v)) }\n")
		writeFile(t, pkg, "output_test.go", "package fixture\nfunc x() { fmt.Print(); slog.New(); _ = os.Stdout }\n")
	}
	writeFile(t, filepath.Join(dir, "other"), "output.go", "package fixture\nfunc x() { slog.New(); _ = os.Stdout }\n")
	if err := runLint(dir, lintFixtureFiles(t, dir)); err != nil {
		t.Fatal(err)
	}
}

// DHF-TEST: keel/requirement-15 keel/ac-1038
func TestLintRedactImportBindings(t *testing.T) {
	for _, tc := range []struct {
		name, imports, body string
		want                bool
	}{
		{"external struct keys", "(\"os/exec\"; . \"os\")", "_ = Stdin; _ = exec.Cmd{Stdout:nil, Stderr:nil}", false},
		{"external struct value stream", "(\"os/exec\"; . \"os\")", "_ = exec.Cmd{Stdout:Stderr}", true},
		{"fmt alias", "output \"fmt\"", "output.Println()", true},
		{"os alias", "operating \"os\"", "_ = operating.Stdout", true},
		{"slog alias", "logging \"log/slog\"", "logging.Info(\"secret\")", true},
		{"fmt dot", ". \"fmt\"", "Println()", true},
		{"dot os local fields", ". \"os\"", "_ = Stdin; v := struct{Stdout, Stderr int}{Stdout: 1, Stderr: 2}; _ = v.Stdout; _ = v.Stderr", false},
		{"dot os named fields", ". \"os\"", "_ = Stdin; type fields struct{Stdout, Stderr int}; v := fields{Stdout: 1, Stderr: 2}; _ = v.Stdout; _ = v.Stderr", false},
		{"dot os alias chain", ". \"os\"", "_ = Stdin; type original struct{Stdout int}; type alias = original; type next = alias; _ = next{Stdout: 1}", false},
		{"dot os slice element", ". \"os\"", "_ = Stdin; _ = []struct{Stdout int}{{Stdout: 1}}", false},
		{"dot os map value", ". \"os\"", "_ = Stdin; _ = map[int]struct{Stderr int}{1: {Stderr: 2}}", false},
		{"dot os pointer element", ". \"os\"", "_ = Stdin; _ = []*struct{Stdout int}{{Stdout: 1}}", false},
		{"dot os contextual map key", ". \"os\"", "_ = []map[*File]int{{Stdout: 1}}", true},
		{"dot os contextual field value", ". \"os\"", "_ = []struct{Stream *File}{{Stream: Stderr}}", true},
		{"dot os map key", ". \"os\"", "_ = map[*File]int{Stdout: 1}", true},
		{"dot os field value", ". \"os\"", "_ = struct{Stream *File}{Stream: Stderr}", true},
		{"os dot", ". \"os\"", "_ = Stderr", true},
		{"slog dot", ". \"log/slog\"", "Info(\"secret\")", true},
		{"local slog", "", "slog := struct{ Error func() }{func(){}}; slog.Error()", false},
		{"local os", "", "os := struct{ Stdout int }{}; _ = os.Stdout", false},
		{"shadow alias", "logging \"log/slog\"", "logging := struct{ Info func() }{func(){}}; logging.Info()", false},
		{"shadow dot", ". \"log/slog\"", "Info := func(){}; Info()", false},
		{"value alias", "logging \"log/slog\"", "_ = logging.IntValue(1)", false},
		{"value dot", ". \"log/slog\"", "_ = IntValue(1)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pkg := filepath.Join(dir, "redact", "nested")
			if err := os.MkdirAll(pkg, 0o755); err != nil {
				t.Fatal(err)
			}
			imports := ""
			if tc.imports != "" {
				imports = "import " + tc.imports + "\n"
			}
			writeFile(t, pkg, "binding.go", "package fixture\n"+imports+"func x(){\n"+tc.body+"\n}\n")
			err := runLint(dir, lintFixtureFiles(t, dir))
			if (err != nil) != tc.want {
				t.Fatalf("want violation %v, got %v", tc.want, err)
			}
			if tc.want && !strings.Contains(err.Error(), "binding.go:4") {
				t.Fatalf("missing location: %v", err)
			}
		})
	}
}

// DHF-TEST: keel/requirement-15 keel/ac-1038
func TestLintRedactCrossFileTypes(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"struct keys", "_ = fields{Stdout: 1, Stderr: 2}", false},
		{"alias chain", "_ = alias{Stdout: 1}", false},
		{"elided element", "_ = []alias{{Stdout: 1}}", false},
		{"map key stream", "_ = streams{Stdout: 1}", true},
		{"field value stream", "_ = holder{Stream: Stderr}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pkg := filepath.Join(dir, "redact")
			if err := os.MkdirAll(pkg, 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, pkg, "types.go", "package fixture\nimport \"os\"\ntype fields struct{Stdout, Stderr int}; type alias = fields; type streams map[*os.File]int; type holder struct{Stream *os.File}\n")
			writeFile(t, pkg, "use.go", "package fixture\nimport . \"os\"\nfunc x(){ _ = Stdin; "+tc.body+" }\n")
			err := runLint(dir, lintFixtureFiles(t, dir))
			if (err != nil) != tc.want {
				t.Fatalf("want violation %v, got %v", tc.want, err)
			}
			if tc.want && !strings.Contains(err.Error(), "use.go:3") {
				t.Fatalf("missing location: %v", err)
			}
		})
	}
}

// DHF-TEST: keel/requirement-15 keel/ac-1038
func TestLintRedactGenericFieldsAndMethods(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         bool
	}{
		{"generic slice struct", "type List[T any] []T; func x(){ _ = Stdin; _ = List[struct{Stdout int}]{{Stdout:1}} }", false},
		{"generic slice map", "type List[T any] []T; func x(){ _ = List[map[*File]int]{{Stdout:1}} }", true},
		{"generic field", "type fields[T any] struct{Stdout T}; func x(){ _ = Stdin; _ = fields[int]{Stdout:1} }", false},
		{"multiple type arguments", "type fields[T, U any] struct{Stdout T; Stderr U}; func x(){ _ = Stdin; _ = fields[int,int]{Stdout:1, Stderr:2} }", false},
		{"generic map stream", "type streams[T comparable] map[T]int; func x(){ _ = streams[*File]{Stdout:1} }", true},
		{"generic field stream", "type fields[T any] struct{Stdout T}; func x(){ _ = fields[*File]{Stdout:Stderr} }", true},
		{"method names", "type value struct{}; func (value) Stdout(){}; func (*value) Stderr(){}; func x(){ _ = Stdin }", false},
		{"method body stream", "type value struct{}; func (value) Stdout(){ _ = Stderr }", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pkg := filepath.Join(dir, "redact")
			if err := os.MkdirAll(pkg, 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, pkg, "names.go", "package fixture\nimport . \"os\"\n"+tc.source+"\n")
			err := runLint(dir, lintFixtureFiles(t, dir))
			if (err != nil) != tc.want {
				t.Fatalf("want violation %v, got %v", tc.want, err)
			}
			if tc.want && !strings.Contains(err.Error(), "names.go:3") {
				t.Fatalf("missing location: %v", err)
			}
		})
	}
}

// DHF-TEST: keel/requirement-15 keel/ac-1038
func TestLintRedactModuleLocalTypes(t *testing.T) {
	for _, location := range []string{".", "redact/model"} {
		for _, tc := range []struct {
			name, body string
			want       bool
		}{
			{"struct keys", "_ = model.Fields{Stdout:1, Stderr:2}", false},
			{"elided struct", "_ = []model.Fields{{Stdout:1}}", false},
			{"map key", "_ = model.Streams{Stdout:1}", true},
			{"field value", "_ = model.Holder{Stream:Stderr}", true},
		} {
			t.Run(location+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				pkg := filepath.Join(dir, location)
				if err := os.MkdirAll(pkg, 0o755); err != nil {
					t.Fatal(err)
				}
				writeFile(t, dir, "go.mod", "module example.test/fixture\n")
				writeFile(t, pkg, "types.go", "package model\nimport \"os\"\ntype Fields struct{Stdout, Stderr int}; type Streams map[*os.File]int; type Holder struct{Stream *os.File}\n")
				if err := os.MkdirAll(filepath.Join(dir, "redact"), 0o755); err != nil {
					t.Fatal(err)
				}
				importPath := "example.test/fixture"
				if location != "." {
					importPath += "/" + location
				}
				writeFile(t, filepath.Join(dir, "redact"), "use.go", "package fixture\nimport (. \"os\"; \""+importPath+"\")\nfunc x(){ _ = Stdin; "+tc.body+" }\n")
				err := runLint(dir, lintFixtureFiles(t, dir))
				if (err != nil) != tc.want {
					t.Fatalf("want violation %v, got %v", tc.want, err)
				}
				if tc.want && !strings.Contains(err.Error(), "use.go:3") {
					t.Fatalf("missing location: %v", err)
				}
			})
		}
	}
}
