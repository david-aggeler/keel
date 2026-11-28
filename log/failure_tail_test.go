package log_test

import (
	"strings"
	"testing"

	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-193 (keel/ac-849)
func TestNewValidatesFailureTailLines(t *testing.T) {
	for _, value := range []int{-1, 1001} {
		_, err := logging.New(logging.Config{FailureTailLines: value})
		if err == nil || !strings.Contains(err.Error(), "FailureTailLines") {
			t.Errorf("New(FailureTailLines: %d) error = %v, want field-naming error", value, err)
		}
	}
	logger, err := logging.New(logging.Config{FailureTailLines: 1000})
	if err != nil || logger == nil {
		t.Fatalf("New(FailureTailLines: 1000) = %#v, %v; want logger, nil", logger, err)
	}
}

// DHF-TEST: keel/requirement-193
func TestDerivedLoggersKeepFailureTailLines(t *testing.T) {
	logger, err := logging.New(logging.Config{FailureTailLines: 5})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for name, derived := range map[string]*logging.Logger{
		"With":      logger.With("task", "t1"),
		"WithGroup": logger.WithGroup("child"),
	} {
		if got := derived.FailureTailLines(); got != 5 {
			t.Errorf("%s FailureTailLines = %d, want 5", name, got)
		}
	}
}
