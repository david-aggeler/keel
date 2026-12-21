// Package credentialkey classifies credential attribute names.
package credentialkey

import (
	"strings"
	"unicode"
)

// Sensitive reports whether the final word of key names a credential.
// DHF-REQ: keel/requirement-177
func Sensitive(key string) bool {
	parts := words(key)
	if len(parts) == 0 {
		return false
	}
	last := parts[len(parts)-1]
	switch last {
	case "token", "password", "passwd", "secret", "authorization", "pat", "apikey":
		return true
	case "key":
		if len(parts) < 2 {
			return false
		}
		switch parts[len(parts)-2] {
		case "api", "private", "secret", "access", "signing", "encryption":
			return true
		}
	}
	return false
}

// words lowercases key and splits it into words on '_', '-', '.', ' ' and
// lower→upper camelCase boundaries: "X-Auth-Token" → [x auth token],
// "apiToken" → [api token].
func words(key string) []string {
	var parts []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			parts = append(parts, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	var prev rune
	for _, r := range key {
		switch {
		case r == '_' || r == '-' || r == '.' || r == ' ':
			flush()
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
		prev = r
	}
	flush()
	return parts
}
