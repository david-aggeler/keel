package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	logging "github.com/david-aggeler/keel/log"
)

// raceFixtureTest is the only test of the hermetic race fixture module. Two
// goroutines each write one shared variable and the test waits for both. With
// guarded set, a mutex serializes the writes; without it the writes race.
func raceFixtureTest(guarded bool) string {
	lock, unlock := "", ""
	if guarded {
		lock, unlock = "mu.Lock()\n\t\t\t", "\n\t\t\tmu.Unlock()"
	}
	return `package fixture

import (
	"sync"
	"testing"
)

func TestSharedWrite(t *testing.T) {
	var (
		mu     sync.Mutex
		shared int
		wg     sync.WaitGroup
	)
	_ = &mu
	wg.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer wg.Done()
			` + lock + `shared++` + unlock + `
		}()
	}
	wg.Wait()
	if shared == 0 {
		t.Fatal("no write landed")
	}
}
`
}

// writeRaceFixture writes a one-package module to a temp dir and returns it.
// The child go process inherits this test's environment; cgo is forced on so
// the fixture never depends on the caller's CGO_ENABLED, GOWORK is off so
// no enclosing workspace file can claim the temp module, and GOFLAGS and
// GOTOOLCHAIN are pinned so a developer setting cannot change the outcome.
func writeRaceFixture(t *testing.T, guarded bool) string {
	t.Helper()
	requireTool(t, "go")
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOTOOLCHAIN", "local")
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/fixture\n\ngo 1.25\n")
	writeFile(t, dir, "fixture_test.go", raceFixtureTest(guarded))
	return dir
}

// raceStageFor returns the race stage of the battery built over packages.
func raceStageFor(t *testing.T, in gateInputs) step {
	t.Helper()
	stage, ok := selectGateStage(ciStepsFrom(in), "race")
	if !ok {
		t.Fatal("gate battery has no race stage")
	}
	return stage
}

// recordsText renders every captured record as one JSON line each, so a test
// can search child output wherever keel/exec placed it.
func recordsText(records []map[string]any) string {
	var b strings.Builder
	for _, rec := range records {
		line, _ := json.Marshal(rec)
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func countRecords(records []map[string]any, msg, key, value string) int {
	n := 0
	for _, rec := range records {
		if rec["msg"] != msg {
			continue
		}
		if key != "" && rec[key] != value {
			continue
		}
		n++
	}
	return n
}

// DHF-TEST: keel/requirement-223 (keel/ac-1056)
func TestGateBatteryDeclaresRaceStageDirectlyAfterTest(t *testing.T) {
	names := gateStageNames()
	testAt, raceAt, races := -1, -1, 0
	for i, name := range names {
		switch name {
		case "test":
			testAt = i
		case "race":
			raceAt = i
			races++
		}
	}
	if races != 1 {
		t.Fatalf("stage inventory %v holds race %d times, want exactly once", names, races)
	}
	if testAt < 0 || raceAt != testAt+1 {
		t.Fatalf("stage inventory %v: race at %d, test at %d; want race immediately after test", names, raceAt, testAt)
	}

	gate := commandSpecByPath(commandTree(), "gate")
	if gate == nil {
		t.Fatal("keel-dev declares no gate namespace")
	}
	invocable := false
	for _, sub := range gate.Subcommands {
		if sub.Name == "race" && sub.Handler != nil {
			invocable = true
		}
	}
	if !invocable {
		t.Fatal("gate race is not an invocable stage command")
	}

	helpJSON, _ := captureProcessStreams(t, func() {
		if code := run([]string{"--help-json"}); code != 0 {
			t.Fatalf("keel-dev --help-json exit = %d, want 0", code)
		}
	})
	var inventory []struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(helpJSON), &inventory); err != nil {
		t.Fatalf("parse command inventory: %v", err)
	}
	listed := false
	for _, cmd := range inventory {
		if cmd.Path == "gate race" {
			listed = true
		}
	}
	if !listed {
		t.Fatal("command inventory does not list gate race")
	}
}

// DHF-TEST: keel/requirement-223 (keel/ac-1057)
func TestRaceStageArgvIsRaceOverExactlyTheTrackedPackages(t *testing.T) {
	packages := []string{".", "./cmd/keel-dev", "./log"}
	stage := raceStageFor(t, gateInputs{goPackages: packages})
	if stage.program != "go" || stage.fn != nil || stage.tool != "" {
		t.Fatalf("race stage = program %q fn-set %v tool %q, want one go subprocess", stage.program, stage.fn != nil, stage.tool)
	}
	want := []string{"test", "-race", ".", "./cmd/keel-dev", "./log"}
	if !reflect.DeepEqual(stage.args, want) {
		t.Fatalf("race argv = %v, want %v", stage.args, want)
	}
	for _, arg := range stage.args {
		if arg == "..." || strings.HasSuffix(arg, "/...") || strings.HasPrefix(arg, "-cover") {
			t.Fatalf("race argv %v carries %q; no recursive pattern and no -cover flag allowed", stage.args, arg)
		}
	}
	if stage.advisory {
		t.Fatal("race stage is advisory; a race must fail the gate")
	}
}

// DHF-TEST: keel/requirement-223 (keel/ac-1057)
func TestRaceStageArgvOmitsIgnoredPackages(t *testing.T) {
	requireTool(t, "git")
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/fixture\n\ngo 1.25\n")
	writeFile(t, root, ".gitignore", "scratchpad/\n")
	for _, dir := range []string{"tracked", filepath.Join("scratchpad", "ignored")} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, root, "tracked/tracked.go", "package tracked\n")
	writeFile(t, root, "scratchpad/ignored/ignored.go", "package ignored\n")
	mustRun(t, root, "git", "init", "-q")
	mustRun(t, root, "git", "add", ".")

	cfg, err := loadKeelDevConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	in := collectGateInputs(context.Background(), logging.Discard(), root, cfg)
	tracked, err := trackedGoPackages(context.Background(), logging.Discard(), root)
	if err != nil {
		t.Fatal(err)
	}
	stage := raceStageFor(t, in)
	want := append([]string{"test", "-race"}, tracked...)
	if !reflect.DeepEqual(stage.args, want) || !reflect.DeepEqual(tracked, []string{"./tracked"}) {
		t.Fatalf("race argv = %v (tracked %v), want test -race ./tracked only", stage.args, tracked)
	}
}

// DHF-TEST: keel/requirement-223 (keel/ac-1059)
func TestRaceStageFailsTheGateOnADataRace(t *testing.T) {
	dir := writeRaceFixture(t, false)
	stage := raceStageFor(t, gateInputs{goPackages: []string{"."}})
	logger, cap := testLogger("keel-dev")

	err := runGateSteps(context.Background(), logger, nil, dir, []step{stage})
	if err == nil {
		t.Fatal("race stage returned nil over a fixture with an unsynchronized concurrent write")
	}
	var opErr *logging.OperationalError
	if !errors.As(err, &opErr) {
		t.Fatalf("race stage error = %T %v, want the gate's OperationalError", err, err)
	}
	if opErr.Task != "ci:race" || !strings.Contains(opErr.Message, `"race"`) {
		t.Fatalf("gate error task %q message %q, want it to name stage race", opErr.Task, opErr.Message)
	}
	if opErr.ExitCode == 0 {
		t.Fatal("gate error carries exit code 0; keel-dev ci must exit non-zero")
	}
	records := cap.AllJSON()
	if !strings.Contains(recordsText(records), "WARNING: DATA RACE") {
		t.Fatalf("logged child output lacks the race detector marker:\n%s", recordsText(records))
	}
	if countRecords(records, "gate passed", "gate", "race") != 0 {
		t.Fatal("race stage logged gate passed over a data race")
	}
}

// DHF-TEST: keel/requirement-223 (keel/ac-1059)
func TestRaceStagePassesTheMutexGuardedTwin(t *testing.T) {
	dir := writeRaceFixture(t, true)
	stage := raceStageFor(t, gateInputs{goPackages: []string{"."}})
	logger, cap := testLogger("keel-dev")

	if err := runGateSteps(context.Background(), logger, nil, dir, []step{stage}); err != nil {
		t.Fatalf("race stage failed over the mutex-guarded fixture: %v\n%s", err, recordsText(cap.AllJSON()))
	}
}

// DHF-TEST: keel/requirement-223 (keel/ac-1060)
func TestRaceStageFailsLoudWithoutCgo(t *testing.T) {
	dir := writeRaceFixture(t, true)
	t.Setenv("CGO_ENABLED", "0")
	stage := raceStageFor(t, gateInputs{goPackages: []string{"."}})
	logger, cap := testLogger("keel-dev")

	err := runGateSteps(context.Background(), logger, nil, dir, []step{stage})
	if err == nil {
		t.Fatal("race stage returned nil with CGO_ENABLED=0")
	}
	records := cap.AllJSON()
	if !strings.Contains(err.Error(), "-race requires cgo") && !strings.Contains(recordsText(records), "-race requires cgo") {
		t.Fatalf("neither the error %q nor the logged child output carries the toolchain message:\n%s", err, recordsText(records))
	}
	if countRecords(records, "gate passed", "gate", "race") != 0 {
		t.Fatal("race stage logged gate passed without cgo")
	}
	for _, rec := range records {
		if msg, _ := rec["msg"].(string); strings.Contains(strings.ToLower(msg), "skip") && rec["step"] == nil {
			t.Fatalf("race stage reported a skip without cgo; it must fail: %v", rec)
		}
	}
}

// DHF-TEST: keel/requirement-223 (keel/ac-1060)
func TestRaceStageRefusesAnUnlistableOrEmptyPackageSet(t *testing.T) {
	listErr := errors.New("keel-dev: git ls-files failed")
	cases := []struct {
		name string
		in   gateInputs
		want string
		is   error
	}{
		{name: "listing error", in: gateInputs{goPackagesErr: listErr}, want: listErr.Error(), is: listErr},
		{name: "empty set", in: gateInputs{}, want: "no git-tracked Go package"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stage := raceStageFor(t, tc.in)
			logger, cap := testLogger("keel-dev")
			err := runGateSteps(context.Background(), logger, nil, t.TempDir(), []step{stage})
			if err == nil {
				t.Fatalf("race stage returned nil, want an error naming %q", tc.want)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("race stage error = %v, want it to wrap the listing error", err)
			}
			var opErr *logging.OperationalError
			if !errors.As(err, &opErr) {
				t.Fatalf("race stage error = %T %v, want the gate's OperationalError", err, err)
			}
			if cause := opErr.Unwrap(); cause == nil || !strings.Contains(cause.Error(), tc.want) {
				t.Fatalf("race stage error cause = %v, want it to name %q", cause, tc.want)
			}
			records := cap.AllJSON()
			if n := countRecords(records, "process start", "", ""); n != 0 {
				t.Fatalf("race stage launched %d processes; want none before a package set exists", n)
			}
			if countRecords(records, "gate passed", "gate", "race") != 0 {
				t.Fatal("race stage logged gate passed without a package set")
			}
			if countDurationRecords(records, "gate failed", "gate", "race") != 1 {
				t.Fatalf("want one gate failed record with gate=race and integer elapsed_ms:\n%s", recordsText(records))
			}
		})
	}
}

// runRaceStageToJSONL runs the race stage over the fixture in dir through the
// real run logger and returns the run's .jsonl records, flattened so the
// structured fields sit next to msg.
func runRaceStageToJSONL(t *testing.T, dir string) ([]map[string]any, error) {
	t.Helper()
	logDir := t.TempDir()
	var console strings.Builder
	logger, closeSinks, err := openRunLogger(loggerConfigTo(parseRuntime(t), &console), logDir)
	if err != nil {
		t.Fatalf("openRunLogger: %v", err)
	}
	stage := raceStageFor(t, gateInputs{goPackages: []string{"."}})
	runErr := runGateSteps(context.Background(), logger.Slog(), logger, dir, []step{stage})
	closeSinks()

	matches, err := filepath.Glob(filepath.Join(logDir, "*.jsonl"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("want one .jsonl sink in %s, got %v (err %v)", logDir, matches, err)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse .jsonl line %q: %v", line, err)
		}
		records = append(records, rec)
	}
	flat := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		merged := map[string]any{}
		for k, v := range rec {
			merged[k] = v
		}
		if fields, ok := rec["fields"].(map[string]any); ok {
			for k, v := range fields {
				merged[k] = v
			}
		}
		if msg, ok := rec["message"]; ok {
			merged["msg"] = msg
		}
		flat = append(flat, merged)
	}
	return flat, runErr
}

func isIntField(v any) bool {
	f, ok := v.(float64)
	return ok && f == float64(int64(f))
}

// countDurationRecords counts records with the given msg, key=value and an
// integer elapsed_ms.
func countDurationRecords(records []map[string]any, msg, key, value string) int {
	n := 0
	for _, rec := range records {
		if rec["msg"] == msg && rec[key] == value && isIntField(rec["elapsed_ms"]) {
			n++
		}
	}
	return n
}

// DHF-TEST: keel/requirement-223 (keel/ac-1058, keel/ac-1057)
func TestRaceStageLogsLifecycleAndDurationToTheRunJSONL(t *testing.T) {
	dir := writeRaceFixture(t, true)
	flat, runErr := runRaceStageToJSONL(t, dir)
	if runErr != nil {
		t.Fatalf("race stage failed over the mutex-guarded fixture: %v", runErr)
	}
	isInt := isIntField
	if countRecords(flat, "gate started", "gate", "race") != 1 {
		t.Errorf("want one gate started record with gate=race:\n%s", recordsText(flat))
	}
	if countRecords(flat, "gate passed", "gate", "race") != 1 {
		t.Errorf("want one gate passed record with gate=race:\n%s", recordsText(flat))
	}
	starts, ends, stepDurations := 0, 0, 0
	for _, rec := range flat {
		switch rec["msg"] {
		case "process start":
			if rec["program"] == "go" {
				starts++
			}
		case "process end":
			if rec["program"] != "go" {
				continue
			}
			ends++
			if !isInt(rec["exit_code"]) || !isInt(rec["elapsed_ms"]) {
				t.Errorf("process end lacks integer exit_code and elapsed_ms: %v", rec)
			}
		case "step complete":
			if rec["step"] == "race" && isInt(rec["elapsed_ms"]) {
				stepDurations++
			}
		}
	}
	if starts != 1 || ends != 1 {
		t.Errorf("race stage launched %d go processes (%d end records), want exactly one:\n%s", starts, ends, recordsText(flat))
	}
	if stepDurations != 1 {
		t.Errorf("want one step complete record with step=race and integer elapsed_ms:\n%s", recordsText(flat))
	}
}

// DHF-TEST: keel/requirement-223 (keel/ac-1058)
func TestRaceStageLogsDurationToTheRunJSONLWhenItFails(t *testing.T) {
	dir := writeRaceFixture(t, false)
	flat, runErr := runRaceStageToJSONL(t, dir)
	var opErr *logging.OperationalError
	if !errors.As(runErr, &opErr) || opErr.Task != "ci:race" {
		t.Fatalf("race stage error = %v, want the gate's OperationalError naming race", runErr)
	}
	if countRecords(flat, "gate started", "gate", "race") != 1 {
		t.Errorf("want one gate started record with gate=race:\n%s", recordsText(flat))
	}
	if countRecords(flat, "gate passed", "gate", "race") != 0 {
		t.Errorf("race stage logged gate passed over a data race:\n%s", recordsText(flat))
	}
	if countDurationRecords(flat, "gate failed", "gate", "race") != 1 {
		t.Errorf("want one gate failed record with gate=race and integer elapsed_ms:\n%s", recordsText(flat))
	}
}
