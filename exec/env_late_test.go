package exec_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/log/logtest"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-211, keel/ac-1037
func TestEnvironmentLateRegistrationIsolation(t *testing.T) {
	capture := logtest.NewCapture()
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: io.Discard, ConsoleVerbosity: slog.LevelDebug, Handlers: []slog.Handler{capture}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type child struct {
		p    *procexec.Process
		send *io.PipeWriter
	}
	children := make([]child, 2)
	for i, label := range []string{"RUN_A", "RUN_B"} {
		input, send := io.Pipe()
		defer input.Close()
		defer send.Close()
		ready := make(chan struct{}, 1)
		value := []string{"alpha-secret-123", "bravo-secret-456"}[i]
		status := []string{"3", "0"}[i]
		p, startErr := procexec.ProcessStart(ctx, procexec.Request{Logger: l, Program: "/bin/sh", Args: []string{"-c", "printf 'ready\\n'; read late; read a; read b; printf '%s\\n' \"$late\" \"$a\" \"$b\"; exit " + status}, Env: procexec.NewEnv().SetSecret(label, redact.NewSecret(value)), Stdin: input, Stdout: readyWriter{ready: ready}})
		if startErr != nil {
			t.Fatal(startErr)
		}
		children[i] = child{p, send}
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("child did not reach barrier")
		}
	}
	if err = l.RegisterSecret("late", redact.NewSecret("canary-7f3a9c")); err != nil {
		t.Fatal(err)
	}
	for i, c := range children {
		if _, err = io.WriteString(c.send, "canary-7f3a9c\nalpha-secret-123\nbravo-secret-456\n"); err != nil {
			t.Fatal(err)
		}
		c.send.Close()
		_, err = c.p.Wait()
		if (err != nil) != (i == 0) {
			t.Fatalf("child %d exit: %v", i, err)
		}
	}
	groups := map[string][]map[string]any{}
	for _, r := range capture.AllJSON() {
		id, _ := r["process_id"].(string)
		if id != "" {
			groups[id] = append(groups[id], r)
		}
	}
	if len(groups) != 2 {
		t.Fatalf("process groups: %d", len(groups))
	}
	seen := map[string]bool{}
	for _, records := range groups {
		data, _ := json.Marshal(records)
		text := string(data)
		own, other := "RUN_A", "RUN_B"
		raw := "alpha-secret-123"
		foreign := "bravo-secret-456"
		if strings.Contains(text, "[REDACTED:RUN_B]") {
			own, other = "RUN_B", "RUN_A"
			raw, foreign = foreign, raw
		}
		seen[own] = true
		if strings.Contains(text, "canary-7f3a9c") || strings.Contains(text, raw) || strings.Contains(text, "[REDACTED:"+other+"]") || !strings.Contains(text, foreign) {
			t.Fatal("run secret isolation failed")
		}
		lines, tails := map[string]bool{}, map[string]bool{}
		for _, r := range records {
			d, _ := r["data"].(string)
			if r["event_type"] == "process_output" {
				lines[d] = true
			}
			if r["event_type"] == "process_output_tail" {
				tails[d] = true
			}
		}
		for _, marker := range []string{"[REDACTED:late]", "[REDACTED:" + own + "]"} {
			if !lines[marker] || own == "RUN_A" && !tails[marker] {
				t.Fatal("missing line or failure replay marker")
			}
		}
	}
	if !seen["RUN_A"] || !seen["RUN_B"] {
		t.Fatal("missing independent run markers")
	}
}
