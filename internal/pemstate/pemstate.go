// Package pemstate tracks private-key framing for one text or child stream.
package pemstate

import (
	"crypto/sha256"
	"regexp"
	"strings"
)

// Marker replaces each private-key line, including its framing and indentation.
const Marker = "[REDACTED:private_key]"

var begin = regexp.MustCompile(`-----BEGIN ((?:[A-Z0-9]+ )*PRIVATE KEY)-----`)
var header = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*:.*$`)

// State belongs to one stream. Its zero value starts outside a private key.
// DHF-REQ: keel/requirement-213
type State struct {
	end       string
	body      bool
	endDigest [sha256.Size]byte
	digestEnd bool
}

// Span returns the private-key span within one physical line, or (-1, -1).
// A complete inline block keeps the surrounding text. A multiline block masks
// each entire line except its carriage return; the caller owns newline bytes.
func (s *State) Span(line string) (int, int) {
	if m := begin.FindStringSubmatchIndex(line); m != nil {
		end := "-----END " + line[m[2]:m[3]] + "-----"
		if n := strings.Index(line[m[1]:], end); n >= 0 {
			return m[0], m[1] + n + len(end)
		}
		s.end, s.body, s.digestEnd = end, false, false
		return 0, len(strings.TrimSuffix(line, "\r"))
	}
	if s.end == "" {
		return -1, -1
	}
	trimmed := strings.Trim(line, " \t\r")
	if !s.digestEnd && trimmed == s.end || s.digestEnd && sha256.Sum256([]byte(trimmed)) == s.endDigest {
		s.end, s.body = "", false
		return 0, len(strings.TrimSuffix(line, "\r"))
	}
	base64 := trimmed != "" && strings.IndexFunc(trimmed, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '/' || r == '=')
	}) < 0
	if trimmed == "" || base64 || !s.body && header.MatchString(trimmed) {
		s.body = s.body || base64
		return 0, len(strings.TrimSuffix(line, "\r"))
	}
	s.end, s.body = "", false
	return -1, -1
}

// Spans finds every private-key block in one line and advances framing state.
func (s *State) Spans(line string) [][]int {
	var spans [][]int
	for pos := 0; pos < len(line) || pos == 0; {
		start, end := s.Span(line[pos:])
		if start < 0 {
			break
		}
		spans = append(spans, []int{pos + start, pos + end})
		if s.end != "" || end == 0 {
			break
		}
		pos += end
	}
	return spans
}

// RedactLine masks a line while advancing this stream's framing state.
func (s *State) RedactLine(line string) string {
	spans := s.Spans(line)
	if len(spans) == 0 {
		return line
	}
	var out strings.Builder
	pos := 0
	for _, span := range spans {
		out.WriteString(line[pos:span[0]])
		out.WriteString(Marker)
		pos = span[1]
	}
	out.WriteString(line[pos:])
	return out.String()
}
