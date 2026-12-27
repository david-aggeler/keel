package nativeargs

import (
	"context"
	"slices"
	"testing"
)

// TestWithFrom: a context without args gives nil; With copies, so a later
// change of the caller's slice does not reach the carried args.
//
// DHF-TEST: keel/requirement-236
func TestWithFrom(t *testing.T) {
	if got := From(context.Background()); got != nil {
		t.Fatalf("From(empty) = %q, want nil", got)
	}
	in := []string{"--tools", ""}
	ctx := With(context.Background(), in)
	in[0] = "changed"
	got := From(ctx)
	if !slices.Equal(got, []string{"--tools", ""}) {
		t.Fatalf("From = %q, want [--tools \"\"]", got)
	}
	got[0] = "changed"
	if From(ctx)[0] != "--tools" {
		t.Fatal("From returned the carried slice, not a copy")
	}
}
