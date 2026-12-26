package exec

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"

	"github.com/david-aggeler/keel/internal/credentialkey"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

type runLogger struct {
	Logger
	mu           sync.Mutex
	base, engine *redact.Engine
	add          func(b *redact.Builder, base *redact.Engine, generic bool)
}

var knownSecretMarker = regexp.MustCompile(`^\[REDACTED:[A-Za-z0-9._-]{1,64}\]$`)

var envLabel = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (l *runLogger) Redactor() *redact.Engine {
	l.mu.Lock()
	defer l.mu.Unlock()
	base := loggerRedactor(l.Logger)
	if l.engine == nil || base != l.base {
		// Build refuses a label that contains a registered value
		// (keel/issue-317), for example a variable name that holds its own
		// value. The run then labels every value env. A run never fails here:
		// if that is refused too, the run keeps the logger's engine.
		engine := base
		for _, generic := range []bool{false, true} {
			b := base.Extend()
			l.add(b, base, generic)
			if built, err := b.Build(); err == nil {
				engine = built
				break
			}
		}
		l.base, l.engine = base, engine
	}
	return l.engine
}
func (l *runLogger) clean(args []any) []any {
	out := append([]any(nil), args...)
	e := l.Redactor()
	for i := 1; i < len(out); i += 2 {
		switch v := out[i].(type) {
		case string:
			out[i] = e.RedactString(v)
		case error:
			out[i] = fmt.Errorf("%s", e.RedactString(v.Error()))
		case []string:
			// The names of the child environment can hold a value too.
			names := make([]string, len(v))
			for j, n := range v {
				names[j] = e.RedactString(n)
			}
			out[i] = names
		}
	}
	return out
}
func (l *runLogger) Debug(m string, a ...any) {
	l.Logger.Debug(l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) Info(m string, a ...any) {
	l.Logger.Info(l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) Error(m string, a ...any) {
	l.Logger.Error(l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) InfoContext(c context.Context, m string, a ...any) {
	l.Logger.InfoContext(c, l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) Log(c context.Context, level slog.Level, m string, a ...any) {
	logAt(l.Logger, level, l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) ChildOutputLevel() slog.Leveler {
	return slog.Level(childOutputLevel(l.Logger, LineClass{}))
}
func (l *runLogger) FailureTailLines() int { return resolveFailureTailLines(l.Logger) }

// environmentLogger masks the secrets of one run: typed secrets and URLs of
// env, inherited credential variables, git credentials and the SecretStdin
// value, each read through Use.
// DHF-REQ: keel/requirement-211
func environmentLogger(logger Logger, env *Env, entries []string, stdin *secret.Value) *runLogger {
	add := func(b *redact.Builder, base *redact.Engine, generic bool) {
		addSecret := func(label string, s secret.Value) {
			// A value already fully masked by the family keeps its existing label.
			known := false
			_ = s.Use(func(c []byte) error {
				known = knownSecretMarker.MatchString(base.RedactString(string(c)))
				return nil
			})
			if known {
				return
			}
			b.AddSecret(label, s)
		}
		for _, entry := range entries {
			n, v, _ := strings.Cut(entry, "=")
			label := n
			if generic || !envLabel.MatchString(n) {
				label = "env"
			}
			specified := envValue{}
			explicit := false
			if env != nil && env.state != nil {
				specified, explicit = env.state().set[n]
			}
			switch {
			case specified.url != nil:
				b.AddSecretURL(label, *specified.url)
			case specified.secret != nil || !explicit && credentialkey.Sensitive(n):
				addSecret(label, secret.New(v))
			}
		}
		// A git credential reaches git over a pipe, not a variable; the run
		// masks it under the label of its former variable (keel/requirement-211).
		if env != nil && env.state != nil {
			for i, g := range env.state().git {
				label := fmt.Sprintf("KEEL_GIT_%d_PASSWORD", i)
				if generic {
					label = "env"
				}
				addSecret(label, g.secret)
			}
		}
		if stdin != nil {
			addSecret("stdin", *stdin)
		}
	}
	return &runLogger{Logger: logger, add: add}
}
