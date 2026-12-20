package redactdata

import (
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
	var report Report
	if err := json.Unmarshal([]byte(strings.Join(lines[3:], "\n")), &report); err != nil {
		return fmt.Errorf("keel/internal/redactdata: %s:4: invalid template JSON", path)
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
			for _, word := range wordPattern.FindAllString(value, -1) {
				if !words[word] {
					return fmt.Errorf("keel/internal/redactdata: %s:%d: word outside allowlist", path, i+3)
				}
			}
		}
	}
	return nil
}
