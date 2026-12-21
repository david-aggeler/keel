package redact

import (
	"fmt"
	"io"
	"log/slog"
)

// DHF-REQ: keel/requirement-209
func (Builder) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, "[REDACTED:Builder]") }
func (Engine) Format(state fmt.State, _ rune)  { _, _ = io.WriteString(state, "[REDACTED:Engine]") }
func (Writer) Format(state fmt.State, _ rune)  { _, _ = io.WriteString(state, "[REDACTED:Writer]") }
func (Builder) MarshalJSON() ([]byte, error)   { return []byte(`"[REDACTED:Builder]"`), nil }
func (Engine) MarshalJSON() ([]byte, error)    { return []byte(`"[REDACTED:Engine]"`), nil }
func (Writer) MarshalJSON() ([]byte, error)    { return []byte(`"[REDACTED:Writer]"`), nil }
func (Builder) LogValue() slog.Value           { return slog.StringValue("[REDACTED:Builder]") }
func (Engine) LogValue() slog.Value            { return slog.StringValue("[REDACTED:Engine]") }
func (Writer) LogValue() slog.Value            { return slog.StringValue("[REDACTED:Writer]") }
