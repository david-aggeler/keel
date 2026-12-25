package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/cli"
)

// DHF-TEST: keel/requirement-107
func TestKeelDevCommandTreeUsesCLIPositionalsAndValidateTree(t *testing.T) {
	tree := commandTree()
	if err := tree.ValidateTree(); err != nil {
		t.Fatalf("keel-dev command tree failed ValidateTree: %v", err)
	}

	for _, tc := range []struct {
		path []string
		want cli.PositionalSpec
	}{
		{path: []string{"ci"}, want: cli.PositionalSpec{Name: "args", Min: 0, Max: 0}},
		{path: []string{"release"}, want: cli.PositionalSpec{Name: "version", Min: 1, Max: 1}},
		{path: []string{"verify"}, want: cli.PositionalSpec{Name: "version", Min: 1, Max: 1}},
	} {
		spec := commandSpecByPath(tree, tc.path...)
		if spec == nil {
			t.Fatalf("missing command %s", strings.Join(tc.path, " "))
		}
		if len(spec.Positionals) != 1 || spec.Positionals[0] != tc.want {
			t.Fatalf("%s positionals = %+v, want %+v", strings.Join(tc.path, " "), spec.Positionals, tc.want)
		}
	}
}

// DHF-TEST: keel/requirement-107
func TestTestBridgeCommandTreeIsFlatAndUsesCLIBoundFlags(t *testing.T) {
	tree := commandTree()
	testBridge := commandSpecByPath(tree, "test-bridge")
	if testBridge == nil {
		t.Fatal("missing test-bridge command")
	}

	got := commandLeafUses(testBridge)
	want := []string{
		"test-bridge config-init",
		"test-bridge config-upgrade",
		"test-bridge discover [--format json]",
		"test-bridge desired-state [--format json] [--id test-id]",
		"test-bridge run [--dry-run] [--source surface] --id test-id",
	}
	if !stringSlicesEqual(got, want) {
		t.Fatalf("test-bridge leaves = %#v, want %#v", got, want)
	}

	for _, tc := range []struct {
		path []string
		want string
	}{
		{path: []string{"test-bridge", "config-init"}, want: "Config"},
		{path: []string{"test-bridge", "config-upgrade"}, want: "Config"},
		{path: []string{"test-bridge", "discover"}, want: "Tests"},
		{path: []string{"test-bridge", "desired-state"}, want: "Tests"},
		{path: []string{"test-bridge", "run"}, want: "Tests"},
	} {
		spec := commandSpecByPath(tree, tc.path...)
		if spec == nil {
			t.Fatalf("missing command %s", strings.Join(tc.path, " "))
		}
		if spec.HelpCategory != tc.want {
			t.Fatalf("%s help category = %q, want %q", strings.Join(tc.path, " "), spec.HelpCategory, tc.want)
		}
	}
	helpText, _ := captureProcessStreams(t, func() {
		if code := run([]string{"help", "test-bridge"}); code != 0 {
			t.Fatalf("keel-dev help test-bridge exit = %d, want 0", code)
		}
	})
	for _, want := range []string{
		"Config:\n  config-init",
		"Config:\n  config-init     Write .vscode/test-bridge.json if absent.\n  config-upgrade",
		"Tests:\n  discover",
	} {
		if !strings.Contains(helpText, want) {
			t.Fatalf("test-bridge help = %q, want section containing %q", helpText, want)
		}
	}
	if strings.Contains(helpText, "Other:") {
		t.Fatalf("test-bridge help = %q, want no Other group", helpText)
	}

	assertStringFlagTarget(t, commandSpecByPath(tree, "test-bridge", "discover"), "format", []string{"json"}, false)
	assertStringFlagTarget(t, commandSpecByPath(tree, "test-bridge", "desired-state"), "format", []string{"json"}, false)
	assertStringSliceFlagTarget(t, commandSpecByPath(tree, "test-bridge", "desired-state"), "id", true, false)
	assertStringSliceFlagTarget(t, commandSpecByPath(tree, "test-bridge", "run"), "id", true, true)
	assertBoolFlagTarget(t, commandSpecByPath(tree, "test-bridge", "run"), "dry-run")
}

// DHF-TEST: keel/requirement-107
func TestKeelDevMigrationRemovesHandRolledArgParsing(t *testing.T) {
	for _, fn := range []string{"handleCI", "handleRelease", "handleVerify"} {
		if callsBuiltinLenOnArgs(t, "commands.go", fn) {
			t.Fatalf("%s still performs a hand-rolled len(args) arity check", fn)
		}
	}
	for _, fn := range []string{"handleDiscover", "handleDesiredState", "handleRun"} {
		if scansFlagShapedArgs(t, "../../testbridge/testbridge.go", fn) {
			t.Fatalf("%s still scans flag-shaped args manually", fn)
		}
	}
	if comparesArgsIndexToString(t, "vsix.go", "handleVSIXGate", "ci") {
		t.Fatal("handleVSIXGate still performs handler-level vsix verb routing")
	}
	vsixCI := commandSpecByPath(commandTree(), "vsix", "ci")
	if vsixCI == nil {
		t.Fatal("missing vsix ci leaf")
	}
	want := cli.PositionalSpec{Name: "args", Min: 0, Max: 0}
	if len(vsixCI.Positionals) != 1 || vsixCI.Positionals[0] != want {
		t.Fatalf("vsix ci positionals = %+v, want %+v", vsixCI.Positionals, want)
	}
}

func assertStringFlagTarget(t *testing.T, spec *cli.CommandSpec, name string, enum []string, required bool) {
	t.Helper()
	flag, ok := flagByName(spec, name)
	if !ok {
		t.Fatalf("%s missing --%s", spec.UsageSuffix, name)
	}
	if flag.StringTarget == nil {
		t.Fatalf("%s --%s StringTarget is nil", spec.UsageSuffix, name)
	}
	if !stringSlicesEqual(flag.Enum, enum) {
		t.Fatalf("%s --%s enum = %#v, want %#v", spec.UsageSuffix, name, flag.Enum, enum)
	}
	if flag.Required != required {
		t.Fatalf("%s --%s required = %t, want %t", spec.UsageSuffix, name, flag.Required, required)
	}
}

func assertStringSliceFlagTarget(t *testing.T, spec *cli.CommandSpec, name string, repeatable, required bool) {
	t.Helper()
	flag, ok := flagByName(spec, name)
	if !ok {
		t.Fatalf("%s missing --%s", spec.UsageSuffix, name)
	}
	if flag.StringSliceTarget == nil {
		t.Fatalf("%s --%s StringSliceTarget is nil", spec.UsageSuffix, name)
	}
	if flag.Repeatable != repeatable {
		t.Fatalf("%s --%s repeatable = %t, want %t", spec.UsageSuffix, name, flag.Repeatable, repeatable)
	}
	if flag.Required != required {
		t.Fatalf("%s --%s required = %t, want %t", spec.UsageSuffix, name, flag.Required, required)
	}
}

func assertBoolFlagTarget(t *testing.T, spec *cli.CommandSpec, name string) {
	t.Helper()
	flag, ok := flagByName(spec, name)
	if !ok {
		t.Fatalf("%s missing --%s", spec.UsageSuffix, name)
	}
	if flag.BoolTarget == nil {
		t.Fatalf("%s --%s BoolTarget is nil", spec.UsageSuffix, name)
	}
}

func flagByName(spec *cli.CommandSpec, name string) (cli.FlagSpec, bool) {
	if spec == nil {
		return cli.FlagSpec{}, false
	}
	for _, flag := range spec.Flags {
		if flag.Name == name {
			return flag, true
		}
	}
	return cli.FlagSpec{}, false
}

func callsBuiltinLenOnArgs(t *testing.T, path, fnName string) bool {
	t.Helper()
	fn := parseFuncDecl(t, path, fnName)
	found := false
	ast.Inspect(fn, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		ident, ok := call.Fun.(*ast.Ident)
		if !ok || ident.Name != "len" || len(call.Args) != 1 {
			return true
		}
		arg, ok := call.Args[0].(*ast.Ident)
		if ok && arg.Name == "args" {
			found = true
			return false
		}
		return true
	})
	return found
}

func scansFlagShapedArgs(t *testing.T, path, fnName string) bool {
	t.Helper()
	fn := parseFuncDecl(t, path, fnName)
	found := false
	ast.Inspect(fn, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "HasPrefix" || len(call.Args) != 2 {
			return true
		}
		prefix, ok := call.Args[1].(*ast.BasicLit)
		if ok && prefix.Value == `"--"` {
			found = true
			return false
		}
		return true
	})
	return found
}

func comparesArgsIndexToString(t *testing.T, path, fnName, value string) bool {
	t.Helper()
	fn := parseFuncDecl(t, path, fnName)
	found := false
	ast.Inspect(fn, func(node ast.Node) bool {
		expr, ok := node.(*ast.BinaryExpr)
		if !ok {
			return true
		}
		if basicLitString(expr.X) == value && argsIndexExpr(expr.Y) {
			found = true
			return false
		}
		if basicLitString(expr.Y) == value && argsIndexExpr(expr.X) {
			found = true
			return false
		}
		return true
	})
	return found
}

func argsIndexExpr(expr ast.Expr) bool {
	index, ok := expr.(*ast.IndexExpr)
	if !ok {
		return false
	}
	ident, ok := index.X.(*ast.Ident)
	return ok && ident.Name == "args"
}

func basicLitString(expr ast.Expr) string {
	lit, ok := expr.(*ast.BasicLit)
	if !ok {
		return ""
	}
	return strings.Trim(lit.Value, `"`)
}

func parseFuncDecl(t *testing.T, path, fnName string) *ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == fnName {
			return fn
		}
	}
	t.Fatalf("missing function %s in %s", fnName, path)
	return nil
}
