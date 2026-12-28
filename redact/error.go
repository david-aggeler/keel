package redact

import (
	"fmt"
	"io"
	"strconv"
)

// RedactError masks err's text once while preserving its cause for errors.Is
// and errors.As. Nil stays nil; clean errors retain their identity. A nil
// Engine uses Default. Unwrapping the result exposes the original text.
//
// DHF-REQ: keel/requirement-242
func (e *Engine) RedactError(err error) error {
	if err == nil {
		return nil
	}
	original := err.Error()
	text := e.RedactString(original)
	if text == original {
		return err
	}
	return &redactedError{cause: err, text: text}
}

type redactedError struct {
	cause error
	text  string
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.cause }

// Format protects the cause even from reflective formatting such as %#v.
func (e *redactedError) Format(s fmt.State, verb rune) {
	text := e.text
	if verb == 'q' {
		text = strconv.Quote(text)
	}
	_, _ = io.WriteString(s, text)
}
