package redactdata

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-216 keel/ac-1007
func TestGeneratedLineLengthsExcludeNewline(t *testing.T) {
	d, err := Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range d.ChildLines {
		if line.Name == "boundary/line_65536" && len(bytes.TrimSuffix(bytes.Join(line.Writes, nil), []byte{'\n'})) != 65536 {
			t.Fatal("line_65536 must contain 65536 bytes before its newline")
		}
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1007
func TestGeneratedURLPasswordSpan(t *testing.T) {
	d, err := Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range d.ChildLines {
		if line.Rule == "url_token_user" && len(line.Spans) != 2 {
			t.Fatal("token user URL must plant both user and password spans")
		}
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1007
func TestGeneratedBase64HasCompleteEnvelope(t *testing.T) {
	d, err := Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range d.ChildLines {
		if strings.HasPrefix(line.Encoding, "base64_") {
			raw := bytes.TrimSuffix(bytes.Join(line.Writes, nil), []byte{'\n'})
			if _, err := base64.StdEncoding.DecodeString(string(raw)); err != nil {
				t.Errorf("%s must be a complete base64 line", line.Name)
			}
		}
	}
}
