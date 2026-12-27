package preflightstub

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
)

// runStub writes st as a stub binary, runs it with args and stdin, and
// returns the lines its Received file holds.
func runStub(t *testing.T, st Stub, stdin string, args ...string) []string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "stub")
	st.Received = filepath.Join(dir, "received")
	if err := os.WriteFile(bin, []byte(st.Prelude()), 0o755); err != nil {
		t.Fatal(err)
	}
	proc, err := procexec.Start(context.Background(), procexec.Request{Program: bin, Args: args, Stdin: strings.NewReader(stdin), Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proc.Wait(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(st.Received)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// TestStub_DrainRecordsLinesAfterTheScript is the positive control of the
// "received only ..." Preflight tests: a line the client sends after the
// scripted reads (a user message, a thread/start) lands in Received.
//
// DHF-TEST: keel/requirement-235 (keel/ac-1133)
func TestStub_DrainRecordsLinesAfterTheScript(t *testing.T) {
	claude := runStub(t, Claude(), "init\nusage\n{\"type\":\"user\"}\n", "-p", "--input-format", "stream-json")
	if len(claude) != 3 || claude[2] != `{"type":"user"}` {
		t.Errorf("claude received = %q; want the two scripted reads and the late user line", claude)
	}
	codex := runStub(t, Codex(), "initialize\ninitialized\nrateLimits\nmodels\nthread/start\n", "app-server")
	if len(codex) != 5 || codex[4] != "thread/start" {
		t.Errorf("codex received = %q; want the four scripted reads and the late thread/start", codex)
	}
}
