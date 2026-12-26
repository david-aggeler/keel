package exec

import "errors"

// Facts returns exit_code, elapsed_ms, kill_reason, stdout_bytes and stderr_bytes.
// DHF-REQ: keel/requirement-218
func (r Result) Facts() map[string]any {
	return map[string]any{"exit_code": r.ExitCode, "elapsed_ms": r.Duration.Milliseconds(), "kill_reason": string(r.KillReason), "stdout_bytes": r.StdoutBytes, "stderr_bytes": r.StderrBytes}
}

// ResultOf returns the [Result] attached to err by [WithResult] and true.
// It searches err's error chain with [errors.As].
// ResultOf returns the zero [Result] and false when err is nil or has no
// attached [Result].
// DHF-REQ: keel/requirement-218
func ResultOf(err error) (Result, bool) {
	var carried *resultError
	if errors.As(err, &carried) {
		return carried.result, true
	}
	return Result{}, false
}

// WithResult wraps err to attach r so [ResultOf] can read it from the error
// chain. The returned error keeps err's message and unwraps to err.
// WithResult returns nil when err is nil.
func WithResult(err error, r Result) error {
	if err == nil {
		return nil
	}
	return &resultError{err: err, result: r}
}

type resultError struct {
	err    error
	result Result
}

func (e *resultError) Error() string { return e.err.Error() }
func (e *resultError) Unwrap() error { return e.err }
