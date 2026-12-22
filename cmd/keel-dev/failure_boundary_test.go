package main

import (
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
	e.ExitCode = 7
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
		text := string(b)
		if strings.Count(text, "cause-4711") != 1 || !strings.Contains(text, "root_cause") || !strings.Contains(text, "req-1") {
			t.Fatal(text)
		}
	}
}
