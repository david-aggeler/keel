package redactdata

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var wordPattern = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_-]*`)
var quotedStringPattern = regexp.MustCompile(`"(?:\\.|[^"\\])*"`)
var privatePattern = regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+|[a-z0-9-]+\.[a-z][a-z0-9.-]+|/(?:home|Users|projects)/|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\b[0-9a-f]{7,}\b`)

// ValidateTemplate is shared by the gate's committed-file test and the
// temporary-copy positive controls. Errors name locations, never source values.
//
// DHF-REQ: keel/requirement-216 (keel/ac-1004)
func ValidateTemplate(path string, data []byte) error {
	lines := strings.Split(string(data), "\n")
	for i, header := range []string{"Source:", "Regeneration command:", "Reviewed-by:"} {
		if len(lines) <= i || !strings.HasPrefix(lines[i], header) || strings.TrimSpace(strings.TrimPrefix(lines[i], header)) == "" {
			return fmt.Errorf("keel/internal/redactdata: %s:%d: missing or empty %s", path, i+1, header)
		}
	}
	// Provenance is fixed, so a filesystem root or host cannot hide in a header.
	expected := strings.Split(headers, "\n")
	for i := range 2 {
		if lines[i] != expected[i] {
			return fmt.Errorf("keel/internal/redactdata: %s:%d: invalid provenance header", path, i+1)
		}
	}
	words := allowedWords()
	body := []byte(strings.Join(lines[3:], "\n"))
	if !json.Valid(body) {
		return fmt.Errorf("keel/internal/redactdata: %s:4: invalid template JSON", path)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var report Report
	if err := decoder.Decode(&report); err != nil {
		return fmt.Errorf("keel/internal/redactdata: %s:%d: invalid template JSON", path, templateJSONErrorLine(lines[3:], err))
	}
	for i, line := range lines[2:] {
		// Statistics are JSON decimal numbers, never copied attribute values.
		// Inspect decoded strings so escaping cannot hide a private value.
		values := []string{line}
		if i > 0 {
			values = nil
			for _, quoted := range quotedStringPattern.FindAllString(line, -1) {
				var decoded string
				_ = json.Unmarshal([]byte(quoted), &decoded)
				values = append(values, decoded)
			}
		}
		for _, value := range values {
			if privatePattern.MatchString(value) {
				return fmt.Errorf("keel/internal/redactdata: %s:%d: forbidden private shape", path, i+3)
			}
			if i > 0 {
				// Consume complete decoded tokens, including every character.
				// A substring scan could silently skip a private Unicode name.
				for _, token := range strings.Split(value, " ") {
					if token != "" && !words[token] && !isPlaceholder(token) {
						return fmt.Errorf("keel/internal/redactdata: %s:%d: word outside allowlist", path, i+3)
					}
				}
				continue
			}
			for _, word := range wordPattern.FindAllString(value, -1) {
				if !words[word] {
					return fmt.Errorf("keel/internal/redactdata: %s:%d: word outside allowlist", path, i+3)
				}
			}
		}
	}
	return nil
}

func isPlaceholder(token string) bool {
	switch token {
	case "<key>", "<string>", "<number>", "<object>", "<array>", "<bool>", "<null>":
		return true
	}
	return false
}

// Unknown-field errors have no JSON offset. Locate the decoded member name
// without including it (or any source value) in the diagnostic. The strict
// decoder owns rejection; this scan only improves its location.
func templateJSONErrorLine(lines []string, err error) int {
	var field string
	if json.Unmarshal([]byte(strings.TrimPrefix(err.Error(), "json: unknown field ")), &field) == nil {
		for i, line := range lines {
			for _, span := range quotedStringPattern.FindAllStringIndex(line, -1) {
				var key string
				_ = json.Unmarshal([]byte(line[span[0]:span[1]]), &key)
				if key == field && strings.HasPrefix(strings.TrimSpace(line[span[1]:]), ":") {
					return i + 4
				}
			}
		}
	}
	return 4
}
