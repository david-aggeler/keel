package log_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	logging "github.com/david-aggeler/keel/log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-212, keel/ac-970
func TestEveryKindRedaction(t *testing.T) {
	const secret = "canary-7f3a9c"
	const dsn = "postgres://u:" + secret + "@h/db"
	object := struct{ URL string }{dsn}
	values := []any{dsn, errors.New(dsn), []byte(dsn), object, &object, map[string]any{"url": dsn}, dsnValuer(dsn), &logging.OperationalError{Metadata: map[string]any{"object": object}}, slog.GroupValue(slog.String("url", dsn))}
	for _, multi := range []bool{false, true} {
		for i, value := range values {
			t.Run(strings.Join([]string{string(rune('a' + i)), map[bool]string{true: "multi", false: "single"}[multi]}, "/"), func(t *testing.T) {
				var console, injected bytes.Buffer
				cfg := logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &console}
				dir := t.TempDir()
				if multi {
					cfg.TextDir = dir
					cfg.JSONLDir = dir
					cfg.Handlers = []slog.Handler{slog.NewJSONHandler(&injected, nil), slog.NewTextHandler(&injected, nil)}
				}
				logger, err := logging.New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				logger.Info("record", "value", value, "a", 1)
				logger.With("bound", value).Info("record", "a", 1)
				logger.Info(dsn, "a", 1)
				if err := logger.Close(); err != nil {
					t.Fatal(err)
				}
				outputs := []string{console.String(), injected.String()}
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
					if err != nil {
						t.Fatal(err)
					}
					outputs = append(outputs, string(b))
				}
				for _, out := range outputs {
					if strings.Contains(out, secret) || strings.Contains(out, base64.StdEncoding.EncodeToString([]byte(dsn))) {
						t.Error("secret reached sink")
					}
					if out != "" && !strings.Contains(out, "record") {
						t.Error("record lost")
					}
				}
			})
		}
	}
}

type panicError struct{}

func (panicError) Error() string { panic("canary-7f3a9c") }

type panicJSON struct{}

func (panicJSON) MarshalJSON() ([]byte, error) { panic("canary-7f3a9c") }

type panicText struct{}

func (panicText) MarshalText() ([]byte, error) { panic("canary-7f3a9c") }

type panicString struct{}

func (panicString) String() string { panic("canary-7f3a9c") }

type panicLog struct{}

func (panicLog) LogValue() slog.Value { panic("canary-7f3a9c") }

// DHF-TEST: keel/requirement-212, keel/ac-972
func TestEveryKindPanic(t *testing.T) {
	for _, v := range []any{panicError{}, panicJSON{}, panicText{}, panicString{}, panicLog{}} {
		var b bytes.Buffer
		l, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &b})
		if err != nil {
			t.Fatal(err)
		}
		l.Info("record", "a", 1, "b", v)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(b.String(), "canary-7f3a9c") || !strings.Contains(b.String(), "[REDACTED:render_error]") || !strings.Contains(b.String(), `"a":1`) {
			t.Fatalf("panic not contained for %T", v)
		}
	}
}

type dsnValuer string

func (v dsnValuer) LogValue() slog.Value { return slog.StringValue(string(v)) }
