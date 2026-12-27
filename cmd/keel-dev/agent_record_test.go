package main

import (
	"context"
	"testing"

	"github.com/david-aggeler/keel/internal/agentrecord"
	logging "github.com/david-aggeler/keel/log"
)

// TestRecordedFixtureSet is the gate fixture check over the committed tree.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1158, keel/ac-1159)
func TestRecordedFixtureSet(t *testing.T) {
	root := repoRootForTest(t)
	files, err := listTrackedFiles(context.Background(), logging.Discard(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := agentrecord.CheckFiles(root, files); err != nil {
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
