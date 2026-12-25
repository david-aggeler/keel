package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"

	"github.com/david-aggeler/keel/cli"
	procexec "github.com/david-aggeler/keel/exec"
)

// DHF-REQ: keel/requirement-220
func testCommandSpec() *cli.CommandSpec {
	return &cli.CommandSpec{Name: "test", Short: "Run selected tests.", Subcommands: []*cli.CommandSpec{
		{Name: "single", UsageSuffix: "test single <rung> <package> <test>", Short: "Run one exact-named Go test (unit or integration).", Positionals: []cli.PositionalSpec{{Name: "rung", Min: 1, Max: 1}, {Name: "package", Min: 1, Max: 1}, {Name: "test", Min: 1, Max: 1}}, Handler: handleTestSingle},
	}}
}

// DHF-REQ: keel/requirement-220
func handleTestSingle(ctx context.Context, args []string) error {
	if args[0] != "unit" && args[0] != "integration" {
		return cli.NewUsageError("unsupported test rung %q: expected unit or integration", args[0])
	}
	if args[1] == "" || strings.HasPrefix(args[1], "-") || args[2] == "" {
		return cli.NewUsageError("test single requires a package and non-empty test name")
	}
	state := stateFrom(ctx)
	parts := strings.Split(args[2], "/")
	for i, part := range parts {
		if part == "" {
			return cli.NewUsageError("test name %q contains an empty path segment", args[2])
		}
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	stdout := newLineLogWriter(state.logger, "test single", "stdout")
	stderr := newLineLogWriter(state.logger, "test single", "stderr")
	stdout.level, stderr.level = slog.LevelInfo, slog.LevelInfo
	matched := false
	observe := newLineFuncWriter(func(line []byte) {
		if strings.TrimSpace(strings.TrimPrefix(string(line), "=== RUN")) == args[2] && strings.HasPrefix(string(line), "=== RUN") {
			matched = true
		}
	})
	proc, err := procexec.Start(ctx, procexec.Request{
		// Keep the observed output format stable even with GOFLAGS=-json.
		Program: "go", Args: []string{"test", "-json=false", "-count=1", "-v", args[1], "-run", strings.Join(parts, "/")},
		Dir: state.root, Logger: state.logger, Stdout: io.MultiWriter(stdout, observe), Stderr: stderr,
	})
	if err != nil {
		return err
	}
	_, err = proc.Wait()
	stdout.Flush()
	stderr.Flush()
	observe.Flush()
	if err != nil {
		return err
	}
	if !matched {
		return fmt.Errorf("keel-dev: no test matched package %q test %q", args[1], args[2])
	}
	return nil
}
