package redact_test

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

func corpus(t testing.TB) []string {
	t.Helper()
	b, err := os.ReadFile("testdata/corpus.txt")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "Source:") || !strings.HasPrefix(lines[1], "Regeneration command:") {
		t.Fatal("corpus must declare its source and regeneration command")
	}
	return lines[2:]
}

// DHF-TEST: keel/requirement-206, keel/ac-943
func TestReferenceCorpus(t *testing.T) {
	for i, s := range corpus(t) {
		want := legacyString(s)
		// The email addition intentionally changes this formerly clean corpus row.
		if s == "http://host:8080/path contact synthetic"+"@"+"example.test" {
			want = "http://host:8080/path contact [REDACTED:email]"
		}
		if got := redact.Default().RedactString(s); got != want {
			t.Errorf("line %d string differs", i)
		}
		dst := []byte("prefix:")
		if got := redact.Default().Append(dst, []byte(s)); string(got) != "prefix:"+want {
			t.Errorf("line %d append differs", i)
		}
	}
}

func cleanLine() string { return strings.Repeat("build completed successfully; ", 4)[:110] }

// DHF-TEST: keel/requirement-206, keel/ac-944
func TestCleanInputDoesNotAllocate(t *testing.T) {
	s := cleanLine()
	src := []byte(s)
	dst := make([]byte, 0, len(src))
	var got []byte
	if n := testing.AllocsPerRun(100, func() { got = redact.Default().Append(dst[:0], src) }); n != 0 {
		t.Fatalf("Append allocations = %v", n)
	}
	if !bytes.Equal(got, src) {
		t.Fatal("Append changed clean input")
	}
	var text string
	if n := testing.AllocsPerRun(100, func() { text = redact.Default().RedactString(s) }); n != 0 {
		t.Fatalf("RedactString allocations = %v", n)
	}
	if text != s {
		t.Fatal("RedactString changed clean input")
	}
}

// DHF-TEST: keel/requirement-206
func TestEngineZeroValuesOffsetsAndConcurrentUse(t *testing.T) {
	var builder redact.Builder
	e, err := builder.Build()
	if err != nil {
		t.Fatal(err)
	}
	var nilEngine *redact.Engine
	input := ("x" + " " + "b" + "e" + "a" + "r" + "e" + "r" + " " + "a" + "b" + "c" + "1" + "2" + "3" + " " + "y")
	offsets := []int{0, 2, 8, 9, 15, 17}
	wantOffsets := []int{0, 2, -1, -1, 19, 21}
	for _, engine := range []*redact.Engine{e, nilEngine} {
		got, mapped := engine.RedactStringWithOffsets(input, offsets)
		if got != "x bearer [REDACTED] y" || !reflect.DeepEqual(mapped, wantOffsets) {
			t.Fatalf("got %q, %v", got, mapped)
		}
	}
	if !reflect.DeepEqual(offsets, []int{0, 2, 8, 9, 15, 17}) {
		t.Fatal("input offsets mutated")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if e.RedactString(input) != "x bearer [REDACTED] y" {
					t.Error("concurrent redaction differs")
				}
			}
		})
	}
	wg.Wait()
}
