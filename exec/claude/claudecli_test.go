package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/codex"
	logging "github.com/david-aggeler/keel/log"
)

// writeStub writes an executable stub that emits the given stdout and exits
// with the given code. Used in place of the real claude binary.
func writeStub(t *testing.T, stdout string, exitCode int) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "claude-stub")
	script := preflightstub.ClaudePrelude()
	if stdout != "" {
		script += "cat <<'STUBEOF'\n" + stdout + "\nSTUBEOF\n"
	}
	script += "exit " + itoa(exitCode) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeArgvStub(t *testing.T, stdout string, exitCode int, argvFile string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "claude-stub")
	script := preflightstub.ClaudePrelude()
	script += "printf '%s\\n' \"$@\" > " + shellQuote(argvFile) + "\n"
	if stdout != "" {
		script += "cat <<'STUBEOF'\n" + stdout + "\nSTUBEOF\n"
	}
	script += "exit " + itoa(exitCode) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeEnvStub(t *testing.T, stdout string, exitCode int, envFile string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "claude-stub")
	script := preflightstub.ClaudePrelude()
	script += "printf '%s\\n' \"$KEEL_CLAUDE_TEST_OVERRIDE\" \"$KEEL_CLAUDE_TEST_FRESH\" > " + shellQuote(envFile) + "\n"
	if stdout != "" {
		script += "cat <<'STUBEOF'\n" + stdout + "\nSTUBEOF\n"
	}
	script += "exit " + itoa(exitCode) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

const fixtureResult = `{"type":"result","is_error":false,"result":"HELLO-WORLD-SKILL-ACTIVATED v2","num_turns":4,"duration_ms":12345,"total_cost_usd":0.0123,"usage":{"input_tokens":42,"output_tokens":17,"cache_creation_input_tokens":1000,"cache_read_input_tokens":9000}}`

// TestRun_EnvExportsAssignmentsToChild proves Request.Env assignments reach
// the claude child's environment and override inherited values.
//
// DHF-TEST: keel/requirement-156
func TestRun_EnvExportsAssignmentsToChild(t *testing.T) {
	if os.Getenv("KEEL_ENV_FIXTURE") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRun_EnvExportsAssignmentsToChild$")
		cmd.Env = append(os.Environ(), "KEEL_ENV_FIXTURE=1", "KEEL_CLAUDE_TEST_OVERRIDE=inherited")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}

	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	stub := writeEnvStub(t, fixtureResult, 0, envFile)

	_, err := Run(context.Background(), Request{
		PermissionMode: PermissionModeDontAsk,
		MaxTurns:       4,
		Timeout:        time.Minute,
		Prompt:         "x",
		Dir:            dir,
		Bin:            stub,
		Env: procexec.NewEnv().SetEntries(
			"KEEL_CLAUDE_TEST_OVERRIDE=request-before",
			"KEEL_CLAUDE_TEST_OVERRIDE=request",
			"KEEL_CLAUDE_TEST_FRESH=fresh",
		),
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	envBytes, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("read child env: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(envBytes), "\n"), "\n")
	want := []string{"request", "fresh"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("child env = %q, want %q", got, want)
	}
}

// TestRun_NilEnvLeavesParentEnvironmentIntact proves a Request with no Env
// gives the child only its adapter profile.
//
// DHF-TEST: keel/requirement-156
func TestRun_NilEnvLeavesParentEnvironmentIntact(t *testing.T) {
	if os.Getenv("KEEL_ENV_FIXTURE") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRun_NilEnvLeavesParentEnvironmentIntact$")
		cmd.Env = append(os.Environ(), "KEEL_ENV_FIXTURE=1", "KEEL_CLAUDE_TEST_OVERRIDE=inherited")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}

	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	stub := writeEnvStub(t, fixtureResult, 0, envFile)

	_, err := Run(context.Background(), Request{
		PermissionMode: PermissionModeDontAsk,
		MaxTurns:       4,
		Timeout:        time.Minute,
		Prompt:         "x",
		Dir:            dir,
		Bin:            stub,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	envBytes, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("read child env: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(envBytes), "\n"), "\n")
	want := []string{"", ""}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("child env = %q, want %q", got, want)
	}
}

// TestRun_EnvDoesNotMutateCallerEnvironment proves Env is passed only to the
// child process and does not mutate os.Environ in the caller.
//
// DHF-TEST: keel/requirement-156
func TestRun_EnvDoesNotMutateCallerEnvironment(t *testing.T) {
	if os.Getenv("KEEL_ENV_FIXTURE") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRun_EnvDoesNotMutateCallerEnvironment$")
		cmd.Env = append(os.Environ(), "KEEL_ENV_FIXTURE=1", "KEEL_CLAUDE_TEST_OVERRIDE=inherited")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}

	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	stub := writeEnvStub(t, fixtureResult, 0, envFile)

	before := os.Environ()
	if containsEnvKey(before, "KEEL_CLAUDE_TEST_FRESH") {
		t.Fatal("test precondition failed: KEEL_CLAUDE_TEST_FRESH is already set in the caller")
	}

	_, err := Run(context.Background(), Request{
		PermissionMode: PermissionModeDontAsk,
		MaxTurns:       4,
		Timeout:        time.Minute,
		Prompt:         "x",
		Dir:            dir,
		Bin:            stub,
		Env: procexec.NewEnv().SetEntries(
			"KEEL_CLAUDE_TEST_OVERRIDE=request",
			"KEEL_CLAUDE_TEST_FRESH=fresh",
		),
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	after := os.Environ()
	if strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("caller environment changed\nbefore: %q\nafter:  %q", before, after)
	}
}

// TestRequestEnvFieldShapeMatchesCodex proves both CLI adapters expose the
// same per-run environment field shape.
//
// DHF-TEST: keel/requirement-156
func TestRequestEnvFieldShapeMatchesCodex(t *testing.T) {
	envType := reflect.TypeOf((*procexec.Env)(nil))
	for name, typ := range map[string]reflect.Type{
		"claude.Request": reflect.TypeOf(Request{}),
		"codex.Request":  reflect.TypeOf(codex.Request{}),
	} {
		field, ok := typ.FieldByName("Env")
		if !ok {
			t.Fatalf("%s has no Env field", name)
		}
		if field.Type != envType {
			t.Fatalf("%s.Env type = %s, want %s", name, field.Type, envType)
		}
	}
}

func containsEnvKey(env []string, key string) bool {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}
	return false
}

// TestRun_ParsesResultEvent proves the wrapper parses the result event into
// typed fields: text, turns, duration, cost, and all four usage counters.
func TestRun_ParsesResultEvent(t *testing.T) {
	stub := writeStub(t, fixtureResult, 0)

	res, err := Run(context.Background(), Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Prompt: "greet me", Bin: stub})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "HELLO-WORLD-SKILL-ACTIVATED v2" {
		t.Errorf("Text = %q", res.Text)
	}
	if res.Turns != 4 || res.ReportedDuration != 12345*time.Millisecond || res.CostUSD != 0.0123 {
		t.Errorf("metrics = turns=%d dur=%d cost=%f", res.Turns, res.ReportedDuration, res.CostUSD)
	}
	if res.Usage.InputTokens != 42 || res.Usage.OutputTokens != 17 ||
		res.Usage.CacheCreationInputTokens != 1000 || res.Usage.CacheReadInputTokens != 9000 {
		t.Errorf("usage = %+v", res.Usage)
	}
	if got := res.Usage.TotalInput(); got != 42+1000+9000 {
		t.Errorf("TotalInput = %d", got)
	}
	if res.IsError {
		t.Error("IsError must be false")
	}
}

// TestRun_EmptyPrompt proves the wrapper rejects an empty prompt before
// spawning anything.
func TestRun_EmptyPrompt(t *testing.T) {
	if _, err := Run(context.Background(), Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute}); err == nil {
		t.Fatal("expected error for empty prompt")
	}
}

// TestRun_NonZeroExitEmptyStdout proves a failed spawn with no JSON output
// returns an error carrying stderr context, not a nil-deref or empty Result.
func TestRun_NonZeroExitEmptyStdout(t *testing.T) {
	stub := writeStub(t, "", 3)

	res, err := Run(context.Background(), Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Prompt: "x", Bin: stub})
	if err == nil {
		t.Fatal("expected error for non-zero exit with empty stdout")
	}
	if res != nil {
		t.Errorf("expected nil result, got %+v", res)
	}
}

// TestRun_ErrorResultParses proves an is_error result event still parses into
// a Result the caller can read — now returned alongside the error the shared
// outcome contract requires for a structured CLI failure (keel/ac-534). Before
// the ruling on keel/issue-162 this run reported no error at all.
//
// DHF-TEST: keel/requirement-134
func TestRun_ErrorResultParses(t *testing.T) {
	stub := writeStub(t, `{"type":"result","is_error":true,"result":"Error: Reached max turns (3)","num_turns":3,"usage":{}}`, 1)

	res, err := Run(context.Background(), Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Prompt: "x", Bin: stub})
	if err == nil {
		t.Fatal("Run returned nil err; a failing terminal event fails the run")
	}
	if res == nil {
		t.Fatal("Run returned nil Result; want the decoded Result alongside the error")
	}
	if !res.IsError {
		t.Error("IsError must be true")
	}
	if res.Text == "" {
		t.Error("Text must carry the error message")
	}
}

// TestRun_AllowedToolsPassedInOrder proves each AllowedTools entry reaches
// argv as its own --allowedTools flag, in order, and that no permission-skip
// flag is ever passed.
//
// DHF-TEST: openbrain/requirement-615
func TestRun_AllowedToolsPassedInOrder(t *testing.T) {
	dir := t.TempDir()
	argvFile := filepath.Join(dir, "argv.txt")
	stub := writeArgvStub(t, fixtureResult, 0, argvFile)

	_, err := Run(context.Background(), Request{
		PermissionMode: PermissionModeDontAsk,
		MaxTurns:       4,
		Timeout:        time.Minute,
		Prompt:         "x",
		Bin:            stub,
		AllowedTools:   []string{"Bash", "mcp__gold__get_change_request"},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	argvBytes, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatalf("read argv: %v", err)
	}
	argv := strings.Split(strings.TrimSpace(string(argvBytes)), "\n")
	var allowedFlags []string
	for i, arg := range argv {
		if arg == "--dangerously-skip-permissions" {
			t.Fatalf("argv contains --dangerously-skip-permissions: %v", argv)
		}
		if arg == "--allowedTools" {
			if i+1 >= len(argv) {
				t.Fatalf("--allowedTools at end of argv: %v", argv)
			}
			allowedFlags = append(allowedFlags, argv[i+1])
		}
	}
	want := []string{"Bash", "mcp__gold__get_change_request"}
	if strings.Join(allowedFlags, "\n") != strings.Join(want, "\n") {
		t.Fatalf("allowed tools = %v, want %v; argv=%v", allowedFlags, want, argv)
	}
}

// TestVersion_RunsBinVersionAndTrims proves Version shells out to `<bin>
// --version` and returns the trimmed output.
//
// DHF-TEST: keel/requirement-56
func TestVersion_RunsBinVersionAndTrims(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "claude-ver")
	script := "#!/bin/sh\n[ \"$1\" = \"--version\" ] && printf 'claude-cli 1.2.3  \\n' || exit 2\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := Version(context.Background(), stub)
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if got != "claude-cli 1.2.3" {
		t.Errorf("Version = %q, want %q (trimmed)", got, "claude-cli 1.2.3")
	}
}

// DHF-TEST: keel/requirement-56
func TestVersion_ReturnsErrorOnNonZeroExit(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "claude-ver")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 7\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := Version(context.Background(), stub)
	if err == nil {
		t.Fatal("expected error for non-zero version probe")
	}
	if got != "" {
		t.Fatalf("Version output = %q, want empty string on error", got)
	}
	if !strings.Contains(err.Error(), "keel/exec/claude:") {
		t.Fatalf("error = %q, want keel/exec/claude prefix", err)
	}
}

// DHF-TEST: keel/requirement-56
func TestVersion_ReturnsErrorOnUnresolvableBinary(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-claude")

	got, err := Version(context.Background(), missing)
	if err == nil {
		t.Fatal("expected error for missing binary")
	}
	if got != "" {
		t.Fatalf("Version output = %q, want empty string on error", got)
	}
	if !strings.Contains(err.Error(), "keel/exec/claude:") {
		t.Fatalf("error = %q, want keel/exec/claude prefix", err)
	}
}

// DHF-TEST: keel/requirement-2
func TestRun_UsesStartWithClaudeStreamAdapterAndPreservesResult(t *testing.T) {
	dir := t.TempDir()
	argvFile := filepath.Join(dir, "argv.txt")
	stream := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Inspecting repository status."}]}}`,
		`{"type":"result","is_error":false,"result":"done","num_turns":2,"duration_ms":3456,"total_cost_usd":0.0042,"usage":{"input_tokens":5,"output_tokens":7,"cache_creation_input_tokens":11,"cache_read_input_tokens":13}}`,
	}, "\n")
	stub := writeArgvStub(t, stream, 0, argvFile)

	var logBuf bytes.Buffer
	logger, err := logging.New(logging.Config{
		Service:       "claudecli-test",
		ConsoleLevel:  slog.LevelDebug,
		Console:       logging.ConsoleJSON,
		ConsoleWriter: &logBuf,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	res, err := Run(context.Background(), Request{
		PermissionMode: PermissionModeDontAsk,
		MaxTurns:       4,
		Timeout:        time.Minute,
		Prompt:         "summarize the branch",
		Dir:            dir,
		Bin:            stub,
		Logger:         logger,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "done" || res.Turns != 2 || res.ReportedDuration != 3456*time.Millisecond || res.CostUSD != 0.0042 {
		t.Fatalf("Result = %+v, want parsed final result event", res)
	}
	if res.Usage.TotalInput() != 5+11+13 {
		t.Fatalf("Usage.TotalInput = %d, want all input token classes", res.Usage.TotalInput())
	}

	argvBytes, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatalf("read argv: %v", err)
	}
	argv := strings.Split(strings.TrimSpace(string(argvBytes)), "\n")
	if got := strings.Join(argv, " "); !strings.Contains(got, "--output-format stream-json") || !strings.Contains(got, "--verbose") {
		t.Fatalf("argv = %q, want claude stream-json verbose mode", got)
	}

	records := parseJSONLogRecords(t, logBuf.String())
	run := runRecords(t, records)
	start := findLogRecord(t, run, "event_type", "process_start")
	end := findLogRecord(t, run, "event_type", "process_end")
	progress := findLogRecord(t, records, "msg", "claude progress")

	commandLine, ok := start["command_line"].(string)
	if !ok {
		t.Fatalf("process_start command_line = %#v, want string", start["command_line"])
	}
	if !strings.Contains(commandLine, "--output-format stream-json") || !strings.Contains(commandLine, "summarize the branch") {
		t.Fatalf("process_start command_line = %q, want full claude stream command", commandLine)
	}
	if got, ok := start["working_dir"].(string); !ok || got != dir {
		t.Fatalf("process_start working_dir = %#v, want %q", start["working_dir"], dir)
	}
	if got, ok := end["exit_code"].(float64); !ok || got != 0 {
		t.Fatalf("process_end exit_code = %#v, want 0", end["exit_code"])
	}
	if got, ok := progress["detail"].(string); !ok || !strings.Contains(got, "Inspecting repository status.") {
		t.Fatalf("claude progress detail = %#v, want curated assistant text", progress["detail"])
	}
}

// TestRun_OutputCapExceededAfterResultEventFailsTheRun proves the output
// ceiling outranks the adapter's own outcome policy: a stub that emits a
// well-formed result event and only then writes past the configured ceiling
// must still fail the run with the cap sentinel, even though the terminal
// event's is_error flag would otherwise absorb the wait error
// (keel/issue-160).
//
// DHF-TEST: keel/requirement-81
func TestRun_OutputCapExceededAfterResultEventFailsTheRun(t *testing.T) {
	// A complete result event first, then 16 KiB of trailing output — well past
	// the 4 KiB ceiling below, and far short of the 64 MiB default the test must
	// never have to write.
	var stdout strings.Builder
	stdout.WriteString(`{"type":"result","is_error":true,"result":"boom","num_turns":1,"usage":{}}`)
	for i := 0; i < 16; i++ {
		stdout.WriteString("\n" + strings.Repeat("x", 1024))
	}
	stub := writeStub(t, stdout.String(), 1)

	_, err := Run(context.Background(), Request{
		PermissionMode:    PermissionModeDontAsk,
		MaxTurns:          4,
		Timeout:           time.Minute,
		Prompt:            "x",
		Bin:               stub,
		OutputBudgetBytes: 4096,
	})
	if !errors.Is(err, procexec.ErrOutputLimitExceeded) {
		t.Fatalf("Run err = %v, want one satisfying errors.Is(err, procexec.ErrOutputLimitExceeded)", err)
	}
}

func parseJSONLogRecords(t *testing.T, logs string) []map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(logs), "\n")
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// runRecords returns the records of the run process only: the process_id of
// the START record that carries the Preflight snapshot (catalog_size), so
// the Preflight processes that start before it are left out.
func runRecords(t *testing.T, records []map[string]any) []map[string]any {
	t.Helper()
	var id any
	for _, record := range records {
		if _, ok := record["catalog_size"]; ok && record["event_type"] == "process_start" {
			id = record["process_id"]
			break
		}
	}
	if id == nil {
		t.Fatalf("no run process_start with catalog_size in %#v", records)
	}
	var out []map[string]any
	for _, record := range records {
		if record["process_id"] == id {
			out = append(out, record)
		}
	}
	return out
}

func findLogRecord(t *testing.T, records []map[string]any, key string, value string) map[string]any {
	t.Helper()
	for _, record := range records {
		if got, ok := record[key].(string); ok && got == value {
			return record
		}
	}
	t.Fatalf("missing log record with %s=%q in %#v", key, value, records)
	return nil
}
