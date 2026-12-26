package secretdata

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/internal/redactdata"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestCommittedSecretFixtures(t *testing.T) {
	committed, err := os.ReadFile("../../secret/testdata/generated.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(committed, []byte(`"link_target": "..data/key"`)) {
		t.Fatal("fixture does not describe the Kubernetes symlink target")
	}
	data, err := Read(committed)
	if err != nil {
		t.Fatal(err)
	}
	var observed redactdata.Report
	for _, row := range data.URLShapes {
		switch row.Source {
		case "run logs":
			observed.URLs = append(observed.URLs, row.Shape)
		case "planted contract case":
		default:
			t.Fatal("missing URL shape provenance")
		}
	}
	// Reuse the existing allowlist and private-shape validator for every shape.
	raw, err := redactdata.Render(observed)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte("Reviewed-by:\n"), []byte("Reviewed-by: agent:codex 2026-12-26 keel/change_request-384\n"), 1)
	if err := redactdata.ValidateTemplate("observed URL shapes", raw); err != nil {
		t.Fatal(err)
	}
	regenerated, err := Generate(observed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(committed, regenerated) {
		t.Fatal("committed fixtures differ from their real producers; regenerate and review")
	}
	second, err := Generate(observed)
	if err != nil || !bytes.Equal(regenerated, second) {
		t.Fatalf("non-deterministic regeneration: %v", err)
	}
	for _, file := range [][]byte{inputs, committed} {
		if redact.Default().Check(file) != nil {
			t.Fatalf("default credential match in committed fixture: %+v", redact.Default().Find(file))
		}
	}
	// Independent expectations: no producer output is a golden rendering oracle.
	if len(data.Markers) != 9 || len(data.Mounts) != 3 || len(observed.URLs) == 0 {
		t.Fatal("incomplete committed fixture inventory")
	}
	if data.Mounts[0].Mode != 0o444 || data.Mounts[0].Link || data.Mounts[0].Payload != "canary\n" {
		t.Fatal("wrong Docker mount")
	}
	if data.Mounts[1].Mode != 0o644 || !data.Mounts[1].Link || data.Mounts[1].Payload != "canary" {
		t.Fatal("wrong Kubernetes mount")
	}
	if data.Mounts[2].Mode != 0o644 || !data.Mounts[2].Link || data.Mounts[2].Payload != "canary\r\n" {
		t.Fatal("wrong Kubernetes CRLF mount")
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestSecretTemplateHeaderControls(t *testing.T) {
	for i, name := range []string{"Source:", "Regeneration command:", "Reviewed-by:"} {
		lines := strings.Split(string(inputs), "\n")
		lines[i] = name
		if _, err := GenerateFrom([]byte(strings.Join(lines, "\n")), redactdata.Report{}); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("empty %s: %v", name, err)
		}
		lines = strings.Split(string(inputs), "\n")
		lines = append(lines[:i], lines[i+1:]...)
		if _, err := GenerateFrom([]byte(strings.Join(lines, "\n")), redactdata.Report{}); err == nil {
			t.Errorf("missing %s accepted", name)
		}
	}
	for _, body := range []string{`{"unknown":true}`, `{} {}`, `{`} {
		if _, err := GenerateFrom(append([]byte(header), []byte(body)...), redactdata.Report{}); err == nil {
			t.Fatal("malformed specification accepted")
		}
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestSecretFixturePrivacyControls(t *testing.T) {
	// The existing default-rule kit supplies a positive control per default rule.
	generated, err := redactdata.Generate(356)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range generated.ChildLines {
		if line.Rule == "" {
			continue
		}
		raw := bytes.Join(line.Writes, nil)
		if redact.Default().Check(raw) == nil {
			t.Errorf("missing positive control for %s", line.Rule)
		}
	}
	// A copied private record cannot hide inside the shape vocabulary.
	for _, value := range []string{"consumer-product", "person@example.test", "host.internal", "/projects/person", "12345678-1234-1234-1234-123456789abc", "abcdef01234567"} {
		report := redactdata.Report{URLs: []redactdata.URLShape{{Scheme: value}}}
		raw, _ := redactdata.Render(report)
		raw = bytes.Replace(raw, []byte("Reviewed-by:\n"), []byte("Reviewed-by: agent:codex 2026-12-26 keel/change_request-384\n"), 1)
		if redactdata.ValidateTemplate("control", raw) == nil {
			t.Errorf("private shape accepted")
		}
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestSecretProducerRejectsUnknownRecipe(t *testing.T) {
	var spec specification
	if err := decode(inputs, &spec); err != nil {
		t.Fatal(err)
	}
	spec.Markers = []string{"unknown"}
	body, _ := json.Marshal(spec)
	if _, err := GenerateFrom(append([]byte(header), body...), redactdata.Report{}); err == nil {
		t.Fatal("unknown producer accepted")
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestSecretSpecificationRejectsPrivateInput(t *testing.T) {
	for _, mutate := range []func(*specification){
		func(s *specification) { s.Synthetic = "host.internal" },
		func(s *specification) { s.Precision[0] = "consumer-product" },
		func(s *specification) { s.Mounts[0].Name = "consumer-product" },
		func(s *specification) { s.Mounts[0].Mode = 0o777 },
		func(s *specification) { s.Mounts[0].Payload = "/projects/person" },
		func(s *specification) { s.URLShapes[0].Scheme = "host.internal" },
		func(s *specification) { s.URLShapes[0].Depth = -1 },
		func(s *specification) { s.URLShapes[0].Userinfo = "consumer-product" },
	} {
		var spec specification
		if err := decode(inputs, &spec); err != nil {
			t.Fatal(err)
		}
		mutate(&spec)
		body, _ := json.Marshal(spec)
		if _, err := GenerateFrom(append([]byte(header), body...), redactdata.Report{}); err == nil {
			t.Fatal("unsafe specification accepted")
		}
	}
}
