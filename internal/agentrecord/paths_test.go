package agentrecord

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFake writes an executable shell script that answers --version and then
// runs body.
func writeFake(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake")
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'fake 1.2.3'; exit 0; fi\n" + body
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// opHome builds an operator home holding the credential file of every CLI.
func opHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, c := range credentialFiles {
		p := filepath.Join(home, c.file)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("credential"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func readCase(t *testing.T, root, cli, name, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, RecordedDir, cli, name, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func readManifest(t *testing.T, root, cli, name string) Manifest {
	t.Helper()
	var m Manifest
	if err := json.Unmarshal([]byte(readCase(t, root, cli, name, "manifest.json")), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// An exchange writes each request line and each response line in order, keeps
// the recorder's request lines verbatim, and derives quota from it.
//
// DHF-TEST: keel/requirement-238
func TestRecordExchangeAndDeriveCodexQuota(t *testing.T) {
	root := t.TempDir()
	fake := writeFake(t, `while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/^{"id":\([0-9]*\).*/\1/p')
  [ -z "$id" ] && continue
  case "$line" in
    *rateLimits*) printf '{"id":%s,"result":{"rateLimits":{"limitId":"codex","primary":{"usedPercent":5},"secondary":{"usedPercent":7}}}}\n' "$id" ;;
    *) printf '{"id":%s,"result":{"data":[{"id":"gpt-6-luna","model":"gpt-6-luna"}],"installationId":"abc"}}\n' "$id" ;;
  esac
done
`)
	rec := &Recorder{Root: root, Bin: fake, CredentialHome: opHome(t), ReviewedBy: "agent:test"}
	if err := rec.Record(context.Background(), "codex", "preflight"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	rpc := readCase(t, root, "codex", "preflight", "rpc.jsonl")
	c, _ := Lookup("codex", "preflight")
	for _, s := range c.Steps {
		if !strings.Contains(rpc, s.Line+"\n") {
			t.Errorf("request line not kept verbatim: %s", s.Line)
		}
	}
	if !strings.Contains(rpc, `"id":"gpt-6-luna"`) || !strings.Contains(rpc, `"installationId":"<id>"`) {
		t.Errorf("allow-list not applied to responses: %s", rpc)
	}
	if got := strings.Count(rpc, "\n"); got != 7 {
		t.Errorf("rpc.jsonl has %d lines, want 4 requests and 3 responses", got)
	}

	if err := rec.Record(context.Background(), "codex", "quota_exhausted"); err != nil {
		t.Fatalf("derive: %v", err)
	}
	quota := readCase(t, root, "codex", "quota_exhausted", "rpc.jsonl")
	if strings.Count(quota, `"usedPercent":100`) != 2 || strings.Contains(quota, `"usedPercent":5`) {
		t.Errorf("usedPercent not set to the limit: %s", quota)
	}
	m := readManifest(t, root, "codex", "quota_exhausted")
	if m.DerivedFrom != "codex/preflight" || len(m.EditedFields) == 0 || m.CLIVersion != "1.2.3" {
		t.Errorf("derived manifest: %+v", m)
	}
}

// DHF-TEST: keel/requirement-238
func TestRecordCommandsAndDeriveAgyQuota(t *testing.T) {
	root := t.TempDir()
	fake := writeFake(t, `case "$1" in
  usage) printf '{"status":"SUCCESS","response":"Gemini\\tWeekly\\t90%%\\t\\n","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":0.9}]}]}}}\n' ;;
  models) echo 'gemini-4-hydrogen-low	Gemini Hydrogen (Low)'; echo 'Fetching' >&2 ;;
esac
`)
	rec := &Recorder{Root: root, Bin: fake, CredentialHome: opHome(t), ReviewedBy: "agent:test"}
	if err := rec.Record(context.Background(), "agy", "preflight"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	var lines []commandLine
	dec := json.NewDecoder(strings.NewReader(readCase(t, root, "agy", "preflight", "commands.jsonl")))
	for dec.More() {
		var l commandLine
		if err := dec.Decode(&l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l)
	}
	if len(lines) != 2 || strings.Join(lines[0].Argv, " ") != "agy usage --json" || lines[1].Stderr != "Fetching\n" {
		t.Fatalf("commands.jsonl: %+v", lines)
	}
	if !strings.Contains(lines[0].Stdout, `"remaining_fraction":0.9`) || !strings.Contains(lines[1].Stdout, "gemini-4-hydrogen-low") {
		t.Errorf("command stdout lost its decoded fields: %+v", lines)
	}

	if err := rec.Record(context.Background(), "agy", "quota_exhausted"); err != nil {
		t.Fatalf("derive: %v", err)
	}
	quota := readCase(t, root, "agy", "quota_exhausted", "commands.jsonl")
	if !strings.Contains(quota, `\"remaining_fraction\":0`) || strings.Contains(quota, "90%") {
		t.Errorf("remaining_fraction not set to the limit: %s", quota)
	}
}

// DHF-TEST: keel/requirement-238
func TestRecordInterruptSendsSignalWithToolInFlight(t *testing.T) {
	root := t.TempDir()
	fake := writeFake(t, `trap 'echo "{\"type\":\"turn.interrupted\"}"; exit 1' TERM
echo '{"type":"item.started","item":{"type":"command_execution","command":"sleep 60"}}'
i=0; while [ $i -lt 300 ]; do sleep 0.1; i=$((i+1)); done
`)
	rec := &Recorder{Root: root, Bin: fake, CredentialHome: opHome(t), ReviewedBy: "agent:test"}
	start := time.Now()
	if err := rec.Record(context.Background(), "codex", "interrupt"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if time.Since(start) > 20*time.Second {
		t.Errorf("interrupt took %s", time.Since(start))
	}
	if got := readCase(t, root, "codex", "interrupt", "exit.txt"); got != "1\n" {
		t.Errorf("exit.txt = %q, want the trap's exit 1", got)
	}
	if !strings.Contains(readCase(t, root, "codex", "interrupt", "stdout.jsonl"), "turn.interrupted") {
		t.Error("the CLI's output after the signal is missing")
	}
}

// DHF-TEST: keel/requirement-238
func TestRecordInterruptRefusesRunWithoutTool(t *testing.T) {
	root := t.TempDir()
	rec := &Recorder{Root: root, Bin: writeFake(t, "echo '{\"type\":\"turn.completed\"}'\n"), CredentialHome: opHome(t), ReviewedBy: "agent:test"}
	err := rec.Record(context.Background(), "codex", "interrupt")
	if err == nil || !strings.Contains(err.Error(), "no interrupt was sent") {
		t.Fatalf("err = %v", err)
	}
}

// DHF-TEST: keel/requirement-238
func TestRecordDerivesClaudeQuotaAndAgyHTTP400(t *testing.T) {
	root := t.TempDir()
	home := opHome(t)
	claude := writeFake(t, `echo '{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"seven_day":{"utilization":0.36,"status":"allowed"}},"usageScopes":{"others":{"x":{"utilization":0.3,"at_limit":false}}}}}'
echo '{"type":"result","subtype":"success","result":"OK"}'
`)
	rec := &Recorder{Root: root, Bin: claude, CredentialHome: home, ReviewedBy: "agent:test"}
	for _, name := range []string{"success", "quota_exhausted"} {
		if err := rec.Record(context.Background(), "claude", name); err != nil {
			t.Fatalf("claude %s: %v", name, err)
		}
	}
	quota := readCase(t, root, "claude", "quota_exhausted", "stdout.jsonl")
	for _, want := range []string{`"status":"rejected","unifiedWindows":{"seven_day":{"utilization":1,"status":"rejected"}}`, `"utilization":1,"at_limit":true`, `"result":"OK"`} {
		if !strings.Contains(quota, want) {
			t.Errorf("quota_exhausted lacks %s: %s", want, quota)
		}
	}

	rec.Bin = writeFake(t, `echo '{"event":"init","conversation_id":"c","init":{"model":"m"}}'
echo '{"event":"step_update","step_update":{"state":"DONE"}}'
echo '{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"OK"}}'
`)
	for _, name := range []string{"success", "upstream_http_400"} {
		if err := rec.Record(context.Background(), "agy", name); err != nil {
			t.Fatalf("agy %s: %v", name, err)
		}
	}
	stdout := readCase(t, root, "agy", "upstream_http_400", "stdout.jsonl")
	if strings.Contains(stdout, "step_update") || !strings.Contains(stdout, `"status":"ERROR"`) || !strings.Contains(stdout, `"finished_reason":"error"`) {
		t.Errorf("upstream_http_400 stdout: %s", stdout)
	}
	if got := readCase(t, root, "agy", "upstream_http_400", "exit.txt"); got != "3\n" {
		t.Errorf("exit.txt = %q", got)
	}
	if !strings.HasPrefix(readCase(t, root, "agy", "upstream_http_400", "stderr.txt"), "AGY_ERROR: ") {
		t.Error("stderr.txt lacks the recorded AGY_ERROR line")
	}
}

// DHF-TEST: keel/requirement-238
func TestRecordRefusals(t *testing.T) {
	root := t.TempDir()
	rec := &Recorder{Root: root, Bin: writeFake(t, ""), CredentialHome: opHome(t), ReviewedBy: "agent:test"}
	cases := map[string][2]string{
		"unknown case":       {"claude", "no_such_case"},
		"derive w/o source":  {"agy", "upstream_http_400"},
		"signed-in no creds": {"claude", "success"},
	}
	for name, cc := range cases {
		t.Run(name, func(t *testing.T) {
			r := *rec
			if name == "signed-in no creds" {
				r.CredentialHome = t.TempDir()
			}
			if err := r.Record(context.Background(), cc[0], cc[1]); err == nil {
				t.Fatal("Record succeeded")
			}
			if _, err := os.Stat(filepath.Join(root, RecordedDir, cc[0], cc[1])); !os.IsNotExist(err) {
				t.Errorf("case directory written: %v", err)
			}
		})
	}
	r := *rec
	r.ReviewedBy = " "
	if err := r.Record(context.Background(), "claude", "success"); err == nil || !strings.Contains(err.Error(), "reviewed_by") {
		t.Errorf("empty reviewed_by: %v", err)
	}
}

// A signed-out case copies no credential, and a credential the CLI rotates
// during a signed-in run is written back to the operator home.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1181)
func TestRecordCredentialHandling(t *testing.T) {
	root := t.TempDir()
	home := opHome(t)
	fake := writeFake(t, `ls -A "$CLAUDE_CONFIG_DIR" | sed 's/^/{"type":"file","name":"/; s/$/"}/'
[ -f "$CLAUDE_CONFIG_DIR/.credentials.json" ] && printf rotated > "$CLAUDE_CONFIG_DIR/.credentials.json"
exit 0
`)
	rec := &Recorder{Root: root, Bin: fake, CredentialHome: home, ReviewedBy: "agent:test"}
	if err := rec.Record(context.Background(), "claude", "auth_failure"); err != nil {
		t.Fatalf("signed out: %v", err)
	}
	if got := readCase(t, root, "claude", "auth_failure", "stdout.jsonl"); got != "" {
		t.Errorf("signed-out config home was not empty: %s", got)
	}
	if !strings.Contains(readManifest(t, root, "claude", "auth_failure").EnvProfile, "signed out") {
		t.Error("manifest env_profile does not say signed out")
	}
	if err := rec.Record(context.Background(), "claude", "success"); err != nil {
		t.Fatalf("signed in: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(home, ".claude", ".credentials.json"))
	if err != nil || !bytes.Equal(got, []byte("rotated")) {
		t.Errorf("rotated credential not written back: %q %v", got, err)
	}
}

// DHF-TEST: keel/requirement-238
func TestSanitizerTextAndNonJSONLines(t *testing.T) {
	s := NewSanitizer("agy", []Literal{{Value: "/srv/box", Placeholder: "<home>"}, {Value: "", Placeholder: "<ignored>"}})
	out := string(s.Sanitize([]byte("plain /srv/box/x 0123abcd-0000-1111-2222-333344445555\r\n[not json\n{\"event\":\"x\",\"n\":1.50,\"b\":true,\"z\":null,\"a\":[{\"id\":\"q\"}]}\n")))
	want := "plain <home>/x <id>\r\n[not json\n{\"event\":\"x\",\"n\":1.50,\"b\":true,\"z\":null,\"a\":[{\"id\":\"<id>\"}]}\n"
	if out != want {
		t.Errorf("got  %q\nwant %q", out, want)
	}
}

// The operator's own CLI refreshes the operator credential during the
// recording: the newer operator file is kept, whether or not the CLI also
// rotated the sandbox copy.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1181)
func TestRecordKeepsNewerOperatorCredential(t *testing.T) {
	for name, rotate := range map[string]string{
		"sandbox unchanged": "",
		"sandbox rotated":   `printf rotated > "$CLAUDE_CONFIG_DIR/.credentials.json"` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			home := opHome(t)
			opCred := filepath.Join(home, ".claude", ".credentials.json")
			fake := writeFake(t, "printf newer > '"+opCred+"'\n"+rotate+`echo '{"type":"result"}'`+"\n")
			rec := &Recorder{Root: t.TempDir(), Bin: fake, CredentialHome: home, ReviewedBy: "agent:test"}
			if err := rec.Record(context.Background(), "claude", "success"); err != nil {
				t.Fatalf("Record: %v", err)
			}
			if got, err := os.ReadFile(opCred); err != nil || string(got) != "newer" {
				t.Errorf("operator credential = %q %v, want the newer operator file", got, err)
			}
		})
	}
}

// A credential the CLI rotated is written back also when the recording
// fails after the run.
//
// DHF-TEST: keel/requirement-238 (keel/ac-1181)
func TestRecordWritesBackRotatedCredentialOnError(t *testing.T) {
	home := opHome(t)
	fake := writeFake(t, `printf rotated > "$CLAUDE_CONFIG_DIR/.credentials.json"
echo '{"type":"result"}'
exit 0
`)
	rec := &Recorder{Root: t.TempDir(), Bin: fake, CredentialHome: home, ReviewedBy: "agent:test"}
	// No tool is ever in flight, so the interrupt case fails after the run.
	if err := rec.Record(context.Background(), "claude", "interrupt"); err == nil {
		t.Fatal("interrupt case without a tool in flight succeeded")
	}
	if got, err := os.ReadFile(filepath.Join(home, ".claude", ".credentials.json")); err != nil || string(got) != "rotated" {
		t.Errorf("operator credential = %q %v, want the rotated credential", got, err)
	}
}

// The child exits after its first response while steps remain: the recorder
// fails instead of blocking on the next request write.
//
// DHF-TEST: keel/requirement-238
func TestRecordExchangeChildExitsBetweenSteps(t *testing.T) {
	fake := writeFake(t, `read line
echo '{"id":1,"result":{}}'
exit 0
`)
	rec := &Recorder{Root: t.TempDir(), Bin: fake, CredentialHome: opHome(t), ReviewedBy: "agent:test"}
	result := make(chan error, 1)
	go func() { result <- rec.Record(context.Background(), "codex", "preflight") }()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("exchange with an exited child succeeded")
		}
		// Step 1 was answered before the exit; only a later step may fail.
		if strings.Contains(err.Error(), "request 1") {
			t.Fatalf("step 1 failed although the child answered it: %v", err)
		}
		if !strings.Contains(err.Error(), "write request") && !strings.Contains(err.Error(), "request 2") {
			t.Fatalf("error does not name the step after the exit: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Record blocked after the child exited")
	}
}

// TestAwaitResponseReturnsQueuedResponseAfterExit: a CLI that answers the
// awaited request and then exits leaves the id queued and done closed at
// the same time. The queued answer wins every time.
// DHF-TEST: keel/requirement-238
func TestAwaitResponseReturnsQueuedResponseAfterExit(t *testing.T) {
	done := make(chan struct{})
	close(done)
	for i := 0; i < 500; i++ {
		responses := make(chan string, 4)
		responses <- "0"
		responses <- "1"
		if err := awaitResponse(responses, "1", done); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	responses := make(chan string, 4)
	responses <- "0"
	if err := awaitResponse(responses, "1", done); err == nil || !strings.Contains(err.Error(), "request 1") {
		t.Fatalf("missing response after exit: err = %v, want the exited error naming request 1", err)
	}
}
