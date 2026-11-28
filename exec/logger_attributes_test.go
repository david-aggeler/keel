package exec_test

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
)

func loggerWithTask(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})).With("task", "t1")
}

func requireTaskOnEveryRecord(t *testing.T, records []map[string]any) {
	t.Helper()
	if len(records) == 0 {
		t.Fatal("no records emitted")
	}
	for _, record := range records {
		if got := record["task"]; got != "t1" {
			t.Errorf("%v record task = %#v, want t1: %#v", record["event_type"], got, record)
		}
	}
}

// DHF-TEST: keel/requirement-192 (keel/ac-845)
func TestRequestLoggerAttributesReachEveryChildRecord(t *testing.T) {
	var logBuf bytes.Buffer
	proc, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Logger:  loggerWithTask(&logBuf),
		Program: "sh",
		Args: []string{"-c", `
			printf 'out-1\nout-2\nout-3\n'
			printf 'err-1\nerr-2\nerr-3\n' >&2
			exit 1
		`},
	})
	if err != nil {
		t.Fatalf("ProcessStart: %v", err)
	}
	_, _ = proc.Wait()
	records := parseJSONLogRecords(t, logBuf.String())
	for _, event := range []string{"process_start", "process_output", "process_output_tail", "process_end"} {
		if got := recordsWithEvent(records, event); len(got) == 0 {
			t.Errorf("no %s records in %#v", event, records)
		}
	}
	requireTaskOnEveryRecord(t, records)
}

// DHF-TEST: keel/requirement-192 (keel/ac-846)
func TestRequestLoggerAttributesReachLaunchFailureRecords(t *testing.T) {
	var logBuf bytes.Buffer
	_, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Logger:  loggerWithTask(&logBuf),
		Program: filepath.Join(t.TempDir(), "missing-program"),
	})
	if err == nil {
		t.Fatal("ProcessStart returned nil error for missing program")
	}
	records := parseJSONLogRecords(t, logBuf.String())
	if starts, ends := recordsWithEvent(records, "process_start"), recordsWithEvent(records, "process_end"); len(starts) != 1 || len(ends) != 1 {
		t.Fatalf("start/end records = %d/%d, want 1/1: %#v", len(starts), len(ends), records)
	}
	requireTaskOnEveryRecord(t, records)
}
