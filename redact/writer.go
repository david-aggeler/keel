package redact

import (
	"bytes"
	"io"

	"github.com/david-aggeler/keel/internal/pemstate"
)

const maxLineBytes = 65536

// Writer masks complete lines before forwarding them to a destination. It
// retains at most 64 KiB of an unfinished line. Longer lines are replaced by
// [REDACTED:overlong], preserving their newline if present. A destination error
// is returned unchanged and remains sticky. Writer is not concurrency-safe.
//
// DHF-REQ: keel/requirement-206
type Writer struct {
	engine    *Engine
	dst       io.Writer
	pending   []byte
	overlong  bool
	closed    bool
	err       error
	key       pemstate.State
	discarded pemstate.DiscardedLine
}

// NewWriter wraps w without taking ownership of it. Close flushes a partial
// final line but never closes w. A nil engine uses Default.
func (e *Engine) NewWriter(w io.Writer) *Writer { return &Writer{engine: e.effective(), dst: w} }

// Write accepts bytes for redaction. Complete lines are flushed immediately;
// incomplete lines remain buffered until a newline or Close. Once closed,
// Write returns io.ErrClosedPipe unless a destination error was latched first.
func (w *Writer) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.closed {
		return 0, io.ErrClosedPipe
	}
	consumed := 0
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		n := end
		if n < 0 {
			n = len(p)
		}
		if w.overlong {
			w.discarded.Write(p[:n])
		} else {
			if n > maxLineBytes-len(w.pending) {
				w.discarded = w.key.DiscardLine()
				w.discarded.Write(w.pending)
				w.discarded.Write(p[:n])
				w.overlong = true
				w.pending = w.pending[:0]
			} else {
				if cap(w.pending) < len(w.pending)+n {
					buf := make([]byte, len(w.pending), maxLineBytes)
					copy(buf, w.pending)
					w.pending = buf
				}
				w.pending = append(w.pending, p[:n]...)
			}
		}
		consumed += n
		p = p[n:]
		if end < 0 {
			break
		}
		consumed++
		p = p[1:]
		if err := w.flush(true); err != nil {
			return consumed, err
		}
	}
	return consumed, nil
}

// Close flushes an unfinished line without adding a newline. It is idempotent
// and leaves the destination open.
func (w *Writer) Close() error {
	if w.err != nil {
		return w.err
	}
	if w.closed {
		return nil
	}
	w.closed = true
	if w.overlong || len(w.pending) > 0 {
		return w.flush(false)
	}
	return nil
}

func (w *Writer) flush(newline bool) error {
	var out []byte
	if w.overlong {
		w.discarded.Finish()
		out = []byte("[REDACTED:overlong]")
	} else {
		line := string(w.pending)
		masked := w.key.RedactLine(line)
		// Framing within this line goes through the engine's default order.
		// Only continuation lines need state from previous writes.
		if bytes.Contains(w.pending, []byte("-----BEGIN ")) {
			masked = line
		}
		out = []byte(w.engine.RedactString(masked))
	}
	if newline {
		out = append(out, '\n')
	}
	n, err := w.dst.Write(out)
	if err == nil && n != len(out) {
		err = io.ErrShortWrite
	}
	w.err = err
	w.pending = w.pending[:0]
	w.overlong = false
	return err
}
