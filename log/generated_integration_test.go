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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/internal/redactdata"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/redact/redacttest"
)

// DHF-TEST: keel/requirement-216 keel/ac-1002 keel/ac-1006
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
		if redacttest.Emit(os.Stdout, values) != nil || redacttest.Emit(os.Stderr, values) != nil {
			os.Exit(3)
		}
	default:
		i, err := strconv.Atoi(mode)
		if err != nil || i < 0 || i >= len(d.ChildLines) {
			os.Exit(4)
		}
		line := d.ChildLines[i]
		var w io.Writer = os.Stdout
		if line.Stream == "stderr" {
			w = os.Stderr
		}
		for _, part := range line.Writes {
			if _, err := w.Write(part); err != nil {
				os.Exit(5)
			}
		}
	}
	os.Exit(0)
}

// DHF-TEST: keel/requirement-216 keel/ac-1002 keel/ac-1006 keel/ac-1008
func TestGeneratedRealSinks(t *testing.T) {
	d, err := redactdata.Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	b := redact.NewBuilder()
	for _, v := range d.Registered {
		b.AddSecret(v.Label, redact.NewSecret(v.Value))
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
			logger, err := logging.New(logging.Config{Service: "keel-dev", Redactor: e, Console: logging.ConsoleJSON, Writer: console, TextDir: dir, JSONLDir: dir, ConsoleVerbosity: slog.LevelDebug})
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
			modes := []string{"emit", "dual"}
			for i := range d.ChildLines {
				modes = append(modes, strconv.Itoa(i))
			}
			rawPath := filepath.Join(dir, "raw-child")
			rawFile, err := os.Create(rawPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, mode := range modes {
				env := procexec.NewEnv().InheritAll().Set("KEEL_FIXTURE_CHILD", mode)
				req := procexec.Request{Program: binary, Args: []string{"-test.run=^TestGeneratedChild$"}, Env: env, Logger: logger, Stdout: rawFile, Stderr: rawFile}
				if useSlog {
					req.Logger = logger.Slog()
				}
				child, err := procexec.ProcessStart(context.Background(), req)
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
			var values []string
			for _, line := range d.ChildLines {
				for _, span := range line.Spans {
					values = append(values, strings.Split(span.Value, "\n")...)
				}
			}
			for _, path := range []string{consolePath, logger.TextLogPath(), logger.JSONLLogPath()} {
				hits, err := redacttest.Sweep([]string{path}, values)
				if err != nil || len(hits) != 0 {
					t.Errorf("%s leaked %d planted values: %v", filepath.Base(path), len(hits), err)
				}
			}
			expectedChild := 2 // dual stream case
			for _, line := range d.ChildLines {
				data := bytes.Join(line.Writes, nil)
				expectedChild += bytes.Count(data, []byte{'\n'})
				if !bytes.HasSuffix(data, []byte{'\n'}) {
					expectedChild++
				}
			}
			var emitted bytes.Buffer
			if err := redacttest.Emit(&emitted, []string{d.Registered[0].Value, d.Registered[1].Value}); err != nil {
				t.Fatal(err)
			}
			expectedChild += 2 * bytes.Count(emitted.Bytes(), []byte{'\n'})
			for _, jsonPath := range []string{consolePath, logger.JSONLLogPath()} {
				raw, err := os.ReadFile(jsonPath)
				if err != nil {
					t.Fatal(err)
				}
				count := 0
				childExpected := map[string]map[string]int{}
				started := map[string]string{}
				consoleExpected := map[string]int{}
				for _, mode := range modes {
					for key, count := range expectedChildData(t, d, mode) {
						consoleExpected[key] += count
					}
				}
				textBytes, err := os.ReadFile(logger.TextLogPath())
				if err != nil {
					t.Fatal(err)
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
					if (event == "process_start" || event == "process_output" || event == "process_end") && jsonPath == logger.JSONLLogPath() {
						var fields map[string]any
						if err := json.Unmarshal(line, &fields); err != nil {
							t.Fatal(err)
						}
						id, _ := fields["process_id"].(string)
						if id == "" {
							t.Fatal("missing process id")
						}
						if fields["service"] != "keel-dev" {
							t.Fatal("changed lifecycle/child service")
						}
						switch event {
						case "process_start":
							command, _ := fields["command_line"].(string)
							if fields["program"] != binary || !strings.Contains(command, "-test.run=^TestGeneratedChild$") {
								t.Fatal("changed start command")
							}
							if _, exists := started[id]; exists {
								t.Fatal("duplicate start")
							}
							// Process IDs are assigned in modes order; start precedes output.
							mode := modes[len(started)]
							started[id] = command
							childExpected[id] = expectedChildData(t, d, mode)
							if fields["msg"] != "process start" || fields["level"] != "INFO" {
								t.Fatal("changed start fields")
							}
						case "process_output":
							if fields["msg"] != "process output" || fields["level"] != "DEBUG" {
								t.Fatal("changed child fields")
							}
							stream, _ := fields["stream"].(string)
							data, _ := fields["data"].(string)
							key := stream + "\x00" + data
							if childExpected[id][key] == 0 {
								t.Fatalf("unexpected child data for %s: %q", stream, data)
							}
							childExpected[id][key]--
							suffix := " process_id=" + id
							if truncated, ok := fields["truncated_bytes"]; ok {
								suffix = fmt.Sprintf(" truncated_bytes=%v", truncated) + suffix
							}
							normalizedText := strings.Map(func(r rune) rune { return r }, string(textBytes))
							if !strings.Contains(normalizedText, "event_type=process_output stream="+stream+" data="+data+suffix+"\n") {
								t.Fatal("text child clean fields differ")
							}
						case "process_end":
							if fields["command_line"] != started[id] || fields["program"] != binary || fields["exit_code"] != float64(0) || fields["msg"] != "process end" || fields["level"] != "INFO" {
								t.Fatal("changed end fields")
							}
							if elapsed, ok := fields["elapsed_ms"].(float64); !ok || elapsed < 0 {
								t.Fatal("invalid elapsed time")
							}
							if _, err := time.Parse(time.RFC3339Nano, fmt.Sprint(fields["started_at"])); err != nil {
								t.Fatal(err)
							}
						}
						// All scalar clean attributes also survive in the human file.
						for _, key := range []string{"event_type", "stream", "program", "command_line", "working_dir", "process_id", "started_at", "exit_code", "elapsed_ms", "truncated_bytes"} {
							if value, ok := fields[key]; ok && !bytes.Contains(textBytes, []byte(fmt.Sprintf("%s=%v", key, value))) {
								t.Errorf("text missing clean %s field", key)
							}
						}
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
				for _, pending := range childExpected {
					for key, count := range pending {
						if count != 0 {
							t.Errorf("missing child data %q count %d", key, count)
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

// DHF-TEST: keel/requirement-216 keel/ac-1008
func TestGeneratedSinkPositiveControls(t *testing.T) {
	d, err := redactdata.Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for index, line := range d.ChildLines {
		t.Run(line.Name, func(t *testing.T) {
			dir := t.TempDir()
			consolePath := filepath.Join(dir, "console")
			f, err := os.Create(consolePath)
			if err != nil {
				t.Fatal(err)
			}
			logger, err := logging.New(logging.Config{Service: "keel-dev", Console: logging.ConsoleJSON, Writer: f, TextDir: dir, JSONLDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			raw := logging.RawSinksForTest(logger)
			rawPath := filepath.Join(dir, "raw")
			out, err := os.Create(rawPath)
			if err != nil {
				t.Fatal(err)
			}
			// Capture the actual child bytes first, then replay line records through
			// the real serializers while bypassing the redacting record pass.
			child, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: binary, Args: []string{"-test.run=^TestGeneratedChild$"}, Env: procexec.NewEnv().InheritAll().Set("KEEL_FIXTURE_CHILD", strconv.Itoa(index)), Stdout: out, Stderr: out})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := child.Wait(); err != nil {
				t.Fatal(err)
			}
			if err := out.Close(); err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(rawPath)
			if err != nil {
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
			paths := map[string]string{"raw": rawPath, "console": consolePath, "text": logger.TextLogPath(), "json": logger.JSONLLogPath()}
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
			logger, err := logging.New(logging.Config{Service: "keel-dev", Console: logging.ConsoleJSON, Writer: f, TextDir: dir, JSONLDir: dir})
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
			paths := map[string]string{"console": path, "text": logger.TextLogPath(), "json": logger.JSONLLogPath()}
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
	for index, line := range d.ChildLines {
		if mode == "dual" {
			if line.Name != "boundary/stdout" && line.Name != "boundary/stderr" {
				continue
			}
		} else if strconv.Itoa(index) != mode {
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
