package exec_test

import (
	"context"
	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/log/logtest"
	"io"
	"log/slog"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-213, keel/ac-1167
func TestGitEmailInheritance(t *testing.T) {
	author := strings.Join([]string{"author", "example.org"}, "@")
	committer := strings.Join([]string{"committer", "example.org"}, "@")
	t.Setenv("GIT_AUTHOR_EMAIL", author)
	t.Setenv("GIT_COMMITTER_EMAIL", committer)
	capture := logtest.NewCapture()
	var console strings.Builder
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &console, ConsoleLevel: slog.LevelDebug, Handlers: []slog.Handler{capture}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	out := procexec.NewCapture(4096)
	req := procexec.Request{Program: "/bin/sh", Args: []string{"-c", `printf '%s\n' "$GIT_AUTHOR_EMAIL" "$GIT_COMMITTER_EMAIL"`}, Env: procexec.NewEnv().InheritProfiles(procexec.EnvProfileGit), Logger: l, Stdout: out}
	p, err := procexec.Start(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Wait(); err != nil {
		t.Fatal(err)
	}
	if out.String() != author+"\n"+committer+"\n" {
		t.Fatalf("child values: %q", out.String())
	}
	count := 0
	for _, r := range capture.Records() {
		if r["event_type"] == "process_output" {
			count++
			if r["data"] != "[REDACTED:email]" {
				t.Fatalf("record: %v", r)
			}
		}
	}
	if count != 2 {
		t.Fatalf("output records: %d", count)
	}
	if strings.Contains(console.String(), author) || strings.Contains(console.String(), committer) || !strings.Contains(console.String(), "[REDACTED:email]") {
		t.Fatal("console masking")
	}
	t.Setenv("GIT_AUTHOR_EMAIL", "https://user:"+"pw@"+"h.example/x")
	req.Logger = nil
	req.Stdout = io.Discard
	if p, err = procexec.Start(context.Background(), req); err == nil {
		_, _ = p.Wait()
		t.Fatal("credential accepted")
	} else if !strings.Contains(err.Error(), "holds a credential") {
		t.Fatal(err)
	}
}
