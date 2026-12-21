// Package redact masks credentials in strings, byte slices and line-oriented
// streams. Engines are immutable and safe for concurrent use. A Writer belongs
// to one stream and must not be used concurrently.
package redact

import (
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
)

// Rule adds a consumer-specific mask. ID is a 1–64 byte ASCII label containing
// letters, digits, dots, underscores or hyphens. Pattern is an RE2 expression;
// capture group 1 is masked when it participates, otherwise the whole match is
// masked.
// Trigger is a literal of at least three bytes, matched without ASCII case.
// Every input matched by Pattern must contain Trigger. The marker is
// [REDACTED:<ID>]. Build validates all fields.
type Rule struct {
	ID      string
	Pattern string
	Trigger string
}

// Builder collects consumer rules in addition to the defaults. Its zero value
// is ready for use. Builders are not safe for concurrent modification.
type Builder struct{ storage func() *builderState }
type builderState struct {
	counts       *counterFamily
	aliases      []alias
	configErrors []error
	rules        []Rule
	registry     *registryBuilder
}

func (b *Builder) state() *builderState {
	if b.storage == nil {
		state := &builderState{}
		b.storage = func() *builderState { return state }
	}
	return b.storage()
}

// NewBuilder starts a builder containing the default rules.
func NewBuilder() *Builder { return &Builder{} }

// AddRule collects a rule. Validation is deferred until Build.
func (b *Builder) AddRule(r Rule) *Builder { b.state().rules = append(b.state().rules, r); return b }

// Build validates all collected rules and returns an independent engine.
// Further changes to the builder do not affect the returned engine.
//
// DHF-REQ: keel/requirement-206
func (b *Builder) Build() (*Engine, error) {
	if err := b.configError(); err != nil {
		return nil, err
	}
	rules := append([]compiledRule(nil), defaultRules...)
	ids := make(map[string]bool, len(rules)+len(b.state().rules))
	for _, r := range rules {
		ids[r.id] = true
	}
	for _, r := range b.state().rules {
		if !labelPattern.MatchString(r.ID) {
			return nil, fmt.Errorf("keel/redact: invalid rule ID %q", r.ID)
		}
		if ids[r.ID] {
			return nil, fmt.Errorf("keel/redact: duplicate rule ID %q", r.ID)
		}
		if len(r.Trigger) < 3 {
			return nil, fmt.Errorf("keel/redact: rule %q trigger must contain at least 3 bytes", r.ID)
		}
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			return nil, fmt.Errorf("keel/redact: rule %q invalid pattern", r.ID)
		}
		rules = append(rules, compiledRule{id: r.ID, trigger: asciiLower(r.Trigger), re: re, capture: true})
		ids[r.ID] = true
	}
	registry, err := b.buildRegistry()
	if err != nil {
		return nil, err
	}
	seenAliases := map[string]bool{}
	for _, a := range b.state().aliases {
		if len(a.value) < 3 || seenAliases[a.value] {
			return nil, fmt.Errorf("keel/redact: short or duplicate alias")
		}
		seenAliases[a.value] = true
	}
	if len(b.state().aliases) > 0 && registry == nil {
		registry = &registryEngine{}
	}
	counts := b.state().counts
	if counts == nil {
		counts = &counterFamily{values: map[string]uint64{}}
	}
	state := &engineState{counts: counts, rules: rules, registry: registry, aliases: append([]alias(nil), b.state().aliases...)}
	if registry != nil {
		state.triggers = compileTriggers(rules, registry.values)
	}
	return newEngine(state), nil
}

// Engine is an immutable redactor. A nil *Engine uses Default.
//
// DHF-REQ: keel/requirement-206
type Engine struct{ storage func() *engineState }

func (e *Engine) state() *engineState  { return e.storage() }
func newEngine(s *engineState) *Engine { return &Engine{storage: func() *engineState { return s }} }

type engineState struct {
	counts   *counterFamily
	aliases  []alias
	rules    []compiledRule
	registry *registryEngine
	triggers *triggerMachine
	// The observer is set only by test helpers, never by the public API.
	observe         atomic.Pointer[func(string)]
	observePatterns atomic.Pointer[func(string)]
}

type compiledRule struct {
	id          string
	trigger     string
	re          *regexp.Regexp
	replacement func(string) string
	capture     bool
	unicodeFold bool
	find        func(string) [][]int
	boundary    bool
	exactClass  string
}

var labelPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var defaultEngine = newEngine(&engineState{rules: defaultRules, counts: &counterFamily{values: map[string]uint64{}}})

// Default returns the shared engine containing only the default rules.
func Default() *Engine { return defaultEngine }

func (e *Engine) effective() *Engine {
	if e == nil || e.storage == nil {
		return defaultEngine
	}
	return e
}

// Append appends the masked src to dst. Clean input allocates nothing when dst
// has sufficient capacity. It does not modify src except through dst's append
// storage, following the usual append convention.
//
// DHF-REQ: keel/requirement-206
func (e *Engine) Append(dst, src []byte) []byte {
	e = e.effective()
	if e.state().triggers != nil {
		if len(e.state().aliases) == 0 && !triggerMatch(e.state().triggers, src) {
			return append(dst, src...)
		}
		return append(dst, e.RedactString(string(src))...)
	}
	for _, r := range e.state().rules {
		if containsFold(src, r.trigger, r.unicodeFold) {
			return append(dst, e.RedactString(string(src))...)
		}
	}
	return append(dst, src...)
}

// RedactString returns s with credentials masked. Clean input is returned
// unchanged without allocating.
//
// DHF-REQ: keel/requirement-206
func (e *Engine) RedactString(s string) string {
	s, _ = e.RedactStringWithOffsets(s, nil)
	return s
}

// RedactStringWithOffsets also maps byte offsets into the masked result. An
// offset strictly inside a replaced span maps to -1; the start and end map to
// the marker's start and end. The input offsets slice is never modified.
//
// DHF-REQ: keel/requirement-206
func (e *Engine) RedactStringWithOffsets(s string, offsets []int) (string, []int) {
	e = e.effective()
	return e.redactRegistry(s, offsets)
}

func (e *Engine) redactLegacy(s string, offsets []int) (string, []int) {
	e = e.effective()
	if e.state().registry != nil {
		if len(e.state().aliases) == 0 && !triggerMatch(e.state().triggers, s) {
			return s, append([]int(nil), offsets...)
		}
		return e.redactRegistry(s, offsets)
	}
	if observer := e.state().observe.Load(); observer != nil {
		(*observer)(s)
	}
	mapped := append([]int(nil), offsets...)
	// Track PEM line boundaries through earlier substitutions. Detecting the
	// block after token replacement could mistake a masked base64 line for a
	// foreign line and expose the rest of the block.
	// DHF-REQ: keel/requirement-213
	userOffsets := len(mapped)
	var privateSpans [][]int
	var framing []bool
	if containsFold(s, "private key-----", false) {
		privateSpans = privateKeySpans(s)
		for _, span := range privateSpans {
			mapped = append(mapped, span...)
			framing = append(framing, strings.Contains(s[span[0]:span[1]], "-----BEGIN "))
		}
	}
	for _, r := range e.state().rules {
		if r.id == "private_key" && r.find != nil && len(privateSpans) > 0 {
			var spans [][]int
			for i := range privateSpans {
				start, end := mapped[userOffsets+2*i], mapped[userOffsets+2*i+1]
				if start < 0 || end < start {
					continue
				}
				// An earlier enclosing header or JSON rule owns framing it has
				// already replaced. Body lines still get the private-key marker.
				if framing[i] && !strings.Contains(s[start:end], "-----BEGIN ") {
					continue
				}
				spans = append(spans, []int{start, end})
			}
			if observer := e.state().observePatterns.Load(); observer != nil {
				(*observer)(r.id)
			}
			s, mapped = replaceSpans(s, mapped, spans, func(string) string { return "[REDACTED:private_key]" })
			continue
		}
		if !containsFold(s, r.trigger, r.unicodeFold) {
			continue
		}
		if observer := e.state().observePatterns.Load(); observer != nil {
			(*observer)(r.id)
		}
		if r.find != nil {
			s, mapped = replaceSpans(s, mapped, r.find(s), func(string) string { return "[REDACTED:" + r.id + "]" })
			continue
		}
		if !r.capture {
			s, mapped = replace(s, mapped, r.re, r.replacement)
			continue
		}
		spans := ruleMatchSpans(s, r)
		s, mapped = replaceSpans(s, mapped, spans, func(string) string { return "[REDACTED:" + r.id + "]" })
	}
	if userOffsets == 0 {
		return s, nil
	}
	return s, mapped[:userOffsets]
}

func containsFold[T ~string | ~[]byte](s T, trigger string, unicodeFold bool) bool {
	for i := 0; i+len(trigger) <= len(s); i++ {
		if lower(s[i]) != trigger[0] && !(unicodeFold && s[i] >= 0x80) {
			continue
		}
		j, pos := 0, i
	match:
		for j < len(trigger) && pos < len(s) {
			switch {
			case lower(s[pos]) == trigger[j]:
				pos++
			// Long s and Kelvin sign are the only non-ASCII runes in
			// Unicode simple-fold cycles containing ASCII letters. Default
			// (?i) regexps accept them; consumer triggers stay ASCII-only.
			case unicodeFold && trigger[j] == 's' && pos+1 < len(s) && s[pos] == 0xc5 && s[pos+1] == 0xbf:
				pos += 2
			case unicodeFold && trigger[j] == 'k' && pos+2 < len(s) && s[pos] == 0xe2 && s[pos+1] == 0x84 && s[pos+2] == 0xaa:
				pos += 3
			default:
				break match
			}
			j++
		}
		if j == len(trigger) {
			return true
		}
	}
	return false
}

func lower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// ruleMatchSpans selects captures and enforces token boundaries for both engines.
func ruleMatchSpans(s string, r compiledRule) [][]int {
	if r.find != nil {
		return r.find(s)
	}
	matches := r.re.FindAllStringSubmatchIndex(s, -1)
	spans := make([][]int, 0, len(matches))
	for _, m := range matches {
		span := m[:2]
		// DHF-REQ: keel/requirement-206
		if r.capture && len(m) > 2 && m[2] >= 0 {
			span = m[2:4]
		}
		if span[0] >= 0 {
			if r.boundary && span[0] > 0 && tokenWord(s[span[0]-1]) {
				continue
			}
			if r.exactClass != "" && span[1] < len(s) && strings.ContainsRune(r.exactClass, rune(s[span[1]])) {
				continue
			}
			spans = append(spans, span)
		}
	}
	return spans
}
