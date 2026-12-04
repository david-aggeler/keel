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
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/fixture\n\ngo 1.25\n")
	writeFile(t, root, ".gitignore", "scratchpad/\n")
	writeFile(t, root, keelDevConfigFile, "gate:\n  excludes:\n    - excluded/**\n")
	for _, dir := range []string{"tracked", "excluded", "scratchpad/broken"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, root, "tracked/tracked.go", "package tracked\n")
	writeFile(t, root, "excluded/excluded.go", "package excluded\n")
	writeFile(t, root, "scratchpad/broken/broken.go", "package broken\n\nfunc Broken(\n")
	mustRun(t, root, "git", "init", "-q")
	mustRun(t, root, "git", "add", ".")

	cfg, err := loadKeelDevConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	steps := ciStepsFrom(collectGateInputs(context.Background(), logging.Discard(), root, cfg))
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
