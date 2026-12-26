package redact

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/david-aggeler/keel/internal/maskgrammar"
)

// SkippedSecret describes a rejected registration without retaining its value.
// DHF-REQ: keel/requirement-208
type SkippedSecret struct {
	Label  string
	Reason string
}
type registration struct {
	label, value string
	spelling     string
	user         string
	basic        bool
}
type registryBuilder struct {
	added     []registration
	excluded  map[string]bool
	inherited *registryEngine
}
type valuePattern struct {
	label, trigger string
	re             *regexp.Regexp
}
type registryEngine struct {
	excluded map[string]bool
	values   []valuePattern
	skipped  []SkippedSecret
}

func (b *Builder) registryState() *registryBuilder {
	if b.state().registry == nil {
		b.state().registry = &registryBuilder{}
	}
	return b.state().registry
}

// AddSecret registers a value. Validation and exclusion occur at Build.
// DHF-REQ: keel/requirement-209
func (b *Builder) AddSecret(label string, s Secret) *Builder {
	r := b.registryState()
	r.added = append(r.added, registration{label: label, value: s.Expose()})
	return b
}

// AddBasicAuth registers the standard base64 spelling of user and secret.
func (b *Builder) AddBasicAuth(label, user string, s Secret) *Builder {
	r := b.registryState()
	r.added = append(r.added, registration{label: label, value: s.Expose(), user: user, basic: true})

	return b
}

// AddSecretURL registers URL credentials: the password, a token user (token
// prefix, token-only userinfo or user:x-oauth-basic), the Basic-auth form, and
// the values of credential query parameters.
// DHF-REQ: keel/requirement-207, keel/requirement-209
func (b *Builder) AddSecretURL(label string, u SecretURL) *Builder {
	c, err := parseURLCredentials(u.Expose())
	if err != nil {
		return b
	}
	r := b.registryState()
	for _, v := range c.values {
		r.added = append(r.added, registration{label: label, value: v.value, spelling: v.spelling})
	}
	if c.parsed.User != nil {
		// An empty password has no Basic form worth a value; the default
		// authorization rule masks the header.
		if password, ok := c.parsed.User.Password(); ok && password != "" {
			b.AddBasicAuth(label, c.parsed.User.Username(), NewSecret(password))
		}
	}
	return b
}

// ExcludePublicDefaults excludes newly added values regardless of call order.
func (b *Builder) ExcludePublicDefaults(values ...string) *Builder {
	r := b.registryState()
	if r.excluded == nil {
		r.excluded = map[string]bool{}
	}
	for _, v := range values {
		r.excluded[v] = true
	}
	return b
}

// Skipped returns an independent copy of the skipped registrations.
func (e *Engine) Skipped() []SkippedSecret {
	e = e.effective()
	if e.state().registry == nil {
		return nil
	}
	return append([]SkippedSecret(nil), e.state().registry.skipped...)
}

// Extend starts an independent builder preserving the engine's registrations.
func (e *Engine) Extend() *Builder {
	e = e.effective()
	b := NewBuilder()
	b.state().registry = &registryBuilder{inherited: e.state().registry}
	if e.state().registry != nil {
		b.state().registry.excluded = cloneExclusions(e.state().registry.excluded)
	}
	b.state().aliases = append([]alias(nil), e.state().aliases...)
	b.state().counts = e.state().counts
	for _, r := range e.state().rules[len(defaultRules):] {
		b.state().rules = append(b.state().rules, Rule{ID: r.id, Pattern: r.re.String(), Trigger: r.trigger})
	}
	return b
}

func (b *Builder) buildRegistry() (*registryEngine, error) {
	if b.state().registry == nil {
		return nil, nil
	}
	r := b.state().registry
	result := &registryEngine{excluded: cloneExclusions(r.excluded)}
	if r.inherited != nil {
		result.values = append(result.values, r.inherited.values...)
		result.skipped = append(result.skipped, r.inherited.skipped...)
	}
	seen := map[registration]bool{}
	for _, a := range r.added {
		if !maskgrammar.ValidLabel(a.label) {
			return nil, fmt.Errorf("keel/redact: invalid secret label")
		}
		if seen[a] {
			continue
		}
		seen[a] = true
		reason := ""
		switch {
		case r.excluded[a.value]:
			reason = "public_default"
		case len(a.value) < 8:
			reason = "too_short"
		case strings.ContainsAny(a.value, "\r\n"):
			reason = "multiline"
		case len(a.value) > 4096:
			reason = "too_long"
		}
		if reason != "" {
			result.skipped = append(result.skipped, SkippedSecret{a.label, reason})
			continue
		}
		if a.basic {
			v := base64.StdEncoding.EncodeToString([]byte(a.user + ":" + a.value))
			result.values = append(result.values, valuePattern{a.label, v, nil})
			continue
		}
		forms := []string{a.value, url.QueryEscape(a.value), url.PathEscape(a.value)}
		if a.spelling != "" {
			forms = append(forms, a.spelling)
		}
		js, _ := json.Marshal(a.value)
		forms = append(forms, string(js[1:len(js)-1]))
		var buf bytes.Buffer
		encoder := json.NewEncoder(&buf)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(a.value)
		v := buf.String()
		forms = append(forms, v[1:len(v)-2])
		unique := map[string]bool{}
		for _, v := range forms {
			if !unique[v] {
				result.values = append(result.values, valuePattern{a.label, v, nil})
				unique[v] = true
			}
		}
		for offset := 0; offset < 3; offset++ {
			pattern, trigger := alignedBase64(a.value, offset)
			result.values = append(result.values, valuePattern{a.label, trigger, regexp.MustCompile(pattern)})
		}
	}
	return result, nil
}

// Each encoded character is constrained only by the secret bits it carries;
// leading and trailing bits from neighboring bytes remain unconstrained.
func alignedBase64(value string, offset int) (string, string) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	first := offset * 8 / 6
	last := (offset*8 + len(value)*8 + 5) / 6
	var pattern, trigger strings.Builder
	longest := ""
	for c := first; c < last; c++ {
		mask, bits := 0, 0
		for j := 0; j < 6; j++ {
			bit := c*6 + j - offset*8
			if bit >= 0 && bit < len(value)*8 {
				mask |= 1 << (5 - j)
				if value[bit/8]&(1<<(7-bit%8)) != 0 {
					bits |= 1 << (5 - j)
				}
			}
		}
		if mask == 63 {
			ch := alphabet[bits]
			pattern.WriteString(regexp.QuoteMeta(string(ch)))
			trigger.WriteByte(ch)
		} else {
			if trigger.Len() > len(longest) {
				longest = trigger.String()
			}
			trigger.Reset()
			pattern.WriteByte('[')
			for n := 0; n < 64; n++ {
				if n&mask == bits {
					pattern.WriteByte(alphabet[n])
				}
			}
			pattern.WriteByte(']')
		}
	}
	if trigger.Len() > len(longest) {
		longest = trigger.String()
	}
	return pattern.String(), longest
}

type registrySpan struct {
	start, end   int
	marker, name string
	// rules names every match merged into this span, in merge order
	// (keel/issue-315). Find puts name first.
	rules    []string
	priority int
	isAlias  bool
	// Legacy rules invalidate offsets throughout the whole regex match,
	// even when the replacement preserves its prefix and suffix.
	mapStart, mapEnd int
}

func (e *Engine) collectSpans(s string) []registrySpan {
	if observer := e.state().observe.Load(); observer != nil {
		(*observer)(s)
	}
	var spans []registrySpan
	markers := newMarkerIndex(s, e.state().own)
	for index, r := range e.state().rules {
		if !containsFold(s, r.trigger, r.unicodeFold) {
			continue
		}
		if observer := e.state().observePatterns.Load(); observer != nil {
			(*observer)(r.id)
		}
		priority := len(defaultRules)
		if index < len(defaultRules) {
			priority = index
		}
		add := func(start, end int, marker string) {
			// A grammar rule skips every marker; a shape rule skips only an own
			// marker (keel/issue-317).
			kind := markers.inside(start, end)
			if (start < end || start == end && r.id == "private_key") && (kind == markerNone || kind == markerForeign && r.shape) {
				spans = append(spans, registrySpan{start: start, end: end, marker: marker, name: r.id, priority: priority, mapStart: start, mapEnd: end})
			}
		}
		for _, m := range ruleMatchSpans(s, r) {
			start, end := m[0], m[1]
			if r.capture || r.find != nil {
				if r.maskedValue && maskedParamValue(s, start) {
					continue
				}
				add(start, end, "[REDACTED:"+r.id+"]")
				continue
			}
			original := s[start:end]
			replacement := r.replacement(original)
			if r.maskedValue && maskedParamValue(s, start+len(replacement)-len("***")) {
				continue
			}
			prefix := 0
			for prefix < len(original) && prefix < len(replacement) && original[prefix] == replacement[prefix] {
				prefix++
			}
			suffix := 0
			for suffix < len(original)-prefix && suffix < len(replacement)-prefix && original[len(original)-1-suffix] == replacement[len(replacement)-1-suffix] {
				suffix++
			}
			previous := len(spans)
			add(start+prefix, end-suffix, replacement[prefix:len(replacement)-suffix])
			if len(spans) > previous {
				spans[len(spans)-1].mapStart = start
				spans[len(spans)-1].mapEnd = end
			}
		}
	}
	var values []valuePattern
	if e.state().registry != nil {
		values = e.state().registry.values
	}
	for _, v := range values {
		if !strings.Contains(s, v.trigger) {
			continue
		}
		var matches [][]int
		if v.re != nil {
			matches = v.re.FindAllStringIndex(s, -1)
		} else {
			for from := 0; from < len(s); {
				i := strings.Index(s[from:], v.trigger)
				if i < 0 {
					break
				}
				start := from + i
				matches = append(matches, []int{start, start + len(v.trigger)})
				from = start + 1
			}
		}
		for _, m := range matches {
			// A registered value applies inside a foreign marker, so input
			// cannot hide it by forging one (keel/issue-317).
			if markers.inside(m[0], m[1]) == markerOwn {
				continue
			}
			spans = append(spans, registrySpan{start: m[0], end: m[1], marker: "[REDACTED:" + v.label + "]", name: "value:" + v.label, priority: len(defaultRules), mapStart: m[0], mapEnd: m[1]})
		}
	}
	sort.Slice(spans, func(i, j int) bool {
		a, b := spans[i], spans[j]
		if a.start != b.start {
			return a.start < b.start
		}
		if a.priority != b.priority {
			return a.priority < b.priority
		}
		if a.end != b.end {
			return a.end > b.end
		}
		return a.name < b.name
	})
	var merged []registrySpan
	for _, span := range spans {
		if len(merged) > 0 && span.start < merged[len(merged)-1].end {
			if last := &merged[len(merged)-1]; !slices.Contains(last.rules, span.name) {
				last.rules = append(last.rules, span.name)
			}
			if span.name == "private_key" && !strings.Contains(s[span.start:span.end], "-----BEGIN ") {
				merged[len(merged)-1].marker = span.marker
				merged[len(merged)-1].name = span.name
			}
			if span.end > merged[len(merged)-1].end {
				merged[len(merged)-1].end = span.end
				merged[len(merged)-1].mapEnd = span.mapEnd
			}
		} else {
			span.rules = []string{span.name}
			merged = append(merged, span)
		}
	}
	merged = append(merged, aliasSpans(s, e.state().aliases, merged, markers)...)
	sort.Slice(merged, func(i, j int) bool { return merged[i].start < merged[j].start })
	return merged
}

func (e *Engine) redactRegistry(s string, offsets []int) (string, []int) {
	merged := e.collectSpans(s)
	mapped := append([]int(nil), offsets...)
	for i, offset := range mapped {
		for _, span := range merged {
			if offset > span.mapStart && offset < span.mapEnd {
				mapped[i] = -1
				break
			}
		}
	}
	// Replace all disjoint unions together to copy the input only once.
	matches := make([][]int, len(merged))
	for i, span := range merged {
		matches[i] = []int{span.start, span.end}
	}
	next := 0
	s, mapped = replaceSpans(s, mapped, matches, func(string) string {
		e.count(merged[next].name)
		marker := merged[next].marker
		next++
		return marker
	})
	return s, mapped
}

// markerIndex answers "is this span inside an existing redaction marker" for
// one input. It indexes '[' and ']' once, on the first query, so each query
// costs O(log n) instead of a scan over the prefix (keel/issue-313). The
// verdict matches the scan it replaces: the last '[' at or before start, the
// first ']' after it, and that bracket pair must cover end and be a marker.
//
// DHF-REQ: keel/requirement-206
type markerIndex struct {
	s       string
	own     map[string]bool
	built   bool
	opens   []int
	closes  []int
	verdict map[int]markerKind
}

// markerKind tells an own marker, whose label the engine can emit, from a
// foreign one: another engine's marker in a chain, or a forged one
// (keel/issue-317).
type markerKind uint8

const (
	markerNone markerKind = iota
	markerOwn
	markerForeign
)

func newMarkerIndex(s string, own map[string]bool) *markerIndex {
	return &markerIndex{s: s, own: own}
}

func (m *markerIndex) build() {
	m.built = true
	for i := 0; i < len(m.s); {
		j := strings.IndexAny(m.s[i:], "[]")
		if j < 0 {
			break
		}
		i += j
		if m.s[i] == '[' {
			m.opens = append(m.opens, i)
		} else {
			m.closes = append(m.closes, i)
		}
		i++
	}
}

// maxMarkerLen bounds a marker: "[REDACTED:" + a 64-byte label + "]".
const maxMarkerLen = len("[REDACTED:") + 64 + 1

func (m *markerIndex) inside(start, end int) markerKind {
	if !m.built {
		m.build()
	}
	if len(m.opens) == 0 {
		return markerNone
	}
	limit := min(start, len(m.s)-1)
	i := sort.SearchInts(m.opens, limit+1) - 1
	if i < 0 {
		return markerNone
	}
	left := m.opens[i]
	// The span may cover the whole marker, brackets included: a grammar rule
	// whose value is a marker masks exactly that (keel/issue-317).
	j := sort.SearchInts(m.closes, left)
	if j == len(m.closes) || m.closes[j] < end-1 {
		return markerNone
	}
	right := m.closes[j]
	if v, ok := m.verdict[left]; ok {
		return v
	}
	v := markerNone
	if right-left+1 <= maxMarkerLen {
		marker := m.s[left : right+1]
		switch {
		case marker == "[REDACTED]":
			v = markerOwn
		default:
			if label, ok := maskgrammar.MarkerLabel(marker); ok {
				v = markerForeign
				if m.own[label] {
					v = markerOwn
				}
			}
		}
	}
	if m.verdict == nil {
		m.verdict = map[int]markerKind{}
	}
	m.verdict[left] = v
	return v
}

func cloneExclusions(values map[string]bool) map[string]bool {
	result := make(map[string]bool, len(values))
	for k, v := range values {
		result[k] = v
	}
	return result
}
