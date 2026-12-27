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
	"github.com/david-aggeler/keel/secret"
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

// envValue is one set or inherited variable. A typed secret keeps its
// carrier; the run reads it through Use at each start.
type envValue struct {
	value  string
	secret *secret.Value
	url    *secret.URL
}

// carrier reports whether v holds a typed secret.
func (v envValue) carrier() bool { return v.secret != nil || v.url != nil }

// unsetError carries a fixed text and wraps secret.ErrUnset, so errors.Is
// reaches it while the text names only the variable or host.
type unsetError struct{ msg string }

func (e *unsetError) Error() string { return e.msg }
func (e *unsetError) Unwrap() error { return secret.ErrUnset }

// cleartext reads the variable value, through Use for a typed secret.
func (v envValue) cleartext(name string) (string, error) {
	if !v.carrier() {
		return v.value, nil
	}
	var value string
	read := func(c []byte) error { value = string(c); return nil }
	var err error
	if v.url != nil {
		err = v.url.Use(read)
	} else {
		err = v.secret.Use(read)
	}
	if err != nil {
		return "", &unsetError{msg: fmt.Sprintf("keel/exec: secret for environment variable %s is not set", name)}
	}
	return value, nil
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

// SetSecret gives a child a typed secret. The run reads it through Use at
// each start and masks it in the run's records. An unset s fails the start
// with an error that errors.Is matches to secret.ErrUnset.
// DHF-REQ: keel/requirement-211
func (e *Env) SetSecret(name string, s secret.Value) *Env {
	if e.check(name) {
		e.data().set[name] = envValue{secret: &s}
	}
	return e
}

// SetSecretURL gives a child the raw URL. The run masks what
// redact.Builder.AddSecretURL registers for u. An unset u fails the start as
// for SetSecret.
// DHF-REQ: keel/requirement-211
func (e *Env) SetSecretURL(name string, u secret.URL) *Env {
	if e.check(name) {
		e.data().set[name] = envValue{url: &u}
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
			if !s.all && environmentCredential(v) {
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
		v, err := values[n].cleartext(n)
		if err != nil {
			return nil, err
		}
		if strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("keel/exec: invalid value for environment variable %s", n)
		}
		result = append(result, n+"="+v)
	}
	return result, nil
}

// Format hides environment storage for every formatting verb.
func (e *Env) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "[environment]") }

// LogValue hides environment storage from structured logs.
func (e *Env) LogValue() slog.Value { return slog.StringValue("[environment]") }

// MarshalJSON hides environment storage from JSON encoders.
func (e *Env) MarshalJSON() ([]byte, error) { return []byte(`"[environment]"`), nil }

// Email identifies an account but is not an environment credential.
// DHF-REQ: keel/requirement-213
func environmentCredential(value string) bool {
	for _, finding := range redact.Default().Find([]byte(value)) {
		for _, rule := range finding.MatchedRules {
			if rule != "email" {
				return true
			}
		}
	}
	return false
}
