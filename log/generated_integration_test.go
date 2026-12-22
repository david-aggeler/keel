package log_test

import (
	"bytes"
	"context"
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
	if mode == "dual" {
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
	} else if mode == "emit" {
		values := []string{d.Registered[0].Value, d.Registered[1].Value}
		if redacttest.Emit(os.Stdout, values) != nil || redacttest.Emit(os.Stderr, values) != nil {
			os.Exit(3)
		}
	} else {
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
					if _, ok := record["fixture_index"]; ok {
						count++
						var index int
						if err := json.Unmarshal(record["fixture_index"], &index); err != nil {
							t.Fatal(err)
						}
						if index < 0 || index >= len(d.Records) {
							t.Fatal("unknown fixture index")
						}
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
	for _, line := range d.ChildLines {
		raw.Info("fixture", "data", string(bytes.Join(line.Writes, nil)))
	}
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{path, logger.TextLogPath(), logger.JSONLLogPath()} {
		for _, line := range d.ChildLines {
			for _, span := range line.Spans {
				for _, value := range strings.Split(span.Value, "\n") {
					hits, err := redacttest.Sweep([]string{path}, []string{value})
					if err != nil || len(hits) == 0 {
						t.Errorf("%s %s positive control missing: %v", filepath.Base(path), line.Name, err)
					}
				}
			}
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
	if delimiter == '{' {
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
	} else if delimiter == '[' {
		for d.More() {
			if err := uniqueJSONKeys(d); err != nil {
				return err
			}
		}
	}
	_, err = d.Token()
	return err
}
