package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-216 (keel/ac-1004)
func TestRedactGenerateReadsOnlyKeelRecords(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".logs")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data := "{\"service\":\"keel-dev\",\"msg\":\"process start /home/private\",\"elapsed_ms\":2}\n" +
		"{\"service\":\"consumer-private\",\"msg\":\"do not copy this\"}\n" +
		"{\"service\":\"keel-demo\",\"msg\":\"" + strings.Repeat("x", 65537) + "\",\"ok\":true}\n"
	if err := os.WriteFile(filepath.Join(dir, "runs.jsonl"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx := withRunState(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), nil, root)
	if err := dispatchKeelDev(ctx, commandTree(), []string{"testdata", "redact-generate"}); err != nil {
		t.Fatalf("redact-generate: %v", err)
	}
	for _, want := range []string{"files=1", "records=3", "foreign=1", "count=2", "over_64_kib=1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %s: %s", want, out.String())
		}
	}
	path := filepath.Join(root, "internal", "redactdata", "testdata", "templates.txt")
	template, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(template, []byte("Source: .logs/*.jsonl\nRegeneration command: keel-dev testdata redact-generate\nReviewed-by:\n")) {
		t.Fatal("missing template provenance headers")
	}
	for _, private := range []string{"/home/private", "consumer-private", "do not copy", strings.Repeat("x", 30)} {
		if bytes.Contains(template, []byte(private)) {
			t.Fatal("template retained a source value")
		}
	}
}

// DHF-TEST: keel/requirement-216 (keel/ac-1004)
func TestRedactGenerateSkipsMalformedLines(t *testing.T) {
	for i, malformed := range []string{`{"private-content":`, `null`, `[]`, `"private-content"`, `42`, `true`, `{} {}`, ``} {
		t.Run(fmt.Sprintf("case_%d", i), func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".logs")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			first := `{"service":"keel-dev","msg":"start"}`
			last := `{"service":"keel-demo","msg":"end","elapsed_ms":123}`
			path := filepath.Join(dir, "a.jsonl")
			input := first + "\n" + malformed + "\n" + `{"service":"foreign","msg":"private-content"}` + "\n" + `{"private-content":`
			for name, data := range map[string]string{"a.jsonl": input, "b.jsonl": last + "\n"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			ctx := withRunState(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), nil, root)
			if err := dispatchKeelDev(ctx, commandTree(), []string{"testdata", "redact-generate"}); err != nil {
				t.Fatalf("generation must survive malformed lines: %v", err)
			}
			for _, want := range []string{"files=2", "records=5", "foreign=1", "malformed=2", "count=2", "file=" + path + " line=2", "file=" + path + " line=4"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output missing %q: %s", want, out.String())
				}
			}
			if strings.Count(out.String(), "level=WARN") != 2 || strings.Contains(out.String(), "private-content") {
				t.Fatalf("warnings must contain locations only: %s", out.String())
			}
			data, err := os.ReadFile(filepath.Join(root, "internal", "redactdata", "testdata", "templates.txt"))
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				Lengths struct{ Count, Median, P95, P99, Maximum, Over64KiB int }
				Shapes  []struct{ Service, Message string }
			}
			if err := json.Unmarshal(bytes.SplitN(data, []byte{'\n'}, 4)[3], &report); err != nil {
				t.Fatal(err)
			}
			if report.Lengths.Count != 2 || report.Lengths.Median != len(first) || report.Lengths.P95 != len(last) || report.Lengths.P99 != len(last) || report.Lengths.Maximum != len(last) || report.Lengths.Over64KiB != 0 {
				t.Fatalf("statistics must use valid own-service records: %+v", report.Lengths)
			}
			if len(report.Shapes) != 2 || report.Shapes[0].Service != "keel-demo" || report.Shapes[0].Message != "end" || report.Shapes[1].Service != "keel-dev" || report.Shapes[1].Message != "start" || bytes.Contains(data, []byte("private-content")) {
				t.Fatalf("templates must contain only valid own-service shapes: %s", data)
			}
		})
	}
}
