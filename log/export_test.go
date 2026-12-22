package log

import (
	"context"
	"errors"
	redacted "github.com/david-aggeler/keel/internal/redact"
	"log/slog"
	"time"

	"github.com/david-aggeler/keel/log/retention"
)

// NewForTest exposes deterministic construction inputs to the external test
// package without adding them to Config's public API.
func NewForTest(
	cfg Config,
	now func() time.Time,
	apply func(context.Context, retention.Policy, []retention.FileSet) retention.Report,
) (*Logger, error) {
	return newLogger(cfg, now, apply)
}

// RawSinksForTest keeps the real sink serializers while bypassing the record
// pass, exclusively for positive controls on the same generated fixture.
func RawSinksForTest(l *Logger) *slog.Logger {
	h := l.base.Handler().(redacted.Handler).Handler.(multiHandler)
	return slog.New(rawSinksForTest{handlers: h.handlers}).With("service", "keel-dev")
}

type rawSinksForTest struct{ handlers []slog.Handler }

func (h rawSinksForTest) Enabled(context.Context, slog.Level) bool { return true }
func (h rawSinksForTest) Handle(ctx context.Context, r slog.Record) error {
	var err error
	for _, handler := range h.handlers {
		err = errors.Join(err, handler.Handle(ctx, r))
	}
	return err
}
func (h rawSinksForTest) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := rawSinksForTest{}
	for _, handler := range h.handlers {
		next.handlers = append(next.handlers, handler.WithAttrs(attrs))
	}
	return next
}
func (h rawSinksForTest) WithGroup(name string) slog.Handler {
	next := rawSinksForTest{}
	for _, handler := range h.handlers {
		next.handlers = append(next.handlers, handler.WithGroup(name))
	}
	return next
}
