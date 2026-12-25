package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// exportFixtureFile is one file of the no-unconsumed-export fixture module.
type exportFixtureFile struct{ path, body string }

// exportFixturePub is the public package of the fixture. Each declaration pins
// one counting rule of keel/ac-1106; the comment beside it states the expected
// verdict.
const exportFixturePub = `package pub

import "io"

// Used has a non-test caller in another package: passes.
func Used() {}

// Unused has no caller and no anchor: a finding.
func Unused() {}

// TestOnly is called only from a _test.go file: a finding.
func TestOnly() {}

// Anchored has no caller but names a keel requirement: passes.
// DHF-REQ: keel/requirement-1
func Anchored() {}

// AcOnly names only an ac, which is not a requirement anchor: a finding.
// DHF-REQ: keel/ac-1
func AcOnly() {}

// Limit is an unused constant: a finding.
const Limit = 3

// Group constants take the group anchor: both pass.
// DHF-REQ: keel/requirement-2
const (
	// First is anchored by its group.
	First = 1
	// Second is anchored by its group.
	Second = 2
)

// Wire is used by the binary.
type Wire struct {
	// Name is read by encoding/json through its tag: passes.
	Name string ` + "`json:\"name\"`" + `
	// Plain has no tag and no reader: a finding.
	Plain string
	// Hidden opts out of encoding and has no reader: a finding.
	Hidden string ` + "`json:\"-\"`" + `
	// Inner is embedded: not checked.
	Inner
}

// Inner is used by the binary.
type Inner struct{}

// Shape is an anchored type; its fields and methods take its anchor: passes.
// DHF-REQ: keel/requirement-3
type Shape struct {
	// Width is never read.
	Width int
}

// Area is never called.
func (Shape) Area() int { return 0 }

// Sink is used by the binary through io.Writer only.
type Sink struct{}

// Write implements io.Writer, so it is reached through that interface: passes.
func (Sink) Write(p []byte) (int, error) { return len(p), nil }

// Extra is a method no interface declares and no caller uses: a finding.
func (Sink) Extra() {}

// Failure is an error type the binary names.
type Failure struct{ cause error }

// Error implements error: passes.
func (f *Failure) Error() string { return "failure" }

// Unwrap is reached by errors.Is and errors.As: passes.
func (f *Failure) Unwrap() error { return f.cause }

// Plugin is an interface the binary implements: the type and its method pass.
type Plugin interface {
	// Run is called by the package and implemented outside it.
	Run() error
}

// Drive calls a plugin; the binary calls Drive.
func Drive(p Plugin) error { return p.Run() }

var _ io.Writer = Sink{}
`

func exportFixture(pub string) []exportFixtureFile {
	return []exportFixtureFile{
		{"go.mod", "module " + modulePath + "\n\ngo 1.25\n"},
		{"pub/pub.go", pub},
		{"internal/hidden/hidden.go", "package hidden\n\n// Unexamined is in an internal package: not checked.\nfunc Unexamined() {}\n"},
		{"cmd/app/main.go", `package main

import (
	"errors"
	"io"

	"` + modulePath + `/pub"
)

type plugin struct{}

func (plugin) Run() error { return nil }

func main() {
	pub.Used()
	_ = pub.Wire{}
	_ = pub.Inner{}
	var w io.Writer = pub.Sink{}
	_, _ = w.Write(nil)
	var target *pub.Failure
	_ = errors.As(errors.New("x"), &target)
	_ = pub.Drive(plugin{})
}
`},
		{"user/user.go", "package user\n"},
		{"user/user_test.go", "package user\n\nimport (\n\t\"testing\"\n\n\t\"" + modulePath + "/pub\"\n)\n\nfunc TestCall(t *testing.T) { pub.TestOnly() }\n"},
		{"pub/testdata/fixture.go", "package fixture\n\n// Ignored lives under testdata: not loaded.\nfunc Ignored() {}\n"},
	}
}

func writeExportFixture(t *testing.T, files []exportFixtureFile) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		path := filepath.Join(dir, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Dir(path), filepath.Base(path), f.body)
	}
	return dir
}

// TestNoUnconsumedExportsNamesEachUnconsumedSymbol pins the positive case of
// keel/ac-1106: every exported symbol of a public package with neither an
// outside non-test caller nor a keel requirement anchor is named, all in one
// report, and nothing else is.
//
// DHF-TEST: keel/requirement-33
// DHF-TEST: keel/ac-1106
func TestNoUnconsumedExportsNamesEachUnconsumedSymbol(t *testing.T) {
	dir := writeExportFixture(t, exportFixture(exportFixturePub))
	violations, err := scanNoUnconsumedExports(discardLogger(), dir, lintFixtureFiles(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range violations {
		if !strings.Contains(v, exportConsumerPolicy+": ") || !strings.Contains(v, "keel/ac-1106") {
			t.Fatalf("finding lacks policy name or criterion: %q", v)
		}
		fields := strings.Fields(v)
		got = append(got, fields[2]+" "+strings.TrimPrefix(fields[3], modulePath+"/"))
	}
	sort.Strings(got)
	want := []string{
		"const pub.Limit",
		"field pub.Wire.Hidden",
		"field pub.Wire.Plain",
		"func pub.AcOnly",
		"func pub.TestOnly",
		"func pub.Unused",
		"method pub.Sink.Extra",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(violations[0], filepath.FromSlash("pub/pub.go")+":") {
		t.Fatalf("finding does not name the declaring file: %q", violations[0])
	}

	err = runLintStage(discardLogger(), dir, lintFixtureFiles(t, dir))
	if err == nil || !strings.Contains(err.Error(), "7 "+exportConsumerPolicy+" violation(s)") {
		t.Fatalf("lint stage must fail with every finding in one report, got %v", err)
	}
}

// TestNoUnconsumedExportsPassesWhenEverySymbolIsConsumedOrAnchored pins the
// negative case of keel/ac-1106: once each finding is anchored, unexported or
// removed, the lint stage passes.
//
// DHF-TEST: keel/requirement-33
// DHF-TEST: keel/ac-1106
func TestNoUnconsumedExportsPassesWhenEverySymbolIsConsumedOrAnchored(t *testing.T) {
	pub := exportFixturePub
	for _, fix := range []struct{ old, new string }{
		{"func Unused() {}", "func unused() {}\n\nvar _ = unused"},
		{"// TestOnly is called only from a _test.go file: a finding.\n", "// TestOnly is called only from a _test.go file.\n// DHF-REQ: keel/requirement-4\n"},
		{"// DHF-REQ: keel/ac-1\n", "// DHF-REQ: keel/requirement-5 (keel/ac-1)\n"},
		{"const Limit = 3", "const Limit = 3 // DHF-REQ: keel/requirement-6"},
		{"\tPlain string\n", "\tPlain string // DHF-REQ: keel/requirement-7\n"},
		{"\tHidden string `json:\"-\"`\n", ""},
		{"func (Sink) Extra() {}", "func (Sink) extra() {}\n\nvar _ = Sink.extra"},
	} {
		if !strings.Contains(pub, fix.old) {
			t.Fatalf("fixture lost %q", fix.old)
		}
		pub = strings.Replace(pub, fix.old, fix.new, 1)
	}
	dir := writeExportFixture(t, exportFixture(pub))
	if err := runLintStage(discardLogger(), dir, lintFixtureFiles(t, dir)); err != nil {
		t.Fatalf("every symbol consumed or anchored must pass the lint stage, got %v", err)
	}
}

// TestNoUnconsumedExportsSkipsAForeignModuleWithALog pins the scope of
// keel/ac-1106: the criterion measures the keel module, so a module with
// another path yields no finding, and the skip is logged rather than silent.
//
// DHF-TEST: keel/requirement-33
// DHF-TEST: keel/ac-1106
func TestNoUnconsumedExportsSkipsAForeignModuleWithALog(t *testing.T) {
	files := exportFixture(exportFixturePub)
	files[0].body = "module example.com/foreign\n\ngo 1.25\n"
	dir := writeExportFixture(t, files)
	logger, capture := testLogger("keel-dev")
	violations, err := scanNoUnconsumedExports(logger, dir, lintFixtureFiles(t, dir))
	if err != nil || len(violations) != 0 {
		t.Fatalf("foreign module must yield no findings, got %v, %v", violations, err)
	}
	record := capture.LastRecord()
	if record["msg"] != "lint policy skipped" || record["go_module"] != "example.com/foreign" || record["policy"] != exportConsumerPolicy {
		t.Fatalf("skip must be logged naming the policy and the module, got %v", record)
	}
}

// TestNoUnconsumedExportsHelpStatesTheSymbolDefinition pins that the lint
// stage's help carries the definition the policy implements.
//
// DHF-TEST: keel/requirement-33
// DHF-TEST: keel/ac-1106
func TestNoUnconsumedExportsHelpStatesTheSymbolDefinition(t *testing.T) {
	for _, phrase := range []string{
		"no-unconsumed-export", "keel/ac-1106", "Scope: the keel module only", "Public package:", "Exported symbol:",
		"Embedded fields are not checked", "Counted as used:", "json or yaml tag",
		"Anchored:", "DHF-REQ: keel/requirement-N",
	} {
		if !strings.Contains(gateStageLong["lint"], phrase) {
			t.Fatalf("lint stage help lacks %q", phrase)
		}
	}
}
