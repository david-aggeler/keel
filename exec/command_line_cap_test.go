package exec_test

import (
	"bytes"
	"context"
	"fmt"
	"github.com/david-aggeler/keel/redact"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
)

func runCommandLine(t *testing.T, req procexec.Request) (map[string]any, map[string]any, procexec.Result) {
	t.Helper()
	var logBuf bytes.Buffer
	req.Logger = mustLogger(t, logging.Config{
		Service:          "command-line-cap-test",
		ConsoleVerbosity: slog.LevelDebug,
		Console:          logging.ConsoleJSON,
		Writer:           &logBuf,
	})
	proc, err := procexec.ProcessStart(context.Background(), req)
	if err != nil {
		t.Fatalf("ProcessStart: %v", err)
	}
	result, _ := proc.Wait()
	records := parseJSONLogRecords(t, logBuf.String())
	return recordsWithEvent(records, "process_start")[0], recordsWithEvent(records, "process_end")[0], result
}

// DHF-TEST: keel/requirement-191 (keel/ac-839)
func TestCommandLineCapKeepsWholeArguments(t *testing.T) {
	args := make([]string, 40)
	for i := range args {
		args[i] = strings.Repeat(fmt.Sprintf("a%02d", i), 25)
	}
	start, _, _ := runCommandLine(t, procexec.Request{Program: "true", Args: args})
	got := start["command_line"].(string)
	if len(got) > 2048 || !strings.HasSuffix(got, "...") {
		t.Fatalf("command_line length/suffix = %d/%q, want <= 2048 and ellipsis", len(got), got)
	}
	prefix := strings.TrimSuffix(got, "...")
	full := "true " + strings.Join(args, " ")
	if !strings.HasPrefix(full, prefix+" ") {
		t.Fatalf("capped command_line did not stop at an argument boundary: %q", got)
	}
}

// The redaction shortens the first rendered argument, so every later boundary
// offset shifts. Since keel/issue-314 the value stops before the closing quote
// of the rendered argument, which therefore survives.
//
// DHF-TEST: keel/requirement-191 (keel/ac-839), keel/requirement-195 (keel/ac-1069)
func TestCommandLineCapKeepsBoundariesAfterARedactedArgument(t *testing.T) {
	args := []string{"?password=secret"}
	for i := 0; i < 80; i++ {
		args = append(args, fmt.Sprintf("arg-%02d-%s", i, strings.Repeat("x", 40)))
	}

	start, _, _ := runCommandLine(t, procexec.Request{Program: "true", Args: args})
	got := start["command_line"].(string)
	want := `true "?password=***" ` + strings.Join(args[1:43], " ") + "..."
	if got != want {
		t.Fatalf("command_line = %q, want last eligible argument boundary %q", got, want)
	}
}

// DHF-TEST: keel/requirement-177, keel/requirement-191 (keel/ac-839)
func TestCommandLineCapDoesNotTreatSeparateArgumentsAsUserinfo(t *testing.T) {
	args := []string{"postgres://user:cross-argument-secret"}
	for i := 0; i < 30; i++ {
		args = append(args, fmt.Sprintf("secret-part-%02d", i))
	}
	args = append(args, "@db.example/repo")
	for i := 0; i < 80; i++ {
		args = append(args, fmt.Sprintf("visible-%02d-%s", i, strings.Repeat("x", 40)))
	}

	start, _, _ := runCommandLine(t, procexec.Request{Program: "true", Args: args})
	got := start["command_line"].(string)
	if !strings.Contains(got, "cross-argument-secret") || !strings.Contains(got, "secret-part") {
		t.Fatalf("command_line treated separate arguments as one userinfo span: %q", got)
	}
	if len(got) > 2048 || !strings.HasSuffix(got, "...") {
		t.Fatalf("command_line length/suffix = %d/%q, want <= 2048 and ellipsis", len(got), got)
	}
	prefix := strings.TrimSuffix(got, "...")
	full := "true " + strings.Join(args, " ")
	if !strings.HasPrefix(full, prefix+" ") {
		t.Fatalf("capped command_line did not stop at an argument boundary: %q", got)
	}
}

// DHF-TEST: keel/requirement-191 (keel/ac-840)
func TestCommandLineAtOrUnderLimitIsUnchanged(t *testing.T) {
	for _, size := range []int{61, 2043} {
		arg := strings.Repeat("a", size)
		want := "true " + arg
		start, _, _ := runCommandLine(t, procexec.Request{Program: "true", Args: []string{arg}})
		if got := start["command_line"]; got != want {
			t.Fatalf("%d-byte command_line = %#v, want unchanged", len(want), got)
		}
	}
}

// DHF-TEST: keel/requirement-191 (keel/ac-841)
func TestCommandLineCapFallsBackToRuneBoundary(t *testing.T) {
	program := strings.Repeat("界", 1000)
	var logBuf bytes.Buffer
	logger := mustLogger(t, logging.Config{ConsoleVerbosity: slog.LevelDebug, Console: logging.ConsoleJSON, Writer: &logBuf})
	_, _ = procexec.ProcessStart(context.Background(), procexec.Request{Logger: logger, Program: program})
	start := recordsWithEvent(parseJSONLogRecords(t, logBuf.String()), "process_start")[0]
	got := start["command_line"].(string)
	if len(got) > 2048 || !utf8.ValidString(got) || !strings.HasSuffix(got, "...") {
		t.Fatalf("command_line bytes/valid/suffix = %d/%v/%v", len(got), utf8.ValidString(got), strings.HasSuffix(got, "..."))
	}
}

// DHF-TEST: keel/requirement-191 (keel/ac-842)
func TestCappedCommandLineIsIdenticalOnStartAndEnd(t *testing.T) {
	for _, exit := range []string{"exit 0", "exit 7"} {
		t.Run(exit, func(t *testing.T) {
			start, end, _ := runCommandLine(t, procexec.Request{
				Program: "sh",
				Args:    []string{"-c", exit, strings.Repeat("a", 3000)},
			})
			if end["command_line"] != start["command_line"] {
				t.Fatalf("end command_line = %#v, want start value %#v", end["command_line"], start["command_line"])
			}
		})
	}
}

// DHF-TEST: keel/requirement-191 (keel/ac-843)
func TestCommandLineCapDoesNotChangeExecutedArgv(t *testing.T) {
	const count = 3000
	args := []string{"-c", `printf '%s\n' "$#" "${!#}"`, "stub"}
	for i := 0; i < count; i++ {
		args = append(args, fmt.Sprintf("arg-%04d", i))
	}
	var output bytes.Buffer
	_, _, _ = runCommandLine(t, procexec.Request{Program: "bash", Args: args, Stdout: &output})
	want := fmt.Sprintf("%d\narg-%04d\n", count, count-1)
	if output.String() != want {
		t.Fatalf("child stdout = %q, want complete argv report %q", output.String(), want)
	}
}

// DHF-TEST: keel/requirement-191 (keel/ac-844)
func TestCommandLineRedactionPrecedesCap(t *testing.T) {
	secret := strings.Repeat("secret-value-", 200)
	args := []string{strings.Repeat("a", 1900), secret, strings.Repeat("b", 300)}
	start, _, _ := runCommandLine(t, procexec.Request{
		Program: "true",
		Args:    args,
		Env:     procexec.NewEnv().SetSecret("MASK", redact.NewSecret(secret)),
	})
	got := start["command_line"].(string)
	for i := 0; i+4 <= len(secret); i++ {
		if strings.Contains(got, secret[i:i+4]) {
			t.Fatalf("command_line contains secret substring %q: %q", secret[i:i+4], got)
		}
	}
}
