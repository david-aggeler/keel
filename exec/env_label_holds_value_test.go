package exec_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/log/logtest"
	"github.com/david-aggeler/keel/redact"
)

// A variable name that holds its own value would make a marker that carries
// the secret; Build refuses that label, so the run labels the value env.
//
// DHF-TEST: keel/requirement-215, keel/ac-1074
func TestRunMasksAValueWhoseVariableNameHoldsIt(t *testing.T) {
	const value = "Canary7Quokka"
	name := "X_" + value
	capture := logtest.NewCapture()
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: io.Discard, ConsoleVerbosity: slog.LevelDebug, Handlers: []slog.Handler{capture}})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	p, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program: "/bin/sh", Args: []string{"-c", "printf '%s\\n' \"$" + name + "\""},
		Env:    procexec.NewEnv().Inherit("PATH").SetSecret(name, redact.NewSecret(value)),
		Logger: l, Stdout: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Wait(); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != value {
		t.Fatalf("child did not get the value")
	}
	found := false
	for _, r := range capture.AllJSON() {
		if strings.Contains(fmt.Sprint(r), value) {
			t.Fatalf("record holds the value: %v", r)
		}
		if r["data"] == "[REDACTED:env]" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no line record [REDACTED:env]: %v", capture.AllJSON())
	}
}
