package retention

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
)

// DHF-TEST: keel/requirement-204, keel/ac-937
func TestDefaultAndExplicitBudgets(t *testing.T) {
	for _, limit := range []int{0, -1} {
		b := New(limit)
		if b.limit != procexec.DefaultMaxOutputBytes {
			t.Fatalf("resolved limit = %d", b.limit)
		}
		if err := b.Reserve(procexec.DefaultMaxOutputBytes); err != nil {
			t.Fatal(err)
		}
		if err := b.Reserve(1); !errors.Is(err, procexec.ErrOutputLimitExceeded) || !strings.Contains(err.Error(), "DefaultMaxOutputBytes") {
			t.Fatalf("default error = %v", err)
		}
	}
	b := New(10)
	if err := b.Reserve(10); err != nil {
		t.Fatal(err)
	}
	if err := b.Reserve(1); !errors.Is(err, procexec.ErrOutputLimitExceeded) || !strings.Contains(err.Error(), "10 bytes (Request.MaxOutputBytes)") {
		t.Fatalf("explicit error = %v", err)
	}
	b.Release(10)
	if err := b.Reserve(1); err != b.Err() {
		t.Fatalf("overflow is not sticky: %v", err)
	}
}

// DHF-TEST: keel/requirement-204, keel/ac-937, keel/ac-938
func TestConcurrentCaptureSharesCapacityBudget(t *testing.T) {
	b := New(100)
	a, c := procexec.NewCapture(100), procexec.NewCapture(100)
	wa, wc := &CaptureWriter{Budget: b, Capture: a}, &CaptureWriter{Budget: b, Capture: c}
	var wg sync.WaitGroup
	for _, w := range []*CaptureWriter{wa, wc} {
		wg.Go(func() {
			for range 100 {
				_, _ = w.Write([]byte("x"))
			}
		})
	}
	wg.Wait()
	if !errors.Is(b.Err(), procexec.ErrOutputLimitExceeded) {
		t.Fatalf("err = %v", b.Err())
	}
	if cap(a.Bytes())+cap(c.Bytes()) > 100 {
		t.Fatal("captures exceeded shared budget")
	}
	if b.used != cap(a.Bytes())+cap(c.Bytes()) {
		t.Fatalf("accounted %d bytes; storage %d", b.used, cap(a.Bytes())+cap(c.Bytes()))
	}
}

// DHF-TEST: keel/requirement-204, keel/ac-937
func TestLinesFragmentedAndTrailing(t *testing.T) {
	b := New(100)
	var lines Lines
	var got []string
	consume := func(p []byte) error { got = append(got, string(p)); return nil }
	for _, p := range []string{"ab", "c\n\n", "tail"} {
		if n, err := lines.Write(b, []byte(p), errors.New("too long"), consume); n != len(p) || err != nil {
			t.Fatalf("write = %d, %v", n, err)
		}
	}
	if err := lines.Flush(b, consume); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "abc,,tail" || b.used != 0 {
		t.Fatalf("got %v; retained = %d", got, b.used)
	}
	if _, err := lines.Write(New(2), []byte("abc"), errors.New("too long"), consume); !errors.Is(err, procexec.ErrOutputLimitExceeded) {
		t.Fatalf("err = %v", err)
	}
	tooLong := errors.New("too long")
	if _, err := lines.Write(New(10*1024*1024), bytes.Repeat([]byte("x"), 4*1024*1024+1), tooLong, consume); err != tooLong {
		t.Fatalf("err = %v", err)
	}
}

// DHF-TEST: keel/requirement-204, keel/ac-937
func TestAppendCapacityAndFailedFlush(t *testing.T) {
	b := New(5)
	var p []byte
	for range 5 {
		var err error
		p, err = Append(b, p, 'x')
		if err != nil {
			t.Fatal(err)
		}
		if b.used != cap(p) || cap(p) > 5 {
			t.Fatalf("used=%d cap=%d", b.used, cap(p))
		}
	}
	if _, err := Append(b, p, 'x'); !errors.Is(err, procexec.ErrOutputLimitExceeded) {
		t.Fatalf("err = %v", err)
	}
	b = New(10)
	var lines Lines
	errSentinel := errors.New("decode error")
	if _, err := lines.Write(b, []byte("x\n"), nil, func([]byte) error { return errSentinel }); err != errSentinel || b.used != 0 {
		t.Fatalf("flush err=%v, retained=%d", err, b.used)
	}
}
