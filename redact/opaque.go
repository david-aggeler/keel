package redact

import (
	"fmt"
	"io"
	"log/slog"
)

// Format writes "[REDACTED:Builder]" to state for every formatting verb.
// It keeps fmt output from exposing registered secrets or aliases held by the builder.
// DHF-REQ: keel/requirement-209
func (Builder) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, "[REDACTED:Builder]") }

// Format writes "[REDACTED:Engine]" to state for every formatting verb.
// It keeps fmt output from exposing registered secrets or aliases held by the engine.
func (Engine) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, "[REDACTED:Engine]") }

// Format writes "[REDACTED:Writer]" to state for every formatting verb.
// It keeps fmt output from exposing buffered text, secrets, or aliases held by the writer.
func (Writer) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, "[REDACTED:Writer]") }

// MarshalJSON returns the JSON string "[REDACTED:Builder]" and a nil error.
// It keeps JSON encoding from exposing registered secrets or aliases held by the builder.
func (Builder) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED:Builder]"`), nil }

// MarshalJSON returns the JSON string "[REDACTED:Engine]" and a nil error.
// It keeps JSON encoding from exposing registered secrets or aliases held by the engine.
func (Engine) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED:Engine]"`), nil }

// MarshalJSON returns the JSON string "[REDACTED:Writer]" and a nil error.
// It keeps JSON encoding from exposing buffered text, secrets, or aliases held by the writer.
func (Writer) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED:Writer]"`), nil }

// LogValue returns the slog.Value string "[REDACTED:Builder]".
// It keeps structured logs from exposing registered secrets or aliases held by the builder.
func (Builder) LogValue() slog.Value { return slog.StringValue("[REDACTED:Builder]") }

// LogValue returns the slog.Value string "[REDACTED:Engine]".
// It keeps structured logs from exposing registered secrets or aliases held by the engine.
func (Engine) LogValue() slog.Value { return slog.StringValue("[REDACTED:Engine]") }

// LogValue returns the slog.Value string "[REDACTED:Writer]".
// It keeps structured logs from exposing buffered text, secrets, or aliases held by the writer.
func (Writer) LogValue() slog.Value { return slog.StringValue("[REDACTED:Writer]") }
