package redact

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
)

type counterFamily struct {
	mu     sync.Mutex
	values map[string]uint64
}

func (e *Engine) count(rule string) {
	c := e.state().counts
	c.mu.Lock()
	c.values[rule]++
	c.mu.Unlock()
}

// Finding describes a replacement in input bytes without retaining input.
type Finding struct {
	Rule           string
	Offset, Length int
}

// Find reports replacements without changing counters.
// DHF-REQ: keel/requirement-215
func (e *Engine) Find(b []byte) []Finding {
	spans := e.effective().collectSpans(string(b))
	var result []Finding
	for _, s := range spans {
		result = append(result, Finding{s.name, s.start, s.end - s.start})
	}
	return result
}

// Stats returns a copy of family replacement counts.
// DHF-REQ: keel/requirement-215
func (e *Engine) Stats() map[string]uint64 {
	c := e.effective().state().counts
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[string]uint64, len(c.values))
	for k, v := range c.values {
		result[k] = v
	}
	return result
}

// Check refuses input containing secrets, without counting replacements.
// DHF-REQ: keel/requirement-215
func (e *Engine) Check(b []byte) error {
	var findings []Finding
	for _, s := range e.effective().collectSpans(string(b)) {
		if !s.isAlias {
			findings = append(findings, Finding{s.name, s.start, s.end - s.start})
		}
	}
	if len(findings) == 0 {
		return nil
	}
	return &SecretFoundError{held: func() []Finding { return findings }}
}

// SecretFoundError reports secret locations safely, retaining no input text.
type SecretFoundError struct{ held func() []Finding }

// Findings returns an independent copy of secret locations.
func (e *SecretFoundError) Findings() []Finding {
	if e == nil || e.held == nil {
		return nil
	}
	return append([]Finding(nil), e.held()...)
}
func (e *SecretFoundError) Error() string {
	f := e.Findings()
	if len(f) == 0 {
		return "keel/redact: found 0 secrets"
	}
	rule := f[0].Rule
	if strings.HasPrefix(rule, "value:") {
		rule = "registered_value"
	}
	if len(f) == 1 {
		return fmt.Sprintf("keel/redact: found 1 secret (%s at offset %d)", rule, f[0].Offset)
	}
	return fmt.Sprintf("keel/redact: found %d secrets (first: %s at offset %d)", len(f), rule, f[0].Offset)
}

// Format keeps all formatting verbs safe for remote error reporting.
func (e *SecretFoundError) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, e.Error()) }

// MarshalJSON encodes the safe error text.
func (e *SecretFoundError) MarshalJSON() ([]byte, error) { return json.Marshal(e.Error()) }
