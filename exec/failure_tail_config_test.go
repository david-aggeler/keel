package exec_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
)

type testProcessLogger interface {
	Warn(string, ...any)
	Debug(string, ...any)
	Error(string, ...any)
	Info(string, ...any)
	InfoContext(context.Context, string, ...any)
}

type oversizedFailureTailLogger struct {
	testProcessLogger
}

func (oversizedFailureTailLogger) FailureTailLines() int { return 1001 }

func thirtyLineFailureScript() string {
	return "i=1; while [ $i -le 30 ]; do echo line-$i; i=$((i+1)); done; exit 1"
}

// DHF-TEST: keel/requirement-193 (keel/ac-847)
func TestConfiguredFailureTailLengthSurvivesLoggerWith(t *testing.T) {
	var logBuf bytes.Buffer
	logger := mustLogger(t, logging.Config{
		Console:          logging.ConsoleJSON,
		ConsoleLevel:     slog.LevelDebug,
		ConsoleWriter:    &logBuf,
		FailureTailLines: 5,
	}).With("task", "t1")
	proc, err := procexec.Start(context.Background(), procexec.Request{
		Logger: logger, Program: "sh", Args: []string{"-c", thirtyLineFailureScript()},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	_, _ = proc.Wait()
	tail := recordsWithEvent(parseJSONLogRecords(t, logBuf.String()), "process_output_tail")
	if len(tail) != 5 {
		t.Fatalf("tail records = %d, want 5", len(tail))
	}
	for i, record := range tail {
		if got, want := record["data"], fmt.Sprintf("line-%d", i+26); got != want {
			t.Errorf("tail[%d] = %#v, want %q", i, got, want)
		}
	}
}

// DHF-TEST: keel/requirement-193 (keel/ac-848)
func TestFailureTailDefaultsForUnsetAndPlainLoggers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		logger func(*bytes.Buffer) testProcessLogger
	}{
		{
			name: "keel CLI profile",
			logger: func(buf *bytes.Buffer) testProcessLogger {
				cfg := logging.CLIProfile("failure-tail-profile-test")
				cfg.Console = logging.ConsoleJSON
				cfg.ConsoleLevel = slog.LevelDebug
				cfg.ConsoleWriter = buf
				return mustLogger(t, cfg)
			},
		},
		{
			name: "plain slog logger",
			logger: func(buf *bytes.Buffer) testProcessLogger {
				return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			proc, err := procexec.Start(context.Background(), procexec.Request{
				Logger: tc.logger(&logBuf), Program: "sh", Args: []string{"-c", thirtyLineFailureScript()},
			})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			_, _ = proc.Wait()
			if got := len(recordsWithEvent(parseJSONLogRecords(t, logBuf.String()), "process_output_tail")); got != procexec.DefaultFailureTailLines {
				t.Fatalf("tail records = %d, want default %d", got, procexec.DefaultFailureTailLines)
			}
		})
	}
}

// DHF-TEST: keel/requirement-193 (keel/ac-847, keel/ac-848)
func TestFailureTailDefaultsForOutOfRangeLoggerCapability(t *testing.T) {
	var logBuf bytes.Buffer
	logger := oversizedFailureTailLogger{testProcessLogger: slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	proc, err := procexec.Start(context.Background(), procexec.Request{
		Logger: logger, Program: "sh", Args: []string{"-c", thirtyLineFailureScript()},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	_, _ = proc.Wait()
	if got := len(recordsWithEvent(parseJSONLogRecords(t, logBuf.String()), "process_output_tail")); got != procexec.DefaultFailureTailLines {
		t.Fatalf("tail records = %d, want default %d", got, procexec.DefaultFailureTailLines)
	}
}
