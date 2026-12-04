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

var goProcessPrograms = map[string]bool{
	"go":            true,
	"golangci-lint": true,
	"govulncheck":   true,
	"deadcode":      true,
}

// DHF-TEST: keel/requirement-85 (keel/ac-878)
func TestGoProcessInvocationsRejectRecursivePackagePatterns(t *testing.T) {
	root := filepath.Join(repoRootForTest(t), "cmd", "keel-dev")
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
		if violations := recursiveGoPackageArgs(entry.Name(), src); len(violations) > 0 {
			t.Errorf("Go process invocation carries a recursive package pattern:\n%s", strings.Join(violations, "\n"))
		}
	}
}

// DHF-TEST: keel/requirement-85 (keel/ac-878)
func TestRecursiveGoPackageArgsNegativeControls(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want int
	}{
		{name: "go step", src: `package fixture; var _ = step{program: "go", args: []string{"test", "./..."}}`, want: 1},
		{name: "go direct call", src: `package fixture; func f() { captureWithMaxOutput(nil, nil, ".", 1, "go", "test", "./bad/...") }`, want: 1},
		{name: "go analysis request", src: `package fixture; var _ = procexec.Request{Program: "govulncheck", Args: []string{"./..."}}`, want: 1},
		{name: "non-go step", src: `package fixture; var _ = step{program: "pnpm", args: []string{"test", "./packages/..."}}`},
		{name: "non-go direct call", src: `package fixture; func f() { captureWithMaxOutput(nil, nil, ".", 1, "git", "show", "refs/heads/...") }`},
		{name: "non-go request", src: `package fixture; var _ = procexec.Request{Program: "cspell", Args: []string{"docs/..."}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			violations := recursiveGoPackageArgs("fixture.go", []byte(test.src))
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
	if violations := recursiveGoPackageArgs("fixture.go", inMemory); len(violations) != 0 {
		t.Fatalf("in-memory package matchers were treated as process argv: %v", violations)
	}
}

// DHF-REQ: keel/requirement-85 (keel/ac-878)
func recursiveGoPackageArgs(filename string, src []byte) []string {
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
			if err == nil && (arg == "./..." || strings.HasSuffix(arg, "/...")) {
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
			if args := fields[argsKey]; args != nil && isGoProcessProgram(fields[programKey]) {
				report(args)
			}
		case *ast.CallExpr:
			programIndex, ok := directProcessProgramArg[expressionName(n.Fun)]
			if !ok || len(n.Args) <= programIndex || !isGoProcessProgram(n.Args[programIndex]) {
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

func isGoProcessProgram(expr ast.Expr) bool {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return false
	}
	program, err := strconv.Unquote(literal.Value)
	return err == nil && goProcessPrograms[program]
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
