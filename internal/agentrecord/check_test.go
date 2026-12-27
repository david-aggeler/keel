package agentrecord

import (
	"os"
	"os/user"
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

var readme = "# Recorded adapter fixtures\n\nSource: real runs\nRegeneration command: " + RegenerationCommand("<cli>", "<case>") + "\nReviewed-by: agent:test\n"

func manifestJSON(cli, name string, kind Kind) string {
	return `{"cli":"` + cli + `","cli_version":"1.0.0","case":"` + name + `","kind":"` + string(kind) +
		`","recorded_at":"2026-12-27T00:00:00Z","argv":["x"],"env_profile":"base","source":"real run","regeneration_command":"` +
		RegenerationCommand(cli, name) + `","reviewed_by":"agent:test"}`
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
	want := map[string]int{"claude": 7, "codex": 9, "agy": 10}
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

// plantedCaseNames is the planted-case table of keel/ac-1159 (claude 7,
// codex 9, agy 10), written out by hand: it is the oracle the recorder's
// table is checked against, never derived from it.
var plantedCaseNames = []string{
	"claude/success", "claude/denied_action", "claude/auth_failure", "claude/quota_exhausted",
	"claude/model_not_listed", "claude/interrupt", "claude/preflight",
	"codex/success", "codex/denied_action", "codex/auth_failure", "codex/quota_exhausted",
	"codex/model_not_listed", "codex/interrupt", "codex/preflight",
	"codex/auth_failure_dead_token", "codex/preflight_dead_token",
	"agy/success", "agy/denied_action", "agy/auth_failure", "agy/quota_exhausted", "agy/model_not_listed",
	"agy/upstream_http_400", "agy/interrupt", "agy/preflight", "agy/session", "agy/auth_failure_run",
}

// DHF-TEST: keel/requirement-238 (keel/ac-1159)
func TestPlantedCaseNames(t *testing.T) {
	want := map[string]bool{}
	for _, n := range plantedCaseNames {
		want[n] = true
	}
	got := map[string]bool{}
	for _, c := range Cases() {
		got[c.CLI+"/"+c.Name] = true
		if !want[c.CLI+"/"+c.Name] {
			t.Errorf("planted-case table has %s/%s, which keel/ac-1159 does not list", c.CLI, c.Name)
		}
	}
	for _, n := range plantedCaseNames {
		if !got[n] {
			t.Errorf("planted-case table lacks %s", n)
		}
	}
	if len(Cases()) != len(plantedCaseNames) {
		t.Errorf("planted-case table has %d entries, want %d", len(Cases()), len(plantedCaseNames))
	}
}

// Each planted case of the ac-1159 table that has no directory is named.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1159)
func TestCheckFilesNamesEachMissingCase(t *testing.T) {
	for _, name := range plantedCaseNames {
		t.Run(name, func(t *testing.T) {
			tree := completeTree()
			for rel := range tree {
				if strings.HasPrefix(rel, "testdata/recorded/"+name+"/") {
					delete(tree, rel)
				}
			}
			root := t.TempDir()
			err := CheckFiles(root, writeTree(t, root, tree))
			if err == nil || !strings.Contains(err.Error(), name+": planted case has no directory") {
				t.Fatalf("missing %s not named: %v", name, err)
			}
		})
	}
}

// A manifest whose kind or regeneration command differs from the table is
// refused.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1158)
func TestCheckFilesComparesManifestWithTable(t *testing.T) {
	for name, edit := range map[string]func(string) string{
		"kind": func(m string) string { return strings.Replace(m, `"kind":"run"`, `"kind":"exchange"`, 1) },
		"regeneration_command": func(m string) string {
			return strings.Replace(m, RegenerationCommand("claude", "success"), "go run ./cmd/keel-dev testdata agent-record claude success", 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			tree := completeTree()
			dir := "testdata/recorded/claude/success/"
			tree[dir+"manifest.json"] = edit(tree[dir+"manifest.json"])
			if name == "kind" {
				tree[dir+"rpc.jsonl"] = "{}\n"
			}
			root := t.TempDir()
			err := CheckFiles(root, writeTree(t, root, tree))
			if err == nil || !strings.Contains(err.Error(), "claude/success: manifest.json "+map[string]string{"kind": "kind", "regeneration_command": "regeneration_command"}[name]) {
				t.Fatalf("manifest %s mismatch not refused: %v", name, err)
			}
		})
	}
}

// The fixture check does not depend on HOME, the user name or the host name
// of the box: HOME=/ and names such as claude, agent or codex that occur in
// fixture text find nothing. A home path of any box is still found.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1158)
func TestCheckFilesIndependentOfHomeUserAndHost(t *testing.T) {
	for _, home := range []string{"/", "", "/root", t.TempDir()} {
		t.Run("HOME="+home, func(t *testing.T) {
			t.Setenv("HOME", home)
			tree := completeTree()
			dir := "testdata/recorded/agy/success/"
			tree[dir+"stdout.jsonl"] = `{"event":"x","text":"claude agent codex wrote / and /root"}` + "\n"
			root := t.TempDir()
			if err := CheckFiles(root, writeTree(t, root, tree)); err != nil {
				t.Fatalf("tree refused: %v", err)
			}
			for _, leak := range []string{"/home/alice/x", "/Users/bob/y", "/root/.codex/auth.json"} {
				tree[dir+"stderr.txt"] = "at " + leak + "\n"
				root = t.TempDir()
				err := CheckFiles(root, writeTree(t, root, tree))
				if err == nil || !strings.Contains(err.Error(), "agy/success/stderr.txt: redact.Default() finds host_identity") {
					t.Fatalf("home path %s not found: %v", leak, err)
				}
			}
		})
	}
}

// A user or host name matches only as a whole token; a short name never
// matches inside a longer word or inside placeholder text.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1160)
func TestWordLiteralMatchesWholeTokens(t *testing.T) {
	l := []Literal{{Value: "ab", Placeholder: "<user>", Word: true}}
	for _, clean := range []string{"about the tab", "cab-ab1 ab_c", "<user> TMPDIR=<tmp>/x"} {
		if got := Findings([]byte(clean), l); len(got) != 0 {
			t.Errorf("Findings(%q) = %v, want none", clean, got)
		}
	}
	for _, leak := range []string{"user ab here", "ab", "ab@box", "/srv/ab/x", `"ab"`} {
		if got := Findings([]byte(leak), l); len(got) != 1 || got[0] != hostIdentityKind {
			t.Errorf("Findings(%q) = %v, want [%s]", leak, got, hostIdentityKind)
		}
	}
	s := NewSanitizer("agy", l)
	if got := s.Text("ab wrote about ab/x"); got != "<user> wrote about <user>/x" {
		t.Errorf("Text = %q", got)
	}
}

// DHF-TEST: keel/requirement-238 (keel/ac-1158)
func TestGateLiteralsSkipGenericHome(t *testing.T) {
	for _, home := range []string{"/", "/root", "/nonexistent"} {
		t.Setenv("HOME", home)
		for _, l := range gateLiterals() {
			if l.Placeholder == "<home>" {
				t.Errorf("HOME %q: generic home %q kept as a literal", home, l.Value)
			}
		}
	}
	private := t.TempDir()
	t.Setenv("HOME", private)
	found := false
	for _, l := range gateLiterals() {
		found = found || (l.Placeholder == "<home>" && l.Value == private)
	}
	if !found {
		t.Errorf("HOME %q not kept as a literal", private)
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
	literals := []Literal{{Value: "tmp", Placeholder: "<user>", Word: true}, {Value: "/srv/box", Placeholder: "<tmp>"}}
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

// TestBoxLiteralsHoldProductionHostAndUser: the recorder's second pass
// searches for the box host name and user name as whole-token literals
// (ac-1160). The package TestMain stubs hostIdentity, so this test calls
// boxLiterals directly.
// DHF-TEST: keel/requirement-238
func TestBoxLiteralsHoldProductionHostAndUser(t *testing.T) {
	want := map[string]string{}
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		want["<host>"] = host
	}
	if u, err := user.Current(); err == nil && strings.TrimSpace(u.Username) != "" {
		want["<user>"] = u.Username
	}
	if len(want) == 0 {
		t.Skip("box reports no host name and no user name")
	}
	got := boxLiterals()
	for placeholder, value := range want {
		found := false
		for _, l := range got {
			if l.Placeholder == placeholder && l.Value == value {
				found = true
				if !l.Word {
					t.Errorf("%s literal %q is not a whole-token literal", placeholder, value)
				}
			}
		}
		if !found {
			t.Errorf("boxLiterals() has no %s literal %q: %+v", placeholder, value, got)
		}
	}
}
