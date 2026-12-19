package redact_test

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

var benchResult string

// DHF-TEST: keel/requirement-206, keel/ac-947
func BenchmarkRedaction(b *testing.B) {
	if os.Getenv("KEEL_REDACT_BENCH") != "1" {
		b.Skip("on demand: KEEL_REDACT_BENCH=1")
	}
	for _, input := range []struct{ name, text string }{
		{"clean110", cleanLine()},
		{"dirty", "postgres://user:synthetic-password@localhost/db Bearer synthetic.token"},
		{"clean66000", strings.Repeat("x", 66000)},
	} {
		for _, engine := range []struct {
			name string
			run  func(string) string
		}{
			{"public", redact.Default().RedactString}, {"v0190", legacyString},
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
