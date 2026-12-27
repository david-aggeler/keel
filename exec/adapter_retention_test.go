package exec_test

import (
	"context"
	"errors"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
)

// DHF-TEST: keel/requirement-204
func TestCodexRawPreservesBlankLines(t *testing.T) {
	want := "\n\n{\"type\":\"thread.started\",\"thread_id\":\"t\"}\n\n{\"type\":\"result\"}\n\n\n"
	bin := retentionStub(t, "cat <<'EVENTS'\n"+want+"EVENTS\n")
	r, err := codex.Run(context.Background(), codex.Request{Timeout: time.Minute, Prompt: "x", Bin: bin})
	if err != nil {
		t.Fatal(err)
	}
	if string(r.RawStdout) != want || len(r.Events) != 2 {
		t.Fatalf("Raw = %q, events = %d; want %q and two events", r.RawStdout, len(r.Events), want)
	}
}

// DHF-TEST: keel/requirement-204, keel/ac-937, keel/ac-938
func TestAdaptersAggregateRetainedCapacity(t *testing.T) {
	// Count reachable output allocations at the public boundary, including spare
	// slice capacity. Raw/Final aliases are counted once; Codex's two raw copies
	// are independent allocations and both count. Stderr is observed verbatim
	// through the error, so its length is a lower bound on retained capacity.
	claudeBytes := func(r *claude.Result) int {
		n := len(r.Text) + cap(r.Events)*int(unsafe.Sizeof(claude.Event{})) + cap(r.Denials)*int(unsafe.Sizeof(claude.Denial{}))
		for _, ev := range r.Events {
			n += len(ev.Type) + cap(ev.Raw)
		}
		for _, d := range r.Denials {
			n += len(d.ToolName) + len(d.ToolUseID) + cap(d.ToolInput)
		}
		return n
	}
	codexBytes := func(r *codex.Result) int {
		n := cap(r.RawStdout) + len(r.ThreadID) + cap(r.Events)*int(unsafe.Sizeof(codex.Event{}))
		for _, ev := range r.Events {
			n += len(ev.Type) + cap(ev.Raw)
		}
		return n
	}
	denials := strings.TrimSuffix(strings.Repeat(`{"tool_name":"Read","tool_use_id":"id","tool_input":null},`, 8), ",")
	for _, adapter := range []struct {
		name, events string
		run          func(string, int) (int, bool, error)
	}{
		{"claude", `{"type":"result","result":"ok","permission_denials":[` + denials + `]}`, func(bin string, limit int) (int, bool, error) {
			r, err := claude.Run(context.Background(), claude.Request{PermissionMode: claude.PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Prompt: "x", Bin: bin, OutputBudgetBytes: limit})
			if r == nil {
				return 0, false, err
			}
			return claudeBytes(r), true, err
		}},
		{"codex", "{\"type\":\"thread.started\",\"thread_id\":\"t\"}\n{\"type\":\"result\"}", func(bin string, limit int) (int, bool, error) {
			r, err := codex.Run(context.Background(), codex.Request{Timeout: time.Minute, Prompt: "x", Bin: bin, OutputBudgetBytes: limit})
			if r == nil {
				return 0, false, err
			}
			return codexBytes(r), true, err
		}},
	} {
		t.Run(adapter.name, func(t *testing.T) {
			const limit = 4096
			script := "cat <<'EVENTS'\n" + adapter.events + "\nEVENTS\n"
			retained, ok, err := adapter.run(retentionStub(t, script+"exit 1\n"), limit)
			if !ok || err == nil || errors.Is(err, procexec.ErrOutputLimitExceeded) || retained >= limit {
				t.Fatalf("baseline retained=%d, Result=%v, err=%v", retained, ok, err)
			}
			for _, size := range []int{1, limit - retained - 64, limit - retained, limit - retained + 1} {
				// Let the newline-delimited terminal event leave the decoder's
				// temporary line storage before applying stderr pressure.
				stderr := strings.Repeat("e", size)
				body := script + "sleep 0.05\nprintf '%s' '" + stderr + "' >&2\nexit 1\n"
				bytes, result, err := adapter.run(retentionStub(t, body), limit)
				if !result {
					if !errors.Is(err, procexec.ErrOutputLimitExceeded) {
						t.Fatalf("stderr=%d: nil Result without limit error: %v", size, err)
					}
					continue
				}
				if err == nil || !strings.HasSuffix(err.Error(), "stderr: "+stderr) {
					t.Fatalf("stderr=%d: missing captured stderr: %v", size, err)
				}
				if bytes+size > limit {
					t.Fatalf("retained output capacity %d + stderr %d exceeds budget %d", bytes, size, limit)
				}
				t.Logf("retained output capacity=%d stderr=%d budget=%d", bytes, size, limit)
			}
		})
	}
}

func retentionStub(t *testing.T, body string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "adapter-stub")
	if err := os.WriteFile(bin, []byte(preflightstub.Both().Prelude()+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// DHF-TEST: keel/requirement-204, keel/ac-937, keel/ac-938
func TestAdaptersRetainedOutputBudget(t *testing.T) {
	adapters := []struct {
		name string
		run  func(string, int) (bool, error)
	}{
		{"claude", func(bin string, limit int) (bool, error) {
			r, err := claude.Run(context.Background(), claude.Request{PermissionMode: claude.PermissionModeDontAsk, MaxTurns: 4, Prompt: "x", Bin: bin, OutputBudgetBytes: limit, Timeout: 5 * time.Second})
			return r == nil, err
		}},
		{"codex", func(bin string, limit int) (bool, error) {
			r, err := codex.Run(context.Background(), codex.Request{Prompt: "x", Bin: bin, OutputBudgetBytes: limit, Timeout: 5 * time.Second})
			return r == nil, err
		}},
	}
	for _, adapter := range adapters {
		t.Run(adapter.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, script string
				limit        int
			}{
				// Wire output fits, but retained raw plus decoded payload does not.
				{"retained copies", "printf '%s\\n' '{\"type\":\"result\",\"result\":\"" + strings.Repeat("x", 200) + "\"}'\n", 300},
				{"stderr", "head -c 1025 /dev/zero >&2\n", 1024},
				{"shared streams", "printf '%s\\n' '{\"type\":\"result\",\"result\":\"" + strings.Repeat("x", 200) + "\"}'\nhead -c 700 /dev/zero >&2\n", 1024},
			} {
				t.Run(tc.name, func(t *testing.T) {
					nilResult, err := adapter.run(retentionStub(t, tc.script), tc.limit)
					if !nilResult || !errors.Is(err, procexec.ErrOutputLimitExceeded) {
						t.Fatalf("nil Result = %v, err = %v; want nil Result and output-limit error", nilResult, err)
					}
					if !strings.Contains(err.Error(), "OutputBudgetBytes") {
						t.Fatalf("limit source missing: %v", err)
					}
				})
			}
		})
	}
}

// DHF-TEST: keel/requirement-81, keel/ac-494
func TestAdaptersBudgetAfterTerminalEvent(t *testing.T) {
	bin := retentionStub(t, "printf '%s\\n' '{\"type\":\"result\",\"is_error\":false,\"result\":\"ok\"}'\nhead -c 4096 /dev/zero >&2\n")
	c, ce := claude.Run(context.Background(), claude.Request{PermissionMode: claude.PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Prompt: "x", Bin: bin, OutputBudgetBytes: 1024})
	x, xe := codex.Run(context.Background(), codex.Request{Timeout: time.Minute, Prompt: "x", Bin: bin, OutputBudgetBytes: 1024})
	if c != nil || !errors.Is(ce, procexec.ErrOutputLimitExceeded) {
		t.Fatalf("claude: Result = %v, err = %v", c, ce)
	}
	if x != nil || !errors.Is(xe, procexec.ErrOutputLimitExceeded) {
		t.Fatalf("codex: Result = %v, err = %v", x, xe)
	}
}

// DHF-TEST: keel/requirement-204, keel/ac-939
func TestAdapterVersionsBoundBothStreams(t *testing.T) {
	for _, version := range []struct {
		name string
		call func(context.Context, string) (string, error)
	}{{"claude", claude.Version}, {"codex", codex.Version}} {
		for _, stream := range []string{"", " >&2"} {
			t.Run(version.name+stream, func(t *testing.T) {
				bin := filepath.Join(t.TempDir(), "version-stub")
				if err := os.WriteFile(bin, []byte("#!/bin/sh\nhead -c 65537 /dev/zero"+stream+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				out, err := version.call(context.Background(), bin)
				if out != "" || !errors.Is(err, procexec.ErrOutputLimitExceeded) {
					t.Fatalf("Version output length = %d, err = %v; want empty and output-limit error", len(out), err)
				}
			})
		}
	}
}
