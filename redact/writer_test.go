package redact_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

type closeSpy struct {
	bytes.Buffer
	closes int
}

func (w *closeSpy) Close() error {
	w.closes++
	return nil
}

// DHF-TEST: keel/requirement-206, keel/ac-945
func TestWriterCloseLeavesDestinationOpen(t *testing.T) {
	dst := &closeSpy{}
	var destination io.WriteCloser = dst
	w := redact.Default().NewWriter(destination)
	const input = "partial Bearer synthetic"
	if n, err := w.Write([]byte(input)); n != len(input) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if dst.Len() != 0 {
		t.Fatal("unfinished line forwarded before Close")
	}
	for range 2 {
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if got := dst.String(); got != "partial Bearer [REDACTED]" {
			t.Fatalf("Close output = %q", got)
		}
		if dst.closes != 0 {
			t.Fatalf("destination Close calls = %d", dst.closes)
		}
	}
}

// DHF-TEST: keel/requirement-206, keel/ac-945
func TestWriterEverySplitAndFinalLine(t *testing.T) {
	input := "first\nBearer synthetic.token\npartial Bearer synthetic"
	want := "first\nBearer [REDACTED]\npartial Bearer [REDACTED]"
	for split := 0; split <= len(input); split++ {
		var dst bytes.Buffer
		w := redact.Default().NewWriter(&dst)
		for _, s := range []string{input[:split], input[split:]} {
			if n, err := w.Write([]byte(s)); err != nil || n != len(s) {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if dst.String() != want {
			t.Fatalf("split %d: %q", split, dst.String())
		}
		if _, err := w.Write([]byte("later")); err == nil {
			t.Fatal("Write after Close succeeded")
		}
	}
	var dst bytes.Buffer
	w := redact.Default().NewWriter(&dst)
	for i := range len(input) {
		if _, err := w.Write([]byte{input[i]}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if dst.String() != want {
		t.Fatalf("byte writes: %q", dst.String())
	}
}

// DHF-TEST: keel/requirement-206, keel/ac-945
func TestWriterLineLimits(t *testing.T) {
	for _, n := range []int{65536, 65537, 1 << 20} {
		for _, end := range []string{"", "\n"} {
			var dst bytes.Buffer
			w := redact.Default().NewWriter(&dst)
			input := strings.Repeat("x", n-len(" Bearer synthetic")) + " Bearer synthetic"
			if _, err := w.Write([]byte(input + end)); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			want := "[REDACTED:overlong]" + end
			if n == 65536 {
				want = strings.Repeat("x", n-len(" Bearer synthetic")) + " Bearer [REDACTED]" + end
			}
			if dst.String() != want {
				t.Fatalf("length %d end %q: got %d bytes", n, end, dst.Len())
			}
		}
	}
	var dst bytes.Buffer
	w := redact.Default().NewWriter(&dst)
	for range 1024 {
		if _, err := w.Write(bytes.Repeat([]byte{'x'}, 1024)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Write([]byte("\nnext\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if dst.String() != "[REDACTED:overlong]\nnext\n" {
		t.Fatal("overlong state did not reset")
	}
}

type failingWriter struct {
	err   error
	short bool
}

func (w failingWriter) Write(p []byte) (int, error) {
	if w.short {
		return len(p) - 1, nil
	}
	return 0, w.err
}

// DHF-TEST: keel/requirement-206, keel/ac-945
func TestWriterLatchesDestinationErrors(t *testing.T) {
	sentinel := errors.New("destination refused")
	for _, closeFirst := range []bool{false, true} {
		for _, short := range []bool{false, true} {
			w := redact.Default().NewWriter(failingWriter{err: sentinel, short: short})
			wantErr := sentinel
			if short {
				wantErr = io.ErrShortWrite
			}
			input := "Bearer synthetic\n"
			if closeFirst {
				input = strings.TrimSuffix(input, "\n")
			}
			_, err := w.Write([]byte(input))
			if closeFirst {
				if err != nil {
					t.Fatal(err)
				}
				err = w.Close()
			}
			if err != wantErr {
				t.Fatalf("error = %v, want identical %v", err, wantErr)
			}
			if _, err := w.Write([]byte("next\n")); err != wantErr {
				t.Fatal("error not sticky on Write")
			}
			if err := w.Close(); err != wantErr {
				t.Fatal("error not sticky on Close")
			}
		}
	}
}

// DHF-TEST: keel/requirement-206, keel/ac-945
func TestConsumerRuleAcrossAPIsAndBuilderSnapshot(t *testing.T) {
	b := redact.NewBuilder().AddRule(redact.Rule{ID: "custom", Pattern: `custom=([a-z]+)`, Trigger: "custom="})
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	b.AddRule(redact.Rule{ID: "other", Pattern: `other`, Trigger: "other"})
	input, want := "custom=synthetic other", "custom=[REDACTED:custom] other"
	if got := e.RedactString(input); got != want {
		t.Fatalf("string = %q", got)
	}
	if got := e.Append(nil, []byte(input)); string(got) != want {
		t.Fatalf("append = %q", got)
	}
	if got, _ := e.RedactStringWithOffsets(input, nil); got != want {
		t.Fatalf("offset form = %q", got)
	}
	var dst bytes.Buffer
	w := e.NewWriter(&dst)
	if _, err := w.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if dst.String() != want {
		t.Fatalf("writer = %q", dst.String())
	}
}

// DHF-TEST: keel/requirement-206, keel/ac-945
func TestConsumerTriggerKeepsASCIIFolding(t *testing.T) {
	e, err := redact.NewBuilder().AddRule(redact.Rule{
		ID: "custom", Pattern: `(?i)key=([a-z]+)`, Trigger: "key=",
	}).Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ input, want string }{
		{"KEY=synthetic", "KEY=[REDACTED:custom]"},
		{"Key=synthetic", "Key=synthetic"},
	} {
		if got := e.RedactString(tc.input); got != tc.want {
			t.Fatalf("string %q = %q, want %q", tc.input, got, tc.want)
		}
		if got := e.Append(nil, []byte(tc.input)); string(got) != tc.want {
			t.Fatalf("append %q = %q, want %q", tc.input, got, tc.want)
		}
	}
}
