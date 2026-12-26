package redactdata

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"reflect"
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

// DHF-TEST: keel/requirement-216 keel/ac-1007
func TestGeneratedRegistrations(t *testing.T) {
	d, err := Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Registered) < 4 {
		t.Fatal("missing labeled registrations for fixture, encoding, stdout and stderr")
	}
	for _, r := range d.Registered {
		if r.Label == "" || r.Value == "" {
			t.Fatal("empty registration")
		}
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1006
func TestCollectorOmitsSinkKeys(t *testing.T) {
	shape := shapeOf(map[string]json.RawMessage{"ts": json.RawMessage(`"now"`), "level": json.RawMessage(`"INFO"`), "msg": json.RawMessage(`"start"`), "service": json.RawMessage(`"keel-dev"`)}, "keel-dev", "start", allowedWords())
	if len(shape.Attributes) != 0 {
		t.Fatal("sink-owned keys retained as attributes")
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestShapeOfNeedsExactlyOneURL(t *testing.T) {
	got, err := ShapeOf("https://app:@h.example:8443/a/b?Sig=1&%73ig=2#f")
	want := URLShape{Scheme: "https", Userinfo: "user-empty-password", Port: true, Depth: 2, Keys: []string{"Sig", "sig"}, Fragment: true}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ShapeOf = %+v, %v", got, err)
	}
	for _, raw := range []string{"no url", "https://a.example/ https://b.example/"} {
		if _, err := ShapeOf(raw); err == nil {
			t.Errorf("ShapeOf(%q) accepted", raw)
		}
	}
}
