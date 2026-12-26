package exec_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-210, keel/ac-965
func TestFamilyChildEngine(t *testing.T) {
	for _, form := range []string{"keel", "slog", "derived", "context", "foreign"} {
		t.Run(form, func(t *testing.T) {
			for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo} {
				var out bytes.Buffer
				e, err := redact.NewBuilder().AddSecret("c", secret.New("canary-7f3a9c")).Build()
				if err != nil {
					t.Fatal(err)
				}
				l, err := logging.New(logging.Config{Redactor: e, Console: logging.ConsoleJSON, ConsoleWriter: &out, ConsoleLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
				req := procexec.Request{Logger: l, Program: "sh", Args: []string{"-c", "printf '%s\\n' \"$1\"; printf '%s\\n' \"$1\" >&2; exit 3", "child", "canary-7f3a9c"}}
				switch form {
				case "slog":
					req.Logger = l.Slog()
				case "derived":
					req.Logger = l.Slog().With("k", "v")
				case "context":
					req.Logger = logging.FromContext(logging.WithLogger(context.Background(), l.Slog()))
				case "foreign":
					req.Logger = slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: level}))
					req.Args[3] = "Bearer synthetic.token"
				}
				p, err := procexec.Start(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = p.Wait(); err == nil {
					t.Fatal("missing child failure")
				}
				value, marker := "canary-7f3a9c", "[REDACTED:c]"
				if form == "foreign" {
					value = "synthetic.token"
					marker = "[REDACTED]"
				}
				counts := map[string]int{}
				for _, row := range strings.Split(strings.TrimSpace(out.String()), "\n") {
					var r map[string]any
					if err := json.Unmarshal([]byte(row), &r); err != nil {
						t.Fatal(err)
					}
					event, _ := r["event_type"].(string)
					switch event {
					case "process_start", "process_end":
						if !strings.Contains(r["command_line"].(string), marker) {
							t.Fatalf("unmasked lifecycle %s", event)
						}
						counts[event]++
					case "process_output", "process_output_tail":
						expected := marker
						if form == "foreign" {
							expected = "Bearer " + marker
						}
						if r["data"] != expected {
							t.Fatalf("unmasked output %s", event)
						}
						counts[event+":"+r["stream"].(string)]++
					}
				}
				for _, event := range []string{"process_start", "process_end", "process_output_tail:stdout", "process_output_tail:stderr"} {
					if counts[event] != 1 {
						t.Fatalf("event %s count %d", event, counts[event])
					}
				}
				for _, stream := range []string{"stdout", "stderr"} {
					want := 0
					if level == slog.LevelDebug {
						want = 1
					}
					if counts["process_output:"+stream] != want {
						t.Fatal("enabled line count")
					}
				}
				if strings.Contains(out.String(), value) || !strings.Contains(out.String(), marker) {
					t.Fatalf("child records not masked for %s", form)
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-210, keel/ac-989
func TestFamilyRunningChild(t *testing.T) {
	var out bytes.Buffer
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &out, ConsoleLevel: slog.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	input, send := io.Pipe()
	defer input.Close()
	defer send.Close()
	ready := make(chan struct{}, 1)
	p, err := procexec.Start(context.Background(), procexec.Request{Logger: l.Slog(), Program: "sh", Args: []string{"-c", "printf 'canary-7f3a9c\ncanary-'; read signal; printf '7f3a9c\n'; exit 3"}, Stdin: input, Stdout: readyWriter{ready: ready}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not reach barrier")
	}
	if err = l.RegisterSecret("late", secret.New("canary-7f3a9c")); err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(send, "go\n"); err != nil {
		t.Fatal(err)
	}
	send.Close()
	if _, err = p.Wait(); err == nil {
		t.Fatal("missing child failure")
	}
	var lines, tails int
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var r map[string]any
		if err = json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r["event_type"] == "process_output" {
			lines++
			if lines == 2 && r["data"] != "[REDACTED:late]" {
				t.Fatal("buffered line used stale engine")
			}
		}
		if r["event_type"] == "process_output_tail" {
			tails++
			if r["data"] != "[REDACTED:late]" {
				t.Fatal("tail used stale engine")
			}
		}
	}
	if lines != 2 || tails != 2 {
		t.Fatalf("line/tail counts %d/%d", lines, tails)
	}
}

type readyWriter struct{ ready chan struct{} }

func (w readyWriter) Write(p []byte) (int, error) {
	select {
	case w.ready <- struct{}{}:
	default:
	}
	return len(p), nil
}

// DHF-TEST: keel/requirement-210, keel/ac-966, keel/requirement-81, keel/ac-889
func TestFamilyOverlongChild(t *testing.T) {
	for _, end := range []string{"\n", "\r\n", ""} {
		for _, size := range []int{65536, 65600} {
			var out bytes.Buffer
			l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &out, ConsoleLevel: slog.LevelDebug})
			if err != nil {
				t.Fatal(err)
			}
			line := strings.Repeat("x", size)
			if size > 65536 {
				line = strings.Repeat("x", 65510) + "ghp_" + strings.Repeat("A", 36) + strings.Repeat("x", 50)
			}
			calls := 0
			p, err := procexec.Start(context.Background(), procexec.Request{Logger: l, Program: "sh", Args: []string{"-c", "cat; exit 3"}, Stdin: strings.NewReader(line + end), Classify: func(_, _ string) procexec.LineClass { calls++; return procexec.LineClass{} }})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.Wait(); err == nil {
				t.Fatal("missing failure")
			}
			l.Close()
			seen := 0
			for _, row := range strings.Split(strings.TrimSpace(out.String()), "\n") {
				var r map[string]any
				if err = json.Unmarshal([]byte(row), &r); err != nil {
					t.Fatal(err)
				}
				if r["event_type"] != "process_output" && r["event_type"] != "process_output_tail" {
					continue
				}
				seen++
				if size > 65536 {
					if r["data"] != "[REDACTED:overlong]" || r["truncated_bytes"] != float64(65600) {
						t.Fatalf("overlong record has data length %d and truncated_bytes %v", len(r["data"].(string)), r["truncated_bytes"])
					}
				} else if r["event_type"] == "process_output" && (r["data"] != line || r["truncated_bytes"] != nil) {
					t.Fatal("boundary line changed")
				}
			}
			if seen != 2 || (size > 65536 && calls != 0) || (size == 65536 && calls != 1) {
				t.Fatalf("records/calls %d/%d", seen, calls)
			}
		}
	}
}

// DHF-TEST: keel/requirement-210, keel/ac-966
func TestFamilyChildBlankAfterCRLF(t *testing.T) {
	var out bytes.Buffer
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &out, ConsoleLevel: slog.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p, err := procexec.Start(context.Background(), procexec.Request{Logger: l, Program: "sh", Args: []string{"-c", "printf 'first\\r\\n\\nlast\\n'"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"first", "last"} {
		if !strings.Contains(out.String(), `"data":"`+value+`"`) {
			t.Fatalf("missing line %s", value)
		}
	}
}

// DHF-TEST: keel/requirement-210, keel/ac-989
func TestFamilyLateRegistrationAcrossTailCut(t *testing.T) {
	var out bytes.Buffer
	l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &out, ConsoleLevel: slog.LevelDebug})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	input, send := io.Pipe()
	defer input.Close()
	defer send.Close()
	ready := make(chan struct{}, 1)
	p, err := procexec.Start(context.Background(), procexec.Request{Logger: l.Slog(), Program: "sh", Args: []string{"-c", "cat; exit 3"}, Stdin: input, Stdout: readyWriter{ready: ready}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(send, strings.Repeat("x", 4090)+"canary-7f3a9c\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not reach barrier")
	}
	if err = l.RegisterSecret("late", secret.New("canary-7f3a9c")); err != nil {
		t.Fatal(err)
	}
	send.Close()
	if _, err = p.Wait(); err == nil {
		t.Fatal("missing child failure")
	}
	var lines, tails int
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var r map[string]any
		if err = json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r["event_type"] == "process_output" {
			lines++
		}
		if r["event_type"] == "process_output_tail" {
			tails++
			if r["data"] != "[REDACTED:truncated]" {
				t.Fatal("tail used stale engine")
			}
		}
	}
	if lines != 1 || tails != 1 {
		t.Fatalf("line/tail counts %d/%d", lines, tails)
	}
}
