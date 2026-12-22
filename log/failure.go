package log

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// Failure writes a host diagnostic and returns a public error.
// DHF-REQ: keel/requirement-217
func (l *Logger) Failure(msg string, err error, args ...any) error {
	return l.FailureContext(context.Background(), msg, err, args...)
}

// FailureContext is Failure with the caller's context.
// DHF-REQ: keel/requirement-217
func (l *Logger) FailureContext(ctx context.Context, msg string, err error, args ...any) error {
	if err == nil {
		return nil
	}
	if e, ok := err.(*OperationalError); ok && e == nil {
		return nil
	}
	e := firstOperationalError(err)
	if e == nil {
		e = NewOperationalError("", err)
	}
	replaced := false
	if e.CorrelationID == "" || !publicTokenPattern.MatchString(e.CorrelationID) {
		copy := *e
		replaced = e.CorrelationID != ""
		copy.CorrelationID = newCorrelationID()
		e = &copy
	}
	if l != nil {
		attrs := []any{"err", e}
		if root := failureCause(err); root != "" {
			attrs = append(attrs, "root_cause", root)
		}
		if replaced {
			attrs = append(attrs, "correlation_id_replaced", true)
		}
		// Let slog parse odd arguments and Attr values using its standard rules.
		r := slog.NewRecord(time.Time{}, slog.LevelError, "", 0)
		r.Add(args...)
		r.Attrs(func(a slog.Attr) bool {
			appendFailureArg(&attrs, a)
			return true
		})
		l.slog().Log(context.WithValue(ctx, failureContextKey{}, true), slog.LevelError, msg, attrs...)
	}
	return e
}
func firstOperationalError(err error) *OperationalError {
	if err == nil {
		return nil
	}
	if e, ok := err.(*OperationalError); ok && e != nil {
		return e
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range u.Unwrap() {
			if e := firstOperationalError(child); e != nil {
				return e
			}
		}
		return nil
	}
	return firstOperationalError(errors.Unwrap(err))
}
func failureCause(err error) string {
	if err == nil {
		return ""
	}
	if e, ok := err.(*OperationalError); ok {
		if e == nil {
			return ""
		}
		cause := e.Unwrap()
		if nested, ok := cause.(*OperationalError); ok && nested != nil {
			text := nested.Error()
			if tail := failureCause(nested); tail != "" {
				text += ": " + tail
			}
			return text
		}
		return failureCause(cause)
	}
	text := err.Error()
	for _, tail := range failurePrivateCauses(err) {
		text += ": " + tail
	}

	return text
}

// failurePrivateCauses walks wrappers and joins without rendering their text again.
func failurePrivateCauses(err error) []string {
	if err == nil {
		return nil
	}
	if e, ok := err.(*OperationalError); ok {
		if tail := failureCause(e); tail != "" {
			return []string{tail}
		}
		return nil
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		var tails []string
		for _, child := range u.Unwrap() {
			tails = append(tails, failurePrivateCauses(child)...)
		}
		return tails
	}
	return failurePrivateCauses(errors.Unwrap(err))
}
func failureReserved(k string) bool {
	switch k {
	case "code", "correlation_id", "public", "err", "root_cause", "correlation_id_replaced":
		return true
	}
	return false
}

type failureContextKey struct{}

// appendFailureArg applies reserved keys at the effective top-level slog scope.
// Named groups retain their own namespace; anonymous groups inline their members.
func appendFailureArg(attrs *[]any, a slog.Attr) {
	if failureReserved(a.Key) {
		return
	}
	a.Value = a.Value.Resolve()
	if a.Key == "" && a.Value.Kind() == slog.KindGroup {
		for _, child := range a.Value.Group() {
			appendFailureArg(attrs, child)
		}
		return
	}
	*attrs = append(*attrs, a)
}
