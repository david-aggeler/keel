package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	logging "github.com/david-aggeler/keel/log"
)

var staticPackageStepPrefixes = map[string][]string{
	"build":         {"build"},
	"vet":           {"vet"},
	"golangci-lint": {"run"},
	"govulncheck":   {},
	"deadcode":      {"-test"},
}

// DHF-TEST: keel/requirement-85 (keel/ac-871, keel/ac-873)
func TestStaticGateStepsUseOnlyTheTrackedPackageSet(t *testing.T) {
	packages := []string{".", "./cmd/keel-dev", "./log"}
	steps := ciStepsFrom(gateInputs{goPackages: packages})

	for name, prefix := range staticPackageStepPrefixes {
		stage, ok := selectGateStage(steps, name)
		if !ok {
			t.Fatalf("gate battery has no %q step", name)
		}
		want := append(append([]string(nil), prefix...), packages...)
		if !reflect.DeepEqual(stage.args, want) {
			t.Errorf("%s args = %v, want flags followed by tracked packages %v", name, stage.args, want)
		}
	}

	for _, stage := range steps {
		for _, arg := range stage.args {
			if arg == "./..." || strings.HasSuffix(arg, "/...") {
				t.Errorf("gate step %q carries recursive package pattern %q", stage.name, arg)
			}
		}
	}
}

// DHF-TEST: keel/requirement-85 (keel/ac-869, keel/ac-871, keel/ac-874)
func TestStaticGateStepsExcludeIgnoredAndConfiguredPackages(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	repoRoot, err := findModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	repoCfg, err := loadKeelDevConfig(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/fixture\n\ngo 1.25\n")
	writeFile(t, root, ".gitignore", "scratchpad/\n")
	writeFile(t, root, keelDevConfigFile, "gate:\n  excludes:\n    - excluded/**\n")
	for _, dir := range []string{"tracked", "excluded"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, root, "tracked/tracked.go", "package tracked\n")
	writeFile(t, root, "excluded/excluded.go", "package excluded\n")
	mustRun(t, root, "git", "init", "-q")
	mustRun(t, root, "git", "add", ".")
	mustRun(t, root, "git", "-c", "user.name=Keel Test", "-c", "user.email=keel-test@example.invalid", "commit", "-qm", "fixture")

	buildSteps := func() []step {
		cfg, err := loadKeelDevConfig(root)
		if err != nil {
			t.Fatal(err)
		}
		inputs := collectGateInputs(context.Background(), logging.Discard(), root, cfg)
		inputs.pins = repoCfg.toolPins()
		return ciStepsFrom(inputs)
	}
	baseline := runStaticPackageSteps(t, root, buildSteps())

	if err := os.MkdirAll(filepath.Join(root, "scratchpad", "broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "scratchpad/broken/broken.go", "package broken\n\nfunc Broken(\n")
	status := exec.Command("git", "status", "--porcelain")
	status.Dir = root
	statusOut, err := status.CombinedOutput()
	if err != nil {
		t.Fatalf("git status: %v: %s", err, statusOut)
	}
	if len(statusOut) != 0 {
		t.Fatalf("fixture tracked tree is not clean after adding ignored package: %s", statusOut)
	}

	steps := buildSteps()
	for name, prefix := range staticPackageStepPrefixes {
		stage, ok := selectGateStage(steps, name)
		if !ok {
			t.Fatalf("gate battery has no %q step", name)
		}
		want := append(append([]string(nil), prefix...), "./tracked")
		if !reflect.DeepEqual(stage.args, want) {
			t.Errorf("%s args = %v, want %v; ignored and configured-excluded packages must be absent", name, stage.args, want)
		}
	}
	withIgnoredPackage := runStaticPackageSteps(t, root, steps)
	for name, before := range baseline {
		after := withIgnoredPackage[name]
		if before.verdict != "" {
			t.Errorf("%s baseline verdict = %q, want green", name, before.verdict)
		}
		if after.verdict != before.verdict {
			t.Errorf("%s verdict with ignored package that does not compile = %q, want baseline verdict %q", name, after.verdict, before.verdict)
		}
		if strings.Contains(after.output, "scratchpad/broken") || strings.Contains(after.output, "example.com/fixture/scratchpad/broken") {
			t.Errorf("%s reported a finding or load error for the ignored package: %s", name, after.output)
		}
	}
}

type staticPackageStepObservation struct {
	verdict string
	output  string
}

func runStaticPackageSteps(t *testing.T, root string, steps []step) map[string]staticPackageStepObservation {
	t.Helper()
	observations := make(map[string]staticPackageStepObservation, len(staticPackageStepPrefixes))
	for name := range staticPackageStepPrefixes {
		stage, ok := selectGateStage(steps, name)
		if !ok {
			t.Fatalf("gate battery has no %q step", name)
		}
		logger, capture := testLogger("keel-dev")
		err := runStep(context.Background(), logger, root, stage)
		verdict := ""
		if err != nil {
			verdict = err.Error()
		}
		observations[name] = staticPackageStepObservation{
			verdict: verdict,
			output:  capture.buf.String(),
		}
	}
	return observations
}

// DHF-TEST: keel/requirement-85 (keel/ac-869, keel/ac-871)
func TestStaticGateStepsFailWhenPackageSelectionFails(t *testing.T) {
	wantErr := errors.New("tracked package selection failed")
	steps := ciStepsFrom(gateInputs{goPackagesErr: wantErr})
	for name := range staticPackageStepPrefixes {
		stage, ok := selectGateStage(steps, name)
		if !ok {
			t.Fatalf("gate battery has no %q step", name)
		}
		if stage.fn == nil {
			t.Errorf("%s has no error stage after package selection failure", name)
			continue
		}
		if err := stage.fn(context.Background(), logging.Discard(), t.TempDir()); !errors.Is(err, wantErr) {
			t.Errorf("%s error = %v, want %v", name, err, wantErr)
		}
	}
}
