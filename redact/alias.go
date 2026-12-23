package redact

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type alias struct{ value, replacement string }

// AddAlias registers a name or path replacement, validated by Build.
// DHF-REQ: keel/requirement-214
func (b *Builder) AddAlias(value, replacement string) *Builder {
	b.state().aliases = append(b.state().aliases, alias{value, replacement})
	return b
}

var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Pseudonym derives a stable keyed replacement using HMAC-SHA-256.
// DHF-REQ: keel/requirement-214
func Pseudonym(key Secret, kind, value string) (string, error) {
	if len(key.Expose()) < 16 || !kindPattern.MatchString(kind) {
		return "", fmt.Errorf("keel/redact: invalid pseudonym key or kind")
	}
	mac := hmac.New(sha256.New, []byte(key.Expose()))
	_, _ = mac.Write([]byte(kind + "\x00" + value))
	return fmt.Sprintf("<%s:%x>", kind, mac.Sum(nil)[:6]), nil
}

// aliasSpans walks s once. secrets is sorted by start and disjoint, so one
// cursor replaces a scan over all secrets per position (keel/issue-313).
func aliasSpans(s string, aliases []alias, secrets []registrySpan, markers *markerIndex) []registrySpan {
	if len(aliases) == 0 {
		return nil
	}
	var spans []registrySpan
	cursor := 0
	for start := 0; start < len(s); {
		for cursor < len(secrets) && secrets[cursor].end <= start {
			cursor++
		}
		var best *alias
		for i := range aliases {
			a := &aliases[i]
			end := start + len(a.value)
			if !strings.HasPrefix(s[start:], a.value) || markers.inside(start, end) != markerNone {
				continue
			}
			blocked := false
			for _, span := range secrets[cursor:] {
				if span.start >= end {
					break
				}
				if start < span.end {
					blocked = true
					break
				}
			}
			if blocked {
				continue
			}
			word := func(r rune) bool {
				return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || strings.HasPrefix(a.value, "/") && (r == '-' || r == '.')
			}
			if start > 0 {
				r, _ := utf8.DecodeLastRuneInString(s[:start])
				if word(r) {
					continue
				}
			}
			if end < len(s) {
				r, _ := utf8.DecodeRuneInString(s[end:])
				if word(r) {
					continue
				}
			}
			if best == nil || len(a.value) > len(best.value) {
				best = a
			}
		}
		if best != nil {
			end := start + len(best.value)
			spans = append(spans, registrySpan{start: start, end: end, marker: best.replacement, name: "alias", rules: []string{"alias"}, isAlias: true, priority: len(defaultRules) + 1, mapStart: start, mapEnd: end})
			start = end
		} else {
			_, n := utf8.DecodeRuneInString(s[start:])
			start += n
		}
	}
	return spans
}
