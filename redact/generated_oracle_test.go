package redact_test

import (
	"bytes"
	"testing"

	"github.com/david-aggeler/keel/internal/redactdata"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-216 keel/ac-1008
func TestGeneratedSpanOracles(t *testing.T) {
	d, err := redactdata.Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	b := redact.NewBuilder()
	for _, v := range d.Registered {
		b.AddSecret(v.Label, redact.NewSecret(v.Value))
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
		if got := e.Append(nil, input); !bytes.Equal(got, want.Bytes()) {
			t.Errorf("%s append differs from planted-span oracle", line.Name)
		}
	}
}
