package main

import (
	"encoding/json"
	"errors"
	logging "github.com/david-aggeler/keel/log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1014
func TestFailureBoundaryHostFiles(t *testing.T) {
	dir := t.TempDir()
	l, err := logging.New(logging.Config{Console: logging.ConsoleNone, TextDir: dir, JSONLDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	e := logging.NewOperationalError("tool.failed", errors.New("cause-4711"))
	e.CorrelationID = "req-1"
	e.ExitStatus = 7
	if code := exitFor(l.Slog(), e); code != 7 {
		t.Fatalf("exit=%d", code)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatal(files)
	}
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(path, ".jsonl") {
			count := 0
			for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				var record map[string]any
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatal(err)
				}
				if record["level"] != "ERROR" {
					continue
				}
				count++
				attrs, ok := record["err"].(map[string]any)
				if !ok || attrs["correlation_id"] != "req-1" || record["root_cause"] != "cause-4711" {
					t.Fatalf("Error record: %s", line)
				}
			}
			if count != 1 {
				t.Fatalf("Error count=%d: %s", count, b)
			}
		} else {
			count := 0
			for _, line := range strings.Split(string(b), "\n") {
				if !strings.Contains(line, "\tERROR\t") {
					continue
				}
				count++
				if !strings.Contains(line, "correlation_id=req-1") || !strings.Contains(line, "root_cause=cause-4711") {
					t.Fatalf("Error record: %s", line)
				}
			}
			if count != 1 {
				t.Fatalf("Error count=%d: %s", count, b)
			}
		}
	}
}
