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
	add          func(*redact.Builder)
}

var envLabel = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

func (l *runLogger) Redactor() *redact.Engine {
	l.mu.Lock()
	defer l.mu.Unlock()
	base := loggerRedactor(l.processLogger)
	if base != l.base {
		b := base.Extend()
		l.add(b)
		engine, err := b.Build()
		if err == nil {
			l.base, l.engine = base, engine
		} else {
			return base
		}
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
	add := func(b *redact.Builder) {
		for _, entry := range entries {
			n, v, _ := strings.Cut(entry, "=")
			label := n
			if !envLabel.MatchString(n) {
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
				b.AddSecret(label, redact.NewSecret(v))
			}
		}
		if r, ok := stdin.(interface{ RedactionSecret() redact.Secret }); ok {
			b.AddSecret("stdin", r.RedactionSecret())
		}
	}
	return &runLogger{processLogger: logger, add: add}
}
