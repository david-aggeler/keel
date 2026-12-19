package exec_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
)

func retentionStub(t *testing.T, body string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "adapter-stub")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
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
			r, err := claude.Run(context.Background(), claude.Request{Prompt: "x", Bin: bin, MaxOutputBytes: limit, Timeout: 5 * time.Second})
			return r == nil, err
		}},
		{"codex", func(bin string, limit int) (bool, error) {
			r, err := codex.Run(context.Background(), codex.Request{Prompt: "x", Bin: bin, MaxOutputBytes: limit, Timeout: 5 * time.Second})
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
					if !strings.Contains(err.Error(), "MaxOutputBytes") {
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
	c, ce := claude.Run(context.Background(), claude.Request{Prompt: "x", Bin: bin, MaxOutputBytes: 1024})
	x, xe := codex.Run(context.Background(), codex.Request{Prompt: "x", Bin: bin, MaxOutputBytes: 1024})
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
				bin := retentionStub(t, "head -c 65537 /dev/zero"+stream+"\n")
				out, err := version.call(context.Background(), bin)
				if out != "" || !errors.Is(err, procexec.ErrOutputLimitExceeded) {
					t.Fatalf("Version output length = %d, err = %v; want empty and output-limit error", len(out), err)
				}
			})
		}
	}
}
