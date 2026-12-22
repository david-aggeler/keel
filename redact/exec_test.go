package redact_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/log/logtest"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-206, keel/ac-1031, keel/ac-946
func TestExecJSONDataMatchesOrdinaryString(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"html", "got <nil> && a->b", "got <nil> && a->b"},
		{"secret", ("g" + "o" + "t" + " " + "<" + "n" + "i" + "l" + ">" + " " + "&" + "&" + " " + "a" + "-" + ">" + "b" + " " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c" + "." + "t" + "o" + "k" + "e" + "n"), "got <nil> && a->b Bearer [REDACTED]"},
		{"escaping", "got <nil> && a->b \"quoted\" \\path\t日本語\u2028end", "got <nil> && a->b \"quoted\" \\path\t日本語\u2028end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var console bytes.Buffer
			logger, err := logging.New(logging.Config{
				Console: logging.ConsoleJSON, Writer: &console,
				ConsoleVerbosity: slog.LevelDebug, JSONLDir: t.TempDir(),
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := logger.Close(); err != nil {
					t.Error(err)
				}
			})
			var calls atomic.Int64
			restore := redact.ObserveForTest(redact.Default(), func(s string) {
				if s == tc.input || s == tc.want {
					calls.Add(1)
				}
			})
			defer restore()
			p, err := procexec.ProcessStart(context.Background(), procexec.Request{
				Logger: logger, Program: "sh", Args: []string{"-c", "cat; exit 7"},
				Stdin: strings.NewReader(tc.input + "\n"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Wait(); err == nil {
				t.Fatal("expected child failure")
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("line engine invocations = %d, want 2", got)
			}
			logger.Info("ordinary string", "event_type", "ordinary", "data", tc.want)
			file, err := os.ReadFile(logger.JSONLLogPath())
			if err != nil {
				t.Fatal(err)
			}
			for sink, output := range map[string][]byte{"console": console.Bytes(), "jsonl": file} {
				values := make(map[string][]json.RawMessage)
				for _, line := range bytes.Split(bytes.TrimSpace(output), []byte{'\n'}) {
					var record struct {
						Event string          `json:"event_type"`
						Data  json.RawMessage `json:"data"`
					}
					if err := json.Unmarshal(line, &record); err != nil {
						t.Fatal(err)
					}
					values[record.Event] = append(values[record.Event], record.Data)
				}
				ordinary := values["ordinary"]
				if len(ordinary) != 1 || !bytes.Contains(ordinary[0], []byte("got <nil> && a->b")) {
					t.Fatalf("%s ordinary string encoding = %s", sink, ordinary)
				}
				var decoded string
				if err := json.Unmarshal(ordinary[0], &decoded); err != nil || decoded != tc.want {
					t.Fatalf("%s ordinary data = %q, %v", sink, decoded, err)
				}
				for _, event := range []string{"process_output", "process_output_tail"} {
					got := values[event]
					if len(got) != 1 || !bytes.Equal(got[0], ordinary[0]) {
						t.Errorf("%s %s raw data = %s, want %s", sink, event, got, ordinary[0])
					}
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-206, keel/ac-946
func TestExecRedactsEachObservedLineOnce(t *testing.T) {
	const line = ("l" + "i" + "n" + "e" + "-" + "c" + "o" + "u" + "n" + "t" + "e" + "r" + "-" + "s" + "e" + "n" + "t" + "i" + "n" + "e" + "l" + " " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c" + "." + "t" + "o" + "k" + "e" + "n")
	for _, mode := range []logging.Console{logging.ConsoleJSON, logging.ConsolePlain, logging.ConsoleSparseAI} {
		t.Run(string(mode), func(t *testing.T) {
			var calls atomic.Int64
			restore := redact.ObserveForTest(redact.Default(), func(s string) {
				if strings.Contains(s, "line-counter-sentinel") {
					calls.Add(1)
				}
			})
			defer restore()
			var dst bytes.Buffer
			capture := logtest.NewCapture()
			logger, err := logging.New(logging.Config{Console: mode, Writer: &dst, ConsoleVerbosity: slog.LevelDebug, Handlers: []slog.Handler{capture}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := logger.Close(); err != nil {
					t.Error(err)
				}
			}()
			p, err := procexec.ProcessStart(context.Background(), procexec.Request{Logger: logger, Program: "sh", Args: []string{"-c", "cat"}, Stdin: strings.NewReader(line + "\n")})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Wait(); err != nil {
				t.Fatal(err)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("line engine invocations = %d, want 1", got)
			}
			if strings.Contains(dst.String(), "synthetic.token") || !strings.Contains(dst.String(), "Bearer [REDACTED]") {
				t.Fatalf("sink: %s", dst.String())
			}
			var found bool
			for _, rec := range capture.AllJSON() {
				if rec["event_type"] == "process_output" {
					found = true
					if rec["data"] != "line-counter-sentinel Bearer [REDACTED]" {
						t.Fatalf("injected sink = %#v", rec)
					}
				}
			}
			if !found {
				t.Fatal("missing injected line record")
			}
		})
	}
}

type stringDataCapture struct {
	mu   sync.Mutex
	data map[string][]slog.Value
}

func (*stringDataCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *stringDataCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var event string
	var data slog.Value
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "event_type":
			event = a.Value.String()
		case "data":
			data = a.Value
		}
		return true
	})
	if event == "process_output" || event == "process_output_tail" {
		c.data[event] = append(c.data[event], data)
	}
	return nil
}
func (c *stringDataCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *stringDataCapture) WithGroup(string) slog.Handler      { return c }

// DHF-TEST: keel/requirement-206, keel/ac-946
func TestExecCustomHandlersReceiveStringData(t *testing.T) {
	for _, kind := range []string{"slog", "keel", "keel-slog", "keel-slog-derived", "keel-zero", "keel-zero-with", "keel-zero-group"} {
		t.Run(kind, func(t *testing.T) {
			capture := &stringDataCapture{data: make(map[string][]slog.Value)}
			logger := slog.New(capture)
			var request procexec.Request
			if kind == "slog" {
				request.Logger = logger
			} else if strings.HasPrefix(kind, "keel-zero") {
				previous := slog.Default()
				slog.SetDefault(logger)
				t.Cleanup(func() { slog.SetDefault(previous) })
				keel := &logging.Logger{}
				switch kind {
				case "keel-zero-with":
					keel = keel.With("caller", "test")
				case "keel-zero-group":
					keel = keel.WithGroup("child")
				}
				request.Logger = keel
			} else {
				keel, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: &bytes.Buffer{}, ConsoleVerbosity: slog.LevelDebug, Handlers: []slog.Handler{capture}})
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := keel.Close(); err != nil {
						t.Error(err)
					}
				}()
				switch kind {
				case "keel":
					request.Logger = keel
				case "keel-slog":
					request.Logger = keel.Slog()
				case "keel-slog-derived":
					request.Logger = keel.Slog().With("caller", "test").WithGroup("child")
				}
			}
			var calls atomic.Int64
			restore := redact.ObserveForTest(redact.Default(), func(s string) {
				if strings.Contains(s, "string-data-sentinel") {
					calls.Add(1)
				}
			})
			defer restore()
			request.Program = "sh"
			request.Args = []string{"-c", "cat; exit 7"}
			request.Stdin = strings.NewReader(("s" + "t" + "r" + "i" + "n" + "g" + "-" + "d" + "a" + "t" + "a" + "-" + "s" + "e" + "n" + "t" + "i" + "n" + "e" + "l" + " " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c" + "." + "t" + "o" + "k" + "e" + "n" + "\n"))
			p, err := procexec.ProcessStart(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Wait(); err == nil {
				t.Fatal("expected child failure")
			}
			for _, event := range []string{"process_output", "process_output_tail"} {
				values := capture.data[event]
				if len(values) != 1 {
					t.Fatalf("%s values = %v, want one", event, values)
				}
				if values[0].Kind() != slog.KindString {
					t.Fatalf("%s data kind = %s, want String", event, values[0].Kind())
				}
				if got, ok := values[0].Any().(string); !ok || got != "string-data-sentinel Bearer [REDACTED]" {
					t.Fatalf("%s data = %#v", event, values[0].Any())
				}
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("line engine invocations = %d, want 2", got)
			}
		})
	}
}

// DHF-TEST: keel/requirement-206, keel/ac-946
func TestExecWithoutLoggerSkipsLineRedaction(t *testing.T) {
	const line = ("u" + "n" + "s" + "e" + "e" + "n" + "-" + "c" + "o" + "u" + "n" + "t" + "e" + "r" + "-" + "s" + "e" + "n" + "t" + "i" + "n" + "e" + "l" + " " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c" + "." + "t" + "o" + "k" + "e" + "n")
	var calls atomic.Int64
	restore := redact.ObserveForTest(redact.Default(), func(s string) {
		if strings.Contains(s, "unseen-counter-sentinel") {
			calls.Add(1)
		}
	})
	defer restore()
	var raw bytes.Buffer
	p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", "cat"}, Stdin: strings.NewReader(line + "\n"), Stdout: &raw})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Wait(); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatalf("unseen line engine invocations = %d", calls.Load())
	}
	if raw.String() != line+"\n" {
		t.Fatal("raw delivery changed")
	}
}

type levelCapture struct {
	mu   sync.Mutex
	tail string
}

func (*levelCapture) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}
func (c *levelCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Message == "process output tail" {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "data" {
				c.tail = a.Value.String()
			}
			return true
		})
	}
	return nil
}
func (c *levelCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *levelCapture) WithGroup(string) slog.Handler      { return c }

type enabledLogger struct {
	*slog.Logger
	calls atomic.Int64
}

func (l *enabledLogger) Log(ctx context.Context, level slog.Level, message string, args ...any) {
	if message == "process output" {
		l.calls.Add(1)
	}
	l.Logger.Log(ctx, level, message, args...)
}

// DHF-TEST: keel/requirement-206, keel/ac-946
func TestExecDisabledLineRedactsBeforeFailureTailCut(t *testing.T) {
	// The registered value begins before byte 4096 and ends after it.
	line := "tail-counter-sentinel " + strings.Repeat("x", 4060) + " Bearer " + strings.Repeat("a", 100)
	var calls atomic.Int64
	restore := redact.ObserveForTest(redact.Default(), func(s string) {
		if strings.Contains(s, "tail-counter-sentinel") {
			calls.Add(1)
		}
	})
	defer restore()
	capture := &levelCapture{}
	logger := &enabledLogger{Logger: slog.New(capture)}
	p, err := procexec.ProcessStart(context.Background(), procexec.Request{Logger: logger, Program: "sh", Args: []string{"-c", "cat; exit 7"}, Stdin: strings.NewReader(line + "\n")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Wait(); err == nil {
		t.Fatal("expected child failure")
	}
	if calls.Load() != 2 {
		t.Fatalf("disabled line engine invocations = %d", calls.Load())
	}
	if logger.calls.Load() != 0 {
		t.Fatalf("built %d disabled line records", logger.calls.Load())
	}
	if capture.tail == "" || strings.Contains(capture.tail, ("B"+"e"+"a"+"r"+"e"+"r"+" "+"a")) || strings.Contains(capture.tail, strings.Repeat("a", 8)) {
		t.Fatalf("unsafe tail %q", capture.tail)
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-977
func TestExecPrivateKeysStayWithinChildStream(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "enabled", false: "disabled"}[enabled], func(t *testing.T) {
			capture := logtest.NewCapture()
			level := slog.LevelDebug
			if !enabled {
				level = slog.LevelInfo
			}
			logger, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: &bytes.Buffer{}, ConsoleVerbosity: level, Handlers: []slog.Handler{thresholdHandler{Handler: capture, minimum: level}}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := logger.Close(); err != nil {
					t.Error(err)
				}
			}()
			block := ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n") + strings.Repeat("A", 64) + "\n\n" + strings.Repeat("B", 80) + "\n-----END PRIVATE KEY-----\nbuild finished: 3 files\n"
			for _, input := range []string{block, ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "A" + "A" + "A" + "A" + "\n"), "next run text\n"} {
				p, err := procexec.ProcessStart(context.Background(), procexec.Request{Logger: logger, Program: "sh", Args: []string{"-c", "cat; printf 'other stream text\\n' >&2; exit 3"}, Stdin: strings.NewReader(input)})
				if err != nil {
					t.Fatal(err)
				}
				if result, err := p.Wait(); err == nil || result.ExitCode != 3 {
					t.Fatalf("child result: %+v, %v", result, err)
				}
			}
			var markers, finished, other, next, records int
			for _, rec := range capture.AllJSON() {
				if rec["event_type"] != "process_output" && rec["event_type"] != "process_output_tail" {
					continue
				}
				data, _ := rec["data"].(string)
				if rec["event_type"] == "process_output" {
					records++
				}
				if strings.Contains(data, "AAAA") || strings.Contains(data, "BBBB") || strings.Contains(data, "PRIVATE KEY-----") {
					t.Errorf("leaked child line %q", data)
				}
				switch data {
				case "[REDACTED:private_key]":
					markers++
				case "build finished: 3 files":
					finished++
				case "other stream text":
					other++
				case "next run text":
					next++
				}
			}
			if markers == 0 || finished == 0 || other == 0 || next == 0 {
				t.Fatalf("missing output: markers=%d finished=%d other=%d next=%d", markers, finished, other, next)
			}
			if !enabled && records != 0 {
				t.Fatalf("disabled output built %d line records", records)
			}
		})
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-977
func TestExecPrivateKeyLineMatrix(t *testing.T) {
	for _, width := range []int{64, 80} {
		for _, ending := range []string{"\n", "\r\n"} {
			for _, indent := range []string{"", "  ", strings.Repeat(" ", 65536)} {
				for _, headers := range []bool{false, true} {
					for _, enabled := range []bool{false, true} {
						name := fmt.Sprintf("width=%d/crlf=%t/indent=%d/headers=%t/enabled=%t", width, ending == "\r\n", len(indent), headers, enabled)
						t.Run(name, func(t *testing.T) {
							lines := []string{("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "R" + "S" + "A" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-")}
							if headers {
								lines = append(lines, "Proc-Type: 4,ENCRYPTED", "DEK-Info: synthetic", "")
							}
							lines = append(lines, strings.Repeat("A", width), strings.Repeat("B", width), "-----END RSA PRIVATE KEY-----")
							var input strings.Builder
							var want []string
							for _, line := range lines {
								input.WriteString(indent + line + ending)
								// Empty and whitespace-only child lines produce no record.
								if line != "" {
									marker := "[REDACTED:private_key]"
									if len(indent)+len(line) > 65536 {
										marker = "[REDACTED:overlong]"
									}
									want = append(want, marker)
								}
							}
							input.WriteString("build finished: 3 files" + ending)
							want = append(want, "build finished: 3 files")
							capture := logtest.NewCapture()
							level := slog.LevelInfo
							if enabled {
								level = slog.LevelDebug
							}
							logger, err := logging.New(logging.Config{Console: logging.ConsoleJSON, Writer: &bytes.Buffer{}, ConsoleVerbosity: level, Handlers: []slog.Handler{thresholdHandler{Handler: capture, minimum: level}}})
							if err != nil {
								t.Fatal(err)
							}
							t.Cleanup(func() {
								if err := logger.Close(); err != nil {
									t.Error(err)
								}
							})
							p, err := procexec.ProcessStart(context.Background(), procexec.Request{Logger: logger, Program: "sh", Args: []string{"-c", "cat; exit 3"}, Stdin: strings.NewReader(input.String())})
							if err != nil {
								t.Fatal(err)
							}
							if result, err := p.Wait(); err == nil || result.ExitCode != 3 {
								t.Fatalf("child result: %+v, %v", result, err)
							}
							var records, tails []string
							for _, rec := range capture.AllJSON() {
								data, _ := rec["data"].(string)
								switch rec["event_type"] {
								case "process_output":
									records = append(records, data)
								case "process_output_tail":
									tails = append(tails, data)
								}
							}
							if !slices.Equal(tails, want) {
								t.Fatalf("tail = %q, want %q", tails, want)
							}
							if enabled {
								if !slices.Equal(records, want) {
									t.Fatalf("records = %q, want %q", records, want)
								}
							} else if len(records) != 0 {
								t.Fatalf("disabled records = %q", records)
							}
						})
					}
				}
			}
		}
	}
}

type thresholdHandler struct {
	slog.Handler
	minimum slog.Level
}

func (h thresholdHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.minimum && h.Handler.Enabled(ctx, level)
}
func (h thresholdHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return thresholdHandler{Handler: h.Handler.WithAttrs(attrs), minimum: h.minimum}
}
func (h thresholdHandler) WithGroup(group string) slog.Handler {
	return thresholdHandler{Handler: h.Handler.WithGroup(group), minimum: h.minimum}
}
