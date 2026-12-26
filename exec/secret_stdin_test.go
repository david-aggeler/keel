package exec_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/log/logtest"
	"github.com/david-aggeler/keel/secret"
)

// stdinRun starts a stub child with req, a keel logger that writes JSON
// records at Debug, and a caller-owned stdout writer, then waits for it.
func stdinRun(t *testing.T, req procexec.Request) (stdout string, records string, res procexec.Result, err error) {
	t.Helper()
	var out, logs bytes.Buffer
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &logs, ConsoleLevel: slog.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	req.Logger = l
	req.Stdout = &out
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p, err := procexec.Start(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	res, err = p.Wait()
	if closeErr := l.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	return out.String(), logs.String(), res, err
}

// DHF-TEST: keel/requirement-211, keel/ac-1102
func TestSecretStdinDeliversAndMasks(t *testing.T) {
	const canary = "canary-7f3a9c"
	s := secret.New(canary)
	witness := filepath.Join(t.TempDir(), "eof")
	// cat copies stdin to stdout; the witness proves the child saw EOF.
	out, records, _, err := stdinRun(t, procexec.Request{Program: "/bin/sh", Args: []string{"-c", `cat; touch "$1"`, "stub", witness}, SecretStdin: &s})
	if err != nil {
		t.Fatal(err)
	}
	if out != canary {
		t.Fatalf("child stdout = %q, want %q", out, canary)
	}
	if _, err := os.Stat(witness); err != nil {
		t.Fatalf("child did not see EOF: %v", err)
	}
	if strings.Contains(records, canary) {
		t.Fatalf("records hold the stdin secret:\n%s", records)
	}
	if !strings.Contains(records, "[REDACTED:stdin]") {
		t.Fatalf("line record does not show [REDACTED:stdin]:\n%s", records)
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-1102
func TestSecretStdinLargePayload(t *testing.T) {
	payload := strings.Repeat("p", 128<<10)
	s := secret.New(payload)
	out, records, _, err := stdinRun(t, procexec.Request{Program: "/bin/cat", SecretStdin: &s})
	if err != nil {
		t.Fatal(err)
	}
	if out != payload {
		t.Fatalf("child stdout holds %d bytes, want %d", len(out), len(payload))
	}
	if strings.Contains(records, payload[:4096]) {
		t.Fatal("records hold the payload")
	}
	var warns, echoes []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(records), "\n") {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("record is not JSON: %v\n%.200s", err, line)
		}
		switch {
		case r["msg"] == "process secret not masked":
			warns = append(warns, r)
		case r["msg"] == "process output" && r["stream"] == "stdout":
			echoes = append(echoes, r)
		}
	}
	if len(warns) != 1 || warns[0]["level"] != "WARN" || warns[0]["label"] != "stdin" || warns[0]["reason"] != "too_long" {
		t.Fatalf("want exactly one Warn record with label stdin and reason too_long, got %v", warns)
	}
	if len(echoes) != 1 || echoes[0]["data"] != "[REDACTED:overlong]" {
		t.Fatalf("want one echo line record with data [REDACTED:overlong], got %.2000v", echoes)
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-1102
func TestSecretStdinChildExitsBeforeReading(t *testing.T) {
	payload := strings.Repeat("p", 128<<10)
	s := secret.New(payload)
	_, records, res, err := stdinRun(t, procexec.Request{Program: "/bin/true", SecretStdin: &s})
	if err != nil {
		t.Fatalf("Wait returned %v for a child that exits before it reads stdin", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit code %d, want 0", res.ExitCode)
	}
	if strings.Contains(records, payload[:64]) {
		t.Fatal("records hold the payload")
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-1102
func TestSecretStdinRefusals(t *testing.T) {
	s := secret.New("canary-7f3a9c")
	for _, tc := range []struct {
		name  string
		req   procexec.Request
		want  string
		unset bool
	}{
		{"unset", procexec.Request{SecretStdin: &secret.Value{}}, "keel/exec: SecretStdin points to an unset secret", true},
		{"with Stdin", procexec.Request{SecretStdin: &s, Stdin: strings.NewReader("x")}, "keel/exec: SecretStdin and Stdin are exclusive", false},
		{"Configure sets cmd.Stdin", procexec.Request{SecretStdin: &s, Configure: func(c *exec.Cmd) { c.Stdin = strings.NewReader("x") }}, "keel/exec: Configure set cmd.Stdin while SecretStdin is set", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			witness := filepath.Join(t.TempDir(), "started")
			tc.req.Program = "/bin/sh"
			tc.req.Args = []string{"-c", `touch "$1"`, "stub", witness}
			p, err := procexec.Start(context.Background(), tc.req)
			if p != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("Start = %v, %v; want nil and %q", p, err, tc.want)
			}
			if errors.Is(err, secret.ErrUnset) != tc.unset {
				t.Fatalf("errors.Is(err, secret.ErrUnset) = %v, want %v", !tc.unset, tc.unset)
			}
			if _, err := os.Stat(witness); !os.IsNotExist(err) {
				t.Fatalf("the child started: %v", err)
			}
		})
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-1102
func TestSecretStdinNilKeepsStdin(t *testing.T) {
	out, _, _, err := stdinRun(t, procexec.Request{Program: "/bin/cat", Stdin: strings.NewReader("plain input")})
	if err != nil || out != "plain input" {
		t.Fatalf("stdout %q, err %v", out, err)
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-998
func TestEnvUnsetCarriersWrapErrUnset(t *testing.T) {
	for _, tc := range []struct {
		env  *procexec.Env
		want string
	}{
		{procexec.NewEnv().SetSecret("A", secret.Value{}), "keel/exec: secret for environment variable A is not set"},
		{procexec.NewEnv().SetSecretURL("U", secret.URL{}), "keel/exec: secret for environment variable U is not set"},
		{procexec.NewEnv().SetGitCredential("https://h", "u", secret.Value{}), "keel/exec: git credential for https://h is not set"},
	} {
		p, err := procexec.Start(context.Background(), procexec.Request{Program: "/bin/true", Env: tc.env})
		if p != nil || err == nil || err.Error() != tc.want || !errors.Is(err, secret.ErrUnset) {
			t.Errorf("Start = %v, %v; want nil and %q wrapping secret.ErrUnset", p, err, tc.want)
		}
	}
}

// The run masks the SecretStdin value that Start received. A caller that
// reassigns the pointed-to value during the run, followed by an engine
// rebuild (a late family registration), changes nothing (keel/ac-1102).
//
// DHF-TEST: keel/requirement-211, keel/ac-1102
func TestSecretStdinCopiedAtStart(t *testing.T) {
	const first, second = "first-canary-7f3a9c", "second-canary-4b2d"
	capture := logtest.NewCapture()
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: io.Discard, ConsoleLevel: slog.LevelDebug, Handlers: []slog.Handler{capture}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	gate := filepath.Join(t.TempDir(), "go")
	ready := make(chan struct{}, 1)
	s := secret.New(first)
	// The child reads the whole secret, signals ready, waits for the gate
	// file, then echoes the secret it read.
	script := `v=$(cat); printf 'ready\n'; while [ ! -e "$1" ]; do sleep 0.01; done; printf '%s\n' "$v"`
	p, err := procexec.Start(ctx, procexec.Request{Logger: l, Program: "/bin/sh", Args: []string{"-c", script, "stub", gate}, SecretStdin: &s, Stdout: readyWriter{ready: ready}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("child did not reach the barrier")
	}
	s = secret.New(second)
	if err = l.RegisterSecret("late", secret.New("late-canary-91e0")); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Wait(); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(capture.Records())
	if strings.Contains(string(data), first) {
		t.Fatalf("records hold the SecretStdin value given to Start:\n%s", data)
	}
	if !strings.Contains(string(data), "[REDACTED:stdin]") {
		t.Fatalf("echo line record does not show [REDACTED:stdin]:\n%s", data)
	}
}
