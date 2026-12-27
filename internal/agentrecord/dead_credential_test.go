package agentrecord

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCodex writes a codex stand-in that answers --version and, for a run,
// records the files of its CODEX_HOME, the auth.json it was given and its
// stdin into factsPath, overwrites auth.json (a token rotation), and prints a
// failed-turn stream.
func fakeCodex(t *testing.T, factsPath string) string {
	t.Helper()
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then echo 'codex-cli 9.9.9'; exit 0; fi\n" +
		"{\n" +
		"  echo \"config_files=$(cd \"$CODEX_HOME\" && find . -mindepth 1 | sort | tr '\\n' ' ')\"\n" +
		"  echo \"auth=$(cat \"$CODEX_HOME/auth.json\")\"\n" +
		"  echo \"stdin=$(cat)\"\n" +
		"  for a in \"$@\"; do printf 'arg=%s\\n' \"$a\"; done\n" +
		"} > '" + factsPath + "'\n" +
		"printf '%s' '{\"rotated\":true}' > \"$CODEX_HOME/auth.json\"\n" +
		"echo '{\"type\":\"turn.failed\",\"error\":{\"message\":\"Your access token could not be refreshed.\"}}'\n" +
		"exit 1\n"
	path := filepath.Join(t.TempDir(), "fake-codex")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// codexOperatorHome builds an operator home with a live codex credential.
func codexOperatorHome(t *testing.T) (home, live string) {
	t.Helper()
	home = t.TempDir()
	live = filepath.Join(home, ".codex", "auth.json")
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte(`{"live":"credential"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, live
}

// A dead-token case copies the operator-supplied dead credential file, never
// the live login, into the new config home; a token the CLI rotates there is
// never written back over the operator's live credential; and the manifest
// names the flag, never the path.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1159)
func TestRecordDeadTokenCaseUsesTheDeadCredential(t *testing.T) {
	root := t.TempDir()
	facts := filepath.Join(t.TempDir(), "facts.txt")
	opHome, live := codexOperatorHome(t)
	dead := filepath.Join(t.TempDir(), "stale", "auth.json")
	if err := os.MkdirAll(filepath.Dir(dead), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dead, []byte(`{"dead":"credential"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &Recorder{Root: root, Bin: fakeCodex(t, facts), CredentialHome: opHome, DeadCredentialFile: dead, ReviewedBy: "agent:test"}
	if err := rec.Record(context.Background(), "codex", "auth_failure_dead_token"); err != nil {
		t.Fatalf("Record: %v", err)
	}

	f := readFacts(t, facts)
	if got := strings.TrimSpace(strings.Join(f["config_files"], "")); got != "./auth.json" {
		t.Errorf("config home must hold only auth.json, got %q", got)
	}
	if got := strings.Join(f["auth"], ""); got != `{"dead":"credential"}` {
		t.Errorf("config home auth.json = %q, want the dead credential", got)
	}
	if got := strings.Join(f["stdin"], ""); got != promptOK {
		t.Errorf("stdin = %q, want the recorder's constant prompt %q", got, promptOK)
	}
	if args := f["arg"]; len(args) == 0 || args[len(args)-1] != "-" {
		t.Errorf("argv = %q, want a trailing - (prompt on stdin)", args)
	}
	if got, err := os.ReadFile(live); err != nil || string(got) != `{"live":"credential"}` {
		t.Errorf("operator live credential = %q (%v); the dead home's rotation must never be written back", got, err)
	}

	dir := filepath.Join(root, "testdata", "recorded", "codex", "auth_failure_dead_token")
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), "--dead-credential <dead-credential-file>") {
		t.Errorf("manifest.json does not name the flag: %s", manifest)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), filepath.Dir(dead)) || strings.Contains(string(data), "dead\":\"credential") {
			t.Errorf("%s holds the dead credential path or content", e.Name())
		}
	}
}

// A dead-token case refuses to run without the flag, and a case that takes no
// dead credential refuses the flag; neither writes anything.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1159)
func TestRecordDeadCredentialFlagMatchesTheCase(t *testing.T) {
	opHome, _ := codexOperatorHome(t)
	for name, tc := range map[string]struct {
		caseName, dead, want string
	}{
		"dead case without flag": {"auth_failure_dead_token", "", "--dead-credential"},
		"live case with flag":    {"success", filepath.Join(t.TempDir(), "auth.json"), "takes no --dead-credential"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			facts := filepath.Join(t.TempDir(), "facts.txt")
			rec := &Recorder{Root: root, Bin: fakeCodex(t, facts), CredentialHome: opHome, DeadCredentialFile: tc.dead, ReviewedBy: "agent:test"}
			err := rec.Record(context.Background(), "codex", tc.caseName)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Record = %v, want an error naming %q", err, tc.want)
			}
			if _, statErr := os.Stat(facts); !os.IsNotExist(statErr) {
				t.Error("the CLI ran")
			}
			if _, statErr := os.Stat(filepath.Join(root, "testdata")); !os.IsNotExist(statErr) {
				t.Error("something was written")
			}
		})
	}
}

// The regeneration command of a dead-token case names the flag with a
// placeholder; every other case's command carries no such flag.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1159)
func TestRegenerationCommandNamesTheDeadCredentialFlag(t *testing.T) {
	for _, c := range Cases() {
		cmd := RegenerationCommand(c.CLI, c.Name)
		if got := strings.Contains(cmd, "--dead-credential <dead-credential-file>"); got != c.DeadCredential {
			t.Errorf("%s/%s: %q names the flag = %v, want %v", c.CLI, c.Name, cmd, got, c.DeadCredential)
		}
	}
}

// A dead credential that holds the same bytes as the live login still never
// writes the CLI's rotated token back over the live credential. Equal bytes
// defeat the "file still holds the copied bytes" check, so only the
// dead-credential guard in the write-back path keeps the live file intact.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1159)
func TestRecordDeadTokenCaseNeverWritesBackEqualBytes(t *testing.T) {
	opHome, live := codexOperatorHome(t)
	liveBytes, err := os.ReadFile(live)
	if err != nil {
		t.Fatal(err)
	}
	dead := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(dead, liveBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &Recorder{Root: t.TempDir(), Bin: fakeCodex(t, filepath.Join(t.TempDir(), "facts.txt")), CredentialHome: opHome, DeadCredentialFile: dead, ReviewedBy: "agent:test"}
	if err := rec.Record(context.Background(), "codex", "auth_failure_dead_token"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if got, err := os.ReadFile(live); err != nil || string(got) != string(liveBytes) {
		t.Errorf("operator live credential = %q (%v), want %q; the dead home's rotation must never be written back", got, err, liveBytes)
	}
}
