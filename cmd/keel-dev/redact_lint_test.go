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
				writeFile(t, pkg, "bad.go", "package fixture\nfunc x() {\n"+expr+"\n}\n")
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
