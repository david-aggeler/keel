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
// Rule names the match that won the merge and chose the marker: a default
// rule id, a consumer Rule id, "value:<label>" or "alias". MatchedRules lists every
// match merged into the span, Rule first, each once, so a registered value
// under a grammar rule stays visible.
//
// DHF-REQ: keel/requirement-215
type Finding struct {
	// Rule names the match that won the merge and chose the marker: a default rule ID, a consumer Rule.ID, "value:<label>", or "alias".
	// Its zero value is the empty string.
	// Findings returned by Engine.Find and SecretFoundError.Findings always set Rule.
	Rule string
	// Offset is the zero-based byte offset in the input where the replaced span starts.
	// Its zero value is 0, which refers to the first byte of the input.
	Offset int
	// Length is the length of the replaced span in bytes.
	// Its zero value is 0, which represents an empty span such as a blank line inside a private_key block.
	Length int
	// MatchedRules lists every match merged into the span, with Rule first and each name once.
	// Its zero value is nil.
	// Findings returned by Engine.Find and SecretFoundError.Findings always contain at least Rule.
	MatchedRules []string
}

func newFinding(s registrySpan) Finding {
	rules := make([]string, 0, len(s.rules)+1)
	rules = append(rules, s.name)
	for _, r := range s.rules {
		if r != s.name {
			rules = append(rules, r)
		}
	}
	return Finding{Rule: s.name, Offset: s.start, Length: s.end - s.start, MatchedRules: rules}
}

// Find reports replacements without changing counters.
// DHF-REQ: keel/requirement-215
func (e *Engine) Find(b []byte) []Finding {
	spans := e.effective().collectSpans(string(b))
	var result []Finding
	for _, s := range spans {
		result = append(result, newFinding(s))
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
			findings = append(findings, newFinding(s))
		}
	}
	if len(findings) == 0 {
		return nil
	}
	return &SecretFoundError{held: func() []Finding { return findings }}
}

// SecretFoundError reports secret locations safely, retaining no input text.
// DHF-REQ: keel/requirement-215
type SecretFoundError struct{ held func() []Finding }

// Findings returns an independent copy of secret locations.
func (e *SecretFoundError) Findings() []Finding {
	if e == nil || e.held == nil {
		return nil
	}
	return append([]Finding(nil), e.held()...)
}

// Error returns a summary with the "keel/redact:" prefix giving the secret count and the first rule and byte offset.
// It replaces any "value:<label>" rule name with "registered_value" so the text exposes no input bytes or secret labels.
// A nil or empty receiver returns "keel/redact: found 0 secrets".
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
