package redact

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"reflect"
	"strings"
)

var (
	errSecretUnset  = errors.New("keel/redact: secret is not set")
	errSecretMarker = errors.New("keel/redact: marker is not a secret")
	errSecretJSON   = errors.New("keel/redact: invalid secret JSON")
	errSecretURL    = errors.New("keel/redact: invalid secret URL")
	errHeaderNil    = errors.New("keel/redact: header is nil")
	errBearerToken  = errors.New("keel/redact: secret is not a valid bearer token")
	errBasicUser    = errors.New("keel/redact: invalid basic-auth user")
)

// Secret holds a secret in a closure so reflection-based printers cannot
// discover its bytes. The zero value is unset. Copies share immutable storage.
// Use Equal rather than reflect.DeepEqual to compare secrets.
//
// DHF-REQ: keel/requirement-207
type Secret struct{ value func() string }

// NewSecret wraps value. An empty value returns an unset Secret.
func NewSecret(value string) Secret {
	if value == "" {
		return Secret{}
	}
	return Secret{value: func() string { return value }}
}

// Expose returns the raw value. Prefer the destination helpers where possible.
func (s Secret) Expose() string {
	if s.value == nil {
		return ""
	}
	return s.value()
}

// IsSet reports whether the secret has a value.
func (s Secret) IsSet() bool { return s.value != nil }

// Equal compares two set values using subtle.ConstantTimeCompare. Unset
// secrets never compare equal, including to each other.
func (s Secret) Equal(other Secret) bool {
	return s.IsSet() && other.IsSet() && subtle.ConstantTimeCompare([]byte(s.Expose()), []byte(other.Expose())) == 1
}

// String returns the masked rendering, or the empty string when unset.
func (s Secret) String() string {
	if !s.IsSet() {
		return ""
	}
	return "[REDACTED]"
}

// GoString returns the masked rendering.
func (s Secret) GoString() string { return s.String() }

// Format writes the masked rendering for every verb, ignoring flags, width
// and precision so formatting cannot truncate or transform the marker.
func (s Secret) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, s.String()) }

// LogValue returns the masked rendering for structured logging.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// MarshalText returns the masked rendering.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// MarshalJSON encodes the masked rendering as a JSON string.
func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(s.String()) }

// UnmarshalText stores value unless it is a redaction marker. On failure the
// receiver is unchanged; errors never repeat input.
func (s *Secret) UnmarshalText(value []byte) error {
	if secretMarker(string(value)) {
		return errSecretMarker
	}
	*s = NewSecret(string(value))
	return nil
}

// UnmarshalJSON accepts a string or null, without echoing malformed input.
func (s *Secret) UnmarshalJSON(data []byte) error {
	value, err := decodeSecretJSON(data)
	if err != nil {
		return err
	}
	return s.UnmarshalText([]byte(value))
}

func secretMarker(value string) bool {
	return value == "***" || value == "[REDACTED]" || strings.HasPrefix(value, "[REDACTED:") && strings.HasSuffix(value, "]")
}

func decodeSecretJSON(data []byte) (string, error) {
	var value *string
	if err := json.Unmarshal(data, &value); err != nil {
		return "", errSecretJSON
	}
	if value == nil {
		return "", nil
	}
	return *value, nil
}

// HeaderSetter is a trusted destination for an Authorization header. The Set
// method receives the raw value; the caller controls the destination.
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

// ApplyBearer sets Authorization to Bearer followed by the secret. Validation
// errors leave the destination unchanged and never include the secret.
func (s Secret) ApplyBearer(h HeaderSetter) error {
	if nilHeader(h) {
		return errHeaderNil
	}
	if !s.IsSet() {
		return errSecretUnset
	}
	value := s.Expose()
	if !validToken68(value) {
		return errBearerToken
	}
	h.Set("Authorization", "Bearer "+value)
	return nil
}

// ApplyBasic sets Authorization to a Basic credential for user and the secret.
// Validation errors leave the destination unchanged.
func (s Secret) ApplyBasic(h HeaderSetter, user string) error {
	if nilHeader(h) {
		return errHeaderNil
	}
	if !s.IsSet() {
		return errSecretUnset
	}
	if strings.ContainsAny(user, ":\r\n\x00") {
		return errBasicUser
	}
	h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+s.Expose())))
	return nil
}

func validToken68(value string) bool {
	n := 0
	for n < len(value) {
		c := value[n]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~+/", rune(c))) {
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

// ParseBearer accepts a case-insensitive Bearer scheme, one or more ASCII
// spaces and exactly one token68. Invalid input returns an unset secret.
func ParseBearer(header string) (Secret, bool) {
	scheme, value, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return Secret{}, false
	}
	value = strings.TrimLeft(value, " ")
	if !validToken68(value) {
		return Secret{}, false
	}
	return NewSecret(value), true
}

// Reader returns an independent reader whose storage is opaque to printers.
// Reading an unset secret returns an error. A reader is for one consumer;
// concurrent consumers should each obtain their own reader.
func (s Secret) Reader() io.Reader {
	offset := 0
	return secretReader{secret: s, read: func(p []byte) (int, error) {
		if !s.IsSet() {
			return 0, errSecretUnset
		}
		if len(p) == 0 {
			return 0, nil
		}
		value := s.Expose()
		if offset == len(value) {
			return 0, io.EOF
		}
		n := copy(p, value[offset:])
		offset += n
		return n, nil
	}}
}

type secretReader struct {
	secret Secret
	read   func([]byte) (int, error)
}

// RedactionSecret identifies the unwrapped reader for per-run protection.
func (r secretReader) RedactionSecret() Secret { return r.secret }

func (r secretReader) Read(p []byte) (int, error) { return r.read(p) }

// SecretURL holds a URL in a closure. Renderings mask only its credentials,
// preserving the other bytes. The zero value is unset.
//
// DHF-REQ: keel/requirement-207
type SecretURL struct{ value func() (raw, masked string) }

// ParseSecretURL validates raw once, retaining its original bytes. Empty input
// returns an unset URL. Parse errors never repeat input.
// DHF-REQ: keel/requirement-207
func ParseSecretURL(raw string) (SecretURL, error) {
	if secretMarker(raw) {
		return SecretURL{}, errSecretMarker
	}
	if raw == "" {
		return SecretURL{}, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return SecretURL{}, errSecretURL
	}
	masked := raw
	if parsed.User != nil {
		// Userinfo exists only in a hierarchical authority. Locate its raw
		// bounds rather than reserializing the URL, which normalizes bytes.
		start := 2
		if parsed.Scheme != "" {
			start += len(parsed.Scheme) + 1
		}
		end := len(raw)
		if i := strings.IndexAny(raw[start:], "/?#"); i >= 0 {
			end = start + i
		}
		// net/url accepts literal @ bytes inside userinfo; only the last @
		// terminates it. Apply the default credential policy to that entire
		// span, retaining the original username and the remaining URL bytes.
		end = start + strings.LastIndexByte(raw[start:end], '@')
		userinfo := raw[start:end]
		credential := "***"
		if colon := strings.IndexByte(userinfo, ':'); colon >= 0 {
			user := userinfo[:colon]
			if tokenUserRegex.MatchString(parsed.User.Username()) {
				user = "***"
			}
			credential = user + ":"
			if colon+1 < len(userinfo) {
				credential = user + ":***"
			}
		}
		masked = raw[:start] + credential + raw[end:]
	}
	return SecretURL{value: func() (string, string) { return raw, masked }}, nil
}

// Expose returns the original URL, including credentials.
func (s SecretURL) Expose() string {
	if s.value == nil {
		return ""
	}
	raw, _ := s.value()
	return raw
}

// IsSet reports whether the URL has a value.
func (s SecretURL) IsSet() bool { return s.value != nil }

// String returns the URL with credentials masked, or an empty string when unset.
func (s SecretURL) String() string {
	if s.value == nil {
		return ""
	}
	_, masked := s.value()
	return masked
}

// GoString returns the URL with credentials masked.
func (s SecretURL) GoString() string { return s.String() }

// Format writes the masked URL, ignoring verb, flags, width and precision.
func (s SecretURL) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, s.String()) }

// LogValue returns the masked URL for structured logging.
func (s SecretURL) LogValue() slog.Value { return slog.StringValue(s.String()) }

// MarshalText returns the masked URL.
func (s SecretURL) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// MarshalJSON encodes the masked URL as a JSON string.
func (s SecretURL) MarshalJSON() ([]byte, error) { return json.Marshal(s.String()) }

// UnmarshalText parses a URL without changing the receiver on failure.
func (s *SecretURL) UnmarshalText(value []byte) error {
	u, err := ParseSecretURL(string(value))
	if err != nil {
		return err
	}
	*s = u
	return nil
}

// UnmarshalJSON accepts a URL string or null, without echoing malformed input.
func (s *SecretURL) UnmarshalJSON(data []byte) error {
	value, err := decodeSecretJSON(data)
	if err != nil {
		return err
	}
	return s.UnmarshalText([]byte(value))
}
