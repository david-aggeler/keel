package log

import (
	"context"
	"encoding/json"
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

// rawControlString bypasses the legacy sensitive-string ReplaceAttr check
// without changing either sink's serialized value.
type rawControlString string

func (v rawControlString) String() string               { return string(v) }
func (v rawControlString) MarshalJSON() ([]byte, error) { return json.Marshal(string(v)) }

func (h rawSinksForTest) Handle(ctx context.Context, r slog.Record) error {
	next := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		if a.Value.Kind() == slog.KindString && isSensitiveAttrKey(a.Key) {
			a.Value = slog.AnyValue(rawControlString(a.Value.String()))
		}
		next.AddAttrs(a)
		return true
	})
	r = next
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
