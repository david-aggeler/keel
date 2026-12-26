package exec_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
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
	if !strings.Contains(records, `"process secret not masked"`) || !strings.Contains(records, `"label":"stdin"`) || !strings.Contains(records, `"reason":"too_long"`) {
		t.Fatalf("missing Warn record with label stdin and reason too_long:\n%.2000s", records)
	}
	if !strings.Contains(records, "[REDACTED:overlong]") {
		t.Fatalf("echo line record is not [REDACTED:overlong]:\n%.2000s", records)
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
