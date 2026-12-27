package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/david-aggeler/keel/cli"
	"github.com/david-aggeler/keel/internal/agentrecord"
)

// agentRecordReadme is testdata/recorded/README.md. The recorder rewrites it
// on every recording; the Reviewed-by line names the last reviewer.
const agentRecordReadme = `# Recorded adapter fixtures

Each directory <cli>/<case>/ holds one planted case of keel/requirement-238:
stdout.jsonl, stderr.txt and exit.txt for a run, rpc.jsonl for an app-server or
control-protocol exchange, commands.jsonl for a command sequence, and
manifest.json. A derived case names its source recording and the edited fields
in its manifest. Do not edit these files by hand.

A dead-token case also takes --dead-credential <dead-credential-file>: the
operator-supplied credential of a former login whose refresh the backend
refuses. That file is never committed.

Source: real runs of the installed claude, codex and agy CLIs on the operator box, through the recorder
Regeneration command: %s
Reviewed-by: %s
`

// DHF-REQ: keel/requirement-238
func agentRecordCommandSpec() *cli.CommandSpec {
	var reviewedBy, deadCredential string
	return &cli.CommandSpec{
		Name: "agent-record", UsageSuffix: "testdata agent-record --reviewed-by <identity> [--dead-credential <file>] <cli> <case>",
		Short: "Record one planted adapter case from a real CLI run into testdata/recorded; spends tokens.",
		Long: "Runs the logged-in claude, codex or agy CLI in a new empty directory with a config home that holds only " +
			"the credential file and a fixed prompt, sanitizes the output (key allow-list, keel/redact defaults, host identity), " +
			"and writes testdata/recorded/<cli>/<case>/. A second redaction pass that still finds anything writes nothing. " +
			"A derived case is built from its committed source recording. Cases: " + agentRecordCaseList() + ".",
		Positionals: []cli.PositionalSpec{{Name: "cli", Min: 1, Max: 1}, {Name: "case", Min: 1, Max: 1}},
		Flags: []cli.FlagSpec{{
			Name: "reviewed-by", Placeholder: "identity", Required: true,
			Description:  "Identity that reads the written files before commit; written to manifest.json and README.md.",
			StringTarget: &reviewedBy,
		}, {
			Name: "dead-credential", Placeholder: "file",
			Description: "Dead credential file a dead-token case copies into its config home in place of the live login; " +
				"required by a dead-token case, refused by every other case. Never committed or recorded.",
			StringTarget: &deadCredential,
		}},
		Handler: func(ctx context.Context, args []string) error {
			return handleAgentRecord(ctx, args, reviewedBy, deadCredential)
		},
	}
}

func agentRecordCaseList() string {
	var names []string
	for _, c := range agentrecord.Cases() {
		names = append(names, c.CLI+" "+c.Name)
	}
	return strings.Join(names, ", ")
}

func handleAgentRecord(ctx context.Context, args []string, reviewedBy, deadCredential string) error {
	if _, ok := agentrecord.Lookup(args[0], args[1]); !ok {
		return cli.NewUsageError("unknown case %s %s: expected one of %s", args[0], args[1], agentRecordCaseList())
	}
	state := stateFrom(ctx)
	rec := &agentrecord.Recorder{Root: state.root, ReviewedBy: reviewedBy, DeadCredentialFile: deadCredential, Logger: state.logger}
	if err := rec.Record(ctx, args[0], args[1]); err != nil {
		return err
	}
	path := filepath.Join(state.root, filepath.FromSlash(agentrecord.RecordedDir), "README.md")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(agentRecordReadme, agentrecord.RegenerationCommand("<cli>", "<case>"), reviewedBy)), 0o644); err != nil {
		return fmt.Errorf("keel-dev: write %s: %w", path, err)
	}
	return nil
}
