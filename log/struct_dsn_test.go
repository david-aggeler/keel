package log_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-195, keel/ac-1069
func TestStructAttributeKeepsFieldsAfterAKeywordPassword(t *testing.T) {
	const secret = "hunter2secret"
	var console bytes.Buffer
	logger, err := logging.New(logging.Config{Console: logging.ConsoleJSON, ConsoleWriter: &console})
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("record", slog.Any("cfg", struct{ DSN, Host string }{"host=db " + "pass" + "word=" + secret, "keep-me"}))
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	out := console.String()
	if strings.Contains(out, secret) {
		t.Fatalf("secret in output: %s", out)
	}
	if !strings.Contains(out, `keep-me`) {
		t.Fatalf("Host field lost: %s", out)
	}
	line := strings.TrimSpace(strings.Split(out, "\n")[0])
	var record map[string]any
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatalf("record is not JSON: %v: %s", err, line)
	}
	cfg := findKey(record, "cfg")
	text, ok := cfg.(string)
	if !ok {
		t.Fatalf("cfg = %#v, want the redacted JSON text", cfg)
	}
	var fields map[string]string
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatalf("cfg is not JSON: %v: %s", err, text)
	}
	if fields["Host"] != "keep-me" || fields["DSN"] != "host=db "+"pass"+"word=***" {
		t.Fatalf("cfg fields = %#v", fields)
	}
}

func findKey(v any, key string) any {
	switch m := v.(type) {
	case map[string]any:
		if found, ok := m[key]; ok {
			return found
		}
		for _, child := range m {
			if found := findKey(child, key); found != nil {
				return found
			}
		}
	}
	return nil
}
