package redact

import (
	"encoding/json"
	"github.com/david-aggeler/keel/redact"
	"log/slog"
)

// Value is an internal proof that a line has already been redacted. Its field
// is private and the package cannot be imported by consumers. It intentionally
// does not implement slog.LogValuer: Resolve must preserve this proof until the
// built-in sink renders it. External handlers receive an ordinary string.
//
// DHF-REQ: keel/requirement-206
type Value struct{ text string }

// Seal marks already-redacted bytes. Only the exec line and failure-tail paths
// may call this after their redaction and bounded truncation steps.
func Seal(text string) Value { return Value{text: text} }

// String renders the already-redacted text without running the engine again.
func (v Value) String() string { return v.text }

// MarshalJSON preserves a string value in injected JSON sinks.
func (v Value) MarshalJSON() ([]byte, error) { return json.Marshal(v.text) }

// Handler identifies a keel handler that accepts sealed values and normalizes
// them before external fan-out. Derivation preserves this capability.
// DHF-REQ: keel/requirement-206
type Handler struct{ slog.Handler }

func (h Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return Handler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h Handler) WithGroup(name string) slog.Handler {
	return Handler{Handler: h.Handler.WithGroup(name)}
}

// Redactor forwards the optional family-engine capability.
func (h Handler) Redactor() *redact.Engine {
	if r, ok := h.Handler.(interface{ Redactor() *redact.Engine }); ok {
		return r.Redactor()
	}
	return redact.Default()
}
