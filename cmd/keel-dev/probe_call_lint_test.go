package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// proberFixture is a package that defines a ProbeInference method and an
// interface carrying it; the definitions alone are not a violation.
const proberFixture = `package fixture

import "context"

// Prober is the fixture interface.
type Prober interface {
	// ProbeInference is the fixture method.
	ProbeInference(ctx context.Context) (string, error)
}

// Impl implements Prober.
type Impl struct {
	// Hook is a field of func type that shares the method name.
	Hook struct{ ProbeInference func() }
}

// ProbeInference is the fixture method.
func (Impl) ProbeInference(context.Context) (string, error) { return "", nil }
`

// TestLintRejectsPlantedProbeInferenceCall: a call and a method value of
// ProbeInference in a fixture package fail the lint (positive control);
// the definitions, a same-named field, a test file and testdata/ do not.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1145)
func TestLintRejectsPlantedProbeInferenceCall(t *testing.T) {
	dir := discardFixture(t, map[string]string{
		"fixture/fixture.go": proberFixture,
		"fixture/call.go": `package fixture

import "context"

func spend(p Prober) { _, _ = p.ProbeInference(context.Background()) }

func value(i Impl) func(context.Context) (string, error) { return i.ProbeInference }

func field(i Impl) { i.Hook.ProbeInference() }
`,
		"fixture/call_test.go": `package fixture

import "context"

func testSpend(p Prober) { _, _ = p.ProbeInference(context.Background()) }
`,
		"fixture/testdata/planted/planted.go": `package planted

type p interface{ ProbeInference() }

func f(x p) { x.ProbeInference() }
`,
	})
	err := runLint(dir, lintFixtureFiles(t, dir))
	if err == nil {
		t.Fatal("a planted ProbeInference call should fail lint, got nil")
	}
	var probeLines []string
	for _, line := range strings.Split(err.Error(), "\n") {
		if strings.Contains(line, "no-probe-inference-call") {
			probeLines = append(probeLines, line)
		}
	}
	callFile := filepath.Join("fixture", "call.go")
	for _, want := range []string{callFile + ":5 uses method", callFile + ":7 uses method"} {
		found := false
		for _, l := range probeLines {
			found = found || strings.Contains(l, want)
		}
		if !found {
			t.Errorf("no violation %q in:\n%s", want, strings.Join(probeLines, "\n"))
		}
	}
	if len(probeLines) != 2 {
		t.Errorf("violations = %d, want 2 (the field, the definitions, the test file and testdata/ are not violations):\n%s", len(probeLines), strings.Join(probeLines, "\n"))
	}
}

// TestLintRejectsProbeInferenceCallInCopiedKeelFile: a temporary copy of the
// non-test files of keel/exec/agent with one added ProbeInference call is
// reported; the unmodified copy is clean.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1145)
func TestLintRejectsProbeInferenceCallInCopiedKeelFile(t *testing.T) {
	root := repoRootForTest(t)
	sources, err := filepath.Glob(filepath.Join(root, "exec", "agent", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, src := range sources {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		files["exec/agent/"+filepath.Base(src)] = string(data)
	}
	if _, ok := files["exec/agent/probe.go"]; !ok {
		t.Fatal("exec/agent/probe.go not found; the copy would prove nothing")
	}
	clean := discardFixture(t, files)
	if v, err := scanNoProbeInferenceCall(clean, lintFixtureFiles(t, clean)); err != nil || len(v) != 0 {
		t.Fatalf("unmodified copy: violations %q, err %v; want none", v, err)
	}
	files["exec/agent/probe.go"] += "\nfunc selfProbe(ctx context.Context, a *cliAgent) { _, _ = a.ProbeInference(ctx) }\n"
	planted := discardFixture(t, files)
	v, err := scanNoProbeInferenceCall(planted, lintFixtureFiles(t, planted))
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || !strings.Contains(v[0], filepath.Join("exec", "agent", "probe.go")) || !strings.Contains(v[0], "uses method") {
		t.Fatalf("violations = %q; want one call of method ProbeInference in exec/agent/probe.go", v)
	}
}

// TestLintProbeInferenceUnresolvedIsReported: a selector whose receiver
// go/types cannot resolve is reported, never dropped.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1145)
func TestLintProbeInferenceUnresolvedIsReported(t *testing.T) {
	dir := discardFixture(t, map[string]string{
		"fixture/call.go": "package fixture\n\nfunc spend() { undefinedThing.ProbeInference() }\n",
	})
	v, err := scanNoProbeInferenceCall(dir, lintFixtureFiles(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || !strings.Contains(v[0], "cannot resolve") {
		t.Fatalf("violations = %q; want one unresolved report", v)
	}
}
