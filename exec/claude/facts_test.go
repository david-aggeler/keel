package claude

import (
	"context"
	"errors"
	procexec "github.com/david-aggeler/keel/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// DHF-TEST: keel/requirement-218, keel/ac-1030
func TestAdapterProcessFacts(t *testing.T) {
	r, err := runClaudeStub(t, []string{claudeResultLine}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Process.ExitCode != 0 || r.Process.StdoutBytes != int64(len(claudeResultLine)+1) || len(r.Process.Facts()) != 5 {
		t.Fatalf("process = %+v", r.Process)
	}
	for _, key := range []string{"exit_code", "elapsed_ms", "kill_reason", "stdout_bytes", "stderr_bytes"} {
		if _, ok := r.Process.Facts()[key]; !ok {
			t.Fatal("missing fact", key)
		}
	}
	r, err = runClaudeStub(t, []string{claudeResultLine}, 3)
	f, ok := procexec.ResultOf(err)
	if !ok || f.Facts()["exit_code"] != 3 {
		t.Fatal(f, ok, err)
	}
	if r != nil && !reflect.DeepEqual(f.Facts(), r.Process.Facts()) {
		t.Fatal(f, r.Process)
	}
	_, err = runClaudeStub(t, nil, 3)
	if f, ok := procexec.ResultOf(err); !ok || f.Facts()["exit_code"] != 3 {
		t.Fatal(f, ok, err)
	}
}

// DHF-TEST: keel/requirement-218, keel/ac-1030
func TestAdapterFactsPaths(t *testing.T) {
	t.Run("empty success", func(t *testing.T) {
		r, err := runClaudeStub(t, nil, 0)
		if err == nil || r != nil {
			t.Fatal(r, err)
		}
		if f, ok := procexec.ResultOf(err); !ok || f.Facts()["exit_code"] != 0 {
			t.Fatal(f, ok)
		}
	})
	t.Run("failed terminal", func(t *testing.T) {
		r, err := runClaudeStub(t, []string{`{"type":"result","is_error":true}`}, 0)
		f, ok := procexec.ResultOf(err)
		if r == nil || err == nil || !ok || !reflect.DeepEqual(f.Facts(), r.Process.Facts()) {
			t.Fatal(r, err, f, ok)
		}
	})
	for _, tc := range []struct {
		name, text  string
		limit       int
		outputLimit bool
	}{
		{"output limit", strings.Repeat("x", 8192), 4096, true},
		{"stdout read error", strings.Repeat("x", 4*1024*1024+1), 16 * 1024 * 1024, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			_ = dir
			text := tc.text
			bin := writeStub(t, text, 0)
			r, err := Run(context.Background(), Request{PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Prompt: "x", Dir: dir, Bin: bin, OutputBudgetBytes: tc.limit})
			f, ok := procexec.ResultOf(err)
			if err == nil || !ok {
				t.Fatal(r, err, f, ok)
			}
			if tc.outputLimit && (r != nil || !errors.Is(err, procexec.ErrOutputLimitExceeded) || f.Facts()["kill_reason"] != "output_limit") {
				t.Fatal(r, err, f)
			}
		})
	}
	for _, req := range []Request{{Prompt: ""}, {Prompt: "x", Bin: filepath.Join(t.TempDir(), "missing"), PermissionMode: PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute}} {
		_, err := Run(context.Background(), req)
		if f, ok := procexec.ResultOf(err); err == nil || ok || f != (procexec.Result{}) {
			t.Fatal(err, f, ok)
		}
	}
}
