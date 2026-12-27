package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/cli"

	"github.com/david-aggeler/keel/internal/agentrecord"
	logging "github.com/david-aggeler/keel/log"
)

// TestRecordedFixtureSet is the gate fixture check over the committed tree.
// It runs with TMPDIR and HOME unset, generic and box-specific: the result
// must not depend on the TMPDIR or HOME of the box.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1158, keel/ac-1159)
func TestRecordedFixtureSet(t *testing.T) {
	root := repoRootForTest(t)
	files, err := listTrackedFiles(context.Background(), logging.Discard(), root)
	if err != nil {
		t.Fatal(err)
	}
	for name, envs := range map[string][2]string{
		"TMPDIR unset":             {"", ""},
		"TMPDIR set":               {t.TempDir(), ""},
		"HOME=/":                   {"", "/"},
		"HOME unset, TMPDIR set":   {t.TempDir(), "-"},
		"HOME and TMPDIR specific": {t.TempDir(), t.TempDir()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TMPDIR", envs[0])
			switch envs[1] {
			case "":
			case "-":
				t.Setenv("HOME", "")
			default:
				t.Setenv("HOME", envs[1])
			}
			if err := agentrecord.CheckFiles(root, files); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestRecordedFixturesReplayed is the gate replay check over the committed
// tree: every planted case directory is named by a test of its adapter
// package.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1187)
func TestRecordedFixturesReplayed(t *testing.T) {
	root := repoRootForTest(t)
	files, err := listTrackedFiles(context.Background(), logging.Discard(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := agentrecord.CheckReplayTests(root, files); err != nil {
		t.Fatal(err)
	}
}

// DHF-TEST: keel/requirement-238
func TestAgentRecordRefusesUnknownCase(t *testing.T) {
	ctx := withRunState(context.Background(), logging.Discard(), nil, t.TempDir())
	err := dispatchKeelDev(ctx, commandTree(), []string{"testdata", "agent-record", "--reviewed-by", "x", "claude", "no_such_case"})
	if err == nil {
		t.Fatal("unknown case accepted")
	}
}

// The regeneration command of every manifest and of the README runs as
// written: with <identity> filled in, the verb accepts its argv. A derived
// case in an empty root gets past parsing and fails only for its missing
// source recording.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1158)
func TestAgentRecordRegenerationCommandParses(t *testing.T) {
	const prefix = "go run ./cmd/keel-dev "
	for _, c := range agentrecord.Cases() {
		cmd := agentrecord.RegenerationCommand(c.CLI, c.Name)
		if !strings.HasPrefix(cmd, prefix) || !strings.Contains(cmd, "<identity>") {
			t.Fatalf("%s/%s: regeneration command %q", c.CLI, c.Name, cmd)
		}
		var wantErr string
		switch {
		case c.DerivedFrom != "":
			wantErr = "record " + c.CLI + "/" + c.DerivedFrom + " first"
		case c.DeadCredential:
			// A dead-token case gets past parsing and fails only for its
			// missing dead credential file, before any CLI runs.
			wantErr = "read the --dead-credential file"
		default:
			continue
		}
		missing := filepath.Join(t.TempDir(), "no-such-auth.json")
		argv := strings.Fields(strings.NewReplacer("<identity>", "agent:test", "<dead-credential-file>", missing).Replace(strings.TrimPrefix(cmd, prefix)))
		ctx := withRunState(context.Background(), logging.Discard(), nil, t.TempDir())
		err := dispatchKeelDev(ctx, commandTree(), argv)
		var usage *cli.UsageError
		if err == nil || errors.As(err, &usage) || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	root := repoRootForTest(t)
	readme, err := os.ReadFile(filepath.Join(root, "testdata", "recorded", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "Regeneration command: " + agentrecord.RegenerationCommand("<cli>", "<case>"); !strings.Contains(string(readme), want) {
		t.Errorf("README.md lacks %q", want)
	}
}
