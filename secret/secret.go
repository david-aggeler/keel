// Package secret holds credential material in opaque carriers.
//
// A Value holds one secret; a URL holds one URL with credentials. Neither
// type exposes its storage: every formatting, logging and default encoding
// path renders a masked form, and the cleartext leaves a carrier only through
// Use, through the write-only Cleartext form, or into an Authorization header.
// The zero value of every carrier is unset. The carriers are not comparable;
// compare two values with Value.Matches.
//
// Every loader (LookupEnv, ReadFile, ParseURL, ParseBearer and the text and
// JSON decoders) refuses input that contains a redaction marker (***,
// [REDACTED] or [REDACTED:<label>]) anywhere, so a configuration that went
// through a redacted export fails at load. New is a constructor and does not
// check its input.
//
// The package imports only the standard library and keel internal packages.
//
// DHF-REQ: keel/requirement-225
package secret

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/david-aggeler/keel/internal/redaction"
)

// ErrUnset is returned, or wrapped, by every call that needs a set carrier
// and receives an unset one.
//
// DHF-REQ: keel/requirement-225
var ErrUnset = errors.New("keel/secret: secret is not set")

var (
	errMarker   = errors.New("keel/secret: input contains a redaction marker")
	errJSON     = errors.New("keel/secret: expected JSON string or null")
	errNilFunc  = errors.New("keel/secret: nil function")
	errMaskText = "[REDACTED]"
)

// wrapError carries a fixed text and wraps a cause that errors.Is and
// errors.As reach. The text never holds the cause's text.
type wrapError struct {
	msg   string
	cause error
}

func (e *wrapError) Error() string { return e.msg }
func (e *wrapError) Unwrap() error { return e.cause }

// Value holds one secret. The zero value is unset. A Value is immutable and
// safe for concurrent use. No field holds the secret in a form that fmt or
// reflect prints.
//
// DHF-REQ: keel/requirement-225
type Value struct{ held func() []byte }

// New wraps a secret that the program holds. An empty string gives the zero
// value. New does not check for redaction markers.
//
// DHF-REQ: keel/requirement-225
func New(cleartext string) Value {
	if cleartext == "" {
		return Value{}
	}
	return fromBytes([]byte(cleartext))
}

// fromBytes takes ownership of b.
func fromBytes(b []byte) Value {
	if len(b) == 0 {
		return Value{}
	}
	return Value{held: func() []byte { return b }}
}

// LookupEnv reads the environment variable name. The bool is true when the
// variable exists, as in os.LookupEnv. An empty value gives the zero Value,
// true and a nil error. A value that contains a redaction marker gives the
// zero Value, true and an error.
//
// DHF-REQ: keel/requirement-225, keel/requirement-227
func LookupEnv(name string) (Value, bool, error) {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return Value{}, false, nil
	}
	if redaction.Contains(raw) {
		return Value{}, true, errMarker
	}
	return New(raw), true, nil
}

// ReadFile reads the file name and removes at most one trailing line ending
// (\n or \r\n). It does not check the file mode and follows symbolic links,
// so Docker and Kubernetes secret mounts load. An empty result gives the zero
// Value and a nil error. A read error is wrapped with the prefix keel/secret:.
//
// DHF-REQ: keel/requirement-225, keel/requirement-227
func ReadFile(name string) (Value, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return Value{}, fmt.Errorf("keel/secret: %w", err)
	}
	trimmed := b
	if bytes.HasSuffix(trimmed, []byte("\r\n")) {
		trimmed = trimmed[:len(trimmed)-2]
	} else if bytes.HasSuffix(trimmed, []byte("\n")) {
		trimmed = trimmed[:len(trimmed)-1]
	}
	if redaction.Contains(string(trimmed)) {
		clear(b)
		return Value{}, errMarker
	}
	if len(trimmed) == 0 {
		return Value{}, nil
	}
	return fromBytes(trimmed), nil
}

// IsSet reports whether the Value holds a secret.
func (v Value) IsSet() bool { return v.held != nil }

// IsZero reports whether the Value is unset, for omitzero.
func (v Value) IsZero() bool { return v.held == nil }

// Matches reports whether both values are set and hold equal bytes. Two unset
// values do not match. The comparison is constant-time for equal lengths;
// the length is not hidden.
func (v Value) Matches(other Value) bool {
	if !v.IsSet() || !other.IsSet() {
		return false
	}
	return subtle.ConstantTimeCompare(v.held(), other.held()) == 1
}

// Use calls fn once with a new slice that holds the cleartext and overwrites
// the slice with zero bytes after fn returns or panics. The slice is valid
// only inside fn. Use returns the error of fn unchanged, ErrUnset for an
// unset Value, and an error for a nil fn.
//
// DHF-REQ: keel/requirement-228
func (v Value) Use(fn func(cleartext []byte) error) error {
	if !v.IsSet() {
		return ErrUnset
	}
	return lend(v.held(), fn)
}

func lend(src []byte, fn func([]byte) error) error {
	if fn == nil {
		return errNilFunc
	}
	b := append([]byte(nil), src...)
	defer clear(b)
	return fn(b)
}

// Cleartext returns the write-only form of the Value. An unset Value gives a
// Cleartext whose IsZero is true.
//
// DHF-REQ: keel/requirement-228
func (v Value) Cleartext() Cleartext {
	if !v.IsSet() {
		return Cleartext{}
	}
	return Cleartext(v)
}

// String returns [REDACTED], or the empty string when unset.
func (v Value) String() string {
	if !v.IsSet() {
		return ""
	}
	return errMaskText
}

// Format writes the masked form for every verb; width, precision and flags
// do not change it.
func (v Value) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, v.String()) }

// LogValue returns the masked form for log/slog.
func (v Value) LogValue() slog.Value { return slog.StringValue(v.String()) }

// MarshalText returns the masked form.
func (v Value) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// MarshalJSON returns the masked form as a JSON string.
func (v Value) MarshalJSON() ([]byte, error) { return json.Marshal(v.String()) }

// UnmarshalText loads a Value. Empty input gives the zero Value. Input that
// contains a redaction marker is refused; the receiver keeps its value on
// every failure.
//
// DHF-REQ: keel/requirement-227
func (v *Value) UnmarshalText(text []byte) error {
	if redaction.Contains(string(text)) {
		return errMarker
	}
	*v = fromBytes(append([]byte(nil), text...))
	return nil
}

// UnmarshalJSON loads a Value from a JSON string or null. null gives the zero
// Value. Any other JSON value is refused; the receiver keeps its value on
// every failure.
//
// DHF-REQ: keel/requirement-227
func (v *Value) UnmarshalJSON(data []byte) error {
	s, err := decodeJSONString(data)
	if err != nil {
		return err
	}
	return v.UnmarshalText([]byte(s))
}

// decodeJSONString decodes a JSON string or null without repeating input.
func decodeJSONString(data []byte) (string, error) {
	t := bytes.TrimSpace(data)
	if string(t) == "null" {
		return "", nil
	}
	if len(t) == 0 || t[0] != '"' {
		return "", errJSON
	}
	var s string
	if json.Unmarshal(t, &s) != nil {
		return "", errJSON
	}
	return s, nil
}
