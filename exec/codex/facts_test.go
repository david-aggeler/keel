package codex

import (
	"context"
	"errors"
	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// DHF-TEST: keel/requirement-218, keel/ac-1030
func TestAdapterProcessFacts(t *testing.T) {
	r, err := runCodexStub(t, []string{`{"type":"result","is_error":false}`}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Process.ExitCode != 0 || r.Process.StdoutBytes != int64(len(`{"type":"result","is_error":false}`)+1) || len(r.Process.Facts()) != 5 {
		t.Fatalf("process = %+v", r.Process)
	}
	for _, key := range []string{"exit_code", "elapsed_ms", "kill_reason", "stdout_bytes", "stderr_bytes"} {
		if _, ok := r.Process.Facts()[key]; !ok {
			t.Fatal("missing fact", key)
		}
	}
	r, err = runCodexStub(t, []string{`{"type":"result","is_error":false}`}, 3)
	f, ok := procexec.ResultOf(err)
	if !ok || f.Facts()["exit_code"] != 3 {
		t.Fatal(f, ok, err)
	}
	if r != nil && !reflect.DeepEqual(f.Facts(), r.Process.Facts()) {
		t.Fatal(f, r.Process)
	}
	_, err = runCodexStub(t, nil, 3)
	if f, ok := procexec.ResultOf(err); !ok || f.Facts()["exit_code"] != 3 {
		t.Fatal(f, ok, err)
	}
}

// DHF-TEST: keel/requirement-218, keel/ac-1030
func TestAdapterFactsPaths(t *testing.T) {
	t.Run("empty success", func(t *testing.T) {
		r, err := runCodexStub(t, nil, 0)
		if err != nil || r == nil || r.Process.ExitCode != 0 {
			t.Fatal(r, err)
		}
	})
	t.Run("failed terminal", func(t *testing.T) {
		r, err := runCodexStub(t, []string{`{"type":"result","is_error":true}`}, 0)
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
			bin := writeStreamStub(t, filepath.Join(dir, "args"), filepath.Join(dir, "stdin"), []string{text}, 0)
			r, err := Run(context.Background(), Request{Timeout: time.Minute, Prompt: "x", Dir: dir, Bin: bin, OutputBudgetBytes: tc.limit})
			f, ok := procexec.ResultOf(err)
			if err == nil || !ok {
				t.Fatal(r, err, f, ok)
			}
			if tc.outputLimit && (r != nil || !errors.Is(err, procexec.ErrOutputLimitExceeded) || f.Facts()["kill_reason"] != "output_limit") {
				t.Fatal(r, err, f)
			}
		})
	}
	for _, req := range []Request{{Prompt: "", Timeout: time.Minute}, {Prompt: "x", Timeout: time.Minute, Bin: filepath.Join(t.TempDir(), "missing")}} {
		_, err := Run(context.Background(), req)
		if f, ok := procexec.ResultOf(err); err == nil || ok || f != (procexec.Result{}) {
			t.Fatal(err, f, ok)
		}
	}
}

// DHF-TEST: keel/requirement-218, keel/ac-1030
func TestAdapterFactsCancellation(t *testing.T) {
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	bin := filepath.Join(dir, "stub")
	if err := os.WriteFile(bin, []byte(preflightstub.CodexPrelude()+"touch '"+ready+"'\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, Request{Timeout: time.Minute, Prompt: "x", Dir: dir, Bin: bin})
		done <- err
	}()
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-deadline:
			cancel()
			t.Fatalf("child not ready; Run returned %v", <-done)
		case <-ticker.C:
		}
	}
	cancel()
	err := <-done
	f, ok := procexec.ResultOf(err)
	if !errors.Is(err, context.Canceled) || !ok || f.Facts()["kill_reason"] != "context_cancel" {
		t.Fatal(err, f, ok)
	}
}
