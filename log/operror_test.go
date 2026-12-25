package log_test

import (
	"encoding/json"
	"errors"
	"fmt"
	logging "github.com/david-aggeler/keel/log"
	"io/fs"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1009
func TestOperationalErrorPublicEnvelope(t *testing.T) {
	cause := &fs.PathError{Op: "open", Path: "/canary-7f3a9c", Err: fs.ErrNotExist}
	e := logging.NewOperationalError("db.unavailable", cause)
	e.CorrelationID = "req-1"
	e.Public = map[string]any{"attempt": 3}
	e.Op = "canary-7f3a9c"
	e.Detail = e.Op
	e.Task = e.Op
	e.LogFile = e.Op
	e.Hint = e.Op
	e.Metadata = map[string]any{"secret": e.Op}
	if e.Error() != "db.unavailable (correlation_id=req-1)" {
		t.Fatal(e.Error())
	}
	for _, v := range []any{e, *e, struct{ E *logging.OperationalError }{e}, struct{ E logging.OperationalError }{*e}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			text := fmt.Sprintf(verb, v)
			if strings.Contains(text, "canary-7f3a9c") || strings.Contains(text, "63616e6172792d376633613963") {
				t.Fatalf("leak: %s", text)
			}
		}
		b, err := json.Marshal(v)
		if err != nil || strings.Contains(string(b), "canary-7f3a9c") {
			t.Fatalf("JSON: %s %v", b, err)
		}
	}
	for _, v := range []interface{ MarshalText() ([]byte, error) }{e, *e} {
		b, err := v.MarshalText()
		if err != nil || string(b) != "db.unavailable (correlation_id=req-1)" {
			t.Fatalf("text: %s %v", b, err)
		}
	}
	b, _ := json.Marshal(e)
	if string(b) != `{"code":"db.unavailable","correlation_id":"req-1","public":{"attempt":3}}` {
		t.Fatal(string(b))
	}
	var decoded logging.OperationalError
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Code != e.Code || decoded.CorrelationID != "req-1" || decoded.Public["attempt"] != float64(3) || decoded.Metadata != nil {
		t.Fatal("round trip")
	}
	e.Public = map[string]any{"nan": math.NaN(), "inf": math.Inf(1), "struct": struct{}{}, "error": cause, "map": map[string]any{}, "url": "postgres://u:pw123456@h"}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), "[REDACTED:not_public]") != 5 || strings.Contains(string(b), "pw123456") {
		t.Fatal(string(b))
	}
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Public["url"] != "postgres://u:***@h" {
		t.Fatalf("public URL = %v", decoded.Public["url"])
	}
	e.Code = ""
	if e.Error() != "operational error (correlation_id=req-1)" {
		t.Fatal(e.Error())
	}
	e.CorrelationID = ""
	e.Public = nil
	if e.Error() != "operational error" {
		t.Fatal(e.Error())
	}
	if b, err := json.Marshal(e); err != nil || string(b) != `{"code":""}` {
		t.Fatalf("empty: %s %v", b, err)
	}
	var nilError *logging.OperationalError
	if b, err := json.Marshal(nilError); err != nil || string(b) != "null" {
		t.Fatalf("nil JSON: %s %v", b, err)
	}
	if nilError.Error() != "<nil>" || nilError.Unwrap() != nil || len(nilError.LogValue().Group()) != 0 {
		t.Fatal("nil receiver")
	}
}

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1010
func TestOperationalErrorTokens(t *testing.T) {
	for _, s := range []string{"db.unavailable", "E-42", strings.Repeat("a", 64), "dial tcp 10.0.0.5:5432: refused", ".x", "a b", "x\ny", strings.Repeat("a", 65)} {
		e := logging.NewOperationalError(s, nil)
		e.CorrelationID = s
		valid := s == "db.unavailable" || s == "E-42" || s == strings.Repeat("a", 64)
		if valid {
			if e.Error() != s+" (correlation_id="+s+")" {
				t.Fatal(e.Error())
			}
		} else {
			if e.Error() != "invalid_code (correlation_id=invalid_id)" {
				t.Fatal(e.Error())
			}
		}
		wantCode, wantID := s, s
		if !valid {
			wantCode, wantID = "invalid_code", "invalid_id"
		}
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		var envelope map[string]any
		if err := json.Unmarshal(b, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope["code"] != wantCode || envelope["correlation_id"] != wantID {
			t.Fatal(envelope)
		}
		attrs := map[string]string{}
		for _, a := range e.LogValue().Group() {
			attrs[a.Key] = a.Value.String()
		}
		if attrs["code"] != wantCode || attrs["correlation_id"] != wantID {
			t.Fatal(attrs)
		}
	}
	seen := map[string]bool{}
	pattern := regexp.MustCompile(`^[0-9a-f]{16}$`)
	for i := 0; i < 1000; i++ {
		id := logging.NewOperationalError("", nil).CorrelationID
		if seen[id] || !pattern.MatchString(id) {
			t.Fatal(id)
		}
		seen[id] = true
	}
}

// DHF-TEST: keel/requirement-217
// DHF-TEST: keel/ac-1011
func TestOperationalErrorOrdinaryLog(t *testing.T) {
	cause := &fs.PathError{Op: "open", Path: "/canary-7f3a9c", Err: fs.ErrNotExist}
	e := logging.NewOperationalError("fs.missing", cause)
	w := fmt.Errorf("sync: %w", e)
	var path *fs.PathError
	var op *logging.OperationalError
	if !errors.Is(w, fs.ErrNotExist) || !errors.As(w, &path) || path != cause || !errors.As(w, &op) || op != e {
		t.Fatal("chain")
	}
	logger, capture := newJSONCaptureLogger(t, "test")
	e.Detail = "postgres://u:pw123456@h"
	e.Metadata = map[string]any{"task": "collision", "detail": "postgres://u:pw123456@h"}
	e.Task = "sync"
	e.StartLine = 3
	e.ExitStatus = 4
	e.Hint = "inspect"
	e.LogFile = "run.log"
	for _, v := range []error{e, w} {
		logger.Error("failed", slog.Any("err", v))
		b, _ := json.Marshal(capture.LastRecord())
		if strings.Contains(string(b), "canary-7f3a9c") || strings.Contains(string(b), "root_cause") || strings.Contains(string(b), "pw123456") {
			t.Fatal(string(b))
		}
	}
}

// DHF-TEST: keel/requirement-217
func TestOperationalError_LogValue_RedactsStringMetadata(t *testing.T) {
	logger, capture := newJSONCaptureLogger(t, "test-svc")

	opErr := &logging.OperationalError{
		Op:     "http_call",
		Detail: "upstream request failed",
		Metadata: map[string]any{
			"auth_header": "Bearer abc123", // string — must be redacted
			"retry_count": 3,               // int — must pass through unchanged (KD8)
		},
	}

	logger.Error("upstream error", slog.Any("err", opErr))

	got := capture.LastRecord()
	if got == nil {
		t.Fatal("LastRecord returned nil")
	}

	errGroup, ok := got["err"].(map[string]any)
	if !ok {
		t.Fatalf("expected got[\"err\"] to be map[string]any, got %T", got["err"])
	}

	// String metadata value: Bearer token must be redacted.
	authHeader, _ := errGroup["auth_header"].(string)
	if strings.Contains(authHeader, "abc123") {
		t.Errorf("auth_header still contains token: %s", authHeader)
	}
	if !strings.Contains(authHeader, "Bearer [REDACTED]") {
		t.Errorf("auth_header missing redaction marker, got: %s", authHeader)
	}

	// Non-string metadata value: must pass through unchanged per KD8.
	// JSON numbers unmarshal to float64.
	retryCount, ok := errGroup["retry_count"]
	if !ok {
		t.Error("retry_count missing from group — non-string metadata must be emitted (KD8)")
	} else if retryCount != float64(3) {
		t.Errorf("retry_count = %v (%T), want float64(3)", retryCount, retryCount)
	}
}

// DHF-TEST: keel/requirement-217
func TestOperationalError_LogValue_ReservedKeyCollision(t *testing.T) {
	logger, capture := newJSONCaptureLogger(t, "test-svc")

	opErr := &logging.OperationalError{
		Op:     "carrier_op",
		Detail: "carrier_message",
		Metadata: map[string]any{
			"op":         "metadata_op_value",         // reserved — must be dropped
			"message":    "metadata_message_value",    // reserved — must be dropped
			"root_cause": "metadata_root_cause_value", // reserved — must be dropped
			"extra_key":  "extra_value",               // normal — must be present
		},
	}

	logger.Warn("collision test", slog.Any("err", opErr))

	got := capture.LastRecord()
	if got == nil {
		t.Fatal("LastRecord returned nil")
	}

	errGroup, ok := got["err"].(map[string]any)
	if !ok {
		t.Fatalf("expected got[\"err\"] to be map[string]any, got %T", got["err"])
	}

	// Carrier's own values must be present and unmodified.
	if op, _ := errGroup["op"].(string); op != "carrier_op" {
		t.Errorf("err.op = %q, want %q (carrier value must win)", op, "carrier_op")
	}
	if msg, _ := errGroup["message"].(string); msg != "carrier_message" {
		t.Errorf("err.message = %q, want %q (carrier value must win)", msg, "carrier_message")
	}
	if rc, _ := errGroup["root_cause"].(string); rc != "" {
		t.Errorf("err.root_cause = %q, want %q (carrier value must win)", rc, "carrier_root_cause")
	}

	// Normal metadata key must still be present.
	if extra, _ := errGroup["extra_key"].(string); extra != "extra_value" {
		t.Errorf("err.extra_key = %q, want %q", extra, "extra_value")
	}
}
