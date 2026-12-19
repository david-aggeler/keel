package exec_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
)

// DHF-TEST: keel/requirement-202, keel/ac-932
func TestCaptureKeepsPrefixAndAdmitsExactlyLimit(t *testing.T) {
	for _, chunks := range [][]string{{"abcde", "f"}, {"ab", "cdefgh"}} {
		c := procexec.NewCapture(5)
		for i, chunk := range chunks {
			n, err := c.Write([]byte(chunk))
			if i == 0 && (n != len(chunk) || err != nil) {
				t.Fatalf("first Write = %d, %v", n, err)
			}
			if i == 1 && (!errors.Is(err, procexec.ErrOutputLimitExceeded) || !strings.Contains(err.Error(), "5") || !strings.Contains(err.Error(), "NewCapture")) {
				t.Fatalf("overflow Write = %d, %v", n, err)
			}
			if i == 1 && n != 5-len(chunks[0]) {
				t.Fatalf("overflow kept %d bytes", n)
			}
		}
		if c.String() != "abcde" || string(c.Bytes()) != "abcde" || c.Len() != 5 || cap(c.Bytes()) > 5 {
			t.Fatalf("capture = %q, len=%d cap=%d", c.String(), c.Len(), cap(c.Bytes()))
		}
		if n, err := c.Write(nil); n != 0 || err != nil {
			t.Fatalf("empty Write = %d, %v", n, err)
		}
	}
}

// DHF-TEST: keel/requirement-202, keel/ac-933
func TestCaptureGrowthAndDefaultLimit(t *testing.T) {
	c := procexec.NewCapture(257)
	for range 257 {
		if n, err := c.Write([]byte("x")); n != 1 || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
		if cap(c.Bytes()) > 257 {
			t.Fatalf("capacity = %d, want <=257", cap(c.Bytes()))
		}
	}
	for _, limit := range []int{0, -1} {
		c := procexec.NewCapture(limit)
		chunk := []byte(strings.Repeat("x", 1024*1024))
		for range procexec.DefaultMaxOutputBytes / len(chunk) {
			if n, err := c.Write(chunk); n != len(chunk) || err != nil {
				t.Fatalf("default Write = %d, %v", n, err)
			}
		}
		if c.Len() != procexec.DefaultMaxOutputBytes || cap(c.Bytes()) > procexec.DefaultMaxOutputBytes {
			t.Fatalf("default len/cap = %d/%d", c.Len(), cap(c.Bytes()))
		}
		if n, err := c.Write([]byte("!")); n != 0 || !errors.Is(err, procexec.ErrOutputLimitExceeded) || !strings.Contains(err.Error(), "DefaultMaxOutputBytes") {
			t.Fatalf("default overflow = %d, %v", n, err)
		}
	}
}

// DHF-TEST: keel/requirement-202, keel/ac-934
func TestCaptureConcurrentWritesKeepWholeChunks(t *testing.T) {
	c := procexec.NewCapture(800)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				if _, err := c.Write([]byte("x")); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if c.String() != strings.Repeat("x", 800) {
		t.Fatalf("capture length = %d, want 800", c.Len())
	}
}
