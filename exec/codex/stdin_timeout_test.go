package codex

import (
	"bytes"
	"context"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeStdinRecordingStub writes a stub codex that records its argv (one
// element per line) to argvFile, copies everything it reads from stdin until
// EOF to stdinFile, then prints a successful stream and exits 0.
func writeStdinRecordingStub(t *testing.T, argvFile, stdinFile string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codex-stub")
	script := preflightstub.CodexPrelude() +
		"for a in \"$@\"; do printf '%s\\n' \"$a\" >> " + shquote(argvFile) + "; done\n" +
		"cat > " + shquote(stdinFile) + "\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"t\"}'\n" +
		"printf '%s\\n' '{\"type\":\"turn.completed\"}'\n" +
		"exit 0\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRun_PromptGoesToStdinNeverArgv drives codex.Run with a 200 KiB prompt.
// The stub must see `exec`, `--json` and a final `-` on argv, read exactly the
// prompt bytes from stdin followed by EOF, and find no 32-byte window of the
// prompt in any argv element.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1151)
func TestRun_PromptGoesToStdinNeverArgv(t *testing.T) {
	dir := t.TempDir()
	argvFile := filepath.Join(dir, "argv.txt")
	stdinFile := filepath.Join(dir, "stdin.bin")
	stub := writeStdinRecordingStub(t, argvFile, stdinFile)

	// 200 KiB of non-repeating text, so every 32-byte window is distinct
	// enough that a partial argv copy would show.
	var b strings.Builder
	for i := 0; b.Len() < 200*1024; i++ {
		b.WriteString("line ")
		b.WriteString(itoa(i))
		b.WriteString(" of the keel stdin prompt\n")
	}
	prompt := b.String()[:200*1024]

	if _, err := Run(context.Background(), Request{Prompt: prompt, Dir: dir, Bin: stub, Timeout: time.Minute}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	argvBytes, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSuffix(string(argvBytes), "\n"), "\n")
	if argv[0] != "exec" {
		t.Errorf("argv[0] = %q, want exec: %q", argv[0], argv)
	}
	var sawJSON bool
	for _, a := range argv {
		sawJSON = sawJSON || a == "--json"
	}
	if !sawJSON {
		t.Errorf("argv lacks --json: %q", argv)
	}
	if last := argv[len(argv)-1]; last != "-" {
		t.Errorf("last argv element = %q, want -", last)
	}
	for _, a := range argv {
		for off := 0; off+32 <= len(prompt); off += 32 {
			if strings.Contains(a, prompt[off:off+32]) {
				t.Fatalf("argv element %q holds prompt bytes at offset %d", a, off)
			}
		}
	}

	got, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte(prompt)) {
		t.Errorf("stdin bytes = %d, want the %d prompt bytes exactly", len(got), len(prompt))
	}
}

// TestRun_RefusesNonPositiveTimeoutBeforeSpawn proves Timeout is required:
// 0 and -1s are refused with a keel/exec/codex: error naming Timeout, and the
// stub records no start.
//
// DHF-TEST: keel/requirement-7 (keel/ac-1184)
func TestRun_RefusesNonPositiveTimeoutBeforeSpawn(t *testing.T) {
	for name, timeout := range map[string]time.Duration{"zero": 0, "negative": -time.Second} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			starts := filepath.Join(dir, "starts.txt")
			stub := filepath.Join(dir, "codex-stub")
			script := preflightstub.CodexPrelude() + "echo start >> " + shquote(starts) + "\nexit 0\n"
			if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			res, err := Run(context.Background(), Request{Prompt: "x", Dir: dir, Bin: stub, Timeout: timeout})
			if err == nil {
				t.Fatal("Run accepted a non-positive Timeout")
			}
			if !strings.HasPrefix(err.Error(), "keel/exec/codex:") || !strings.Contains(err.Error(), "Timeout") {
				t.Errorf("err = %q, want a keel/exec/codex: error naming Timeout", err)
			}
			if res != nil {
				t.Errorf("Result = %+v, want nil", res)
			}
			if _, statErr := os.Stat(starts); !os.IsNotExist(statErr) {
				t.Errorf("stub recorded a start (stat: %v); want zero starts", statErr)
			}
		})
	}
}
