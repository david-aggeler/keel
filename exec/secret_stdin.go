package exec

import (
	"io"
	"sync"

	"github.com/david-aggeler/keel/secret"
)

// secretStdin is the stdin source of Request.SecretStdin. It holds one copy
// of the cleartext, read through Use, and overwrites it with zero bytes when
// the copy reaches EOF. No reader of the value leaves keel/exec.
type secretStdin struct {
	mu  sync.Mutex
	buf []byte
	off int
}

// newSecretStdin copies the cleartext of v. An unset v gives an error that
// errors.Is matches to secret.ErrUnset.
func newSecretStdin(v secret.Value) (*secretStdin, error) {
	s := &secretStdin{}
	if err := v.Use(func(c []byte) error {
		s.buf = append([]byte(nil), c...)
		return nil
	}); err != nil {
		return nil, &unsetError{msg: "keel/exec: SecretStdin points to an unset secret"}
	}
	return s, nil
}

func (s *secretStdin) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.off >= len(s.buf) {
		s.clearLocked()
		return 0, io.EOF
	}
	n := copy(p, s.buf[s.off:])
	s.off += n
	return n, nil
}

// clear overwrites the copy; later reads give EOF.
func (s *secretStdin) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLocked()
}

func (s *secretStdin) clearLocked() {
	clear(s.buf)
	s.off = len(s.buf)
}
