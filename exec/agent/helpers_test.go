package agent_test

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/david-aggeler/keel/exec/agent"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"github.com/david-aggeler/keel/log/logtest"
)

// The tests of this package share the permgate test hook; none runs in
// parallel.

// Minimal successful run streams, one per CLI.
const (
	claudeOK = `{"type":"result","subtype":"success","is_error":false,"result":"OK","num_turns":1,"session_id":"s-1","total_cost_usd":0.25,"usage":{"input_tokens":1,"output_tokens":2}}`
	codexOK1 = `{"type":"thread.started","thread_id":"t-1"}`
	codexOK2 = `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"OK"}}`
	codexOK3 = `{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":4,"cache_write_input_tokens":1,"output_tokens":2,"reasoning_output_tokens":0}}`
	agyOK    = `{"event":"result","result":{"conversation_id":"c-1","status":"SUCCESS","response":"OK","num_turns":1}}`
)

// okBody returns the run body of a stub that prints a successful stream.
func okBody(cli string) string {
	switch cli {
	case "claude":
		return preflightstub.Write(claudeOK) + "\n"
	case "codex":
		return preflightstub.Drain + "\n" + preflightstub.Write(codexOK1) + "\n" + preflightstub.Write(codexOK2) + "\n" + preflightstub.Write(codexOK3) + "\n"
	case "agy":
		return preflightstub.Write(agyOK) + "\n"
	}
	panic(cli)
}

// defaultStub is the verified-version, valid-login prelude of cli.
func defaultStub(cli string) preflightstub.Stub {
	switch cli {
	case "claude":
		return preflightstub.Claude()
	case "codex":
		return preflightstub.Codex()
	case "agy":
		return preflightstub.Agy()
	}
	panic(cli)
}

// stub is one stub CLI binary that records every invocation and every run.
type stub struct {
	bin, invocations, runs string
}

func newStub(t *testing.T, cli string, st preflightstub.Stub, body string) stub {
	t.Helper()
	dir := t.TempDir()
	s := stub{bin: filepath.Join(dir, cli), invocations: filepath.Join(dir, "invocations"), runs: filepath.Join(dir, "runs")}
	st.Invocations = s.invocations
	script := st.Prelude() + "printf '%s\\n' \"$*\" >> " + preflightstub.Quote(s.runs) + "\n" + body
	if err := os.WriteFile(s.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

// replayBody replays a recorded case of testdata/recorded verbatim.
func replayBody(t *testing.T, cli, name string) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "testdata", "recorded", cli, name))
	if err != nil {
		t.Fatal(err)
	}
	exitText, err := os.ReadFile(filepath.Join(dir, "exit.txt"))
	if err != nil {
		t.Fatal(err)
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(exitText)))
	if err != nil {
		t.Fatal(err)
	}
	body := ""
	if cli == "codex" {
		body = preflightstub.Drain + "\n"
	}
	return body + "cat " + preflightstub.Quote(filepath.Join(dir, "stdout.jsonl")) + "\n" +
		"cat " + preflightstub.Quote(filepath.Join(dir, "stderr.txt")) + " >&2\n" +
		"exit " + strconv.Itoa(code) + "\n"
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// starts is the number of processes the stub saw, the Preflight included.
func (s stub) starts(t *testing.T) int { return len(lines(t, s.invocations)) }

// runArgs is the argv of each run process (the Preflight excluded).
func (s stub) runArgs(t *testing.T) []string { return lines(t, s.runs) }

func (s stub) versionStarts(t *testing.T) int {
	n := 0
	for _, l := range lines(t, s.invocations) {
		if l == "--version" {
			n++
		}
	}
	return n
}

func newAgent(cli string, cfg agent.Config) agent.Agent {
	switch cli {
	case "claude":
		return agent.NewClaude(cfg)
	case "codex":
		return agent.NewCodex(cfg)
	case "agy":
		return agent.NewAgy(cfg)
	}
	panic(cli)
}

// validRequest is a Request that passes every refusal of cli with an
// enabled Permission (bypass on claude and codex, auto on agy).
func validRequest(cli string) agent.Request {
	req := agent.Request{Prompt: "hi", Timeout: time.Minute, Permission: agent.PermissionBypass}
	switch cli {
	case "claude":
		req.MaxTurns = 4
	case "agy":
		req.Permission = agent.PermissionAuto
	}
	return req
}

var agentNames = []string{"claude", "codex", "agy"}

type capture struct {
	c *logtest.Capture
	l *slog.Logger
}

func newCapture() capture {
	c := logtest.NewCapture()
	return capture{c: c, l: slog.New(c)}
}

// runStart returns the one process start record that carries a
// capabilities attribute.
func (c capture) runStart(t *testing.T) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, r := range c.c.Records() {
		if r["event_type"] == "process_start" {
			if _, ok := r["capabilities"]; ok {
				found = append(found, r)
			}
		}
	}
	if len(found) != 1 {
		t.Fatalf("process start records with capabilities = %d, want 1", len(found))
	}
	return found[0]
}
