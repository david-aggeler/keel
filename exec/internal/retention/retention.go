// Package retention accounts for output held by the CLI adapters.
package retention

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sync"
	"unsafe"

	procexec "github.com/david-aggeler/keel/exec"
)

// Budget is shared by stdout's decoder and stderr's capture. Reservations
// precede retention, including spare slice capacity. A failed reservation is
// sticky so a later terminal event cannot erase the infrastructure verdict.
// DHF-REQ: keel/requirement-204
type Budget struct {
	mu          sync.Mutex
	limit, used int
	source      string
	err         error
}

// New resolves the caller's limit, using DefaultCaptureBytes when non-positive.
func New(limit int) *Budget {
	source := "Request.OutputBudgetBytes"
	if limit <= 0 {
		limit, source = procexec.DefaultCaptureBytes, "DefaultCaptureBytes"
	}
	return &Budget{limit: limit, source: source}
}

// Reserve charges n bytes before allocation, or records a sticky limit error.
func (b *Budget) Reserve(n int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err == nil && n > b.limit-b.used {
		b.err = fmt.Errorf("%w: adapter retention limit %d bytes (%s)", procexec.ErrOutputLimitExceeded, b.limit, b.source)
	}
	if b.err != nil {
		return b.err
	}
	b.used += n
	return nil
}

// Used returns the bytes reserved so far. Tests use it to pin what one
// retained value charges.
func (b *Budget) Used() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// Limit returns the resolved budget in bytes. The adapters also pass it to
// keel/exec as the volume limit, so output the decoder drops (non-JSON lines)
// still ends the run at the budget (keel/ac-494).
func (b *Budget) Limit() int { return b.limit }

// Verdict returns the budget's own overflow when it fired, else runErr. A
// keel/exec volume-limit error is annotated with the adapter budget and its
// source, so the operator sees which field to change.
func (b *Budget) Verdict(runErr error) error {
	if err := b.Err(); err != nil {
		return err
	}
	if errors.Is(runErr, procexec.ErrOutputLimitExceeded) {
		return fmt.Errorf("%w (adapter limit %d bytes, %s)", runErr, b.limit, b.source)
	}
	return runErr
}

// Release returns a reservation after the corresponding storage is discarded.
func (b *Budget) Release(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= n
}

// Err returns the first budget overflow, even after storage has been released.
func (b *Budget) Err() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

// Append grows a slice without unaccounted capacity. It tries geometric growth,
// limited by the remaining budget, and reserves before allocating.
func Append[T any](b *Budget, dst []T, p ...T) ([]T, error) {
	needed := len(dst) + len(p)
	if needed > cap(dst) {
		size := int(unsafe.Sizeof(*new(T)))
		b.mu.Lock()
		capacity := min(max(needed, cap(dst)*2), cap(dst)+(b.limit-b.used)/size)
		b.mu.Unlock()
		if err := b.Reserve((max(needed, capacity) - cap(dst)) * size); err != nil {
			return dst, err
		}
		out := make([]T, len(dst), capacity)
		copy(out, dst)
		dst = out
	}
	return append(dst, p...), nil
}

// CaptureWriter charges the same budget as decoded events. Capture itself
// provides the caller-owned bounded storage; neither core Result stream is read.
type CaptureWriter struct {
	mu sync.Mutex
	// Budget is the shared adapter budget, resolved before writes start.
	Budget *Budget
	// Capture is exclusively mutated by this writer and has the same limit.
	Capture *procexec.Capture
}

// Write reserves capture capacity before forwarding output to Capture.
func (w *CaptureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Capture grows geometrically up to its declared limit. Charge spare
	// capacity too, before permitting that growth. Only this writer mutates it.
	buf := w.Capture.Bytes()
	needed := len(buf) + len(p)
	if needed > cap(buf) {
		capacity := max(needed, cap(buf)+min(cap(buf), w.Budget.limit-cap(buf)))
		if err := w.Budget.Reserve(capacity - cap(buf)); err != nil {
			return 0, err
		}
	}
	if err := w.Budget.Err(); err != nil {
		return 0, err
	}
	n, err := w.Capture.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	return n, err
}

// Lines bounds the partial line before copying input. Complete lines are
// borrowed by consume; their temporary reservation is released afterwards.
type Lines struct{ pending []byte }

// Write delivers complete lines without their newline, retaining only a partial
// line between calls. A line over 4 MiB returns tooLong; a budget error wins
// when an earlier partial write exhausted the budget.
func (l *Lines) Write(b *Budget, p []byte, tooLong error, consume func([]byte) error) (int, error) {
	written := 0
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		n := len(p)
		if i >= 0 {
			n = i
		}
		if len(l.pending)+n > 4*1024*1024 {
			return written, tooLong
		}
		var err error
		l.pending, err = Append(b, l.pending, p[:n]...)
		if err != nil {
			return written, err
		}
		written += n
		p = p[n:]
		if i < 0 {
			break
		}
		// A newline completes even an empty line. Flush alone must keep an
		// empty EOF distinct, so it does not fabricate an extra trailing line.
		if len(l.pending) == 0 {
			if err := consume(nil); err != nil {
				return written, err
			}
		} else if err := l.Flush(b, consume); err != nil {
			return written, err
		}
		written++
		p = p[1:]
	}
	return written, nil
}

// Flush delivers the trailing partial line and releases its temporary storage.
func (l *Lines) Flush(b *Budget, consume func([]byte) error) error {
	if len(l.pending) == 0 {
		return nil
	}
	err := consume(l.pending)
	b.Release(cap(l.pending))
	l.pending = nil
	return err
}
