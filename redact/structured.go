package redact

import (
	"regexp"
	"strings"

	"github.com/david-aggeler/keel/internal/credentialkey"
	"github.com/david-aggeler/keel/internal/pemstate"
)

var authorizationHeader = regexp.MustCompile(`(?i)\b(?:proxy-)?authorization:[ \t]*`)
var cookieHeader = regexp.MustCompile(`(?i)\b(?:set-)?cookie:[ \t]*`)

func authorizationSpans(s string) [][]int {
	return headerSpans(s, lineMatches(s, "authorization:", authorizationHeader, false), true)
}
func cookieSpans(s string) [][]int {
	return headerSpans(s, lineMatches(s, "cookie:", cookieHeader, false), false)
}

// DHF-REQ: keel/requirement-213
func headerSpans(s string, matches [][]int, authorization bool) [][]int {
	var spans [][]int
	for _, m := range matches {
		if m[0] > 0 && (tokenWord(s[m[0]-1]) || s[m[0]-1] == '-') {
			continue
		}
		start, end := m[1], len(s)
		if authorization && containsFold(s[start:min(len(s), start+7)], "bearer ", false) {
			continue
		}
		if authorization && len(s)-start >= 6 && strings.EqualFold(s[start:start+6], "bearer") && (len(s) == start+6 || s[start+6] == '\t') {
			continue
		}
		if n := strings.IndexAny(s[start:], "\r\n"); n >= 0 {
			end = start + n
		}
		quote := ""
		if m[0] > 0 && s[m[0]-1] == '"' {
			quote = `"`
			if m[0] > 1 && s[m[0]-2] == '\\' {
				quote = `\"`
			}
		}
		if quote != "" {
			depth := 0
			if len(quote) == 2 {
				depth = 1
			}
			if n := jsonStringEnd(s[:end], start, depth); n >= 0 {
				end = n
			}
		}
		if start < end && (len(spans) == 0 || start >= spans[len(spans)-1][1]) {
			spans = append(spans, []int{start, end})
		}
	}
	return spans
}

// jsonStringEnd respects escapes at both supported encoding depths. For JSON
// inside a string the delimiter has one backslash, while an escaped quote in
// its value has three. A plain delimiter has an even backslash count.
func jsonStringEnd(s string, start, depth int) int {
	for i := start; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		n := 0
		for j := i - 1; j >= start && s[j] == '\\'; j-- {
			n++
		}
		if depth == 0 && n%2 == 0 {
			return i
		}
		if depth == 1 && n%4 == 1 {
			return i - 1
		}
	}
	return -1
}

// DHF-REQ: keel/requirement-213
func jsonMemberSpans(s string) [][]int {
	var spans [][]int
	for i := 0; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		depth := 0
		if i > 0 && s[i-1] == '\\' {
			depth = 1
		}
		keyStart := i + 1
		keyEnd := jsonStringEnd(s, keyStart, depth)
		if keyEnd < 0 {
			continue
		}
		pos := keyEnd + depth + 1
		for pos < len(s) && strings.ContainsRune(" \t\r\n", rune(s[pos])) {
			pos++
		}
		if pos >= len(s) || s[pos] != ':' {
			continue
		}
		pos++
		for pos < len(s) && strings.ContainsRune(" \t\r\n", rune(s[pos])) {
			pos++
		}
		if depth == 1 {
			if pos >= len(s) || s[pos] != '\\' {
				continue
			}
			pos++
		}
		if pos >= len(s) || s[pos] != '"' {
			continue
		}
		start := pos + 1
		end := jsonStringEnd(s, start, depth)
		if end < 0 {
			continue
		}
		key := s[keyStart:keyEnd]
		value := s[start:end]
		if credentialKey(key) && value != "" && value != "***" && !(strings.HasPrefix(value, "[REDACTED:") && strings.HasSuffix(value, "]")) {
			spans = append(spans, []int{start, end})
			i = end + depth
		}
	}
	return spans
}

func credentialKey(key string) bool {
	return strings.EqualFold(key, "cookie") || strings.EqualFold(key, "set-cookie") || credentialkey.Sensitive(key)
}

func privateKeySpans(s string) [][]int {
	var state pemstate.State
	var spans [][]int
	for pos := 0; pos < len(s); {
		end := len(s)
		if n := strings.IndexByte(s[pos:], '\n'); n >= 0 {
			end = pos + n
		}
		for _, span := range state.Spans(s[pos:end]) {
			spans = append(spans, []int{pos + span[0], pos + span[1]})
		}
		pos = end + 1
	}
	return spans
}
