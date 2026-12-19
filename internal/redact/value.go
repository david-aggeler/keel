package redact

import "encoding/json"

// Value is an internal proof that a line has already been redacted. Its field
// is private and the package cannot be imported by consumers. It intentionally
// does not implement slog.LogValuer: Resolve must preserve this proof until the
// sink renders it. Injected JSON and text handlers see a string on the wire.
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
