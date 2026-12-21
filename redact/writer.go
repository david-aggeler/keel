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
type Writer struct{ storage func() *writerState }

func (w *Writer) state() *writerState { return w.storage() }

type writerState struct {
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
func (e *Engine) NewWriter(w io.Writer) *Writer {
	state := &writerState{engine: e.effective(), dst: w}
	return &Writer{storage: func() *writerState { return state }}
}

// Write accepts bytes for redaction. Complete lines are flushed immediately;
// incomplete lines remain buffered until a newline or Close. Once closed,
// Write returns io.ErrClosedPipe unless a destination error was latched first.
func (w *Writer) Write(p []byte) (int, error) {
	if w.state().err != nil {
		return 0, w.state().err
	}
	if w.state().closed {
		return 0, io.ErrClosedPipe
	}
	consumed := 0
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		n := end
		if n < 0 {
			n = len(p)
		}
		if w.state().overlong {
			w.state().discarded.Write(p[:n])
		} else {
			if n > maxLineBytes-len(w.state().pending) {
				w.state().discarded = w.state().key.DiscardLine()
				w.state().discarded.Write(w.state().pending)
				w.state().discarded.Write(p[:n])
				w.state().overlong = true
				w.state().pending = w.state().pending[:0]
			} else {
				if cap(w.state().pending) < len(w.state().pending)+n {
					buf := make([]byte, len(w.state().pending), maxLineBytes)
					copy(buf, w.state().pending)
					w.state().pending = buf
				}
				w.state().pending = append(w.state().pending, p[:n]...)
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
	if w.state().err != nil {
		return w.state().err
	}
	if w.state().closed {
		return nil
	}
	w.state().closed = true
	if w.state().overlong || len(w.state().pending) > 0 {
		return w.flush(false)
	}
	return nil
}

func (w *Writer) flush(newline bool) error {
	var out []byte
	if w.state().overlong {
		w.state().discarded.Finish()
		out = []byte("[REDACTED:overlong]")
		w.state().engine.count("overlong")
	} else {
		line := string(w.state().pending)
		masked := w.state().key.RedactLine(line)
		// Framing within this line goes through the engine's default order.
		// Only continuation lines need state from previous writes.
		if bytes.Contains(w.state().pending, []byte("-----BEGIN ")) {
			masked = line
		} else if masked != line {
			// Continuation markers are already terminal when passed to the engine.
			w.state().engine.count("private_key")
		}
		out = []byte(w.state().engine.RedactString(masked))
	}
	if newline {
		out = append(out, '\n')
	}
	n, err := w.state().dst.Write(out)
	if err == nil && n != len(out) {
		err = io.ErrShortWrite
	}
	w.state().err = err
	w.state().pending = w.state().pending[:0]
	w.state().overlong = false
	return err
}
