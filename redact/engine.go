// Package redact masks credentials in strings, byte slices and line-oriented
// streams. Engines are immutable and safe for concurrent use. A Writer belongs
// to one stream and must not be used concurrently.
package redact

import (
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/david-aggeler/keel/internal/redaction"
)

// Rule adds a consumer-specific mask. ID is a 1–64 byte ASCII label containing
// letters, digits, dots, underscores or hyphens. Pattern is an RE2 expression;
// capture group 1 is masked when it participates, otherwise the whole match is
// masked.
// Trigger is a literal of at least three bytes, matched without ASCII case.
// Every input matched by Pattern must contain Trigger. The marker is
// [REDACTED:<ID>]. Build validates all fields.
// DHF-REQ: keel/requirement-206
type Rule struct {
	// ID names the rule in [REDACTED:<ID>] markers, findings, and counters.
	// It is a unique label of 1 to 64 ASCII bytes using letters, digits, dots, underscores, or hyphens.
	// An empty ID causes Build to return an error with the "keel/redact:" prefix.
	ID string
	// Pattern is the RE2 regular expression that locates text to mask.
	// When capture group 1 participates in a match, the engine masks that group; otherwise it masks the full match.
	// An empty Pattern compiles in Build and produces no replacements.
	// An invalid Pattern causes Build to return an error with the "keel/redact:" prefix.
	Pattern string
	// Trigger is a literal substring of at least 3 bytes that the engine checks without ASCII case before running Pattern.
	// Every input matched by Pattern must contain Trigger.
	// An empty Trigger or a Trigger shorter than 3 bytes causes Build to return an error with the "keel/redact:" prefix.
	Trigger string
}

// Builder collects consumer rules in addition to the defaults. Its zero value
// is ready for use. Builders are not safe for concurrent modification.
// DHF-REQ: keel/requirement-206, keel/requirement-209, keel/requirement-213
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
// DHF-REQ: keel/requirement-206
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
		if !redaction.ValidLabel(r.ID) {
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
	if err := b.checkLabels(registry); err != nil {
		return nil, err
	}
	state := &engineState{counts: counts, rules: rules, registry: registry, aliases: append([]alias(nil), b.state().aliases...), own: ownLabels(rules, registry)}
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
	// own holds every label the engine can emit in a marker: rule ids,
	// registered value labels and overlong (keel/issue-317).
	own map[string]bool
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
	// window selects literal-first matching (keel/issue-313): windowLine for
	// a regexp whose matches stay on one line, windowAnchored for a regexp
	// that starts with \b and the trigger, matched with anchored.
	window   int
	anchored *regexp.Regexp
	// shape marks a rule that recognizes a secret by its own shape (vendor
	// tokens, private keys). It applies inside a foreign marker; a grammar
	// rule, which reads the context around a value, does not (keel/issue-317).
	shape bool
	// maskedValue marks a parameter rule whose value *** stays as it is and
	// gives no finding (keel/requirement-213).
	maskedValue bool
}

const (
	windowNone = iota
	windowLine
	windowAnchored
)

var defaultEngine = newEngine(&engineState{rules: defaultRules, counts: &counterFamily{values: map[string]uint64{}}, own: ownLabels(defaultRules, nil)})

// ownLabels lists the labels an engine can emit in a marker.
//
// DHF-REQ: keel/requirement-209
func ownLabels(rules []compiledRule, registry *registryEngine) map[string]bool {
	own := map[string]bool{"overlong": true}
	for _, r := range rules {
		own[r.id] = true
	}
	if registry != nil {
		for _, v := range registry.values {
			own[v.label] = true
		}
	}
	return own
}

// checkLabels refuses a value label or consumer rule id that contains a
// registered value: such a marker would carry the secret. The error names the
// position, never the label (keel/issue-317).
//
// DHF-REQ: keel/requirement-215
func (b *Builder) checkLabels(registry *registryEngine) error {
	if registry == nil {
		return nil
	}
	var forms []string
	seen := map[string]bool{}
	for _, v := range registry.values {
		if v.re == nil && len(v.trigger) >= 8 && len(v.trigger) <= 64 && !seen[v.trigger] {
			seen[v.trigger] = true
			forms = append(forms, v.trigger)
		}
	}
	if len(forms) == 0 {
		return nil
	}
	holds := func(label string) bool {
		for _, f := range forms {
			if strings.Contains(label, f) {
				return true
			}
		}
		return false
	}
	if r := b.state().registry; r != nil {
		for i, a := range r.added {
			if holds(a.label) {
				return fmt.Errorf("keel/redact: label of registration %d contains a registered value", i+1)
			}
		}
		if r.inherited != nil {
			for _, v := range r.inherited.values {
				if holds(v.label) {
					return fmt.Errorf("keel/redact: label of an inherited registration contains a registered value")
				}
			}
		}
	}
	for i, r := range b.state().rules {
		if holds(r.ID) {
			return fmt.Errorf("keel/redact: id of rule %d contains a registered value", i+1)
		}
	}
	return nil
}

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

func containsFold[T ~string | ~[]byte](s T, trigger string, unicodeFold bool) bool {
	return indexFold(s, 0, trigger, unicodeFold) >= 0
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
	var matches [][]int
	switch r.window {
	case windowLine:
		matches = lineMatches(s, r.trigger, r.re, true)
	case windowAnchored:
		matches = anchoredMatches(s, r.trigger, r.anchored)
	default:
		matches = r.re.FindAllStringSubmatchIndex(s, -1)
	}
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
