package secret

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/david-aggeler/keel/internal/redaction"
)

var (
	errInvalidURL   = errors.New("keel/secret: invalid URL")
	errInvalidAlias = errors.New("keel/secret: invalid URL alias")
	errShortKey     = errors.New("keel/secret: masking key is shorter than 16 bytes")
	errNoQueryKey   = errors.New("keel/secret: no query key given")
	errEmptyKey     = errors.New("keel/secret: empty query key")
)

// minMaskingKeyLen is the shortest HMAC key WithMaskedAuthority accepts.
const minMaskingKeyLen = 16

// oauthBasicPassword is the constant password of the GitHub and Gitea token
// form user:x-oauth-basic, in which the user is the token.
const oauthBasicPassword = "x-oauth-basic"

// URL holds one URL with a scheme followed by "://". The zero value is unset.
// A URL is immutable: every With method returns a copy. No field holds the URL
// in a form that fmt or reflect prints.
//
// The default rendering masks the userinfo credential spans and every value
// under a declared or built-in credential query key as ***; every other byte
// keeps its original form. WithMaskedQuery and WithMaskedAuthority select the
// other renderings.
//
// DHF-REQ: keel/requirement-225, keel/requirement-226
type URL struct{ held func() *urlState }

// urlState is the immutable state of one URL carrier. The byte ranges index
// raw.
type urlState struct {
	raw          string
	scheme, host string
	userMasks    [][2]int
	authEnd      int // first byte after the authority
	pathEnd      int // first byte after the URL path
	hasQuery     bool
	qStart, qEnd int // the raw query, without '?'
	fragStart    int // the '#', or -1

	declared    []string
	maskedQuery bool
	masked      bool
	alias, tag  string
}

func (s *urlState) clone() *urlState {
	c := *s
	c.declared = slices.Clone(s.declared)
	return &c
}

func (s *urlState) query() string {
	if !s.hasQuery {
		return ""
	}
	return s.raw[s.qStart:s.qEnd]
}

func wrapURL(s *urlState) URL { return URL{held: func() *urlState { return s }} }

func (u URL) state() *urlState {
	if u.held == nil {
		return nil
	}
	return u.held()
}

// ParseURL parses raw once and keeps its original bytes. An empty string
// gives the zero URL and a nil error. Input without a scheme followed by
// "://", input that net/url refuses and a user with an invalid percent
// sequence give keel/secret: invalid URL. Input that contains a redaction
// marker, also in a percent-decoded user, password, query key or query value,
// is refused. No error holds a byte of the input.
//
// DHF-REQ: keel/requirement-225, keel/requirement-227
func ParseURL(raw string) (URL, error) {
	if raw == "" {
		return URL{}, nil
	}
	s, err := parseURLState(raw)
	if err != nil {
		return URL{}, err
	}
	return wrapURL(s), nil
}

func parseURLState(raw string) (*urlState, error) {
	if redaction.Contains(raw) {
		return nil, errMarker
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || !strings.HasPrefix(raw[len(parsed.Scheme)+1:], "//") {
		return nil, errInvalidURL
	}
	s := &urlState{raw: raw, scheme: parsed.Scheme, host: parsed.Host, fragStart: -1}
	start := len(parsed.Scheme) + 3
	s.authEnd = len(raw)
	if i := strings.IndexAny(raw[start:], "/?#"); i >= 0 {
		s.authEnd = start + i
	}
	limit := len(raw)
	if i := strings.IndexByte(raw[s.authEnd:], '#'); i >= 0 {
		limit = s.authEnd + i
		s.fragStart = limit
	}
	s.pathEnd = limit
	if i := strings.IndexByte(raw[s.authEnd:limit], '?'); i >= 0 {
		s.pathEnd = s.authEnd + i
		s.hasQuery = true
		s.qStart, s.qEnd = s.pathEnd+1, limit
	}
	if parsed.User != nil {
		user := parsed.User.Username()
		password, hasPassword := parsed.User.Password()
		if redaction.Contains(user) || redaction.Contains(password) {
			return nil, errMarker
		}
		s.userMasks = userinfoMasks(raw, start, s.authEnd, user, password, hasPassword)
	}
	for _, p := range redaction.QueryPairs(s.query()) {
		if p.KeyErr == nil && redaction.Contains(p.Key) || p.ValueErr == nil && redaction.Contains(p.Value) {
			return nil, errMarker
		}
	}
	return s, nil
}

// userinfoMasks returns the byte ranges of raw that the default rendering
// replaces with ***: the password, token-only userinfo, a token-prefixed
// user, an x-oauth-basic user and an empty-password token user.
func userinfoMasks(raw string, start, authEnd int, user, password string, hasPassword bool) [][2]int {
	// net/url accepts literal '@' bytes inside userinfo; only the last '@'
	// ends it.
	end := start + strings.LastIndexByte(raw[start:authEnd], '@')
	userinfo := raw[start:end]
	colon := strings.IndexByte(userinfo, ':')
	if colon < 0 {
		return [][2]int{{start, end}}
	}
	var masks [][2]int
	oauth := hasPassword && strings.EqualFold(password, oauthBasicPassword)
	emptyPassword := colon > 0 && colon+1 == len(userinfo)
	if redaction.HasTokenUserPrefix(user) || oauth || emptyPassword {
		masks = append(masks, [2]int{start, start + colon})
	}
	if colon+1 < len(userinfo) {
		masks = append(masks, [2]int{start + colon + 1, end})
	}
	return masks
}

// declaredPair reports whether the value of p is masked: its decoded key is
// declared or is a built-in credential key.
func (s *urlState) declaredPair(p redaction.Pair) bool {
	if p.KeyErr != nil {
		return false
	}
	return redaction.CredentialQueryKey(p.Key) || slices.Contains(s.declared, p.Key)
}

// maskedQueryText renders the raw query q (without '?') with each declared
// value replaced by ***.
func (s *urlState) maskedQueryText(q string) string {
	if s.maskedQuery && q != "" {
		return errMaskText
	}
	var b strings.Builder
	at := 0
	for _, p := range redaction.QueryPairs(q) {
		if !p.HasValue || p.RawValue == "" || !s.declaredPair(p) {
			continue
		}
		valueStart := p.Offset + len(p.RawKey) + 1
		b.WriteString(q[at:valueStart])
		b.WriteString("***")
		at = valueStart + len(p.RawValue)
	}
	b.WriteString(q[at:])
	return b.String()
}

func (s *urlState) render() string {
	var b strings.Builder
	q := s.query()
	if s.masked {
		b.WriteString(s.scheme)
		b.WriteString("://[REDACTED:")
		b.WriteString(s.tag)
		b.WriteString("][")
		b.WriteString(s.alias)
		b.WriteByte(']')
		b.WriteString(s.raw[s.authEnd:s.pathEnd])
		if q != "" {
			b.WriteByte('?')
			b.WriteString(s.maskedQueryText(q))
		}
		return b.String()
	}
	at := 0
	for _, m := range s.userMasks {
		b.WriteString(s.raw[at:m[0]])
		b.WriteString("***")
		at = m[1]
	}
	b.WriteString(s.raw[at:s.pathEnd])
	if s.hasQuery {
		b.WriteByte('?')
		b.WriteString(s.maskedQueryText(q))
	}
	if s.fragStart >= 0 {
		b.WriteString(s.raw[s.fragStart:])
	}
	return b.String()
}

// IsSet reports whether the URL holds a value.
func (u URL) IsSet() bool { return u.held != nil }

// IsZero reports whether the URL is unset, for omitzero.
func (u URL) IsZero() bool { return u.held == nil }

// Scheme returns the scheme in lower case, or the empty string when unset.
func (u URL) Scheme() string {
	if s := u.state(); s != nil {
		return s.scheme
	}
	return ""
}

// Host returns host and port as net/url gives them in URL.Host, without
// userinfo, or the empty string when unset.
func (u URL) Host() string {
	if s := u.state(); s != nil {
		return s.host
	}
	return ""
}

// Address returns the whole URL, not host and port, with the userinfo and
// its terminating @ removed. Every other byte stays as held. It refuses an
// unset URL, masked authority, masked non-empty query, or secret query value,
// in that order. Errors contain no URL text.
//
// DHF-REQ: keel/requirement-241
func (u URL) Address() (string, error) {
	s := u.state()
	if s == nil {
		return "", ErrUnset
	}
	if s.masked {
		return "", errors.New("keel/secret: URL authority is masked")
	}
	if s.maskedQuery && s.query() != "" {
		return "", errors.New("keel/secret: URL query is masked")
	}
	for _, p := range redaction.QueryPairs(s.query()) {
		if p.HasValue && p.RawValue != "" && s.declaredPair(p) {
			return "", errors.New("keel/secret: URL query holds a secret")
		}
	}
	start := len(s.scheme) + 3
	if end := strings.LastIndexByte(s.raw[start:s.authEnd], '@'); end >= 0 {
		return s.raw[:start] + s.raw[start+end+1:], nil
	}
	return s.raw, nil
}

// WithMaskedAuthority returns a copy that renders as
// <scheme>://[REDACTED:<tag>][<alias>]<URL path>[?<query>]. The tag is the
// first 8 lowercase hex characters of HMAC-SHA-256 under key over the
// ASCII-lower-cased Host(); it is computed here, once, and the copy does not
// keep the key. The alias must match [A-Za-z0-9._-]{1,64}; key must hold at
// least 16 bytes. The checks run in the order receiver set, key set, key
// length, alias. The copy keeps the declared keys and the masked-query
// property; a second call replaces alias and tag.
//
// DHF-REQ: keel/requirement-226
func (u URL) WithMaskedAuthority(alias string, key Value) (URL, error) {
	s := u.state()
	if s == nil || !key.IsSet() {
		return URL{}, ErrUnset
	}
	var tag string
	err := key.Use(func(k []byte) error {
		if len(k) < minMaskingKeyLen {
			return errShortKey
		}
		mac := hmac.New(sha256.New, k)
		mac.Write([]byte(asciiLower(s.host)))
		tag = hex.EncodeToString(mac.Sum(nil))[:8]
		return nil
	})
	if err != nil {
		return URL{}, err
	}
	if !redaction.ValidLabel(alias) {
		return URL{}, errInvalidAlias
	}
	c := s.clone()
	c.masked, c.alias, c.tag = true, alias, tag
	return wrapURL(c), nil
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// WithSecretQueryKeys returns a copy with keys added to the declared secret
// query keys. A declared key matches a query pair whose decoded key equals it
// byte for byte; the rendering masks the value of every matching pair. The
// copy keeps every other property. On an error the zero URL is returned:
// ErrUnset for an unset receiver, and an error for no key, an empty key, a
// query pair that does not decode, a key that matches no pair, and a matching
// pair with an empty value (which wraps ErrUnset).
//
// DHF-REQ: keel/requirement-230
func (u URL) WithSecretQueryKeys(keys ...string) (URL, error) {
	s := u.state()
	if s == nil {
		return URL{}, ErrUnset
	}
	if len(keys) == 0 {
		return URL{}, errNoQueryKey
	}
	if slices.Contains(keys, "") {
		return URL{}, errEmptyKey
	}
	pairs := redaction.QueryPairs(s.query())
	for _, p := range pairs {
		if p.Err() != nil {
			return URL{}, errInvalidURL
		}
	}
	for _, k := range keys {
		if !slices.ContainsFunc(pairs, func(p redaction.Pair) bool { return p.Key == k }) {
			return URL{}, fmt.Errorf("keel/secret: URL has no query parameter %s", strconv.Quote(k))
		}
	}
	for _, k := range keys {
		for _, p := range pairs {
			if p.Key == k && p.Value == "" {
				return URL{}, &wrapError{msg: fmt.Sprintf("keel/secret: secret for query parameter %s is not set", strconv.Quote(k)), cause: ErrUnset}
			}
		}
	}
	c := s.clone()
	for _, k := range keys {
		if !slices.Contains(c.declared, k) {
			c.declared = append(c.declared, k)
		}
	}
	return wrapURL(c), nil
}

// WithMaskedQuery returns a copy with the masked-query property: every
// rendering shows a non-empty query as ?[REDACTED]. The copy keeps every
// other property. An unset receiver gives the zero URL.
//
// DHF-REQ: keel/requirement-226, keel/requirement-230
func (u URL) WithMaskedQuery() URL {
	s := u.state()
	if s == nil {
		return URL{}
	}
	c := s.clone()
	c.maskedQuery = true
	return wrapURL(c)
}

// Use calls fn once with a new slice that holds the raw URL and overwrites
// the slice with zero bytes after fn returns or panics. It returns ErrUnset
// for an unset URL and an error for a nil fn.
//
// DHF-REQ: keel/requirement-228
func (u URL) Use(fn func(cleartext []byte) error) error {
	s := u.state()
	if s == nil {
		return ErrUnset
	}
	return lend([]byte(s.raw), fn)
}

// Cleartext returns the write-only form of the raw URL. An unset URL gives a
// Cleartext whose IsZero is true.
//
// DHF-REQ: keel/requirement-228
func (u URL) Cleartext() Cleartext {
	s := u.state()
	if s == nil {
		return Cleartext{}
	}
	return Cleartext{held: func() []byte { return []byte(s.raw) }}
}

// String returns the masked rendering, or the empty string when unset.
func (u URL) String() string {
	s := u.state()
	if s == nil {
		return ""
	}
	return s.render()
}

// Format writes the masked rendering for every verb.
func (u URL) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, u.String()) }

// LogValue returns the masked rendering for log/slog.
func (u URL) LogValue() slog.Value { return slog.StringValue(u.String()) }

// MarshalText returns the masked rendering.
func (u URL) MarshalText() ([]byte, error) { return []byte(u.String()), nil }

// MarshalJSON returns the masked rendering as a JSON string.
func (u URL) MarshalJSON() ([]byte, error) { return json.Marshal(u.String()) }

// UnmarshalText parses a URL as ParseURL does. The result has no declared
// key and no property. The receiver keeps its value on every failure.
//
// DHF-REQ: keel/requirement-227
func (u *URL) UnmarshalText(text []byte) error {
	parsed, err := ParseURL(string(text))
	if err != nil {
		return err
	}
	*u = parsed
	return nil
}

// UnmarshalJSON parses a URL from a JSON string or null. The receiver keeps
// its value on every failure.
//
// DHF-REQ: keel/requirement-227
func (u *URL) UnmarshalJSON(data []byte) error {
	s, err := decodeJSONString(data)
	if err != nil {
		return err
	}
	return u.UnmarshalText([]byte(s))
}

func init() {
	redaction.SetURLPropertiesAccessor(urlProperties)
}

// urlProperties reads the masking properties of a URL carrier for keel/redact.
func urlProperties(v any) (redaction.URLProperties, bool) {
	var u URL
	switch t := v.(type) {
	case URL:
		u = t
	case *URL:
		if t == nil {
			return redaction.URLProperties{}, false
		}
		u = *t
	default:
		return redaction.URLProperties{}, false
	}
	s := u.state()
	if s == nil {
		return redaction.URLProperties{}, true
	}
	return redaction.URLProperties{DeclaredQueryKeys: slices.Clone(s.declared), MaskedQuery: s.maskedQuery, MaskedAuthority: s.masked}, true
}
