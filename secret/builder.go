package secret

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strconv"
	"strings"

	"github.com/david-aggeler/keel/internal/redaction"
)

var (
	errCheckerNil   = errors.New("keel/secret: checker is nil")
	errBaseFragment = errors.New("keel/secret: base URL has a fragment")
	errUserTwice    = errors.New("keel/secret: user and password set twice")
	errBaseUserinfo = errors.New("keel/secret: base URL already has userinfo")
)

// Checker reports a secret in b with a non-nil error. *redact.Engine
// satisfies it with its Check method.
//
// DHF-REQ: keel/requirement-230
type Checker interface{ Check(b []byte) error }

// URLBuilder assembles a URL from a base and query pairs, where each secret
// query parameter is a Value. Build checks every key and every plain value
// with a Checker. A URLBuilder renders none of its content. Its one
// constructor is NewURLBuilder.
//
// DHF-REQ: keel/requirement-230
type URLBuilder struct{ held func() *builderState }

type builderState struct {
	base        string
	pairs       []builderPair
	maskedQuery bool

	user      string
	password  Value
	userCalls int
}

type builderPair struct {
	key, value string
	secret     Value
	isSecret   bool
}

// NewURLBuilder starts a builder for base. It never fails: every error comes
// from Build.
//
// DHF-REQ: keel/requirement-230
func NewURLBuilder(base string) *URLBuilder {
	st := &builderState{base: base}
	return &URLBuilder{held: func() *builderState { return st }}
}

func (b *URLBuilder) state() *builderState {
	if b.held == nil {
		st := &builderState{}
		b.held = func() *builderState { return st }
	}
	return b.held()
}

// AddQuery appends one plain query pair and returns the receiver.
func (b *URLBuilder) AddQuery(key, value string) *URLBuilder {
	st := b.state()
	st.pairs = append(st.pairs, builderPair{key: key, value: value})
	return b
}

// AddSecretQuery appends one secret query pair and returns the receiver. The
// builder reads v through Use only in Build. The key becomes a declared
// secret query key of the built URL.
func (b *URLBuilder) AddSecretQuery(key string, v Value) *URLBuilder {
	st := b.state()
	st.pairs = append(st.pairs, builderPair{key: key, secret: v, isSecret: true})
	return b
}

// WithUserPassword sets the userinfo of the built URL and returns the
// receiver. The user is plain text; the builder reads the password through
// Use only in Build. Build writes url.UserPassword(user, password).String()
// and '@' directly after "<scheme>://" of the base. A second call makes Build
// fail.
//
// DHF-REQ: keel/requirement-240
func (b *URLBuilder) WithUserPassword(user string, password Value) *URLBuilder {
	st := b.state()
	st.user, st.password = user, password
	st.userCalls++
	return b
}

// WithMaskedQuery sets the masked-query property of the URL that Build
// returns, and returns the receiver.
func (b *URLBuilder) WithMaskedQuery() *URLBuilder {
	b.state().maskedQuery = true
	return b
}

// queryItem is one pair of the built query, in built-query order.
type queryItem struct {
	key, rawKey     string
	value, rawValue string
	base            bool
	pair            builderPair
}

// Build checks, assembles and returns the URL: the base, then the appended
// pairs in call order, each as url.QueryEscape(key)=url.QueryEscape(value).
// The result equals ParseURL of that text, then WithSecretQueryKeys with the
// keys of AddSecretQuery, then WithMaskedQuery when the builder has it.
//
// With WithUserPassword, the userinfo follows "<scheme>://" of the base.
//
// The checks run in this order, each over all its inputs before the next:
// nil checker; base empty or refused by ParseURL; base with a fragment; a
// second WithUserPassword call; a base with userinfo when WithUserPassword
// was called; a base pair that does not decode; an empty appended key; a user
// that c flags; a key that c flags; a key that is both plain and secret; an
// unset password; an unset query secret; a user or password with a redaction
// marker; a key or value with a redaction marker; a base value that c flags;
// an AddQuery value that c flags. An error wraps the checker's error but
// holds none of its text and no byte of a value, user or password. On an
// error Build returns the zero URL. Build does not change the builder and
// registers nothing.
//
// DHF-REQ: keel/requirement-230, keel/requirement-240
func (b *URLBuilder) Build(c Checker) (URL, error) {
	if c == nil {
		return URL{}, errCheckerNil
	}
	st := b.state()
	if st.base == "" {
		return URL{}, errInvalidURL
	}
	base, err := parseURLState(st.base)
	if err != nil {
		return URL{}, err
	}
	if strings.IndexByte(st.base, '#') >= 0 {
		return URL{}, errBaseFragment
	}
	if st.userCalls > 1 {
		return URL{}, errUserTwice
	}
	authStart := len(base.scheme) + len("://")
	if st.userCalls == 1 && strings.IndexByte(st.base[authStart:base.authEnd], '@') >= 0 {
		return URL{}, errBaseUserinfo
	}
	var items []queryItem
	for _, p := range redaction.QueryPairs(base.query()) {
		if p.Err() != nil {
			return URL{}, errInvalidURL
		}
		items = append(items, queryItem{key: p.Key, rawKey: p.RawKey, value: p.Value, rawValue: p.RawValue, base: true})
	}
	for _, p := range st.pairs {
		if p.key == "" {
			return URL{}, errEmptyKey
		}
		items = append(items, queryItem{key: p.key, rawKey: p.key, value: p.value, rawValue: p.value, pair: p})
	}
	if err := checkBuildItems(c, st, items); err != nil {
		return URL{}, err
	}
	return assemble(st, authStart, items)
}

func checkBuildItems(c Checker, st *builderState, items []queryItem) error {
	hasUser := st.userCalls == 1
	if hasUser {
		if err := checkText(c, st.user, url.User(st.user).String()); err != nil {
			return &wrapError{msg: "keel/secret: URL user holds a secret", cause: err}
		}
	}
	for i, it := range items {
		if err := checkText(c, it.key, it.rawKey); err != nil {
			return &wrapError{msg: fmt.Sprintf("keel/secret: query key at position %d holds a secret", i+1), cause: err}
		}
	}
	plain, secret := map[string]bool{}, map[string]bool{}
	for _, it := range items {
		if it.pair.isSecret {
			secret[it.key] = true
		} else {
			plain[it.key] = true
		}
	}
	for _, it := range items {
		if plain[it.key] && secret[it.key] {
			return fmt.Errorf("keel/secret: query parameter %s is both plain and secret", strconv.Quote(it.key))
		}
	}
	if hasUser && !st.password.IsSet() {
		return &wrapError{msg: "keel/secret: secret for URL password is not set", cause: ErrUnset}
	}
	for _, it := range items {
		if it.pair.isSecret && !it.pair.secret.IsSet() {
			return &wrapError{msg: fmt.Sprintf("keel/secret: secret for query parameter %s is not set", strconv.Quote(it.key)), cause: ErrUnset}
		}
	}
	if hasUser {
		if redaction.Contains(st.user) {
			return errMarker
		}
		if err := st.password.Use(func(v []byte) error {
			if redaction.Contains(string(v)) {
				return errMarker
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, it := range items {
		if redaction.Contains(it.key) {
			return errMarker
		}
		if !it.pair.isSecret {
			if redaction.Contains(it.value) {
				return errMarker
			}
			continue
		}
		if err := it.pair.secret.Use(func(v []byte) error {
			if redaction.Contains(string(v)) {
				return errMarker
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, it := range items {
		if it.base {
			if err := checkText(c, it.value, it.rawValue); err != nil {
				return &wrapError{msg: fmt.Sprintf("keel/secret: base query parameter %s holds a secret", strconv.Quote(it.key)), cause: err}
			}
		}
	}
	for _, it := range items {
		if !it.base && !it.pair.isSecret {
			if err := c.Check([]byte(it.value)); err != nil {
				return &wrapError{msg: fmt.Sprintf("keel/secret: query parameter %s holds a secret; use AddSecretQuery", strconv.Quote(it.key)), cause: err}
			}
		}
	}
	return nil
}

// checkText checks the decoded text and, when it differs, the raw spelling.
func checkText(c Checker, decoded, raw string) error {
	if err := c.Check([]byte(decoded)); err != nil {
		return err
	}
	if raw != decoded {
		return c.Check([]byte(raw))
	}
	return nil
}

func assemble(st *builderState, authStart int, items []queryItem) (URL, error) {
	var text strings.Builder
	if st.userCalls == 1 {
		text.WriteString(st.base[:authStart])
		_ = st.password.Use(func(v []byte) error {
			text.WriteString(url.UserPassword(st.user, string(v)).String())
			return nil
		})
		text.WriteByte('@')
		text.WriteString(st.base[authStart:])
	} else {
		text.WriteString(st.base)
	}
	if len(st.pairs) > 0 {
		switch q := strings.IndexByte(st.base, '?'); {
		case q < 0:
			text.WriteByte('?')
		case q == len(st.base)-1 || strings.HasSuffix(st.base, "&"):
		default:
			text.WriteByte('&')
		}
	}
	var secretKeys []string
	first := true
	for _, it := range items {
		if it.base {
			continue
		}
		if !first {
			text.WriteByte('&')
		}
		first = false
		text.WriteString(url.QueryEscape(it.key))
		text.WriteByte('=')
		if !it.pair.isSecret {
			text.WriteString(url.QueryEscape(it.value))
			continue
		}
		secretKeys = append(secretKeys, it.key)
		_ = it.pair.secret.Use(func(v []byte) error {
			text.WriteString(url.QueryEscape(string(v)))
			return nil
		})
	}
	u, err := ParseURL(text.String())
	if err != nil {
		return URL{}, err
	}
	if len(secretKeys) > 0 {
		if u, err = u.WithSecretQueryKeys(secretKeys...); err != nil {
			return URL{}, err
		}
	}
	if st.maskedQuery {
		u = u.WithMaskedQuery()
	}
	return u, nil
}

// builderMask is the rendering of a URLBuilder on every path.
const builderMask = "secret.URLBuilder"

// String returns a fixed text without the base, keys or values.
func (b *URLBuilder) String() string { return builderMask }

// Format writes the fixed text of String for every verb.
func (b *URLBuilder) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, b.String()) }

// LogValue returns the fixed text of String for log/slog.
func (b *URLBuilder) LogValue() slog.Value { return slog.StringValue(b.String()) }

// MarshalJSON returns the fixed text of String as a JSON string.
func (b *URLBuilder) MarshalJSON() ([]byte, error) { return json.Marshal(b.String()) }
