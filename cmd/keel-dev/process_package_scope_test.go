package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var directProcessProgramArg = map[string]int{
	"runCmd":                  3,
	"capture":                 3,
	"captureWithMaxOutput":    4,
	"captureEnv":              4,
	"captureEnvWithMaxOutput": 5,
	"streamWithMaxOutput":     5,
}

// DHF-TEST: keel/requirement-85 (keel/ac-878)
func TestGoProcessInvocationsRejectRecursivePackagePatterns(t *testing.T) {
	repoRoot := repoRootForTest(t)
	cfg, err := loadKeelDevConfig(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	programs := goProcessPrograms(cfg)
	root := filepath.Join(repoRoot, "cmd", "keel-dev")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if violations := recursiveGoPackageArgs(entry.Name(), src, programs); len(violations) > 0 {
			t.Errorf("Go process invocation carries a recursive package pattern:\n%s", strings.Join(violations, "\n"))
		}
	}
}

// DHF-TEST: keel/requirement-85 (keel/ac-878)
func TestRecursiveGoPackageArgsNegativeControls(t *testing.T) {
	cfg := defaultKeelDevConfig()
	cfg.Tools.Pins = append(cfg.Tools.Pins,
		toolPinConfig{Name: "future-go-analysis", Install: toolInstallConfig{Method: toolInstallGo}},
		toolPinConfig{Name: "future-path-tool", Install: toolInstallConfig{Method: toolInstallPath}},
	)
	programs := goProcessPrograms(cfg)
	tests := []struct {
		name string
		src  string
		want int
	}{
		{name: "go step", src: `package fixture; var _ = step{program: "go", args: []string{"test", "./..."}}`, want: 1},
		{name: "bare recursive package", src: `package fixture; var _ = step{program: "go", args: []string{"test", "..."}}`, want: 1},
		{name: "go direct call", src: `package fixture; func f() { captureWithMaxOutput(nil, nil, ".", 1, "go", "test", "./bad/...") }`, want: 1},
		{name: "go analysis request", src: `package fixture; var _ = procexec.Request{Program: "govulncheck", Args: []string{"./..."}}`, want: 1},
		{name: "later pinned Go analysis", src: `package fixture; var _ = step{program: "future-go-analysis", args: []string{"./..."}}`, want: 1},
		{name: "later path tool", src: `package fixture; var _ = step{program: "future-path-tool", args: []string{"docs/..."}}`},
		{name: "non-go step", src: `package fixture; var _ = step{program: "pnpm", args: []string{"test", "./packages/..."}}`},
		{name: "non-go direct call", src: `package fixture; func f() { captureWithMaxOutput(nil, nil, ".", 1, "git", "show", "refs/heads/...") }`},
		{name: "non-go request", src: `package fixture; var _ = procexec.Request{Program: "cspell", Args: []string{"docs/..."}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			violations := recursiveGoPackageArgs("fixture.go", []byte(test.src), programs)
			if len(violations) != test.want {
				t.Fatalf("violations = %v, want %d", violations, test.want)
			}
			if test.want == 1 && !strings.Contains(violations[0], "fixture.go:1") {
				t.Fatalf("violations = %v, want named fixture.go:1 violation", violations)
			}
		})
	}

	inMemory := []byte(`package fixture
func f(s *state, family string) {
	_ = s.packagesForGoPattern("./...")
	switch "./..." { case "./...", "...": }
	_ = laneMember{Go: "./" + family + "/..."}
}`)
	if violations := recursiveGoPackageArgs("fixture.go", inMemory, programs); len(violations) != 0 {
		t.Fatalf("in-memory package matchers were treated as process argv: %v", violations)
	}
}

// DHF-REQ: keel/requirement-85 (keel/ac-878)
func recursiveGoPackageArgs(filename string, src []byte, programs map[string]bool) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return []string{filename + ": parse source: " + err.Error()}
	}
	var violations []string
	report := func(expr ast.Expr) {
		ast.Inspect(expr, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			arg, err := strconv.Unquote(literal.Value)
			if err == nil && (arg == "..." || strings.HasSuffix(arg, "/...")) {
				pos := fset.Position(literal.Pos())
				violations = append(violations, pos.String()+": recursive package argument "+strconv.Quote(arg))
			}
			return true
		})
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.CompositeLit:
			typeName := expressionName(n.Type)
			if typeName != "step" && typeName != "Request" {
				return true
			}
			argsKey := "args"
			programKey := "program"
			if typeName == "Request" {
				argsKey = "Args"
				programKey = "Program"
			}
			fields := keyedCompositeFields(n)
			if args := fields[argsKey]; args != nil && isGoProcessProgram(fields[programKey], programs) {
				report(args)
			}
		case *ast.CallExpr:
			programIndex, ok := directProcessProgramArg[expressionName(n.Fun)]
			if !ok || len(n.Args) <= programIndex || !isGoProcessProgram(n.Args[programIndex], programs) {
				return true
			}
			for _, arg := range n.Args[programIndex+1:] {
				report(arg)
			}
		}
		return true
	})
	return violations
}

func goProcessPrograms(cfg keelDevConfig) map[string]bool {
	programs := map[string]bool{"go": true}
	for _, pin := range cfg.Tools.Pins {
		if pin.Install.Method == toolInstallGo {
			programs[pin.Name] = true
		}
	}
	return programs
}

func isGoProcessProgram(expr ast.Expr, programs map[string]bool) bool {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return false
	}
	program, err := strconv.Unquote(literal.Value)
	return err == nil && programs[program]
}

// cspell:ignore Elts
func keyedCompositeFields(lit *ast.CompositeLit) map[string]ast.Expr {
	fields := make(map[string]ast.Expr)
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := kv.Key.(*ast.Ident); ok {
			fields[key.Name] = kv.Value
		}
	}
	return fields
}

func expressionName(expr ast.Expr) string {
	switch n := expr.(type) {
	case *ast.Ident:
		return n.Name
	case *ast.SelectorExpr:
		return n.Sel.Name
	}
	return ""
}
