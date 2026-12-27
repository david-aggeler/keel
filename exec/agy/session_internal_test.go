//go:build unix

package agy

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	logging "github.com/david-aggeler/keel/log"
)

// The EOF wait of Close is exec.DefaultCancelGrace, read through the same
// package-internal grace hook as the SIGTERM step.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1177)
func TestSessionCloseWaitDefault(t *testing.T) {
	if closeWait() != procexec.DefaultCancelGrace {
		t.Fatalf("closeWait = %s, want exec.DefaultCancelGrace", closeWait())
	}
}

// Close on a stub that ignores stdin EOF and SIGTERM: with the grace hook at
// 300 ms, Close waits 300 ms for the exit, sends SIGTERM, waits 300 ms more
// and sends SIGKILL. It returns no earlier than 600 ms and within 3 s, the
// process records the kill, and no stub process remains.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1177)
func TestSessionCloseEscalatesOnHungAgy(t *testing.T) {
	saved := cancelGrace
	cancelGrace = 300 * time.Millisecond
	defer func() { cancelGrace = saved }()

	dir := t.TempDir()
	script := preflightstub.AgyPrelude() +
		"dir=" + preflightstub.Quote(dir) + "\n" +
		"echo $$ > \"$dir/pid\"\n" +
		"trap 'echo SIGTERM >> \"$dir/signals\"' TERM\n" +
		"while IFS= read -r line; do :; done\n" +
		"echo eof > \"$dir/eof\"\n" +
		"while :; do sleep 0.02; done\n"
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &logs, ConsoleLevel: slog.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	s, err := StartSession(context.Background(), SessionRequest{Mode: ModeAuto, Bin: bin, Logger: logger})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	began := time.Now()
	res, err := s.Close()
	elapsed := time.Since(began)
	if err == nil {
		t.Fatal("Close returned nil error for a killed agy")
	}
	if elapsed < 600*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("Close took %s, want between 600ms and 3s", elapsed)
	}
	if res.Process.ExitCode != -1 || res.Process.KillReason != procexec.KillReasonContextCancel {
		t.Fatalf("Process = %+v, want a signal death by the context cancel", res.Process)
	}
	if !strings.Contains(logs.String(), "SIGKILL sent to the process group") {
		t.Fatalf("no SIGKILL record in the logs:\n%s", logs.String())
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "eof")); string(data) != "eof\n" {
		t.Fatal("stub saw no stdin EOF")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if syscall.Kill(pid, 0) != syscall.ESRCH {
		t.Fatalf("stub process %d remains", pid)
	}
}

// The Send ctx ends, and the turn's result is delivered before Send decides
// to cancel (the reader held the lock). Send returns the delivered result,
// the session stays open, and agy is not stopped.
//
// DHF-TEST: keel/requirement-234 (keel/ac-1177)
func TestSessionSendResultRacingContextEndWins(t *testing.T) {
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdinRead.Close()
	defer stdinWrite.Close()
	stops := 0
	s := &Session{logger: logging.Discard(), stdin: stdinWrite, stop: func() { stops++ }, exited: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	saved := sendCtxEndHook
	sendCtxEndHook = func() {
		s.mu.Lock()
		s.deliverLocked(turnOutcome{turn: TurnResult{Status: StatusSuccess, Text: "done"}})
		s.mu.Unlock()
	}
	defer func() { sendCtxEndHook = saved }()
	go func() {
		// The prompt line on the pipe proves Send registered its turn.
		buf := make([]byte, 256)
		_, _ = stdinRead.Read(buf)
		cancel()
	}()
	tr, err := s.Send(ctx, "one")
	if err != nil || tr.Text != "done" || tr.SessionEnded {
		t.Fatalf("Send = %+v, %v; want the delivered result", tr, err)
	}
	s.mu.Lock()
	ended := s.ended
	s.mu.Unlock()
	if ended != nil || stops != 0 {
		t.Fatalf("ended = %v, stops = %d; want an open session and no stop", ended, stops)
	}
}
