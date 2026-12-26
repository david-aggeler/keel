package redact_test

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

var benchResult string

// DHF-TEST: keel/requirement-206, keel/ac-947, keel/requirement-209, keel/ac-963
func BenchmarkRedaction(b *testing.B) {
	if os.Getenv("KEEL_REDACT_BENCH") != "1" {
		b.Skip("on demand: KEEL_REDACT_BENCH=1")
	}
	builder := redact.NewBuilder()
	for i := 0; i < 64; i++ {
		builder.AddSecret("v", secret.New(fmt.Sprintf("registered-value-%04d", i)))
	}
	registered, err := builder.Build()
	if err != nil {
		b.Fatal(err)
	}
	for _, input := range []struct{ name, text string }{
		{"clean110", cleanLine()},
		{"dirty", ("p" + "o" + "s" + "t" + "g" + "r" + "e" + "s" + ":" + "/" + "/" + "u" + "s" + "e" + "r" + ":" + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c" + "-" + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "@" + "l" + "o" + "c" + "a" + "l" + "h" + "o" + "s" + "t" + "/" + "d" + "b" + " " + "B" + "e" + "a" + "r" + "e" + "r" + " " + "s" + "y" + "n" + "t" + "h" + "e" + "t" + "i" + "c" + "." + "t" + "o" + "k" + "e" + "n")},
		{"clean66000", strings.Repeat("x", 66000)},
	} {
		for _, engine := range []struct {
			name string
			run  func(string) string
		}{
			{"registered64", registered.RedactString}, {"public", redact.Default().RedactString}, {"v0190", legacyString},
		} {
			b.Run(input.name+"/"+engine.name, func(b *testing.B) {
				b.SetBytes(int64(len(input.text)))
				b.ReportAllocs()
				for b.Loop() {
					benchResult = engine.run(input.text)
				}
			})
		}
	}
	b.Run("writer", func(b *testing.B) {
		input := []byte(cleanLine() + "\n")
		b.SetBytes(int64(len(input)))
		b.ReportAllocs()
		w := redact.Default().NewWriter(io.Discard)
		for b.Loop() {
			if _, err := w.Write(input); err != nil {
				b.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
	})
}
