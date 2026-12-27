package agy_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	logging "github.com/david-aggeler/keel/log"
)

// resultSuccess is a terminal result event of agy 1.6.4 that reports success.
const resultSuccess = `{"event":"result","result":{"conversation_id":"conv-1","status":"SUCCESS","response":"OK\n","duration_seconds":1.5,"num_turns":1,"usage":{"input_tokens":10,"output_tokens":2,"thinking_tokens":3,"cache_read_tokens":4,"total_tokens":12}}}`

// stub is one written stub agy and the files it records.
type stub struct {
	bin string
	dir string
}

// writeStub writes a stub agy: the default Preflight prelude, then a run body
// that records one line per run start in starts, its argv one argument per
// line in argv, its environment in env, and the result of its first stdin
// read ("eof" or "data") in stdin, then runs body.
func writeStub(t *testing.T, body string) stub {
	t.Helper()
	return writeStubWith(t, preflightstub.Agy(), body)
}

func writeStubWith(t *testing.T, pre preflightstub.Stub, body string) stub {
	t.Helper()
	dir := t.TempDir()
	pre.Invocations = filepath.Join(dir, "invocations")
	script := pre.Prelude() +
		"dir=" + preflightstub.Quote(dir) + "\n" +
		"echo start >> \"$dir/starts\"\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$dir/argv\"\n" +
		"env > \"$dir/env\"\n" +
		"if IFS= read -r _line; then echo data > \"$dir/stdin\"; else echo eof > \"$dir/stdin\"; fi\n" +
		body + "\n"
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return stub{bin: bin, dir: dir}
}

// emit returns the body step that prints line on stdout.
func emit(line string) string { return preflightstub.Write(line) }

// emitErr returns the body step that prints line on stderr.
func emitErr(line string) string { return preflightstub.Write(line) + " >&2" }

func (s stub) read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// starts is the number of run starts (never a Preflight command).
func (s stub) starts(t *testing.T) int {
	return strings.Count(s.read(t, "starts"), "start")
}

// invocations is the number of times the stub ran at all.
func (s stub) invocations(t *testing.T) int {
	return strings.Count(s.read(t, "invocations"), "\n")
}

// argv is the recorded argv of the last run start.
func (s stub) argv(t *testing.T) []string {
	return strings.Split(strings.TrimSuffix(s.read(t, "argv"), "\n"), "\n")
}

// captureLogger returns a JSON console logger that writes into the returned
// buffer at Debug.
func captureLogger(t *testing.T) (*logging.Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	logger, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &buf, ConsoleLevel: slog.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	return logger, &buf
}

// records decodes the captured JSON log records.
func records(buf *bytes.Buffer) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

// containsSeq reports whether argv holds seq as consecutive elements.
func containsSeq(argv []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(argv); i++ {
		match := true
		for j := range seq {
			if argv[i+j] != seq[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func contains(argv []string, s string) bool { return containsSeq(argv, s) }

// resultText renders res as JSON, for a search of every Result field.
func resultText(t *testing.T, res any) string {
	t.Helper()
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
