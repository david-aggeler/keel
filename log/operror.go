package log

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"reflect"
	"regexp"
)

// OperationalError carries a public face and private diagnostic context.
// DHF-REQ: keel/requirement-217
type OperationalError struct {
	// Code is the consumer-supplied public classification.
	Code string
	// CorrelationID joins the public error to its host diagnostic.
	CorrelationID string
	// Public holds metadata explicitly marked safe for remote callers.
	Public     map[string]any
	cause      func() error
	Op         string         // operation/handler name, e.g. "link_blocks"
	Detail     string         // human-facing summary, e.g. "cross-product link rejected"
	Task       string         // failing task label, e.g. "ci:vet"
	LogFile    string         // run-log file carrying the task's records
	StartLine  int            // 1-based line number of the task's first run-log record
	ExitStatus int            // process exit code to return for this failure
	Hint       string         // human instruction pointing at LogFile and StartLine
	Metadata   map[string]any // structured context; string values are redacted in LogValue
}

// ExitCode returns the process exit status, or zero on a nil receiver.
// DHF-REQ: keel/requirement-33, keel/requirement-217
func (e *OperationalError) ExitCode() int {
	if e == nil {
		return 0
	}
	return e.ExitStatus
}

// Error renders the public code and correlation id, or <nil> on a nil receiver.
func (e *OperationalError) Error() string {
	if e == nil {
		return "<nil>"
	}
	code := publicToken(e.Code, "invalid_code")
	if code == "" {
		code = "operational error"
	}
	if e.CorrelationID != "" {
		code += " (correlation_id=" + publicToken(e.CorrelationID, "invalid_id") + ")"
	}
	return code
}

// Unwrap exposes the private cause for errors.Is and errors.As.
func (e *OperationalError) Unwrap() error {
	if e == nil {
		return nil
	}
	if e.cause != nil {
		return e.cause()
	}
	return nil
}

// reservedLogKeys are the keys that LogValue emits for the carrier's own fields.
// Metadata entries with these keys are silently dropped to avoid duplicate/ambiguous
// attrs in the emitted group.
var reservedLogKeys = map[string]struct{}{
	"code": {}, "correlation_id": {}, "public": {}, "err": {}, "correlation_id_replaced": {},
	"op":         {},
	"message":    {},
	"root_cause": {},
	"task":       {},
	"log_file":   {},
	"start_line": {},
	"exit_code":  {},
	"hint":       {},
}

// LogValue implements [log/slog.LogValuer] by returning a group of the error's
// public fields, non-empty diagnostic fields, and non-reserved Metadata entries.
// It omits the private cause; use [Logger.Failure] or [Logger.FailureContext] to
// log the cause on host sinks. LogFile, Hint, and string Metadata values are
// redacted with the default redactor; non-string Metadata values pass through to
// the log boundary. Metadata keys that collide with reserved failure or carrier
// fields (code, correlation_id, public, err, correlation_id_replaced, op,
// message, root_cause, task, log_file, start_line, exit_code, and hint) are
// dropped. A nil receiver returns an empty group.
//
// DHF-REQ: keel/requirement-18
func (e *OperationalError) LogValue() slog.Value {
	if e == nil {
		return slog.GroupValue()
	}
	attrs := []slog.Attr{slog.String("code", publicToken(e.Code, "invalid_code"))}
	if e.CorrelationID != "" {
		attrs = append(attrs, slog.String("correlation_id", publicToken(e.CorrelationID, "invalid_id")))
	}
	if p := e.publicValues(); len(p) > 0 {
		values := make([]slog.Attr, 0, len(p))
		for k, v := range p {
			values = append(values, slog.Any(k, v))
		}
		attrs = append(attrs, slog.Attr{Key: "public", Value: slog.GroupValue(values...)})
	}
	if e.Op != "" {
		attrs = append(attrs, slog.String("op", e.Op))
	}
	if e.Detail != "" {
		attrs = append(attrs, slog.String("message", e.Detail))
	}

	if e.Task != "" {
		attrs = append(attrs, slog.String("task", e.Task))
	}
	if e.LogFile != "" {
		attrs = append(attrs, slog.String("log_file", redactString(e.LogFile)))
	}
	if e.StartLine > 0 {
		attrs = append(attrs, slog.Int("start_line", e.StartLine))
	}
	if e.ExitStatus != 0 {
		attrs = append(attrs, slog.Int("exit_code", e.ExitStatus))
	}
	if e.Hint != "" {
		attrs = append(attrs, slog.String("hint", redactString(e.Hint)))
	}
	for k, v := range e.Metadata {
		if _, reserved := reservedLogKeys[k]; reserved {
			continue // silently drop; carrier's own field wins
		}
		if s, ok := v.(string); ok {
			attrs = append(attrs, slog.String(k, redactString(s)))
		} else {
			attrs = append(attrs, slog.Any(k, v)) // KD8: non-strings unredacted by contract
		}
	}
	return slog.GroupValue(attrs...)
}

// Compile-time assertions: *OperationalError must satisfy both interfaces.
var _ error = (*OperationalError)(nil)
var _ slog.LogValuer = (*OperationalError)(nil)

var publicTokenPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func publicToken(s, invalid string) string {
	if s != "" && !publicTokenPattern.MatchString(s) {
		return invalid
	}
	return s
}
func newCorrelationID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("keel/log: correlation id: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// NewOperationalError constructs a public error with an opaque private cause.
// DHF-REQ: keel/requirement-217
func NewOperationalError(code string, cause error) *OperationalError {
	return &OperationalError{Code: code, CorrelationID: newCorrelationID(), cause: func() error { return cause }}
}

// Format renders only the public text, including for copied values.
func (e OperationalError) Format(s fmt.State, verb rune) {
	text := (&e).Error()
	switch verb {
	case 'q':
		_, _ = io.WriteString(s, fmt.Sprintf("%q", text))
	case 'x':
		_, _ = io.WriteString(s, fmt.Sprintf("%x", text))
	default:
		_, _ = io.WriteString(s, text)
	}
}

// MarshalText renders the public text.
func (e OperationalError) MarshalText() ([]byte, error) { return []byte((&e).Error()), nil }
func (e OperationalError) publicValues() map[string]any {
	if len(e.Public) == 0 {
		return nil
	}
	out := make(map[string]any, len(e.Public))
	for k, v := range e.Public {
		if v == nil {
			out[k] = "[REDACTED:not_public]"
			continue
		}
		r := reflect.ValueOf(v)
		switch r.Kind() {
		case reflect.String:
			out[k] = redactString(r.String())
		case reflect.Bool:
			out[k] = r.Bool()
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			out[k] = r.Int()
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			out[k] = r.Uint()
		case reflect.Float32, reflect.Float64:
			f := r.Float()
			if math.IsNaN(f) || math.IsInf(f, 0) {
				out[k] = "[REDACTED:not_public]"
			} else {
				out[k] = f
			}
		default:
			out[k] = "[REDACTED:not_public]"
		}
	}
	return out
}

// MarshalJSON renders only the public envelope.
func (e OperationalError) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		// Code is the consumer-supplied public classification.
		Code string `json:"code"`
		// CorrelationID joins the public error to its host diagnostic.
		CorrelationID string `json:"correlation_id,omitempty"`
		// Public holds metadata explicitly marked safe for remote callers.
		Public map[string]any `json:"public,omitempty"`
	}{publicToken(e.Code, "invalid_code"), publicToken(e.CorrelationID, "invalid_id"), e.publicValues()})
}

// UnmarshalJSON decodes only public fields and preserves existing diagnostics.
func (e *OperationalError) UnmarshalJSON(b []byte) error {
	var v struct {
		// Code is the consumer-supplied public classification.
		Code string `json:"code"`
		// CorrelationID joins the public error to its host diagnostic.
		CorrelationID string `json:"correlation_id"`
		// Public holds metadata explicitly marked safe for remote callers.
		Public map[string]any `json:"public"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	e.Code = v.Code
	e.CorrelationID = v.CorrelationID
	e.Public = v.Public
	return nil
}
