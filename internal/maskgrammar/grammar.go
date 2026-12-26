// Package maskgrammar is the one statement in code of the redaction marker
// grammar, the masked form of a masked-authority URL as text, the built-in
// credential query keys, the token prefixes of a URL user and the query pair
// grammar. keel/redact and keel/secret both read it, so a rule and a loader
// never disagree on what a marker is (keel/issue-322).
//
// The package imports only the standard library and no regexp.
package maskgrammar

import (
	"net/url"
	"strings"
	"sync/atomic"
)

const (
	starMarker   = "***"
	plainMarker  = "[REDACTED]"
	labelOpen    = "[REDACTED:"
	maxLabelLen  = 64
	maskedTagLen = 8
)

// labelByte reports whether b belongs to the label alphabet [A-Za-z0-9._-].
func labelByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '.' || b == '_' || b == '-'
}

// ValidLabel reports whether s matches the label grammar [A-Za-z0-9._-]{1,64}.
//
// DHF-REQ: keel/requirement-213
func ValidLabel(s string) bool {
	if len(s) == 0 || len(s) > maxLabelLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !labelByte(s[i]) {
			return false
		}
	}
	return true
}

// MarkerLabel returns the label of s when s is exactly one labeled marker
// [REDACTED:<label>].
//
// DHF-REQ: keel/requirement-213
func MarkerLabel(s string) (string, bool) {
	if !strings.HasPrefix(s, labelOpen) || !strings.HasSuffix(s, "]") {
		return "", false
	}
	label := s[len(labelOpen) : len(s)-1]
	if !ValidLabel(label) {
		return "", false
	}
	return label, true
}

// isMarker reports whether s is exactly one reserved marker.
func isMarker(s string) bool {
	if s == starMarker || s == plainMarker {
		return true
	}
	_, ok := MarkerLabel(s)
	return ok
}

// Contains reports whether a reserved marker (***, [REDACTED] or
// [REDACTED:<label>]) occurs at any byte offset of s.
//
// DHF-REQ: keel/requirement-227
func Contains(s string) bool {
	if strings.Contains(s, starMarker) || strings.Contains(s, plainMarker) {
		return true
	}
	for from := 0; ; {
		i := strings.Index(s[from:], labelOpen)
		if i < 0 {
			return false
		}
		start := from + i + len(labelOpen)
		n := 0
		for start+n < len(s) && n <= maxLabelLen && labelByte(s[start+n]) {
			n++
		}
		if n >= 1 && n <= maxLabelLen && start+n < len(s) && s[start+n] == ']' {
			return true
		}
		from = start
	}
}

// Whole reports whether the complete text s is one reserved marker or one
// masked form of a masked-authority URL:
//
//	<lower-case scheme>://[REDACTED:<8 of 0-9a-f>][<label>][/<path>][?<non-empty query>]
//
// with no whitespace, control byte, '"', '\\' or '#' anywhere.
//
// DHF-REQ: keel/requirement-213, keel/requirement-227
func Whole(s string) bool {
	return isMarker(s) || maskedForm(s)
}

func maskedForm(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b <= ' ' || b == 0x7f || b == '"' || b == '\\' || b == '#' {
			return false
		}
	}
	// Scheme: a lower-case letter, then lower-case letters, digits, '+', '-', '.'.
	if len(s) == 0 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	i := 1
	for i < len(s) && (s[i] >= 'a' && s[i] <= 'z' || s[i] >= '0' && s[i] <= '9' || s[i] == '+' || s[i] == '-' || s[i] == '.') {
		i++
	}
	rest, ok := strings.CutPrefix(s[i:], "://"+labelOpen)
	if !ok || len(rest) < maskedTagLen+1 {
		return false
	}
	for j := 0; j < maskedTagLen; j++ {
		if c := rest[j]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	rest, ok = strings.CutPrefix(rest[maskedTagLen:], "][")
	if !ok {
		return false
	}
	end := strings.IndexByte(rest, ']')
	if end < 0 || !ValidLabel(rest[:end]) {
		return false
	}
	rest = rest[end+1:]
	if rest == "" {
		return true
	}
	if rest[0] == '/' {
		q := strings.IndexByte(rest, '?')
		if q < 0 {
			return true
		}
		rest = rest[q:]
	}
	return len(rest) > 1 && rest[0] == '?'
}

var (
	passwordKeys = []string{"password", "sslpassword"}
	tokenKeys    = []string{"token", "access_token"}
	apiKeyKeys   = []string{"api_key", "api-key", "apikey"}
	tokenPrefix  = []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-"}
)

// PasswordKeys returns the built-in credential query keys of the
// password_param rule, in rule order. The slice is a copy.
//
// DHF-REQ: keel/requirement-213, keel/requirement-230
func PasswordKeys() []string { return append([]string(nil), passwordKeys...) }

// TokenKeys returns the built-in credential query keys of the token_param
// rule, in rule order. The slice is a copy.
//
// DHF-REQ: keel/requirement-213, keel/requirement-230
func TokenKeys() []string { return append([]string(nil), tokenKeys...) }

// APIKeyKeys returns the built-in credential query keys of the api_key_param
// rule, in rule order. The slice is a copy.
//
// DHF-REQ: keel/requirement-213, keel/requirement-230
func APIKeyKeys() []string { return append([]string(nil), apiKeyKeys...) }

// CredentialQueryKey reports whether strings.ToLower of the decoded query key
// is one of the seven built-in credential query keys.
//
// DHF-REQ: keel/requirement-230
func CredentialQueryKey(decodedKey string) bool {
	k := strings.ToLower(decodedKey)
	for _, group := range [][]string{passwordKeys, tokenKeys, apiKeyKeys} {
		for _, name := range group {
			if k == name {
				return true
			}
		}
	}
	return false
}

// TokenUserPrefixes returns the token prefixes of the url_token_user rule.
// The slice is a copy.
//
// DHF-REQ: keel/requirement-213
func TokenUserPrefixes() []string { return append([]string(nil), tokenPrefix...) }

// HasTokenUserPrefix reports whether a URL user starts with a token prefix of
// the url_token_user rule. The match is case-sensitive.
//
// DHF-REQ: keel/requirement-213
func HasTokenUserPrefix(user string) bool {
	for _, p := range tokenPrefix {
		if strings.HasPrefix(user, p) {
			return true
		}
	}
	return false
}

// Pair is one query pair of the query pair grammar. Key and Value are the
// decoded forms; when one does not decode it holds its raw spelling and its
// error field is set.
type Pair struct {
	// Offset is the byte offset of the pair in the raw query.
	Offset           int
	RawKey, RawValue string
	Key, Value       string
	// HasValue is false for a pair without '='.
	HasValue         bool
	KeyErr, ValueErr error
}

// Err returns the first decode error of the pair, or nil.
func (p Pair) Err() error {
	if p.KeyErr != nil {
		return p.KeyErr
	}
	return p.ValueErr
}

// QueryPairs splits a raw query (without its leading '?') by the query pair
// grammar: '&' is the only separator, an empty pair is no pair, the first '='
// splits key from value, and url.QueryUnescape decodes each. A decode failure
// is reported in the pair and changes no other pair.
//
// DHF-REQ: keel/requirement-230
func QueryPairs(rawQuery string) []Pair {
	var pairs []Pair
	for offset := 0; offset <= len(rawQuery); {
		end := strings.IndexByte(rawQuery[offset:], '&')
		if end < 0 {
			end = len(rawQuery)
		} else {
			end += offset
		}
		if raw := rawQuery[offset:end]; raw != "" {
			p := Pair{Offset: offset}
			p.RawKey, p.RawValue, p.HasValue = strings.Cut(raw, "=")
			p.Key, p.KeyErr = unescape(p.RawKey)
			p.Value, p.ValueErr = unescape(p.RawValue)
			pairs = append(pairs, p)
		}
		offset = end + 1
	}
	return pairs
}

func unescape(raw string) (string, error) {
	decoded, err := url.QueryUnescape(raw)
	if err != nil {
		return raw, err
	}
	return decoded, nil
}

// URLProperties are the masking properties of a URL carrier of keel/secret.
type URLProperties struct {
	DeclaredQueryKeys []string
	MaskedQuery       bool
	MaskedAuthority   bool
}

// URLPropertiesAccessor reads the properties of a URL carrier; ok is false
// when v is not one.
type URLPropertiesAccessor func(v any) (URLProperties, bool)

var urlAccessor atomic.Pointer[URLPropertiesAccessor]

// SetURLPropertiesAccessor installs the accessor. keel/secret calls it from
// init; nil removes it.
//
// DHF-REQ: keel/requirement-226
func SetURLPropertiesAccessor(f URLPropertiesAccessor) {
	if f == nil {
		urlAccessor.Store(nil)
		return
	}
	urlAccessor.Store(&f)
}

// URLPropertiesOf returns the properties of a URL carrier. Without an
// installed accessor it reports false for every value.
//
// DHF-REQ: keel/requirement-226
func URLPropertiesOf(v any) (URLProperties, bool) {
	f := urlAccessor.Load()
	if f == nil {
		return URLProperties{}, false
	}
	return (*f)(v)
}
