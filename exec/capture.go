package exec

import (
	"fmt"
	"sync"
)

// Capture is a caller-held, bounded output writer. Writes are safe concurrently,
// including when the same Capture receives stdout and stderr. Chunk order is
// the order in which writes acquire the capture lock. Do not copy a Capture.
// Construct it with NewCapture; its zero value uses DefaultMaxOutputBytes.
//
// DHF-REQ: keel/requirement-202
type Capture struct {
	mu     sync.Mutex
	buf    []byte
	limit  int
	source string
}

// NewCapture keeps the first limit bytes. A non-positive limit selects
// DefaultMaxOutputBytes; there is no unbounded mode. Exactly limit bytes fit.
// A write that exceeds the limit returns the number kept and an error wrapping
// ErrOutputLimitExceeded that names the limit and its source.
//
// DHF-REQ: keel/requirement-202
func NewCapture(limit int) *Capture {
	c := &Capture{limit: limit, source: "NewCapture(limit)"}
	c.defaultLimit()
	return c
}

func (c *Capture) defaultLimit() {
	if c.limit <= 0 {
		c.limit = DefaultMaxOutputBytes
		c.source = "DefaultMaxOutputBytes"
	}
}

// Write keeps the prefix that fits, returning the number of bytes kept.
// Buffer capacity never exceeds the effective limit.
//
// DHF-REQ: keel/requirement-202
func (c *Capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.defaultLimit()
	n := min(len(p), c.limit-len(c.buf))
	needed := len(c.buf) + n
	if needed > cap(c.buf) {
		// Grow geometrically without integer overflow or capacity beyond limit.
		capacity := cap(c.buf) + min(cap(c.buf), c.limit-cap(c.buf))
		capacity = max(capacity, needed)
		buf := make([]byte, len(c.buf), capacity)
		copy(buf, c.buf)
		c.buf = buf
	}
	c.buf = append(c.buf, p[:n]...)
	if n < len(p) {
		return n, fmt.Errorf("%w: capture limit %d bytes (%s)", ErrOutputLimitExceeded, c.limit, c.source)
	}
	return n, nil
}

// Bytes returns the retained prefix after Wait (or after all writes complete).
// The returned slice aliases the capture and must not be changed. Its capacity
// exposes the retained buffer capacity, which is bounded by the limit.
func (c *Capture) Bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf
}

// String returns the retained prefix. Call after Wait to obtain all output.
func (c *Capture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.buf)
}

// Len returns the number of bytes kept.
func (c *Capture) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.buf)
}
