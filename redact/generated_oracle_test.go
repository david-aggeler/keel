package redact_test

import (
	"bytes"
	"testing"

	"github.com/david-aggeler/keel/internal/redactdata"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// DHF-TEST: keel/requirement-216 keel/ac-1008
func TestGeneratedSpanOracles(t *testing.T) {
	d, err := redactdata.Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	b := redact.NewBuilder()
	for _, v := range d.Registered {
		b.AddSecret(v.Label, secret.New(v.Value))
	}
	e, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range d.ChildLines {
		input := bytes.Join(line.Writes, nil)
		var want bytes.Buffer
		pos := 0
		for _, span := range line.Spans {
			want.Write(input[pos:span.Start])
			want.WriteString(span.Marker)
			pos = span.End
		}
		want.Write(input[pos:])
		if got := e.RedactString(string(input)); got != want.String() {
			t.Errorf("%s string differs from planted-span oracle", line.Name)
		}
		var output bytes.Buffer
		writer := e.NewWriter(&output)
		for _, part := range line.Writes {
			if _, err := writer.Write(part); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		writerWant := want.Bytes()
		if len(bytes.TrimSuffix(input, []byte{'\n'})) > 65536 && bytes.Count(input, []byte{'\n'}) <= 1 {
			writerWant = []byte("[REDACTED:overlong]")
			if bytes.HasSuffix(input, []byte{'\n'}) {
				writerWant = append(writerWant, '\n')
			}
		}
		if !bytes.Equal(output.Bytes(), writerWant) {
			t.Errorf("%s writer differs from planted-span oracle", line.Name)
		}
		if got := e.Append(nil, input); !bytes.Equal(got, want.Bytes()) {
			t.Errorf("%s append differs from planted-span oracle", line.Name)
		}
	}
}
