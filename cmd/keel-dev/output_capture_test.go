package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-205 (keel/ac-941)
func TestLineLogWriterRedactsCredentialsAcrossCutoff(t *testing.T) {
	for _, end := range []string{"newline", "flush"} {
		for _, credential := range []string{
			" postgres://u:secret",
			" https://ghp_secret",
			" https://secret",
		} {
			t.Run(end+credential, func(t *testing.T) {
				var console bytes.Buffer
				dir := t.TempDir()
				logger, err := logging.New(logging.Config{
					Service: "line-redaction", Console: logging.ConsoleJSON,
					ConsoleLevel: slog.LevelDebug, ConsoleWriter: &console,
					TextDir: dir, JSONLDir: dir,
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = logger.Close() })
				w := newLineLogWriter(logger.Slog(), "probe", "stdout")
				line := strings.Repeat("x", 65536-len(credential)) + credential + "tail@host"
				for start := 0; start < len(line); start += 4096 {
					chunk := line[start:min(start+4096, len(line))]
					if n, err := w.Write([]byte(chunk)); n != len(chunk) || err != nil {
						t.Fatalf("Write = %d, %v", n, err)
					}
					if w.buf.Len() > 65536 || w.buf.Cap() > 65536 {
						t.Fatal("unfinished line exceeded 64 KiB")
					}
				}
				if end == "newline" {
					_, _ = w.Write([]byte("\n"))
				} else {
					w.Flush()
				}
				w.Flush()
				_, _ = w.Write([]byte("ordinary output\r\n"))
				if err := logger.Close(); err != nil {
					t.Fatal(err)
				}
				sinks := map[string]string{"console": console.String()}
				for _, path := range []string{logger.TextLogPath(), logger.RunLogPath()} {
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					sinks[path] = string(data)
				}
				for name, output := range sinks {
					if strings.Contains(output, "secret") {
						t.Errorf("%s exposed the retained credential fragment", name)
					}
					if !strings.Contains(output, "[REDACTED:overlong]") || !strings.Contains(output, "truncated_bytes") || !strings.Contains(output, "ordinary output") {
						t.Errorf("%s lost redaction, truncation metadata or ordinary output", name)
					}
				}
			})
		}
	}
}

// DHF-TEST: keel/requirement-205 (keel/ac-941)
func TestLineLogWriterBoundsUnfinishedLine(t *testing.T) {
	for _, end := range []string{"newline", "flush"} {
		t.Run(end, func(t *testing.T) {
			logger, records := testLogger("bounded-line")
			w := newLineLogWriter(logger, "probe", "stdout")
			chunk := strings.Repeat("x", 65510) + "ghp_" + strings.Repeat("A", 36) + strings.Repeat("x", 50)
			for range 1 {
				if n, err := w.Write([]byte(chunk)); n != len(chunk) || err != nil {
					t.Fatalf("Write = %d, %v", n, err)
				}
				if w.buf.Cap() > 64*1024 {
					t.Fatalf("unfinished line capacity %d exceeds 65536", w.buf.Cap())
				}
				if w.buf.Len() > 64*1024 {
					t.Fatalf("unfinished line holds %d bytes, want at most 65536", w.buf.Len())
				}
			}
			if end == "newline" {
				_, _ = w.Write([]byte("\n"))
			} else {
				w.Flush()
			}
			w.Flush()
			got := records.Records()
			if len(got) != 1 || got[0]["msg"] != "[REDACTED:overlong]" || got[0]["truncated_bytes"] != float64(65600) {
				t.Fatalf("want one overlong marker with 65600 truncated bytes; got %d records", len(got))
			}
			_, _ = w.Write([]byte("next\n"))
			got = records.Records()
			if len(got) != 2 || got[1]["msg"] != "next" || got[1]["truncated_bytes"] != nil {
				t.Fatal("truncation state leaked into next line")
			}
		})
	}
}

// DHF-TEST: keel/requirement-205 (keel/ac-942)
func TestRunStepCaptureLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		output   string
		overflow bool
	}{
		{"under", "small", false},
		{"overflow", strings.Repeat("x", 65), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			err := runStep(context.Background(), discardLogger(), t.TempDir(), step{
				name: "capture-limit", program: "sh", args: []string{"-c", "printf '%s' \"$1\"", "sh", tc.output},
				maxOutputBytes: 64,
				stdoutFails: func(got string) string {
					called = true
					if got != tc.output {
						t.Errorf("captured output = %q, want %q", got, tc.output)
					}
					return ""
				},
			})
			if tc.overflow {
				if !errors.Is(err, procexec.ErrOutputLimitExceeded) || called {
					t.Fatalf("overflow: err=%v callback=%v", err, called)
				}
			} else if err != nil || !called {
				t.Fatalf("under limit: err=%v callback=%v", err, called)
			}
		})
	}
}

// DHF-TEST: keel/requirement-205 (keel/ac-940)
func TestCallerCapturePreservesBinaryStreams(t *testing.T) {
	out, stderr, err := capture(context.Background(), discardLogger(), t.TempDir(), "sh", "-c", "printf 'out\\000\\r\\nlast'; printf 'err\\000\\r\\nend' >&2")
	if err != nil {
		t.Fatal(err)
	}
	if out != "out\x00\r\nlast" || stderr != "err\x00\r\nend" {
		t.Fatalf("streams changed: %q / %q", out, stderr)
	}
}
