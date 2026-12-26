package log

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	redacted "github.com/david-aggeler/keel/internal/redact"
	"github.com/david-aggeler/keel/internal/redactdata"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-212, keel/ac-970, keel/ac-973
func TestRecordPassGeneratorIntegration(t *testing.T) {
	data, err := redactdata.Generate(350)
	if err != nil {
		t.Fatal(err)
	}
	builder := redact.NewBuilder()
	for _, line := range data.ChildLines {
		if line.Kind != "" {
			for _, span := range line.Spans {
				builder.AddSecret("fixture", secret.New(span.Value))
			}
		}
	}
	engine, err := builder.Build()
	if err != nil {
		t.Fatal(err)
	}
	var console, injected bytes.Buffer
	dir := t.TempDir()
	logger, err := New(Config{Console: ConsoleJSON, ConsoleWriter: &console, TextDir: dir, JSONLDir: dir, Handlers: []slog.Handler{slog.NewJSONHandler(&injected, nil)}})
	if err != nil {
		t.Fatal(err)
	}
	pass := logger.base.Handler().(redacted.Handler).Handler.(multiHandler).pass
	pass.engine = engine // per-pass test hook; public engine selection belongs to requirement-210.
	for _, line := range data.ChildLines {
		if line.Kind == "" {
			continue
		}
		key := "value"
		if line.Kind == "credential" {
			key = "token"
		}
		logger.Slog().LogAttrs(context.Background(), slog.LevelInfo, "record", slog.Any(key, line.Attribute))
		logger.Slog().LogAttrs(context.Background(), slog.LevelDebug-1, "disabled", slog.Any(key, line.Attribute))
	}
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	output := console.String() + injected.String()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		output += string(b)
	}
	for _, line := range data.ChildLines {
		if line.Kind != "" {
			for _, span := range line.Spans {
				if strings.Contains(output, span.Value) || strings.Contains(output, base64.StdEncoding.EncodeToString([]byte(span.Value))) {
					t.Fatalf("planted value leaked for %s", line.Kind)
				}
			}
		}
	}
	if strings.Contains(output, "disabled") {
		t.Fatal("disabled record written")
	}
}
