package agentrecord

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTree writes files (slash paths relative to root) and returns the paths.
func writeTree(t *testing.T, root string, files map[string]string) []string {
	t.Helper()
	var paths []string
	for rel, data := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, rel)
	}
	return paths
}

const readme = "# Recorded adapter fixtures\n\nSource: real runs\nRegeneration command: go run ./cmd/keel-dev testdata agent-record <cli> <case>\nReviewed-by: agent:test\n"

func manifestJSON(cli, name string, kind Kind) string {
	return `{"cli":"` + cli + `","cli_version":"1.0.0","case":"` + name + `","kind":"` + string(kind) +
		`","recorded_at":"2026-12-27T00:00:00Z","argv":["x"],"env_profile":"base","source":"real run","regeneration_command":"go run ./cmd/keel-dev testdata agent-record ` +
		cli + ` ` + name + `","reviewed_by":"agent:test"}`
}

// completeTree returns a fixture tree holding every planted case.
func completeTree() map[string]string {
	files := map[string]string{"testdata/recorded/README.md": readme}
	for _, c := range Cases() {
		dir := "testdata/recorded/" + c.CLI + "/" + c.Name + "/"
		files[dir+"manifest.json"] = manifestJSON(c.CLI, c.Name, c.Kind)
		switch c.Kind {
		case KindRun:
			files[dir+"stdout.jsonl"] = `{"type":"result"}` + "\n"
			files[dir+"stderr.txt"] = ""
			files[dir+"exit.txt"] = "0\n"
		case KindExchange:
			files[dir+"rpc.jsonl"] = `{"id":1,"method":"initialize"}` + "\n" + `{"id":1,"result":{}}` + "\n"
		case KindCommands:
			files[dir+"commands.jsonl"] = `{"argv":["usage"],"stdout":"","stderr":"","exit":0}` + "\n"
		}
	}
	return files
}

// DHF-TEST: keel/requirement-238 (keel/ac-1158, keel/ac-1159)
func TestCheckFilesAcceptsCompleteTree(t *testing.T) {
	root := t.TempDir()
	tree := completeTree()
	// A run that printed nothing on stdout has an empty stdout.jsonl.
	tree["testdata/recorded/codex/auth_failure/stdout.jsonl"] = ""
	files := writeTree(t, root, tree)
	if err := CheckFiles(root, files); err != nil {
		t.Fatalf("complete tree refused: %v", err)
	}
}

// DHF-TEST: keel/requirement-238 (keel/ac-1159)
func TestPlantedCaseCounts(t *testing.T) {
	want := map[string]int{"claude": 7, "codex": 7, "agy": 9}
	got := map[string]int{}
	for _, c := range Cases() {
		got[c.CLI]++
	}
	for cli, n := range want {
		if got[cli] != n {
			t.Errorf("%s planted cases = %d, want %d", cli, got[cli], n)
		}
	}
}

// DHF-TEST: keel/requirement-238 (keel/ac-1159)
func TestCheckFilesNamesEachMissingCase(t *testing.T) {
	tree := completeTree()
	for rel := range tree {
		if strings.HasPrefix(rel, "testdata/recorded/codex/interrupt/") || strings.HasPrefix(rel, "testdata/recorded/agy/session/") {
			delete(tree, rel)
		}
	}
	root := t.TempDir()
	err := CheckFiles(root, writeTree(t, root, tree))
	if err == nil {
		t.Fatal("tree with missing cases accepted")
	}
	for _, want := range []string{"codex/interrupt", "agy/session"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %s: %v", want, err)
		}
	}
}

// DHF-TEST: keel/requirement-238 (keel/ac-1158)
func TestCheckFilesRefusesDefects(t *testing.T) {
	cases := map[string]struct {
		edit func(map[string]string)
		want string
	}{
		"missing manifest": {func(m map[string]string) { delete(m, "testdata/recorded/claude/success/manifest.json") }, "claude/success: missing manifest.json"},
		"empty manifest key": {func(m map[string]string) {
			m["testdata/recorded/claude/success/manifest.json"] = `{"cli":"claude","case":"success","kind":"run"}`
		}, "cli_version"},
		"missing stream file": {func(m map[string]string) { delete(m, "testdata/recorded/codex/preflight/rpc.jsonl") }, "codex/preflight: missing rpc.jsonl"},
		"invalid jsonl line": {func(m map[string]string) {
			m["testdata/recorded/agy/success/stdout.jsonl"] = "{\"ok\":true}\nnot json\n"
		}, "stdout.jsonl line 2"},
		"secret in a file": {func(m map[string]string) {
			m["testdata/recorded/agy/success/stderr.txt"] = "ghp_" + strings.Repeat("Z9y8X7w6V5", 4) + "\n"
		}, "github_token"},
		"readme line missing": {func(m map[string]string) { m["testdata/recorded/README.md"] = "Source: x\n" }, "Reviewed-by:"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tree := completeTree()
			tc.edit(tree)
			root := t.TempDir()
			err := CheckFiles(root, writeTree(t, root, tree))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// The fixture check does not depend on the TMPDIR of the box: a generic
// system temp path such as /tmp is not host identity, and the recorder's own
// placeholder text never counts as a finding. A temp dir specific to the box
// still does.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1158)
func TestCheckFilesIndependentOfTMPDIR(t *testing.T) {
	private := t.TempDir()
	for name, tmpdir := range map[string]string{"unset": "", "set": private} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TMPDIR", tmpdir)
			tree := completeTree()
			dir := "testdata/recorded/codex/success/"
			tree[dir+"manifest.json"] = strings.Replace(manifestJSON("codex", "success", KindRun),
				`"env_profile":"base"`, `"env_profile":"base; HOME=<config_home>; TMPDIR=<tmp>/tmp"`, 1)
			tree[dir+"stdout.jsonl"] = `{"type":"item","text":"wrote /tmp/out.txt and /var/tmp/x"}` + "\n"
			root := t.TempDir()
			if err := CheckFiles(root, writeTree(t, root, tree)); err != nil {
				t.Fatalf("TMPDIR %s: tree refused: %v", name, err)
			}
			if tmpdir == "" {
				return
			}
			// Positive control: the box-specific temp dir is still found.
			tree[dir+"stderr.txt"] = "temp at " + private + "/x\n"
			root = t.TempDir()
			err := CheckFiles(root, writeTree(t, root, tree))
			if err == nil || !strings.Contains(err.Error(), "codex/success/stderr.txt: redact.Default() finds host_identity") {
				t.Fatalf("box-specific temp dir not found: %v", err)
			}
		})
	}
}

// DHF-TEST: keel/requirement-238 (keel/ac-1160)
func TestFindingsIgnorePlaceholderText(t *testing.T) {
	literals := []Literal{{"tmp", "<user>"}, {"/srv/box", "<tmp>"}}
	if got := Findings([]byte("TMPDIR=<tmp>/x; HOME=<config_home>; <string> <path> <id> <user>\n"), literals); len(got) != 0 {
		t.Fatalf("placeholder text reported as %v", got)
	}
	if got := Findings([]byte("user tmp at /srv/box/x\n"), literals); len(got) != 1 || got[0] != hostIdentityKind {
		t.Fatalf("Findings = %v, want [%s]", got, hostIdentityKind)
	}
}

// DHF-TEST: keel/requirement-238 (keel/ac-1160)
func TestBoxLiteralsSkipGenericTempDir(t *testing.T) {
	for _, generic := range []string{"", "/tmp", "/var/tmp", "/tmp/"} {
		t.Setenv("TMPDIR", generic)
		for _, l := range boxLiterals() {
			if l.Placeholder == "<tmp>" {
				t.Errorf("TMPDIR %q: generic temp dir %q kept as a literal", generic, l.Value)
			}
		}
	}
	private := t.TempDir()
	t.Setenv("TMPDIR", private)
	found := false
	for _, l := range boxLiterals() {
		found = found || (l.Placeholder == "<tmp>" && l.Value == private)
	}
	if !found {
		t.Errorf("TMPDIR %q not kept as a literal", private)
	}
}
