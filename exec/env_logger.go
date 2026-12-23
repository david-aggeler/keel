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
)

type runLogger struct {
	processLogger
	mu           sync.Mutex
	base, engine *redact.Engine
	add          func(b *redact.Builder, base *redact.Engine, generic bool)
}

var knownSecretMarker = regexp.MustCompile(`^\[REDACTED:[A-Za-z0-9._-]{1,64}\]$`)

var envLabel = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (l *runLogger) Redactor() *redact.Engine {
	l.mu.Lock()
	defer l.mu.Unlock()
	base := loggerRedactor(l.processLogger)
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
	l.processLogger.Debug(l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) Info(m string, a ...any) {
	l.processLogger.Info(l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) Error(m string, a ...any) {
	l.processLogger.Error(l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) InfoContext(c context.Context, m string, a ...any) {
	l.processLogger.InfoContext(c, l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) Log(c context.Context, level slog.Level, m string, a ...any) {
	logAt(l.processLogger, level, l.Redactor().RedactString(m), l.clean(a)...)
}
func (l *runLogger) ChildOutputLevel() slog.Leveler {
	return slog.Level(childOutputLevel(l.processLogger, LineClass{}))
}
func (l *runLogger) FailureTailLines() int { return resolveFailureTailLines(l.processLogger) }

func environmentLogger(logger processLogger, env *Env, entries []string, stdin any) *runLogger {
	add := func(b *redact.Builder, base *redact.Engine, generic bool) {
		addSecret := func(label string, s redact.Secret) {
			// A value already fully masked by the family keeps its existing label.
			if knownSecretMarker.MatchString(base.RedactString(s.Expose())) {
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
				b.AddURL(label, *specified.url)
			case specified.secret || !explicit && credentialkey.Sensitive(n):
				addSecret(label, redact.NewSecret(v))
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
		if r, ok := stdin.(interface{ RedactionSecret() redact.Secret }); ok {
			addSecret("stdin", r.RedactionSecret())
		}
	}
	return &runLogger{processLogger: logger, add: add}
}
