// Package redact provides the internal compatibility bridge to keel/redact.
package redact

import public "github.com/david-aggeler/keel/redact"

// String delegates credential redaction to the public engine.
func String(s string) string { return public.Default().RedactString(s) }

// StringWithOffsets delegates offset mapping to the public engine.
func StringWithOffsets(s string, offsets []int) (string, []int) {
	return public.Default().RedactStringWithOffsets(s, offsets)
}
