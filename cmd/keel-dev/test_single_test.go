// cspell:ignore subtest Xcase
package main

import (
	"bytes"
	"context"
	"github.com/david-aggeler/keel/cli"
	logging "github.com/david-aggeler/keel/log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-220 (keel/ac-1033, keel/ac-1034)
func TestSingleContract(t *testing.T) {
	root, err := findModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name         string
		code         int
		want, absent string
	}{
		{"TestA", 0, "selected literal subtest", "TestAB"},
		{"TestA/sub.case", 0, "selected literal subtest", "other subtest"},
		{"TestFail", 1, "selected failure", ""},
		{"TestDoesNotExist", 1, "TestDoesNotExist", ""},
		{"TestA/missing", 1, "TestA/missing", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			var output bytes.Buffer
			host, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &output})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = host.Close() })
			logger := host.Slog()
			ctx := withRunState(context.Background(), logger, nil, root)
			err = dispatchKeelDev(ctx, commandTree(), []string{"test", "single", "unit", "./cmd/keel-dev/testdata/single", row.name})
			code := exitFor(logger, err)
			if code != row.code || !strings.Contains(output.String(), row.want) || (row.absent != "" && strings.Contains(output.String(), row.absent)) {
				t.Fatalf("code=%d output=%s", code, output.String())
			}
			if row.code != 0 && strings.Contains(row.name, "missing") && !strings.Contains(output.String(), "./cmd/keel-dev/testdata/single") {
				t.Fatal("missing package in error")
			}
		})
	}
}

// DHF-TEST: keel/requirement-220 (keel/ac-1035)
func TestSingleLogs(t *testing.T) {
	root, err := findModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	var console bytes.Buffer
	cfg := loggerConfig(cliRuntimeForSingle())
	cfg.ConsoleWriter = &console
	dir := t.TempDir()
	logger, closeLogs, err := openRunLogger(cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withRunState(context.Background(), logger.Slog(), logger, root)
	err = dispatchKeelDev(ctx, commandTree(), []string{"test", "single", "integration", "./redact", "TestAddConfigRefusesCleartextAndURLBuilder"})
	closeLogs()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(console.String(), "=== RUN") {
		t.Fatalf("console: %s", console.String())
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("logs: %v %v", paths, err)
	}
	var logs string
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		logs += string(data)
	}
	for _, want := range []string{"process_start", "process_end", "process_output", "=== RUN", "INFO"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing %s in log", want)
		}
	}
}

func cliRuntimeForSingle() cli.RuntimeConfig { return cli.RuntimeConfig{Mode: cli.ModeHuman} }

// DHF-TEST: keel/requirement-220
func TestSingleInvalidName(t *testing.T) {
	var output bytes.Buffer
	host, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &output})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	logger := host.Slog()
	ctx := withRunState(context.Background(), logger, nil, ".")
	for _, name := range []string{"", "TestA/", "/TestA", "TestA//child"} {
		err = dispatchKeelDev(ctx, commandTree(), []string{"test", "single", "unit", "./redact", name})
		if code := exitFor(logger, err); code != 2 {
			t.Fatalf("name %q: code=%d want usage error 2", name, code)
		}
	}
}

// DHF-TEST: keel/requirement-220 (keel/ac-1033, keel/ac-1034)
func TestSingleJSONEnvironment(t *testing.T) {
	t.Setenv("GOFLAGS", "-json")
	TestSingleContract(t)
}
