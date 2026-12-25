package exec

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"unicode"

	"github.com/david-aggeler/keel/redact"
)

// Env describes a child's complete environment. Its zero value is empty.
// Build it before use; concurrent runs may share an unmodified Env.
// DHF-REQ: keel/requirement-211
type Env struct{ state func() *envState }
type envState struct {
	inherit  []string
	profiles []EnvProfile
	git      []gitCredential
	all      bool
	set      map[string]envValue
	err      error
}
type envValue struct {
	value  string
	secret bool
	url    *redact.SecretURL
	unset  bool
}

// NewEnv returns an empty environment.
func NewEnv() *Env { return &Env{} }
func (e *Env) data() *envState {
	if e.state == nil {
		s := &envState{set: map[string]envValue{}}
		e.state = func() *envState { return s }
	}
	return e.state()
}
func validEnvName(name string) bool {
	return name != "" && !strings.ContainsRune(name, '=') && !strings.ContainsFunc(name, unicode.IsControl)
}
func (e *Env) check(name string) bool {
	if !validEnvName(name) {
		e.data().err = errors.New("keel/exec: invalid environment variable name")
		return false
	}
	return true
}

// Inherit names parent variables to resolve at each start.
func (e *Env) Inherit(names ...string) *Env {
	for _, n := range names {
		if e.check(n) {
			e.data().inherit = append(e.data().inherit, n)
		}
	}
	return e
}

// InheritAll explicitly opts into the whole parent environment.
func (e *Env) InheritAll() *Env { e.data().all = true; return e }

// Set gives a value precedence over every inherited value.
func (e *Env) Set(name, value string) *Env {
	if e.check(name) {
		e.data().set[name] = envValue{value: value}
	}
	return e
}

// SetEntries accepts NAME=value entries; the last assignment wins.
func (e *Env) SetEntries(entries ...string) *Env {
	for _, entry := range entries {
		n, v, ok := strings.Cut(entry, "=")
		if !ok {
			e.data().err = errors.New("keel/exec: invalid environment variable name")
			continue
		}
		e.Set(n, v)
	}
	return e
}

// SetSecret gives a child a typed secret.
func (e *Env) SetSecret(name string, s redact.Secret) *Env {
	if e.check(name) {
		e.data().set[name] = envValue{value: s.Expose(), secret: true, unset: !s.IsSet()}
	}
	return e
}

// SetSecretURL gives a child a URL with registered credentials.
func (e *Env) SetSecretURL(name string, u redact.SecretURL) *Env {
	if e.check(name) {
		e.data().set[name] = envValue{value: u.Expose(), url: &u, unset: !u.IsSet()}
	}
	return e
}

// resolve builds the child environment. gitFD is the first descriptor free
// for the git credential pipes: 3 plus the ExtraFiles of Configure.
func (e *Env) resolve(gitFD int) ([]string, error) {
	values := map[string]envValue{}
	if e.state != nil {
		s := e.state()
		if s.err != nil {
			return nil, s.err
		}
		if s.all {
			for _, entry := range os.Environ() {
				n, v, _ := strings.Cut(entry, "=")
				values[n] = envValue{value: v}
			}
		}
		profileValues := map[string]bool{}
		for _, p := range s.profiles {
			for _, n := range profileVariables(p) {
				if v, ok := os.LookupEnv(n); ok {
					values[n] = envValue{value: v}
					profileValues[n] = true
				}
			}
		}
		for _, n := range s.inherit {
			if v, ok := os.LookupEnv(n); ok {
				values[n] = envValue{value: v}
				delete(profileValues, n)
			}
		}
		for n, v := range s.set {
			values[n] = v
			delete(profileValues, n)
		}
		for n := range profileValues {
			v := values[n].value
			if !s.all && redact.Default().RedactString(v) != v {
				return nil, fmt.Errorf("keel/exec: environment variable %s holds a credential; pass it with SetSecretURL or SetSecret", n)
			}
		}
		if err := e.gitValues(values, gitFD); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(values))
	for n := range values {
		names = append(names, n)
	}
	sort.Strings(names)
	result := make([]string, 0, len(names))
	for _, n := range names {
		v := values[n]
		if v.unset {
			return nil, fmt.Errorf("keel/exec: secret for environment variable %s is not set", n)
		}
		if strings.ContainsRune(v.value, 0) {
			return nil, fmt.Errorf("keel/exec: invalid value for environment variable %s", n)
		}
		result = append(result, n+"="+v.value)
	}
	return result, nil
}

// Format hides environment storage for every formatting verb.
func (e *Env) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "[environment]") }

// LogValue hides environment storage from structured logs.
func (e *Env) LogValue() slog.Value { return slog.StringValue("[environment]") }

// MarshalJSON hides environment storage from JSON encoders.
func (e *Env) MarshalJSON() ([]byte, error) { return []byte(`"[environment]"`), nil }
