package exec_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/log/logtest"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-211, keel/ac-995
func TestEnvironmentSecretSources(t *testing.T) {
	const raw = "canary-&/<> 7f3a9c"
	if os.Getenv("KEEL_SECRET_MATRIX") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestEnvironmentSecretSources$")
		cmd.Env = []string{"KEEL_SECRET_MATRIX=1", "API_TOKEN=" + raw}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	forms := []string{raw, url.QueryEscape(raw), url.PathEscape(raw)}
	for _, html := range []bool{false, true} {
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(html)
		if err := e.Encode(raw); err != nil {
			t.Fatal(err)
		}
		q := strings.TrimSpace(b.String())
		forms = append(forms, q[1:len(q)-1])
	}
	for _, prefix := range []string{"", "X", "XY"} {
		forms = append(forms, base64.StdEncoding.EncodeToString([]byte(prefix+raw+"ZZ")))
	}

	for _, source := range []string{"DB_PW", "API_TOKEN", "git", "stdin", "registered", "url", "invalid"} {
		for _, slogSurface := range []bool{false, true} {
			capture := logtest.NewCapture()
			l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: io.Discard, ConsoleVerbosity: slog.LevelDebug, Handlers: []slog.Handler{capture}})
			if err != nil {
				t.Fatal(err)
			}
			env := procexec.NewEnv()
			label := source
			var stdin io.Reader
			switch source {
			case "DB_PW":
				env.SetSecret(source, redact.NewSecret(raw))
			case "API_TOKEN":
				env.Inherit(source)
			case "git":
				env.SetGitCredential("https://h", "u", redact.NewSecret(raw))
				label = "KEEL_GIT_0_PASSWORD"
			case "stdin":
				stdin = redact.NewSecret(raw).Reader()
			case "registered":
				if err = l.RegisterSecret("db", redact.NewSecret(raw)); err != nil {
					t.Fatal(err)
				}
				env.SetSecret("DB_PW", redact.NewSecret(raw))
				label = "db"
			case "url":
				u, e := redact.ParseSecretURL("postgres://app:" + url.PathEscape(raw) + "@h/x")
				if e != nil {
					t.Fatal(e)
				}
				env.SetSecretURL("DB_URL", u)
				label = "DB_URL"
			case "invalid":
				env.SetSecret("A/B:c", redact.NewSecret(raw))
				label = "env"
			}
			engine := l.Redactor()
			req := procexec.Request{Program: "/bin/sh", Args: []string{"-c", "printf '%s\\n' \"$@\"; printf '%s\\n' \"$@\" >&2; exit 3", "stub"}, Env: env, Stdin: stdin, Logger: l}
			req.Args = append(req.Args, forms...)
			if slogSurface {
				req.Logger = l.Slog()
			}
			p, err := procexec.ProcessStart(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.Wait()
			if err == nil {
				t.Fatal("expected failure")
			}
			marker := "[REDACTED:" + label + "]"
			seen := map[string]bool{}
			for _, record := range capture.AllJSON() {
				b, _ := json.Marshal(record)
				text := string(b)
				for _, form := range forms {
					if strings.Contains(text, form) {
						t.Fatalf("%s leaked %s", source, form)
					}
				}
				for _, v := range record {
					if field, ok := v.(string); ok {
						for _, form := range forms {
							if strings.Contains(field, form) {
								t.Fatalf("%s field leaked %s", source, form)
							}
						}
					}
				}
				event, _ := record["event_type"].(string)
				if event != "" {
					seen[event] = true
					if !strings.Contains(text, marker) {
						t.Fatalf("%s %s missing %s: %s", source, event, marker, text)
					}
				}
			}
			for _, event := range []string{"process_start", "process_output", "process_output_tail", "process_end"} {
				if !seen[event] {
					t.Fatalf("missing %s", event)
				}
			}
			for _, form := range forms {
				if strings.Contains(err.Error(), form) {
					t.Fatal("error leaked")
				}
			}
			if l.Redactor() != engine {
				t.Fatal("logger engine replaced")
			}
			l.Close()
		}
	}
}
