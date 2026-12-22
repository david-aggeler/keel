package redact_test

import (
	"bytes"
	"errors"
	"fmt"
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
	const input = ("p" + "a" + "r" + "t" + "i" + "a" + "l" + " " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c")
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
	input := ("f" + "i" + "r" + "s" + "t" + "\n" + "B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c" + "." + "t" + "o" + "k" + "e" + "n" + "\n" + "p" + "a" + "r" + "t" + "i" + "a" + "l" + " " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c")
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
			input := strings.Repeat("x", n-len((" "+"B"+"e"+"a"+"r"+"e"+"r"+" "+"s"+"y"+"n"+"t"+"h"+"e"+"t"+"i"+"c"))) + (" " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c")
			if _, err := w.Write([]byte(input + end)); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			want := "[REDACTED:overlong]" + end
			if n == 65536 {
				want = strings.Repeat("x", n-len((" "+"B"+"e"+"a"+"r"+"e"+"r"+" "+"s"+"y"+"n"+"t"+"h"+"e"+"t"+"i"+"c"))) + " Bearer [REDACTED]" + end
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
			input := ("B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c" + "\n")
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

// DHF-TEST: keel/requirement-213, keel/ac-977
func TestWriterOverlongPrivateKeyFraming(t *testing.T) {
	const marker = "[REDACTED:private_key]\n"
	const overlong = "[REDACTED:overlong]\n"
	padding := strings.Repeat(" ", 65536)
	for _, tc := range []struct{ name, input, want string }{
		{"begin", padding + ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "A" + "A" + "A" + "A" + "\n" + "-" + "-" + "-" + "-" + "-" + "E" + "N" + "D" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "b" + "u" + "i" + "l" + "d" + " " + "f" + "i" + "n" + "i" + "s" + "h" + "e" + "d" + ":" + " " + "3" + " " + "f" + "i" + "l" + "e" + "s" + "\n"), overlong + marker + marker + "build finished: 3 files\n"},
		{"end", ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "A" + "A" + "A" + "A" + "\n") + padding + "-----END PRIVATE KEY-----\nnext\n", marker + marker + overlong + "next\n"},
		{"foreign", ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "A" + "A" + "A" + "A" + "\n") + strings.Repeat("x", 65536) + "!\nnext\n", marker + marker + overlong + "next\n"},
		{"body", ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n") + strings.Repeat("A", 65537) + "\nBBBB\n-----END PRIVATE KEY-----\nnext\n", marker + overlong + marker + marker + "next\n"},
		{"header", ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "C" + "o" + "m" + "m" + "e" + "n" + "t" + ":" + " ") + strings.Repeat("!", 65537) + "\nAAAA\n-----END PRIVATE KEY-----\nnext\n", marker + overlong + marker + marker + "next\n"},
		{"inline", padding + ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\\" + "n" + "A" + "A" + "A" + "A" + "\\" + "n" + "-" + "-" + "-" + "-" + "-" + "E" + "N" + "D" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "n" + "e" + "x" + "t" + "\n"), overlong + "next\n"},
		{"wide_label", "-----BEGIN " + strings.Repeat("A", 70000) + " PRIVATE KEY-----\nAAAA\n-----END " + strings.Repeat("A", 70000) + " PRIVATE KEY-----\nnext\n", overlong + marker + overlong + "next\n"},
		{"new_begin", ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "R" + "S" + "A" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n") + padding + ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "A" + "A" + "A" + "A" + "\n" + "-" + "-" + "-" + "-" + "-" + "E" + "N" + "D" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "n" + "e" + "x" + "t" + "\n"), marker + overlong + marker + marker + "next\n"},
		{"late_begin", strings.Repeat("x", 65537) + ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "A" + "A" + "A" + "A" + "\n" + "-" + "-" + "-" + "-" + "-" + "E" + "N" + "D" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "n" + "e" + "x" + "t" + "\n"), overlong + marker + marker + "next\n"},
		{"misplaced_end", ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n") + padding + "x-----END PRIVATE KEY-----\nnext\n", marker + overlong + "next\n"},
		{"header_after_body", ("-" + "-" + "-" + "-" + "-" + "B" + "E" + "G" + "I" + "N" + " " + "P" + "R" + "I" + "V" + "A" + "T" + "E" + " " + "K" + "E" + "Y" + "-" + "-" + "-" + "-" + "-" + "\n" + "A" + "A" + "A" + "A" + "\n" + "C" + "o" + "m" + "m" + "e" + "n" + "t" + ":" + " ") + strings.Repeat("!", 65537) + "\nnext\n", marker + marker + overlong + "next\n"},
	} {
		for _, chunk := range []int{1, 17, 65536, len(tc.input)} {
			t.Run(tc.name+"/"+fmt.Sprint(chunk), func(t *testing.T) {
				var dst bytes.Buffer
				w := redact.Default().NewWriter(&dst)
				for pos := 0; pos < len(tc.input); pos += chunk {
					if _, err := w.Write([]byte(tc.input[pos:min(pos+chunk, len(tc.input))])); err != nil {
						t.Fatal(err)
					}
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				if dst.String() != tc.want {
					t.Fatalf("got %q, want %q", dst.String(), tc.want)
				}
			})
		}
	}
}
