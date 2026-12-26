package log

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	redacted "github.com/david-aggeler/keel/internal/redact"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

type loggerFamily struct {
	mu     sync.Mutex
	engine atomic.Pointer[redact.Engine]
	owner  *Logger
}

// Redactor returns the current immutable family engine.
// DHF-REQ: keel/requirement-210
func (l *Logger) Redactor() *redact.Engine {
	if l != nil && l.family != nil {
		return l.family.engine.Load()
	}
	return redact.Default()
}

// FromSlog recovers a family logger, preserving bound attributes and groups.
// Foreign loggers receive default redaction but cannot register family secrets.
// DHF-REQ: keel/requirement-210
func FromSlog(l *slog.Logger) *Logger {
	if l == nil {
		return nil
	}
	handler := l.Handler()
	if wrapped, ok := handler.(redacted.Handler); ok {
		handler = wrapped.Handler
	}
	if h, ok := handler.(interface{ FamilyLogger() *Logger }); ok {
		if owner := h.FamilyLogger(); owner != nil {
			next := *owner
			next.base = l
			return &next
		}
	}
	return &Logger{base: slog.New(multiHandler{handlers: []slog.Handler{l.Handler()}, pass: &redactionPass{}})}
}

// RegisterSecret adds protection atomically for the whole family.
// DHF-REQ: keel/requirement-210
func (l *Logger) RegisterSecret(label string, s secret.Value) error {
	return l.register(label, func(b *redact.Builder) { b.AddSecret(label, s) })
}

// RegisterSecretURL adds URL credentials atomically for the whole family.
// DHF-REQ: keel/requirement-210
func (l *Logger) RegisterSecretURL(label string, u secret.URL) error {
	return l.register(label, func(b *redact.Builder) { b.AddSecretURL(label, u) })
}
func (l *Logger) register(label string, add func(*redact.Builder)) error {
	if l == nil || l.family == nil {
		return fmt.Errorf("keel/log: logger is not a keel logger")
	}
	f := l.family
	f.mu.Lock()
	defer f.mu.Unlock()
	old := f.engine.Load()
	b := old.Extend()
	add(b)
	next, err := b.Build()
	if err != nil {
		return fmt.Errorf("keel/log: %s", strings.TrimPrefix(err.Error(), "keel/redact: "))
	}
	if skipped := next.Skipped(); len(skipped) > len(old.Skipped()) {
		s := skipped[len(old.Skipped())]
		return fmt.Errorf("keel/log: secret %s: %s", s.Label, s.Reason)
	}
	f.engine.Store(next)
	return nil
}
