package secret

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
)

// Cleartext is the write-only form of a carrier, for an intentional write of
// the cleartext, for example to a secret store. MarshalText and MarshalJSON
// write the cleartext; String, Format and LogValue mask it. Cleartext has no
// decode method, and no keel function builds a set Cleartext from input.
//
// DHF-REQ: keel/requirement-228
type Cleartext struct{ held func() []byte }

// IsZero reports whether the Cleartext comes from an unset carrier.
func (c Cleartext) IsZero() bool { return c.held == nil }

// String returns [REDACTED], or the empty string when unset.
func (c Cleartext) String() string {
	if c.IsZero() {
		return ""
	}
	return errMaskText
}

// Format writes the masked form for every verb.
func (c Cleartext) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, c.String()) }

// LogValue returns the masked form for log/slog.
func (c Cleartext) LogValue() slog.Value { return slog.StringValue(c.String()) }

// MarshalText returns the cleartext, or an empty slice when unset.
func (c Cleartext) MarshalText() ([]byte, error) {
	if c.IsZero() {
		return []byte{}, nil
	}
	return append([]byte(nil), c.held()...), nil
}

// MarshalJSON returns the cleartext as a JSON string, or "" when unset.
func (c Cleartext) MarshalJSON() ([]byte, error) {
	if c.IsZero() {
		return []byte(`""`), nil
	}
	return json.Marshal(string(c.held()))
}
