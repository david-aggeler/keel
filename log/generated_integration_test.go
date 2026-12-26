package log_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/internal/redactdata"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/redact/redacttest"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-216 keel/ac-1002 keel/ac-1006 keel/ac-1061
func TestGeneratedChild(t *testing.T) {
	mode := os.Getenv("KEEL_FIXTURE_CHILD")
	if mode == "" {
		return
	}
	d, err := redactdata.Generate(356)
	if err != nil {
		os.Exit(2)
	}
	switch mode {
	case "dual":
		var wg sync.WaitGroup
		for _, line := range d.ChildLines {
			if line.Name == "boundary/stdout" || line.Name == "boundary/stderr" {
				wg.Add(1)
				go func(line redactdata.ChildLine) {
					defer wg.Done()
					var w io.Writer = os.Stdout
					if line.Stream == "stderr" {
						w = os.Stderr
					}
					for _, part := range line.Writes {
						if _, err := w.Write(part); err != nil {
							os.Exit(5)
						}
					}
				}(line)
			}
		}
		wg.Wait()
	case "emit":
		values := []string{d.Registered[0].Value, d.Registered[1].Value}
		if redacttest.WriteVariants(os.Stdout, values) != nil || redacttest.WriteVariants(os.Stderr, values) != nil {
			os.Exit(3)
		}
	case "lines", "all":
		writeLine := func(line redactdata.ChildLine) {
			var w io.Writer = os.Stdout
			if mode == "lines" && line.Stream == "stderr" {
				w = os.Stderr
			}
			for _, part := range line.Writes {
				if _, err := w.Write(part); err != nil {
					os.Exit(5)
				}
			}
		}
		for _, line := range d.ChildLines {
			if mode == "lines" && (line.Name == "boundary/stdout" || line.Name == "boundary/stderr" || line.Name == "boundary/no_final_newline") {
				continue
			}
			writeLine(line)
		}
		if mode == "lines" {
			for _, line := range d.ChildLines {
				if line.Name == "boundary/no_final_newline" {
					writeLine(line)
				}
			}
		}
	default:
		os.Exit(4)
	}
	os.Exit(0)
}

// DHF-TEST: keel/requirement-216 keel/ac-1002 keel/ac-1006 keel/ac-1008 keel/ac-1061
func TestGeneratedRealSinks(t *testing.T) {
	d, err := redactdata.Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	b := redact.NewBuilder()
	for _, v := range d.Registered {
		b.AddSecret(v.Label, secret.New(v.Value))
	}
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, useSlog := range []bool{false, true} {
		t.Run(fmt.Sprint(useSlog), func(t *testing.T) {
			dir := t.TempDir()
			consolePath := filepath.Join(dir, "console")
			console, err := os.Create(consolePath)
			if err != nil {
				t.Fatal(err)
			}
			logger, err := logging.New(logging.Config{Service: "keel-dev", Redactor: e, Console: logging.ConsoleJSON, ConsoleWriter: console, TextDir: dir, JSONLDir: dir, ConsoleLevel: slog.LevelDebug})
			if err != nil {
				t.Fatal(err)
			}
			for i, r := range d.Records {
				attrs := append([]slog.Attr{}, r.Attributes...)
				attrs = append(attrs, slog.Int("fixture_index", i))
				if useSlog {
					logger.Slog().LogAttrs(context.Background(), slog.LevelInfo, r.Message, attrs...)
				} else {
					args := make([]any, len(attrs))
					for j, a := range attrs {
						args[j] = a
					}
					logger.Info(r.Message, args...)
				}
			}
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			modes := []string{"emit", "dual", "lines"}
			rawPath := filepath.Join(dir, "raw-child")
			rawFile, err := os.Create(rawPath)
			if err != nil {
				t.Fatal(err)
			}
			starts := 0
			t.Cleanup(func() {
				if starts > 3 {
					t.Errorf("stub child starts %d exceed bound 3", starts)
				}
			})
			for _, mode := range modes {
				starts++
				env := procexec.NewEnv().InheritAll().Set("KEEL_FIXTURE_CHILD", mode).Set("GORACE", "atexit_sleep_ms=0")
				req := procexec.Request{Program: binary, Args: []string{"-test.run=^TestGeneratedChild$"}, Env: env, Logger: logger, Stdout: rawFile, Stderr: rawFile}
				if useSlog {
					req.Logger = logger.Slog()
				}
				child, err := procexec.Start(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := child.Wait(); err != nil {
					t.Fatal(err)
				}
				if mode == "emit" {
					// This file contains only Emit output at this point.
					emitValues := []string{d.Registered[0].Value, d.Registered[1].Value}
					hits, err := redacttest.Sweep([]string{rawPath}, emitValues)
					if err != nil {
						t.Fatal(err)
					}
					for i, value := range emitValues {
						for _, variant := range redacttest.Variants(value) {
							found := false
							for _, hit := range hits {
								if hit.ValueIndex == i && hit.Encoding == variant.Encoding {
									found = true
								}
							}
							if !found {
								t.Errorf("raw Emit missing value %d encoding %s", i, variant.Encoding)
							}
						}
					}
				}
			}
			if err := rawFile.Close(); err != nil {
				t.Fatal(err)
			}
			for _, line := range d.ChildLines {
				for _, span := range line.Spans {
					for _, value := range strings.Split(span.Value, "\n") {
						hits, err := redacttest.Sweep([]string{rawPath}, []string{value})
						if err != nil || len(hits) == 0 {
							t.Errorf("raw child control missing %s: %v", line.Name, err)
						}
					}
				}
			}
			if err := logger.Close(); err != nil {
				t.Fatal(err)
			}
			if err := console.Close(); err != nil {
				t.Fatal(err)
			}
			verifyGeneratedLifecycle(t, d, modes, binary, consolePath, logger.RunLogPath(), logger.TextLogPath())
			var values []string
			for _, line := range d.ChildLines {
				for _, span := range line.Spans {
					values = append(values, strings.Split(span.Value, "\n")...)
				}
			}
			for _, path := range []string{consolePath, logger.TextLogPath(), logger.RunLogPath()} {
				hits, err := redacttest.Sweep([]string{path}, values)
				if err != nil || len(hits) != 0 {
					t.Errorf("%s leaked %d planted values: %v", filepath.Base(path), len(hits), err)
				}
			}
			expectedChild := 0 // Each generated line appears once, including the dual pair.
			for _, line := range d.ChildLines {
				data := bytes.Join(line.Writes, nil)
				expectedChild += bytes.Count(data, []byte{'\n'})
				if !bytes.HasSuffix(data, []byte{'\n'}) {
					expectedChild++
				}
			}
			var emitted bytes.Buffer
			if err := redacttest.WriteVariants(&emitted, []string{d.Registered[0].Value, d.Registered[1].Value}); err != nil {
				t.Fatal(err)
			}
			expectedChild += 2 * bytes.Count(emitted.Bytes(), []byte{'\n'})
			for _, jsonPath := range []string{consolePath, logger.RunLogPath()} {
				raw, err := os.ReadFile(jsonPath)
				if err != nil {
					t.Fatal(err)
				}
				count := 0
				consoleExpected := map[string]int{}
				for _, mode := range modes {
					for key, count := range expectedChildData(t, d, mode) {
						consoleExpected[key] += count
					}
				}
				seen := map[int]bool{}
				events := map[string]int{}
				for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
					if err := uniqueJSONKeys(json.NewDecoder(bytes.NewReader(line))); err != nil {
						t.Fatal(err)
					}
					var record map[string]json.RawMessage
					if err := json.Unmarshal(line, &record); err != nil {
						t.Fatal(err)
					}
					var event string
					_ = json.Unmarshal(record["event_type"], &event)
					events[event]++
					if event == "process_output" && jsonPath == consolePath {
						var data, stream string
						if err := json.Unmarshal(record["data"], &data); err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal(record["stream"], &stream); err != nil {
							t.Fatal(err)
						}
						key := stream + "\x00" + data
						if consoleExpected[key] == 0 {
							t.Fatal("unexpected console child data")
						}
						consoleExpected[key]--
					}
					if _, ok := record["fixture_index"]; ok {
						count++
						var index int
						if err := json.Unmarshal(record["fixture_index"], &index); err != nil {
							t.Fatal(err)
						}
						if index < 0 || index >= len(d.Records) {
							t.Fatal("unknown fixture index")
						}
						if seen[index] {
							t.Fatalf("duplicate fixture index %d", index)
						}
						seen[index] = true
						generated := d.Records[index]
						wantMessage := generated.Message
						for i := len(generated.Spans) - 1; i >= 0; i-- {
							span := generated.Spans[i]
							wantMessage = wantMessage[:span.Start] + span.Marker + wantMessage[span.End:]
						}
						var message string
						if err := json.Unmarshal(record["msg"], &message); err != nil || message != wantMessage {
							t.Errorf("record %d message differs", index)
						}
						for _, attr := range generated.Attributes {
							var want any
							if generated.Kind != "" {
								want = generated.Expected
							} else {
								want = attr.Value.Any()
							}
							if value, ok := want.(time.Duration); ok {
								want = int64(value)
							}
							encoded, err := json.Marshal(want)
							if err != nil {
								t.Fatal(err)
							}
							var expected, actual any
							if err := json.Unmarshal(encoded, &expected); err != nil {
								t.Fatal(err)
							}
							if err := json.Unmarshal(record[attr.Key], &actual); err != nil {
								t.Fatal(err)
							}
							if !reflect.DeepEqual(actual, expected) {
								t.Errorf("record %d kind %s field %s differs: got %v want %v", index, generated.Kind, attr.Key, actual, expected)
							}
						}
					}
				}
				if jsonPath == consolePath {
					for key, count := range consoleExpected {
						if count != 0 {
							t.Errorf("missing console child %q count %d", key, count)
						}
					}
				}
				if count != len(d.Records) {
					t.Errorf("log records %d want %d", count, len(d.Records))
				}
				if events["process_start"] != len(modes) || events["process_end"] != len(modes) || events["process_output"] != expectedChild {
					t.Errorf("record type counts differ: %v, child want %d", events, expectedChild)
				}
			}
			text, err := os.ReadFile(logger.TextLogPath())
			if err != nil {
				t.Fatal(err)
			}
			for index, generated := range d.Records {
				tag := []byte(fmt.Sprintf(" fixture_index=%d\n", index))
				if got := bytes.Count(text, tag); got != 1 {
					t.Errorf("text fixture %d count %d want 1", index, got)
				}
				wantMessage := generated.Message
				for i := len(generated.Spans) - 1; i >= 0; i-- {
					span := generated.Spans[i]
					wantMessage = wantMessage[:span.Start] + span.Marker + wantMessage[span.End:]
				}
				var fields strings.Builder
				fields.WriteString(wantMessage)
				for _, attr := range generated.Attributes {
					want := attr.Value.Any()
					if generated.Kind != "" {
						want = generated.Expected
					}
					if group, ok := want.(map[string]any); ok && generated.Kind == "group" {
						want = "{value=" + fmt.Sprint(group["value"]) + "}"
					}
					if value, ok := want.(time.Time); ok {
						want = value.Format(time.RFC3339Nano)
					}
					fmt.Fprintf(&fields, " %s=%v", attr.Key, want)
				}
				fmt.Fprintf(&fields, " fixture_index=%d\n", index)
				if !bytes.Contains(text, []byte(fields.String())) {
					t.Errorf("text fixture %d fields differ", index)
				}
			}
			for event, want := range map[string]int{"process_start": len(modes), "process_end": len(modes), "process_output": expectedChild} {
				if got := bytes.Count(text, []byte("event_type="+event+" ")) + bytes.Count(text, []byte("event_type="+event+"\n")); got != want {
					t.Errorf("text %s records %d want %d", event, got, want)
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1008 keel/ac-1061
func TestGeneratedSinkPositiveControls(t *testing.T) {
	d, err := redactdata.Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	t.Cleanup(func() {
		if starts > 1 {
			t.Errorf("stub child starts %d exceed bound 1", starts)
		}
	})
	capturePath := filepath.Join(t.TempDir(), "raw-child")
	capture, err := os.Create(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	starts++
	child, err := procexec.Start(context.Background(), procexec.Request{
		Program: binary, Args: []string{"-test.run=^TestGeneratedChild$"},
		Env:    procexec.NewEnv().InheritAll().Set("KEEL_FIXTURE_CHILD", "all").Set("GORACE", "atexit_sleep_ms=0"),
		Stdout: capture, Stderr: capture,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := capture.Close(); err != nil {
		t.Fatal(err)
	}
	captured, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	var expected bytes.Buffer
	for _, line := range d.ChildLines {
		for _, part := range line.Writes {
			expected.Write(part)
		}
	}
	if !bytes.Equal(captured, expected.Bytes()) {
		t.Fatal("raw child differs from concatenated writes")
	}
	offset := 0
	for _, line := range d.ChildLines {
		size := len(bytes.Join(line.Writes, nil))
		content := captured[offset : offset+size]
		offset += size
		t.Run(line.Name, func(t *testing.T) {
			dir := t.TempDir()
			consolePath := filepath.Join(dir, "console")
			f, err := os.Create(consolePath)
			if err != nil {
				t.Fatal(err)
			}
			logger, err := logging.New(logging.Config{Service: "keel-dev", Console: logging.ConsoleJSON, ConsoleWriter: f, TextDir: dir, JSONLDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			raw := logging.RawSinksForTest(logger)
			rawPath := filepath.Join(dir, "raw")
			// Replay this line's captured bytes through the real serializers.
			if err := os.WriteFile(rawPath, content, 0600); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(content, bytes.Join(line.Writes, nil)) {
				t.Fatal("raw child differs")
			}
			lines := bytes.Split(bytes.TrimSuffix(content, []byte{'\n'}), []byte{'\n'})
			for _, part := range lines {
				if len(part) > 65536 {
					raw.Info("process output", "data", "[REDACTED:overlong]")
					continue
				}
				raw.Info("process output", "data", strings.TrimSuffix(string(part), "\r"))
			}
			if err := logger.Close(); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			paths := map[string]string{"raw": rawPath, "console": consolePath, "text": logger.TextLogPath(), "json": logger.RunLogPath()}
			for _, destination := range line.Destinations {
				for _, span := range line.Spans {
					assertControlHits(t, paths[destination], strings.Split(span.Value, "\n"))
				}
			}
		})
	}
	for index, record := range d.Records {
		t.Run(fmt.Sprintf("record/%d/%s", index, record.Kind), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "console")
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			logger, err := logging.New(logging.Config{Service: "keel-dev", Console: logging.ConsoleJSON, ConsoleWriter: f, TextDir: dir, JSONLDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			raw := logging.RawSinksForTest(logger)
			// Preserve attribute Go types, including []byte and LogValuer.
			attrs := append([]slog.Attr{}, record.Attributes...)
			for i, attr := range attrs {
				if value, ok := attr.Value.Any().(error); ok {
					attrs[i] = slog.String(attr.Key, value.Error())
				}
			}
			raw.LogAttrs(context.Background(), slog.LevelInfo, record.Message, attrs...)
			if err := logger.Close(); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			paths := map[string]string{"console": path, "text": logger.TextLogPath(), "json": logger.RunLogPath()}
			for _, destination := range record.Destinations {
				assertControlHits(t, paths[destination], record.ControlValues)
			}
		})
	}
}

func assertControlHits(t *testing.T, path string, values []string) {
	t.Helper()
	for _, value := range values {
		hits, err := redacttest.Sweep([]string{path}, []string{value})
		if err != nil || len(hits) == 0 {
			t.Fatalf("%s positive control missing: %v", path, err)
		}
	}
}

func uniqueJSONKeys(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			if seen[name] {
				return fmt.Errorf("duplicate JSON key %s", name)
			}
			seen[name] = true
			if err := uniqueJSONKeys(d); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err := uniqueJSONKeys(d); err != nil {
				return err
			}
		}
	}
	_, err = d.Token()
	return err
}

// expectedChildData uses only fixture spans and Emit's public contract.
// DHF-TEST: keel/requirement-216 keel/ac-1008
func expectedChildData(t *testing.T, d redactdata.Dataset, mode string) map[string]int {
	t.Helper()
	want := map[string]int{}
	add := func(stream, text string) {
		for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
			line = strings.TrimRight(line, "\r")
			// JSON serializes each invalid byte as a replacement rune.
			var normalized string
			data, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &normalized); err != nil {
				t.Fatal(err)
			}
			want[stream+"\x00"+normalized]++
		}
	}
	if mode == "emit" {
		for _, stream := range []string{"stdout", "stderr"} {
			for _, value := range []string{d.Registered[0].Value, d.Registered[1].Value} {
				for _, variant := range redacttest.Variants(value) {
					text := "[REDACTED:fixture]"
					if strings.HasPrefix(variant.Encoding, "base64_") {
						var k int
						_, _ = fmt.Sscanf(variant.Encoding, "base64_%d", &k)
						encoded := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", k) + value + "suffix"))
						start, end := k*8/6, ((k+len(value))*8+5)/6
						text = encoded[:start] + text + encoded[end:]
					}
					add(stream, text)
				}
				add(stream, "[REDACTED:fixture]")
				add(stream, "\x1b[31m[REDACTED:fixture]\x1b[0m")
				add(stream, "[REDACTED:overlong]")
			}
		}
		return want
	}
	for _, line := range d.ChildLines {
		if mode == "dual" {
			if line.Name != "boundary/stdout" && line.Name != "boundary/stderr" {
				continue
			}
		} else if mode != "lines" || line.Name == "boundary/stdout" || line.Name == "boundary/stderr" {
			continue
		}
		text := string(bytes.Join(line.Writes, nil))
		if len(strings.TrimSuffix(text, "\n")) > 65536 && !strings.Contains(strings.TrimSuffix(text, "\n"), "\n") {
			add(line.Stream, "[REDACTED:overlong]")
			continue
		}
		for i := len(line.Spans) - 1; i >= 0; i-- {
			span := line.Spans[i]
			text = text[:span.Start] + span.Marker + text[span.End:]
		}
		add(line.Stream, text)
	}
	return want
}

// verifyGeneratedLifecycle derives required fields from requests and raw fixture
// lengths. Runtime-assigned IDs and times are checked before comparing sinks.
// DHF-TEST: keel/requirement-216 keel/ac-1008
func verifyGeneratedLifecycle(t *testing.T, d redactdata.Dataset, modes []string, binary, consolePath, jsonPath, textPath string) {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(textPath)
	if err != nil {
		t.Fatal(err)
	}
	// Each body belongs to exactly one record; consume it after matching.
	bodies := map[string]int{}
	for _, line := range strings.Split(strings.TrimSuffix(string(text), "\n"), "\n") {
		parts := strings.SplitN(line, "\t", 4)
		if len(parts) == 4 {
			bodies[parts[1]+"\x00"+strings.TrimSpace(parts[2])+"\x00"+parts[3]]++
		}
	}
	for _, path := range []string{jsonPath, consolePath} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		starts := map[string]string{}
		pending := map[string]map[string]int{}
		for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
			var f map[string]any
			if err := json.Unmarshal(line, &f); err != nil {
				t.Fatal(err)
			}
			event, _ := f["event_type"].(string)
			if event != "process_start" && event != "process_end" && event != "process_output" {
				continue
			}
			id, _ := f["process_id"].(string)
			if id == "" || f["service"] != "keel-dev" {
				t.Fatal("missing lifecycle identity/service")
			}
			keys := []string{"event_type"}
			want := map[string]any{"event_type": event}
			level, message := "INFO", "process start"
			switch event {
			case "process_start", "process_end":
				want["program"], want["command_line"], want["working_dir"] = binary, binary+` "-test.run=^TestGeneratedChild$"`, cwd
				keys = append(keys, "program", "command_line", "working_dir", "process_id")
				if event == "process_start" {
					if _, ok := starts[id]; ok || len(starts) >= len(modes) {
						t.Fatal("unexpected process start")
					}
					mode := modes[len(starts)]
					starts[id] = mode
					pending[id] = expectedChildTruncations(t, d, mode)
				} else {
					if _, ok := starts[id]; !ok {
						t.Fatal("end without start")
					}
					message = "process end"
					want["exit_code"] = float64(0)
					started, err := time.Parse(time.RFC3339Nano, fmt.Sprint(f["started_at"]))
					if err != nil || started.After(time.Now()) {
						t.Fatal("invalid start time")
					}
					if elapsed, ok := f["elapsed_ms"].(float64); !ok || elapsed < 0 {
						t.Fatal("invalid elapsed time")
					}
					keys = append(keys, "started_at", "exit_code", "elapsed_ms")
				}
			case "process_output":
				level, message = "DEBUG", "process output"
				stream, _ := f["stream"].(string)
				data, _ := f["data"].(string)
				truncated := 0
				if n, ok := f["truncated_bytes"].(float64); ok {
					truncated = int(n)
					if n != float64(truncated) || truncated <= 0 {
						t.Fatal("invalid truncation count")
					}
				}
				key := fmt.Sprintf("%s\x00%s\x00%d", stream, data, truncated)
				if pending[id][key] == 0 {
					t.Fatalf("unexpected child fields stream=%s truncated=%d", stream, truncated)
				}
				pending[id][key]--
				keys = append(keys, "stream", "data")
				if truncated > 0 {
					keys = append(keys, "truncated_bytes")
				}
				keys = append(keys, "process_id")
			}
			want["process_id"] = id
			for key, value := range want {
				if f[key] != value {
					t.Fatalf("%s %s differs: got %v want %v", event, key, f[key], value)
				}
			}
			if f["level"] != level || f["msg"] != message {
				t.Fatal("changed lifecycle message/level")
			}
			if path == jsonPath {
				body := level + "\x00keel-dev\x00" + message
				for _, key := range keys {
					body += fmt.Sprintf(" %s=%v", key, f[key])
				}
				// Human text preserves raw invalid UTF-8, whereas JSON replaces it.
				body = strings.ToValidUTF8(body, "�")
				normalized := map[string]int{}
				for candidate, count := range bodies {
					normalized[strings.ToValidUTF8(candidate, "�")] += count
				}
				if normalized[body] == 0 {
					t.Fatalf("text record fields differ for %s", event)
				}
				for candidate := range bodies {
					if strings.ToValidUTF8(candidate, "�") == body {
						bodies[candidate]--
						break
					}
				}
			}
		}
		if len(starts) != len(modes) {
			t.Fatal("missing lifecycle starts")
		}
		for _, counts := range pending {
			for _, count := range counts {
				if count != 0 {
					t.Fatal("missing child field tuple")
				}
			}
		}
	}
}

// expectedChildTruncations combines the span oracle with independent raw byte
// counts. Overlong lines report their complete original length, excluding LF.
func expectedChildTruncations(t *testing.T, d redactdata.Dataset, mode string) map[string]int {
	t.Helper()
	want := map[string]int{}
	for key, count := range expectedChildData(t, d, mode) {
		want[key+"\x000"] = count
	}
	add := func(stream string, raw []byte) {
		for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\n'}) {
			if len(line) > 65536 {
				key := stream + "\x00[REDACTED:overlong]"
				want[key+"\x000"]--
				want[fmt.Sprintf("%s\x00%d", key, len(line))]++
			}
		}
	}
	if mode == "emit" {
		var raw bytes.Buffer
		if err := redacttest.WriteVariants(&raw, []string{d.Registered[0].Value, d.Registered[1].Value}); err != nil {
			t.Fatal(err)
		}
		add("stdout", raw.Bytes())
		add("stderr", raw.Bytes())
	} else {
		for _, line := range d.ChildLines {
			dual := line.Name == "boundary/stdout" || line.Name == "boundary/stderr"
			if mode == "lines" && !dual || mode == "dual" && dual {
				add(line.Stream, bytes.Join(line.Writes, nil))
			}
		}
	}
	return want
}
