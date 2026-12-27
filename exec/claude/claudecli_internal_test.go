package claude

// Internal tests for the stream-writer helpers, closing coverage gaps under
// keel/change_request-4 (keel/ac-37).

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	logging "github.com/david-aggeler/keel/log"
)

type testCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *testCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *testCapture) Records() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw := strings.TrimSpace(c.buf.String())
	out := make([]map[string]any, 0)
	if raw == "" {
		return out
	}
	for _, line := range strings.Split(raw, "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err == nil {
			out = append(out, m)
		}
	}
	return out
}

func testLogger(service string) (*logging.Logger, *testCapture) {
	cap := &testCapture{}
	logger, err := logging.New(logging.Config{
		Service:       service,
		ConsoleLevel:  slog.LevelDebug,
		Console:       logging.ConsoleJSON,
		ConsoleWriter: cap,
	})
	if err != nil {
		panic(err)
	}
	return logger, cap
}

// TestRun_LiveSmoke drives the REAL claude binary end-to-end: wrapper spawns
// `claude -p`, streams its actual stream-json stdout, and parses the result
// event — proving wiring against a live claude, NOT any specific model output.
//
// Mirror of the codex adapter's live smoke (keel/issue-5): guarded behind
// CLAUDECLI_LIVE_SMOKE, so CI always SKIPs and the suite never needs a real
// claude install or network. Run locally with CLAUDECLI_LIVE_SMOKE=1.
//
// Assertions are deliberately lenient: non-empty result text, at least one
// agentic turn, and non-zero token usage — wiring facts, not model content.
//
// DHF-TEST: keel/requirement-2
func TestRun_LiveSmoke(t *testing.T) {
	if os.Getenv("CLAUDECLI_LIVE_SMOKE") == "" {
		t.Skip("set CLAUDECLI_LIVE_SMOKE=1 to run the live claude smoke test")
	}

	version, versionErr := Version(context.Background(), "")
	if versionErr != nil || strings.TrimSpace(version) == "" {
		t.Fatalf("live Version: %q: %v", version, versionErr)
	}
	t.Logf("adapter profile Version: %s; nil Env uses profile configuration, no provider key explicitly supplied", version)

	res, err := Run(context.Background(), Request{
		PermissionMode: PermissionModeDontAsk,
		MaxTurns:       4,
		Prompt:         "Reply with exactly the word: PONG",
		Timeout:        3 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Run against real claude: %v", err)
	}
	if res == nil {
		t.Fatal("Run returned nil Result")
	}
	if strings.TrimSpace(res.Text) == "" {
		t.Error("result text is empty; want the model's reply")
	}
	if res.Turns < 1 {
		t.Errorf("Turns = %d; want >= 1", res.Turns)
	}
	if res.Usage.TotalInput() == 0 {
		t.Error("token usage is zero; result event not parsed from real claude")
	}
}

func TestTruncateBytes(t *testing.T) {
	if got := truncateBytes([]byte("short"), 10); got != "short" {
		t.Errorf("no-truncation case: %q", got)
	}
	if got := truncateBytes([]byte("abcdefgh"), 3); got != "abc…" {
		t.Errorf("truncation case: %q", got)
	}
}

func TestClaudeStreamWriterErrFlushesTrailingLine(t *testing.T) {
	logger, cap := testLogger("t")
	w := &claudeStreamWriter{logger: logger}

	// Unterminated trailing event must be consumed by Err().
	if _, err := w.Write([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"tail"}]}}`)); err != nil {
		t.Fatal(err)
	}
	if err := w.Err(); err != nil {
		t.Fatal(err)
	}
	var saw bool
	for _, rec := range cap.Records() {
		if d, _ := rec["detail"].(string); d == "tail" {
			saw = true
		}
	}
	if !saw {
		t.Error("trailing unterminated event not consumed by Err")
	}

	// A sticky write error is returned by both Write and Err.
	w2 := &claudeStreamWriter{err: errSticky}
	if _, err := w2.Write([]byte("x")); err != errSticky {
		t.Error("sticky error not returned from Write")
	}
	if err := w2.Err(); err != errSticky {
		t.Error("sticky error not returned from Err")
	}
}

var errSticky = &stickyErr{}

type stickyErr struct{}

func (*stickyErr) Error() string { return "sticky" }

func TestClaudeStreamWriterLineTooLong(t *testing.T) {
	w := &claudeStreamWriter{logger: logging.Discard()}
	huge := make([]byte, 5*1024*1024) // > maxLine, no newline
	for i := range huge {
		huge[i] = 'a'
	}
	if _, err := w.Write(huge); err == nil || !strings.Contains(err.Error(), "line too long") {
		t.Errorf("want line-too-long error, got %v", err)
	}
}

func TestConsumeLineEdges(t *testing.T) {
	logger, cap := testLogger("t")
	w := &claudeStreamWriter{logger: logger}

	if err := w.consumeLine([]byte("   ")); err != nil {
		t.Fatal(err)
	}
	if err := w.consumeLine([]byte("not-json")); err != nil {
		t.Fatal(err)
	}
	if err := w.consumeLine([]byte(`{"type":"x"}`)); err != nil {
		t.Fatal(err)
	}

	if err := w.consumeLine([]byte(`{"type":"result","result":"done"}`)); err != nil {
		t.Fatal(err)
	}
	if string(w.ResultRaw()) != `{"type":"result","result":"done"}` {
		t.Errorf("result line not captured: %q", w.ResultRaw())
	}

	// nil logger path falls back to slog.Default without panicking.
	w2 := &claudeStreamWriter{}
	if err := w2.consumeLine([]byte(`{"type":"assistant","text":"hi"}`)); err != nil {
		t.Fatal(err)
	}

	if n := len(cap.Records()); n != 0 {
		t.Errorf("edge lines should produce no progress records, got %d", n)
	}
}

func TestClaudeProgressDetailSources(t *testing.T) {
	cases := []struct {
		name string
		ev   map[string]any
		want string
	}{
		{"top-level text", map[string]any{"text": "a"}, "a"},
		{"top-level summary", map[string]any{"summary": "b"}, "b"},
		{"top-level result", map[string]any{"result": "c"}, "c"},
		{"message text", map[string]any{"message": map[string]any{"text": "d"}}, "d"},
		{"message content", map[string]any{"message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use"},
			map[string]any{"type": "text", "text": "e"},
		}}}, "e"},
		{"content non-map items", map[string]any{"content": []any{"raw", map[string]any{"type": "text", "text": ""}}}, ""},
		{"nothing", map[string]any{"type": "system"}, ""},
		{"long detail trimmed", map[string]any{"text": strings.Repeat("x", 200)}, strings.Repeat("x", 160) + "..."},
	}
	for _, c := range cases {
		if got := claudeProgressDetail(c.ev); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
