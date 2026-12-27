package agentrecord

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCLI writes an executable shell script that answers --version and, for a
// run, records what it saw into factsPath and prints body on stdout.
func fakeCLI(t *testing.T, factsPath, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then echo '9.9.9 (fake)'; exit 0; fi\n" +
		"{\n" +
		"  echo \"cwd=$(pwd)\"\n" +
		"  echo \"cwd_entries=$(ls -A | wc -l | tr -d ' ')\"\n" +
		"  if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then echo in_git=yes; else echo in_git=no; fi\n" +
		"  echo \"config_home=$CLAUDE_CONFIG_DIR\"\n" +
		"  echo \"config_files=$(cd \"$CLAUDE_CONFIG_DIR\" && find . -mindepth 1 | sort | tr '\\n' ' ')\"\n" +
		"  for a in \"$@\"; do printf 'arg=%s\\n' \"$a\"; done\n" +
		"} > '" + factsPath + "'\n" +
		"cat <<'EOF'\n" + body + "\nEOF\n" +
		"echo 'fake stderr line' >&2\n" +
		"exit 0\n"
	path := filepath.Join(dir, "fake-claude")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// credentialHome builds an operator home holding a claude credential file and
// an unrelated file that must not reach the recording's config home.
func credentialHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{".credentials.json": `{"fake":"credential"}`, "settings.json": `{"permissionMode":"auto"}`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func readFacts(t *testing.T, path string) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("fake CLI did not run: %v", err)
	}
	facts := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		facts[k] = append(facts[k], v)
	}
	return facts
}

// DHF-TEST: keel/requirement-238 (keel/ac-1181)
func TestRecordRunsInEmptyDirWithCredentialOnlyHomeAndAllowList(t *testing.T) {
	root := t.TempDir()
	facts := filepath.Join(t.TempDir(), "facts.txt")
	opHome := credentialHome(t)
	init := `{"type":"system","subtype":"init","tools":["Bash","mcp__example__read"],"user_output_styles_dir":"` + opHome + `/.claude/output-styles","zz_unlisted_key":"opaque-value","model":"claude-haiku-5-5"}`
	rec := &Recorder{Root: root, Bin: fakeCLI(t, facts, init), CredentialHome: opHome, ReviewedBy: "agent:test"}
	if err := rec.Record(context.Background(), "claude", "success"); err != nil {
		t.Fatalf("Record: %v", err)
	}

	f := readFacts(t, facts)
	if got := f["cwd_entries"]; len(got) != 1 || got[0] != "0" {
		t.Errorf("cwd was not empty: %v", got)
	}
	if got := f["in_git"]; len(got) != 1 || got[0] != "no" {
		t.Errorf("cwd inside a git work tree: %v", got)
	}
	if got := strings.TrimSpace(strings.Join(f["config_files"], "")); got != "./.credentials.json" {
		t.Errorf("config home must hold only the credential file, got %q", got)
	}
	c, _ := Lookup("claude", "success")
	if !containsArg(f["arg"], c.Prompt) || c.Prompt == "" {
		t.Errorf("fake did not receive the recorder's constant prompt %q: %v", c.Prompt, f["arg"])
	}

	dir := filepath.Join(root, "testdata", "recorded", "claude", "success")
	stdout, err := os.ReadFile(filepath.Join(dir, "stdout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var ev map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &ev); err != nil {
		t.Fatalf("stdout.jsonl line is not JSON: %v: %s", err, stdout)
	}
	for key, want := range map[string]string{"type": "system", "subtype": "init", "model": "claude-haiku-5-5", "user_output_styles_dir": "<path>", "zz_unlisted_key": "<string>"} {
		if ev[key] != want {
			t.Errorf("%s = %v, want %q", key, ev[key], want)
		}
	}
	tools, _ := ev["tools"].([]any)
	if len(tools) != 2 || tools[0] != "<string>" || tools[1] != "<string>" {
		t.Errorf("tool list not replaced by placeholders: %v", ev["tools"])
	}
	for _, leak := range []string{"mcp__example__read", "opaque-value", opHome} {
		if bytes.Contains(stdout, []byte(leak)) {
			t.Errorf("stdout.jsonl retained %q", leak)
		}
	}

	var m Manifest
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if !containsArg(m.Argv, c.Prompt) {
		t.Errorf("manifest argv lacks the constant prompt: %v", m.Argv)
	}
	if m.CLI != "claude" || m.Case != "success" || m.CLIVersion != "9.9.9" || m.ReviewedBy != "agent:test" || m.Kind != KindRun {
		t.Errorf("manifest fields: %+v", m)
	}
	for _, name := range []string{"stderr.txt", "exit.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
}

// DHF-TEST: keel/requirement-238 (keel/ac-1160)
func TestRecordRefusesOutputWithFindingsAfterPassThroughSanitizer(t *testing.T) {
	root := t.TempDir()
	facts := filepath.Join(t.TempDir(), "facts.txt")
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Skip("no host name on this box")
	}
	token := "ghp_" + strings.Repeat("A1b2C3d4E5", 3) + "F6g7H8"
	body := `{"type":"result","result":"token ` + token + ` on ` + host + `"}`
	rec := &Recorder{Root: root, Bin: fakeCLI(t, facts, body), CredentialHome: credentialHome(t), ReviewedBy: "agent:test",
		Sanitize: func(_ *Sanitizer, b []byte) []byte { return b }}
	err = rec.Record(context.Background(), "claude", "success")
	if err == nil {
		t.Fatal("Record succeeded with a token and the host name in its output")
	}
	msg := err.Error()
	for _, want := range []string{"claude/success", "github_token", "host_identity"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %q", msg, want)
		}
	}
	for _, leak := range []string{token, host} {
		if strings.Contains(msg, leak) {
			t.Errorf("error leaks a value: %q", msg)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "testdata", "recorded", "claude", "success")); !os.IsNotExist(err) {
		t.Errorf("case directory exists after refusal: %v", err)
	}
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// A CLI sandbox can leave an empty .git mount target in a temp directory; it
// is not a work tree. A .git file or a .git directory with HEAD is.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1181)
func TestGitWorkTreeIgnoresEmptyDotGit(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "a", "b")
	if err := os.MkdirAll(filepath.Join(base, "a", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := gitWorkTree(dir); got != "" {
		t.Fatalf("empty .git directory counted as a work tree at %s", got)
	}
	if err := os.WriteFile(filepath.Join(base, "a", ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := gitWorkTree(dir); got != filepath.Join(base, "a") {
		t.Fatalf("repository not found: %q", got)
	}
}
