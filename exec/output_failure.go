package exec

import (
	"errors"
	"sync"
)

// outputFailure records the first output failure independently of the process
// exit status. The cancellation operation is shared with context cancellation.
//
// DHF-REQ: keel/requirement-203
type outputFailure struct {
	mu     sync.Mutex
	err    error
	reason KillReason
	cancel func() error
}

// fail latches before cancelling: a racing exit or second writer cannot replace
// the initiating error. Never hold mu while invoking caller-configured Cancel.
//
// DHF-REQ: keel/requirement-203
func (f *outputFailure) fail(err error) {
	if err == nil {
		return
	}
	f.mu.Lock()
	if f.err != nil {
		f.mu.Unlock()
		return
	}
	f.err = err
	f.reason = KillReasonWriterError
	if errors.Is(err, ErrOutputLimitExceeded) {
		f.reason = KillReasonOutputLimit
	}
	f.mu.Unlock()
	if f.cancel != nil {
		_ = f.cancel()
	}
}

func (f *outputFailure) setReason(reason KillReason) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reason == "" {
		f.reason = reason
	}
}

func (f *outputFailure) Err() error {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *outputFailure) Reason() KillReason {
	if f == nil {
		return ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reason
}
