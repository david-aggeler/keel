package exec_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/log/logtest"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-211, keel/ac-996
func TestEnvironmentWarnings(t *testing.T) {
	for _, tc := range []struct {
		value, reason string
		stdin         bool
	}{
		{"1234567", "too_short", false}, {"long\nvalue", "multiline", false}, {strings.Repeat("x", 4097), "too_long", false}, {"public-canary", "public_default", false}, {"long\nvalue", "multiline", true},
	} {
		for _, enabled := range []bool{true, false} {
			capture := logtest.NewCapture()
			engine, err := redact.NewBuilder().ExcludePublicDefaults("public-canary").Build()
			if err != nil {
				t.Fatal(err)
			}
			l, err := logging.New(logging.Config{Redactor: engine, Console: logging.ConsoleJSON, Writer: io.Discard, ConsoleVerbosity: slog.LevelDebug, Handlers: []slog.Handler{capture}})
			if err != nil {
				t.Fatal(err)
			}
			req := procexec.Request{Program: "/bin/true", Env: procexec.NewEnv().Set("B", "vb").SetSecret("A", redact.NewSecret(tc.value))}
			label := "A"
			if tc.stdin {
				req.Env = procexec.NewEnv()
				req.Stdin = redact.NewSecret(tc.value).Reader()
				label = "stdin"
			}
			if enabled {
				req.Logger = l
			}
			p, err := procexec.ProcessStart(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.Wait(); err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, r := range capture.AllJSON() {
				if r["msg"] == "process secret not masked" {
					count++
					if r["label"] != label || r["reason"] != tc.reason || r["level"] != "WARN" || r["process_id"] == nil {
						t.Fatalf("wrong warning: %v", r)
					}
				}
			}
			want := 0
			if enabled {
				want = 1
			}
			if count != want {
				t.Fatalf("%s warnings: %d want %d", tc.reason, count, want)
			}
			if !enabled && len(capture.AllJSON()) != 0 {
				t.Fatal("record without logger")
			}
			l.Close()
		}
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-996
func TestEnvironmentDebugNames(t *testing.T) {
	capture := logtest.NewCapture()
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: io.Discard, ConsoleVerbosity: slog.LevelDebug, Handlers: []slog.Handler{capture}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "/bin/true", Env: procexec.NewEnv().Set("B", "vb").SetSecret("A", redact.NewSecret("canary-7f3a9c")), Logger: l})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Wait(); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, r := range capture.AllJSON() {
		if r["msg"] != "process environment" {
			continue
		}
		count++
		if r["level"] != "DEBUG" || r["process_id"] == nil {
			t.Fatalf("invalid metadata: %v", r)
		}
		names, ok := r["names"].([]interface{})
		if !ok || len(names) != 2 || names[0] != "A" || names[1] != "B" {
			t.Fatalf("invalid names: %v", r)
		}
		for _, v := range r {
			if strings.Contains(fmt.Sprint(v), "vb") || strings.Contains(fmt.Sprint(v), "canary-7f3a9c") {
				t.Fatal("environment value in debug record")
			}
		}
	}
	if count != 1 {
		t.Fatalf("environment records: %d", count)
	}
}
