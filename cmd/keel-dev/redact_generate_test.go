package main

import (
	"bytes"
	"context"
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
