package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/david-aggeler/keel/cli"
	"github.com/david-aggeler/keel/internal/redactdata"
	"github.com/david-aggeler/keel/internal/secretdata"
)

// DHF-REQ: keel/requirement-216 (keel/ac-1004)
func testdataCommandSpec() *cli.CommandSpec {
	return &cli.CommandSpec{
		Name: "testdata", Short: "Generate synthetic test fixtures from local run logs.",
		Subcommands: []*cli.CommandSpec{{
			Name: "redact-generate", UsageSuffix: "testdata redact-generate",
			Short:       "Write redaction shapes and length statistics; review the output before committing.",
			Positionals: []cli.PositionalSpec{{Name: "args", Min: 0, Max: 0}},
			Handler:     handleRedactGenerate,
		}, agentRecordCommandSpec()},
	}
}

func handleRedactGenerate(ctx context.Context, _ []string) error {
	state := stateFrom(ctx)
	report, err := redactdata.CollectWithWarnings(ctx, filepath.Join(state.root, ".logs"), func(path string, line int) {
		state.logger.Warn("malformed JSONL line skipped", "file", path, "line", line)
	})
	if err != nil {
		return err
	}
	data, err := redactdata.Render(report)
	if err != nil {
		return err
	}
	dir := filepath.Join(state.root, "internal", "redactdata", "testdata")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("keel-dev: create template directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "templates.txt"), data, 0o600); err != nil {
		return fmt.Errorf("keel-dev: write templates: %w", err)
	}
	fixtures, err := secretdata.Generate(report)
	if err != nil {
		return err
	}
	fixtureDir := filepath.Join(state.root, "secret", "testdata")
	if err := os.MkdirAll(fixtureDir, 0o755); err != nil {
		return fmt.Errorf("keel-dev: create secret fixture directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(fixtureDir, "generated.txt"), fixtures, 0o600); err != nil {
		return fmt.Errorf("keel-dev: write secret fixtures: %w", err)
	}
	if len(report.URLs) == 0 {
		state.logger.Info("no URLs found")
	}
	s := report.Lengths
	state.logger.Info("redaction templates generated", "files", report.Files, "records", report.Records,
		"foreign", report.Foreign, "malformed", report.Malformed, "count", s.Count, "median", s.Median, "p95", s.P95, "p99", s.P99,
		"maximum", s.Maximum, "over_64_kib", s.Over64KiB)
	return nil
}
