//go:build unix

package agy_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/david-aggeler/keel/exec/internal/preflightstub"
)

// sessionStub is one written stub agy session and its state directory.
type sessionStub struct {
	bin string
	dir string
}

// sessionScript describes a stub agy session. The stub answers the default
// Preflight, records one line per session start in starts and its argv in
// argv, then reads stdin line by line: it appends each line to lines and
// runs turns[n-1] for the n-th line (nothing past the end of turns). At
// stdin EOF it writes eof and runs atEOF, then exits with exit.
type sessionScript struct {
	pre   *preflightstub.Stub
	turns []string
	atEOF string
	exit  int
	// trap, when set, is the shell code the stub runs on SIGTERM.
	trap string
	// atStart runs once before the stub reads stdin.
	atStart string
}

func writeSessionStub(t *testing.T, sc sessionScript) sessionStub {
	t.Helper()
	dir := t.TempDir()
	pre := preflightstub.Agy()
	if sc.pre != nil {
		pre = *sc.pre
	}
	pre.Invocations = filepath.Join(dir, "invocations")
	var b strings.Builder
	b.WriteString(pre.Prelude())
	b.WriteString("dir=" + preflightstub.Quote(dir) + "\n")
	b.WriteString("echo $$ > \"$dir/pid\"\n")
	b.WriteString("echo start >> \"$dir/starts\"\n")
	b.WriteString("for a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$dir/argv\"\n")
	if sc.trap != "" {
		b.WriteString("trap " + preflightstub.Quote("echo SIGTERM >> \"$dir/signals\"; "+sc.trap) + " TERM\n")
	}
	b.WriteString(sc.atStart + "\n")
	b.WriteString("n=0\nwhile IFS= read -r line; do\n  n=$((n+1))\n  printf '%s\\n' \"$line\" >> \"$dir/lines\"\n  case $n in\n")
	for i, turn := range sc.turns {
		b.WriteString("  " + strconv.Itoa(i+1) + ")\n" + turn + "\n  ;;\n")
	}
	b.WriteString("  esac\ndone\necho eof > \"$dir/eof\"\n")
	b.WriteString(sc.atEOF + "\n")
	b.WriteString("exit " + strconv.Itoa(sc.exit) + "\n")
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte(b.String()), 0o700); err != nil {
		t.Fatal(err)
	}
	return sessionStub{bin: bin, dir: dir}
}

func (s sessionStub) read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// lines is every stdin line the stub read.
func (s sessionStub) lines(t *testing.T) []string {
	text := strings.TrimSuffix(s.read(t, "lines"), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func (s sessionStub) argv(t *testing.T) []string {
	return strings.Split(strings.TrimSuffix(s.read(t, "argv"), "\n"), "\n")
}

func (s sessionStub) starts(t *testing.T) int { return strings.Count(s.read(t, "starts"), "start") }

func (s sessionStub) invocations(t *testing.T) int {
	return strings.Count(s.read(t, "invocations"), "\n")
}

// readyStep is the turn step that signals readiness on the stub's readiness
// pipe (a FIFO the test created with mkfifo).
const readyStep = "echo ready > \"$dir/ready\""

// hangStep is the turn step that never answers.
const hangStep = "while :; do sleep 0.02; done"

// makeReady creates the readiness FIFO and returns a channel that receives
// once the stub has written to it.
func (s sessionStub) makeReady(t *testing.T) <-chan struct{} {
	t.Helper()
	path := filepath.Join(s.dir, "ready")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	go func() {
		// Open blocks until the stub opens the FIFO for writing.
		data, err := os.ReadFile(path)
		if err == nil && strings.TrimSpace(string(data)) == "ready" {
			close(ready)
		}
	}()
	return ready
}

func waitReady(t *testing.T, ready <-chan struct{}) {
	t.Helper()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("stub did not signal readiness")
	}
}

// pidGone reports whether the stub process no longer exists.
func (s sessionStub) pidGone(t *testing.T) bool {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(s.read(t, "pid")))
	if err != nil {
		t.Fatalf("stub pid: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// sessionResult renders one agy result event line.
func sessionResult(status, response string, inputTokens, numTurns int, duration float64, extra string) string {
	return `{"event":"result","result":{"conversation_id":"conv-s","status":"` + status + `","response":"` + response +
		`","duration_seconds":` + strconv.FormatFloat(duration, 'f', -1, 64) + `,"num_turns":` + strconv.Itoa(numTurns) +
		`,"usage":{"input_tokens":` + strconv.Itoa(inputTokens) + `,"output_tokens":1,"total_tokens":` + strconv.Itoa(inputTokens+1) + `}` + extra + `}}`
}
