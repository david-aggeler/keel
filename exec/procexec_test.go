package exec_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
)

func mustLogger(t *testing.T, cfg logging.Config) *logging.Logger {
	t.Helper()
	logger, err := logging.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return logger
}

// DHF-TEST: openbrain/requirement-565
func TestProcessStartPlainCommandStreamsCapturesAndReturnsExitCode(t *testing.T) {
	var streamedOut bytes.Buffer
	var streamedErr bytes.Buffer

	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program: "sh",
		Args: []string{
			"-c",
			"printf 'first stdout\n'; printf 'first stderr\n' >&2; exit 7",
		},
		// Both paths are asserted below, which is the CaptureWithTee shape.
		Stdout:         &streamedOut,
		Stderr:         &streamedErr,
		CaptureWithTee: true,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}

	result, err := proc.Wait()
	if err == nil {
		t.Fatal("Wait returned nil error for exit code 7")
	}
	if result.ExitCode != 7 {
		t.Fatalf("ExitCode = %d, want 7", result.ExitCode)
	}
	if got := result.Stdout; !strings.Contains(got, "first stdout\n") {
		t.Fatalf("captured stdout = %q, want command stdout", got)
	}
	if got := result.Stderr; !strings.Contains(got, "first stderr\n") {
		t.Fatalf("captured stderr = %q, want command stderr", got)
	}
	if got := streamedOut.String(); got != result.Stdout {
		t.Fatalf("streamed stdout = %q, captured stdout = %q", got, result.Stdout)
	}
	if got := streamedErr.String(); got != result.Stderr {
		t.Fatalf("streamed stderr = %q, captured stderr = %q", got, result.Stderr)
	}
}

// DHF-TEST: keel/requirement-81
func TestProcessStartOutputCapKillsChildAndReturnsDistinctError(t *testing.T) {
	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program:        "sh",
		Args:           []string{"-c", "printf 'abc'; printf 'def' >&2; printf 'after-cap'; sleep 5"},
		MaxOutputBytes: 5,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}

	result, err := proc.Wait()
	if !errors.Is(err, procexec.ErrOutputLimitExceeded) {
		t.Fatalf("Wait error = %v, want ErrOutputLimitExceeded", err)
	}
	if result.ExitCode == 0 {
		t.Fatalf("ExitCode = 0, want killed/non-success result: %+v", result)
	}
	if got := len(result.Stdout) + len(result.Stderr); got > 5 {
		t.Fatalf("captured bytes = %d, want at most cap 5; stdout=%q stderr=%q", got, result.Stdout, result.Stderr)
	}
}

// DHF-TEST: keel/requirement-81
func TestProcessStartOutputUnderCapCompletesNormally(t *testing.T) {
	var streamedOut bytes.Buffer
	var streamedErr bytes.Buffer

	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program:        "sh",
		Args:           []string{"-c", "printf 'abc'; printf 'de' >&2"},
		MaxOutputBytes: 6,
		Stdout:         &streamedOut,
		Stderr:         &streamedErr,
		// The cap accounting is asserted against Result, so keep both paths live.
		CaptureWithTee: true,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}

	result, err := proc.Wait()
	if err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	if errors.Is(err, procexec.ErrOutputLimitExceeded) {
		t.Fatalf("Wait returned cap error for under-cap output: %v", err)
	}
	if result.Stdout != "abc" || result.Stderr != "de" {
		t.Fatalf("captured stdout/stderr = %q/%q, want abc/de", result.Stdout, result.Stderr)
	}
	if streamedOut.String() != result.Stdout || streamedErr.String() != result.Stderr {
		t.Fatalf("streamed stdout/stderr = %q/%q, captured = %q/%q", streamedOut.String(), streamedErr.String(), result.Stdout, result.Stderr)
	}
}

// DHF-TEST: keel/requirement-81 (keel/ac-885)
func TestProcessStartUnboundedTeePassesTheOutputCeiling(t *testing.T) {
	var streamedOut bytes.Buffer
	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program:        "sh",
		Args:           []string{"-c", "printf 'abcdefgh'"},
		Stdout:         &streamedOut,
		MaxOutputBytes: 5,
		UnboundedTee:   true,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	result, err := proc.Wait()
	if err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	if result.ExitCode != 0 || streamedOut.String() != "abcdefgh" {
		t.Fatalf("ExitCode/tee = %d/%q, want 0/%q", result.ExitCode, streamedOut.String(), "abcdefgh")
	}
}

// DHF-TEST: keel/requirement-81
func TestProcessStartLogsUnboundedTeeOnStartAndEnd(t *testing.T) {
	var logBuf bytes.Buffer
	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Logger:       loggerWithTask(&logBuf),
		Program:      "sh",
		Args:         []string{"-c", "printf ok"},
		Stdout:       &bytes.Buffer{},
		UnboundedTee: true,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	if _, err := proc.Wait(); err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	for _, event := range []string{"process_start", "process_end"} {
		records := recordsWithEvent(parseJSONLogRecords(t, logBuf.String()), event)
		if len(records) != 1 || records[0]["unbounded_tee"] != true {
			t.Fatalf("%s records = %#v, want one with unbounded_tee=true", event, records)
		}
	}
}

// DHF-TEST: keel/requirement-81 (keel/ac-886)
func TestProcessStartTeeOnlyStillUsesTheOutputCeilingByDefault(t *testing.T) {
	var streamedOut bytes.Buffer
	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program:        "sh",
		Args:           []string{"-c", "printf 'abcdefgh'"},
		Stdout:         &streamedOut,
		MaxOutputBytes: 5,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	if _, err := proc.Wait(); !errors.Is(err, procexec.ErrOutputLimitExceeded) {
		t.Fatalf("Wait error = %v, want ErrOutputLimitExceeded", err)
	}
}

// DHF-TEST: keel/requirement-81 (keel/ac-887)
func TestProcessStartUnboundedTeeDoesNotExemptCapturedOutput(t *testing.T) {
	var streamedOut bytes.Buffer
	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program:        "sh",
		Args:           []string{"-c", "printf 'abcdefgh'"},
		Stdout:         &streamedOut,
		CaptureWithTee: true,
		UnboundedTee:   true,
		MaxOutputBytes: 5,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	if _, err := proc.Wait(); !errors.Is(err, procexec.ErrOutputLimitExceeded) {
		t.Fatalf("Wait error = %v, want ErrOutputLimitExceeded", err)
	}
}

// DHF-TEST: keel/requirement-1, keel/requirement-20, openbrain/requirement-602
func TestProcessStartLogsStructuredLifecycleAndRedactsSensitiveArgs(t *testing.T) {
	var logBuf bytes.Buffer
	logger := mustLogger(t, logging.Config{
		Service:          "procexec-test",
		ConsoleVerbosity: slog.LevelDebug,
		Console:          logging.ConsoleJSON,
		Writer:           &logBuf,
	})
	longArg := strings.Repeat("long-visible-argument-", 12)
	secret := "super-secret-token"

	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Logger:  logger,
		Program: "sh",
		Args: []string{
			"-c",
			"printf 'during stdout\n'; printf 'during stderr\n' >&2",
			longArg,
			secret,
		},
		SensitiveArgs: map[int]bool{3: true},
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	result, err := proc.Wait()
	if err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", result.ExitCode)
	}

	records := parseJSONLogRecords(t, logBuf.String())
	start := findLogRecord(t, records, "event_type", "process_start")
	during := findLogRecordWithFields(t, records, map[string]string{
		"event_type": "process_output",
		"stream":     "stdout",
	})
	stderr := findLogRecordWithFields(t, records, map[string]string{
		"event_type": "process_output",
		"stream":     "stderr",
	})
	end := findLogRecord(t, records, "event_type", "process_end")

	commandLine, ok := start["command_line"].(string)
	if !ok {
		t.Fatalf("process_start command_line = %#v, want string", start["command_line"])
	}
	if !strings.Contains(commandLine, "sh -c") || !strings.Contains(commandLine, longArg) {
		t.Fatalf("process_start command_line = %q, want full untruncated command", commandLine)
	}
	if strings.Contains(commandLine, "...") {
		t.Fatalf("process_start command_line = %q, must not be abbreviated", commandLine)
	}
	if strings.Contains(commandLine, secret) {
		t.Fatalf("process_start command_line leaked sensitive arg: %q", commandLine)
	}
	if got, ok := start["working_dir"].(string); !ok || got == "" {
		t.Fatalf("process_start working_dir = %#v, want non-empty cwd", start["working_dir"])
	}

	if got, ok := during["stream"].(string); !ok || got != "stdout" {
		t.Fatalf("process_output stream = %#v, want stdout", during["stream"])
	}
	if got, ok := during["data"].(string); !ok || got != "during stdout" {
		t.Fatalf("process_output data = %#v, want streamed stdout", during["data"])
	}
	if got, ok := during["level"].(string); !ok || got != "DEBUG" {
		t.Fatalf("stdout process_output level = %#v, want DEBUG", during["level"])
	}
	if got, ok := stderr["level"].(string); !ok || got != "DEBUG" {
		t.Fatalf("stderr process_output level = %#v, want DEBUG (same as stdout)", stderr["level"])
	}
	if got, ok := end["exit_code"].(float64); !ok || got != 0 {
		t.Fatalf("process_end exit_code = %#v, want 0", end["exit_code"])
	}
	if got, ok := end["elapsed_ms"].(float64); !ok || got < 0 {
		t.Fatalf("process_end elapsed_ms = %#v, want non-negative duration", end["elapsed_ms"])
	}
}

// DHF-TEST: keel/requirement-1
func TestProcessWaitIsIdempotentAndEmitsProcessEndOnce(t *testing.T) {
	var logBuf bytes.Buffer
	logger := mustLogger(t, logging.Config{
		Service:          "procexec-test",
		ConsoleVerbosity: slog.LevelDebug,
		Console:          logging.ConsoleJSON,
		Writer:           &logBuf,
	})

	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Logger:  logger,
		Program: "sh",
		Args:    []string{"-c", "printf once"},
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}

	first, err := proc.Wait()
	if err != nil {
		t.Fatalf("first Wait returned error: %v", err)
	}
	second, err := proc.Wait()
	if err != nil {
		t.Fatalf("second Wait returned error: %v", err)
	}
	if first.ExitCode != second.ExitCode || first.Stdout != second.Stdout || first.Stderr != second.Stderr || first.Duration != second.Duration {
		t.Fatalf("second Wait result = %#v, want same observable result as first %#v", second, first)
	}

	records := parseJSONLogRecords(t, logBuf.String())
	processEnds := 0
	for _, record := range records {
		if record["event_type"] == "process_end" {
			processEnds++
		}
	}
	if processEnds != 1 {
		t.Fatalf("process_end records = %d, want 1; records=%#v", processEnds, records)
	}
}

// DHF-TEST: keel/requirement-24
func TestRequestLoggerContractIncludesErrorForFailureRouting(t *testing.T) {
	loggerField, ok := reflect.TypeOf(procexec.Request{}).FieldByName("Logger")
	if !ok {
		t.Fatal("Request.Logger field missing")
	}
	errorMethod, ok := loggerField.Type.MethodByName("Error")
	if !ok {
		t.Fatal("Request.Logger contract does not require Error; a non-zero exit's END record can bypass the caller logger")
	}
	if got := errorMethod.Type.String(); got != "func(string, ...interface {})" {
		t.Fatalf("Request.Logger Error method type = %s, want func(string, ...interface {})", got)
	}
}

// DHF-TEST: keel/requirement-1
func TestProcessStartHumanLifecycleShowsFullCommandWithoutEllipsis(t *testing.T) {
	var logBuf bytes.Buffer
	logger := mustLogger(t, logging.Config{Console: logging.ConsolePlain, Service: "procexec-test", Writer: &logBuf, DisableColor: true})
	longArg := strings.Repeat("visible-human-argument-", 12)

	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Logger:  logger,
		Program: "sh",
		Args:    []string{"-c", "printf done", longArg},
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	if _, err := proc.Wait(); err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}

	logged := logBuf.String()
	if !strings.Contains(logged, longArg) {
		t.Fatalf("human lifecycle output = %q, want full long argument", logged)
	}
	if strings.Contains(logged, "...") {
		t.Fatalf("human lifecycle output = %q, must not abbreviate the command", logged)
	}
	if !strings.Contains(logged, "INFO") || !strings.Contains(logged, "process start") || !strings.Contains(logged, "process end") {
		t.Fatalf("human lifecycle output = %q, want concise severity-tagged lifecycle lines", logged)
	}
}

// DHF-TEST: keel/requirement-24
func TestProcessStartLogsChildOutputAsCleanPerLineRecords(t *testing.T) {
	var logBuf bytes.Buffer
	logger := mustLogger(t, logging.Config{
		Service:          "procexec-test",
		ConsoleVerbosity: slog.LevelDebug,
		Console:          logging.ConsoleJSON,
		Writer:           &logBuf,
	})

	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Logger:  logger,
		Program: "sh",
		Args: []string{
			"-c",
			"printf 'out one\\n\\nout two'; printf 'err one\\n\\nerr two' >&2",
		},
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	if _, err := proc.Wait(); err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}

	records := parseJSONLogRecords(t, logBuf.String())
	got := make(map[string][]string)
	for _, record := range records {
		if eventType, _ := record["event_type"].(string); eventType != "process_output" {
			continue
		}
		stream, _ := record["stream"].(string)
		data, _ := record["data"].(string)
		level, _ := record["level"].(string)
		if strings.Contains(data, "\n") {
			t.Fatalf("process_output data retained embedded newline: %#v", record)
		}
		if strings.TrimSpace(data) == "" {
			t.Fatalf("process_output logged empty/blank data: %#v", record)
		}
		if stream == "stdout" && level != "DEBUG" {
			t.Fatalf("stdout process_output level = %q, want DEBUG; record=%#v", level, record)
		}
		if stream == "stderr" && level != "DEBUG" {
			t.Fatalf("stderr process_output level = %q, want DEBUG; record=%#v", level, record)
		}
		got[stream] = append(got[stream], data)
	}
	if strings.Join(got["stdout"], "|") != "out one|out two" {
		t.Fatalf("stdout process_output records = %#v, want clean lines", got["stdout"])
	}
	if strings.Join(got["stderr"], "|") != "err one|err two" {
		t.Fatalf("stderr process_output records = %#v, want clean lines", got["stderr"])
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

func findLogRecordWithFields(t *testing.T, records []map[string]any, fields map[string]string) map[string]any {
	t.Helper()
	for _, record := range records {
		matches := true
		for key, value := range fields {
			if got, ok := record[key].(string); !ok || got != value {
				matches = false
				break
			}
		}
		if matches {
			return record
		}
	}
	t.Fatalf("missing log record with fields %#v in %#v", fields, records)
	return nil
}

// DHF-TEST: keel/requirement-150
func TestProcessWaitTeeWithoutOptInLeavesResultStdoutEmpty(t *testing.T) {
	var streamedOut bytes.Buffer

	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program: "sh",
		Args:    []string{"-c", "printf 'one-path-stdout\n'"},
		Stdout:  &streamedOut,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}

	result, err := proc.Wait()
	if err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	if result.Stdout != "" {
		t.Fatalf("Result.Stdout = %q, want empty when a tee writer is supplied without CaptureWithTee", result.Stdout)
	}
	if got := streamedOut.String(); got != "one-path-stdout\n" {
		t.Fatalf("tee stdout = %q, want the child's stdout exactly once", got)
	}
}

// DHF-TEST: keel/requirement-150
func TestProcessWaitCaptureWithTeeIsTheOnlyBothPathsShape(t *testing.T) {
	var streamedOut bytes.Buffer

	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program:        "sh",
		Args:           []string{"-c", "printf 'both-paths-stdout\n'"},
		Stdout:         &streamedOut,
		CaptureWithTee: true,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	result, err := proc.Wait()
	if err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	if result.Stdout != "both-paths-stdout\n" {
		t.Fatalf("Result.Stdout = %q, want the child's stdout with CaptureWithTee set", result.Stdout)
	}
	if got := streamedOut.String(); got != "both-paths-stdout\n" {
		t.Fatalf("tee stdout = %q, want the child's stdout", got)
	}

	// No other Request shape puts the stream on both paths at once.
	for _, tc := range []struct {
		name     string
		tee      bool
		optIn    bool
		wantBoth bool
	}{
		{name: "tee only", tee: true},
		{name: "capture only", optIn: false},
		{name: "opt-in without a tee", optIn: true},
		{name: "tee plus opt-in", tee: true, optIn: true, wantBoth: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tee bytes.Buffer
			req := procexec.Request{
				Program:        "sh",
				Args:           []string{"-c", "printf 'matrix-stdout\n'"},
				CaptureWithTee: tc.optIn,
			}
			if tc.tee {
				req.Stdout = &tee
			}
			proc, err := procexec.ProcessStart(context.Background(), req)
			if err != nil {
				t.Fatalf("ProcessStart returned error: %v", err)
			}
			result, err := proc.Wait()
			if err != nil {
				t.Fatalf("Wait returned error: %v", err)
			}
			gotBoth := result.Stdout != "" && tee.String() != ""
			if gotBoth != tc.wantBoth {
				t.Fatalf("both paths populated = %v, want %v (Result.Stdout=%q tee=%q)",
					gotBoth, tc.wantBoth, result.Stdout, tee.String())
			}
		})
	}
}

// DHF-TEST: keel/requirement-150
func TestProcessWaitWithoutTeeStillReturnsTheFullCapture(t *testing.T) {
	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program: "sh",
		Args:    []string{"-c", "printf 'capture-only-stdout\n'"},
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	result, err := proc.Wait()
	if err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	if result.Stdout != "capture-only-stdout\n" {
		t.Fatalf("Result.Stdout = %q, want the child's full stdout for a nil tee writer", result.Stdout)
	}
}

// DHF-TEST: keel/requirement-150
func TestProcessWaitStderrPairObeysTheSameOnePathRule(t *testing.T) {
	var streamedErr bytes.Buffer

	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program: "sh",
		Args:    []string{"-c", "printf 'one-path-stderr\n' >&2"},
		Stderr:  &streamedErr,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	result, err := proc.Wait()
	if err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	if result.Stderr != "" {
		t.Fatalf("Result.Stderr = %q, want empty when a tee writer is supplied without CaptureWithTee", result.Stderr)
	}
	if got := streamedErr.String(); got != "one-path-stderr\n" {
		t.Fatalf("tee stderr = %q, want the child's stderr exactly once", got)
	}

	var optedIn bytes.Buffer
	proc, err = procexec.ProcessStart(context.Background(), procexec.Request{
		Program:        "sh",
		Args:           []string{"-c", "printf 'both-paths-stderr\n' >&2"},
		Stderr:         &optedIn,
		CaptureWithTee: true,
	})
	if err != nil {
		t.Fatalf("ProcessStart returned error: %v", err)
	}
	result, err = proc.Wait()
	if err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	if result.Stderr != "both-paths-stderr\n" || optedIn.String() != "both-paths-stderr\n" {
		t.Fatalf("Result.Stderr/tee = %q/%q, want both to carry the child's stderr", result.Stderr, optedIn.String())
	}
}

// DHF-TEST: keel/requirement-150
func TestExecOutputFieldDocsNameCounterpartAndSelector(t *testing.T) {
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	fset := token.NewFileSet()
	docs := map[string]string{}
	for _, src := range sources {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, src, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("ParseFile %s: %v", src, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok || (ts.Name.Name != "Request" && ts.Name.Name != "Result") {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return true
			}
			for _, field := range st.Fields.List {
				if field.Doc == nil {
					continue
				}
				for _, name := range field.Names {
					docs[ts.Name.Name+"."+name.Name] = field.Doc.Text()
				}
			}
			return true
		})
	}

	for _, tc := range []struct{ field, counterpart string }{
		{field: "Request.Stdout", counterpart: "Result.Stdout"},
		{field: "Request.Stderr", counterpart: "Result.Stderr"},
		{field: "Result.Stdout", counterpart: "Request.Stdout"},
		{field: "Result.Stderr", counterpart: "Request.Stderr"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			comment, ok := docs[tc.field]
			if !ok || strings.TrimSpace(comment) == "" {
				t.Fatalf("%s carries no doc comment", tc.field)
			}
			if !strings.Contains(comment, tc.counterpart) {
				t.Fatalf("%s doc comment does not name its counterpart %s: %q", tc.field, tc.counterpart, comment)
			}
			if !strings.Contains(comment, "CaptureWithTee") {
				t.Fatalf("%s doc comment does not name the selecting field CaptureWithTee: %q", tc.field, comment)
			}
		})
	}
}

// DHF-TEST: keel/requirement-167
func TestProcessStartClassifiesChildOutputAtConfiguredLevel(t *testing.T) {
	// keel/ac-711: a consumer-set Config.ChildOutputLevel is the level of the
	// process_output record for a line on either child stream.
	var logBuf bytes.Buffer
	logger := mustLogger(t, logging.Config{
		Console:          logging.ConsoleJSON,
		ConsoleVerbosity: slog.LevelDebug,
		Writer:           &logBuf,
		ChildOutputLevel: slog.LevelWarn,
	})
	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Logger:  logger,
		Program: "sh",
		Args:    []string{"-c", "echo child-out; echo child-err 1>&2"},
	})
	if err != nil {
		t.Fatalf("ProcessStart: %v", err)
	}
	if _, err := proc.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	seen := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		if rec["event_type"] != "process_output" {
			continue
		}
		seen[rec["data"].(string)], _ = rec["level"].(string)
	}
	for _, data := range []string{"child-out", "child-err"} {
		if seen[data] != "WARN" {
			t.Fatalf("process_output %q level = %q, want WARN (records %v)", data, seen[data], seen)
		}
	}
}
