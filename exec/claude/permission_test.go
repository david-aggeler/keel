package claude

import (
	"context"
	"errors"
	"github.com/david-aggeler/keel/exec/internal/preflightstub"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/david-aggeler/keel/exec/internal/permgate"
)

// writeStartStub writes a stub claude that appends one line per start to
// startsFile and its argv (one element per line) to argvFile, then emits
// stdout and exits 0.
func writeStartStub(t *testing.T, stdout, startsFile, argvFile string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude-stub")
	script := preflightstub.ClaudePrelude() +
		"echo start >> " + shellQuote(startsFile) + "\n" +
		"printf '%s\\n' \"$@\" > " + shellQuote(argvFile) + "\n"
	if stdout != "" {
		script += "cat <<'STUBEOF'\n" + stdout + "\nSTUBEOF\n"
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type startStub struct {
	bin, starts, argv string
}

func newStartStub(t *testing.T) startStub {
	t.Helper()
	dir := t.TempDir()
	s := startStub{starts: filepath.Join(dir, "starts"), argv: filepath.Join(dir, "argv")}
	s.bin = writeStartStub(t, fixtureResult, s.starts, s.argv)
	return s
}

func (s startStub) startCount(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(s.starts)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "start\n")
}

func (s startStub) argvList(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(s.argv)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// hasPair reports whether argv contains flag immediately followed by value.
func hasPair(argv []string, flag, value string) bool {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == flag && argv[i+1] == value {
			return true
		}
	}
	return false
}

func hasArg(argv []string, flag string) bool {
	for _, a := range argv {
		if a == flag {
			return true
		}
	}
	return false
}

// TestRun_PermissionModeArgv drives the two always-enabled modes against a
// stub that records argv.
//
// DHF-TEST: keel/requirement-135 (keel/ac-1155)
func TestRun_PermissionModeArgv(t *testing.T) {
	cases := []struct {
		mode        PermissionMode
		wantMode    string
		wantPrompts bool
	}{
		{mode: "dontAsk", wantMode: "dontAsk", wantPrompts: true},
		{mode: "bypassPermissions", wantMode: "bypassPermissions", wantPrompts: false},
	}
	for _, tc := range cases {
		t.Run(string(tc.mode), func(t *testing.T) {
			stub := newStartStub(t)
			_, err := Run(context.Background(), Request{Prompt: "x", Bin: stub.bin, PermissionMode: tc.mode, MaxTurns: 4, Timeout: time.Minute})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			argv := stub.argvList(t)
			if !hasPair(argv, "--permission-mode", tc.wantMode) {
				t.Errorf("argv lacks --permission-mode %s: %q", tc.wantMode, argv)
			}
			if got := hasPair(argv, "--permission-prompts", "none"); got != tc.wantPrompts {
				t.Errorf("--permission-prompts none present = %v, want %v: %q", got, tc.wantPrompts, argv)
			}
			if !tc.wantPrompts && hasArg(argv, "--permission-prompts") {
				t.Errorf("argv carries --permission-prompts for %s: %q", tc.mode, argv)
			}
			if hasArg(argv, "--dangerously-skip-permissions") {
				t.Errorf("argv carries --dangerously-skip-permissions: %q", argv)
			}
		})
	}
}

// TestRun_PermissionModeAutoGated runs the auto mode with the permgate gate
// forced on and forced off, in every commit.
//
// DHF-TEST: keel/requirement-135 (keel/ac-1155)
func TestRun_PermissionModeAutoGated(t *testing.T) {
	t.Run("enabled", func(t *testing.T) {
		t.Cleanup(permgate.Set(permgate.ClaudeAuto, true))
		stub := newStartStub(t)
		if _, err := Run(context.Background(), Request{Prompt: "x", Bin: stub.bin, PermissionMode: "auto", MaxTurns: 4, Timeout: time.Minute}); err != nil {
			t.Fatalf("Run: %v", err)
		}
		argv := stub.argvList(t)
		if !hasPair(argv, "--permission-mode", "auto") {
			t.Errorf("argv lacks --permission-mode auto: %q", argv)
		}
		if hasArg(argv, "--permission-prompts") {
			t.Errorf("argv carries --permission-prompts for auto: %q", argv)
		}
	})
	t.Run("not_enabled", func(t *testing.T) {
		t.Cleanup(permgate.Set(permgate.ClaudeAuto, false))
		stub := newStartStub(t)
		res, err := Run(context.Background(), Request{Prompt: "x", Bin: stub.bin, PermissionMode: "auto", MaxTurns: 4, Timeout: time.Minute})
		if !errors.Is(err, ErrPermissionModeNotVerified) {
			t.Fatalf("err = %v, want errors.Is ErrPermissionModeNotVerified", err)
		}
		if !strings.HasPrefix(err.Error(), "keel/exec/claude:") {
			t.Errorf("error lacks keel/exec/claude: prefix: %v", err)
		}
		if res != nil {
			t.Errorf("Result = %+v, want nil", res)
		}
		if n := stub.startCount(t); n != 0 {
			t.Errorf("stub starts = %d, want 0", n)
		}
	})
}

// TestRun_PermissionModeRefusedBeforeSpawn refuses an empty or unknown mode.
//
// DHF-TEST: keel/requirement-135 (keel/ac-1156)
func TestRun_PermissionModeRefusedBeforeSpawn(t *testing.T) {
	for _, mode := range []PermissionMode{"", "manual", "acceptEdits"} {
		t.Run("mode="+string(mode), func(t *testing.T) {
			stub := newStartStub(t)
			_, err := Run(context.Background(), Request{Prompt: "x", Bin: stub.bin, PermissionMode: mode, MaxTurns: 4, Timeout: time.Minute})
			if err == nil {
				t.Fatal("Run accepted the mode")
			}
			msg := err.Error()
			if !strings.HasPrefix(msg, "keel/exec/claude:") {
				t.Errorf("error lacks keel/exec/claude: prefix: %q", msg)
			}
			if !strings.Contains(msg, "PermissionMode") || !strings.Contains(msg, `"`+string(mode)+`"`) {
				t.Errorf("error does not name the mode %q: %q", mode, msg)
			}
			if errors.Is(err, ErrPermissionModeNotVerified) {
				t.Errorf("unknown mode reported as not verified: %v", err)
			}
			if n := stub.startCount(t); n != 0 {
				t.Errorf("stub starts = %d, want 0", n)
			}
		})
	}
}

// TestRun_MaxTurnsAndTimeoutRequired walks the table of keel/ac-1183.
//
// DHF-TEST: keel/requirement-135 (keel/ac-1183)
func TestRun_MaxTurnsAndTimeoutRequired(t *testing.T) {
	cases := []struct {
		maxTurns  int
		timeout   time.Duration
		wantField string // "" means no refusal
	}{
		{0, time.Minute, "MaxTurns"},
		{-1, time.Minute, "MaxTurns"},
		{4, 0, "Timeout"},
		{4, -time.Second, "Timeout"},
		{4, time.Minute, ""},
	}
	for _, tc := range cases {
		name := "turns=" + itoa(max(tc.maxTurns, 0)) + "/timeout=" + tc.timeout.String()
		if tc.maxTurns < 0 {
			name = "turns=neg/timeout=" + tc.timeout.String()
		}
		t.Run(name, func(t *testing.T) {
			stub := newStartStub(t)
			_, err := Run(context.Background(), Request{Prompt: "x", Bin: stub.bin, PermissionMode: "dontAsk", MaxTurns: tc.maxTurns, Timeout: tc.timeout})
			if tc.wantField == "" {
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if n := stub.startCount(t); n != 1 {
					t.Errorf("stub starts = %d, want 1", n)
				}
				if argv := stub.argvList(t); !hasPair(argv, "--max-turns", "4") {
					t.Errorf("argv lacks --max-turns 4: %q", argv)
				}
				return
			}
			if err == nil {
				t.Fatal("Run accepted the request")
			}
			msg := err.Error()
			if !strings.HasPrefix(msg, "keel/exec/claude:") || !strings.Contains(msg, tc.wantField) {
				t.Errorf("error = %q, want keel/exec/claude: error naming %s", msg, tc.wantField)
			}
			if n := stub.startCount(t); n != 0 {
				t.Errorf("stub starts = %d, want 0", n)
			}
		})
	}
}
