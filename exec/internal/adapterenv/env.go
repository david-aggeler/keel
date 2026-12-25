// Package adapterenv builds the common CLI adapter environment.
package adapterenv

import (
	"strings"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/envprofile"
)

// New returns an adapter profile, optionally omitting proxies for local queries.
// DHF-REQ: keel/requirement-156
func New(configuration string, proxies bool) *procexec.Env {
	env := procexec.NewEnv().Inherit(configuration)
	if proxies {
		return env.InheritProfiles()
	}
	for _, name := range strings.Fields(envprofile.Base) {
		if !strings.HasSuffix(strings.ToLower(name), "_proxy") {
			env.Inherit(name)
		}
	}
	return env
}

// RedactError protects the complete displayed error while preserving its cause.
// DHF-REQ: keel/requirement-211
func RedactError(err error, redact func(string) string) error {
	if err == nil {
		return nil
	}
	text := redact(err.Error())
	if text == err.Error() {
		return err
	}
	return &maskedError{cause: err, text: text}
}

type maskedError struct {
	cause error
	text  string
}

func (e *maskedError) Error() string { return e.text }
func (e *maskedError) Unwrap() error { return e.cause }
