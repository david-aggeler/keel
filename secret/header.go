package secret

import (
	"encoding/base64"
	"errors"
	"reflect"
	"strings"

	"github.com/david-aggeler/keel/internal/redaction"
)

var (
	errHeaderNil   = errors.New("keel/secret: header is nil")
	errBearerToken = errors.New("keel/secret: secret is not a valid bearer token")
	errBasicUser   = errors.New("keel/secret: invalid basic-auth user")
)

// HeaderSetter is the destination of ApplyBearer and ApplyBasic. net/http's
// Header satisfies it; keel/secret does not import net/http.
//
// DHF-REQ: keel/requirement-225
type HeaderSetter interface{ Set(key, value string) }

func nilHeader(h HeaderSetter) bool {
	if h == nil {
		return true
	}
	v := reflect.ValueOf(h)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

// ApplyBearer sets Authorization: Bearer <value> (RFC 6750). The value must
// be one token68. On an error the header is unchanged, and no error holds the
// secret.
//
// DHF-REQ: keel/requirement-225
func (v Value) ApplyBearer(h HeaderSetter) error {
	if nilHeader(h) {
		return errHeaderNil
	}
	if !v.IsSet() {
		return ErrUnset
	}
	value := string(v.held())
	if !validToken68(value) {
		return errBearerToken
	}
	h.Set("Authorization", "Bearer "+value)
	return nil
}

// ApplyBasic sets Authorization: Basic <base64 of user:value> (RFC 7617). A
// user with ':', CR, LF or NUL is refused. On an error the header is
// unchanged, and no error holds the secret.
//
// DHF-REQ: keel/requirement-225
func (v Value) ApplyBasic(h HeaderSetter, user string) error {
	if nilHeader(h) {
		return errHeaderNil
	}
	if !v.IsSet() {
		return ErrUnset
	}
	if strings.ContainsAny(user, ":\r\n\x00") {
		return errBasicUser
	}
	buf := append([]byte(user+":"), v.held()...)
	defer clear(buf)
	h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString(buf))
	return nil
}

// validToken68 reports whether value is one token68 of RFC 7235.
func validToken68(value string) bool {
	n := 0
	for n < len(value) {
		c := value[n]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~+/", c) >= 0) {
			break
		}
		n++
	}
	if n == 0 {
		return false
	}
	for ; n < len(value); n++ {
		if value[n] != '=' {
			return false
		}
	}
	return true
}

// ParseBearer reads the value of an Authorization header: the scheme bearer
// in any case, one or more spaces and exactly one token68. Anything else,
// also a redaction marker, gives the zero Value and false.
//
// DHF-REQ: keel/requirement-225, keel/requirement-227
func ParseBearer(header string) (Value, bool) {
	scheme, value, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "bearer") {
		return Value{}, false
	}
	value = strings.TrimLeft(value, " ")
	if !validToken68(value) || redaction.Contains(value) {
		return Value{}, false
	}
	return New(value), true
}
