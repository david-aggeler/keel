package exec

import "errors"

// Facts returns the public facts of a child run.
// DHF-REQ: keel/requirement-218
func (r Result) Facts() map[string]any {
	return map[string]any{"exit_code": r.ExitCode, "elapsed_ms": r.Duration.Milliseconds(), "kill_reason": r.KillReason, "stdout_bytes": r.StdoutBytes, "stderr_bytes": r.StderrBytes}
}

// FactsOf finds the child run attached to err.
func FactsOf(err error) (map[string]any, bool) {
	var carried *resultError
	if errors.As(err, &carried) {
		return carried.result.Facts(), true
	}
	return nil, false
}

// WithResult attaches a child run to an error.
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
