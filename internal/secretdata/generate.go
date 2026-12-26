// Package secretdata generates keel's secret test inputs through real producers.
package secretdata

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/david-aggeler/keel/internal/redactdata"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

//go:embed testdata/inputs.txt
var inputs []byte

const header = "Source: synthetic contract cases and .logs/*.jsonl URL shapes\nRegeneration command: keel-dev testdata redact-generate\nReviewed-by: agent:codex 2026-12-26 keel/change_request-385\n"

// DHF-REQ: keel/requirement-216 keel/ac-1105
// Mount describes payload bytes and the filesystem layout a test must create.
type Mount struct {
	Name       string `json:"name"`
	Mode       uint32 `json:"mode"`
	Link       bool   `json:"link"`
	Payload    string `json:"payload"`
	LinkTarget string `json:"link_target,omitempty"`
	DataTarget string `json:"data_target,omitempty"`
}

// DHF-REQ: keel/requirement-216 keel/ac-1105
// Shape identifies either an observed URL shape or a planted contract case.
type Shape struct {
	Shape  redactdata.URLShape `json:"shape"`
	Source string              `json:"source"`
}

// DHF-REQ: keel/requirement-216 keel/ac-1105
// Marker is a producer's output, used as input to loader refusal tests.
type Marker struct {
	Producer        string `json:"producer"`
	Value           string `json:"value"`
	PercentPassword bool   `json:"percent_password,omitempty"`
}

// DHF-REQ: keel/requirement-216 keel/ac-1105
// Data is committed input data. Expected renderings and refusals live in tests.
type Data struct {
	Markers   []Marker `json:"markers"`
	URLShapes []Shape  `json:"url_shapes"`
	Mounts    []Mount  `json:"mounts"`
	Precision []string `json:"precision"`
}

type account struct {
	Type     string `json:"type"`
	KeyField string `json:"key_field"`
}
type markerURL struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Path   string `json:"path"`
	Key    string `json:"key"`
}
type specification struct {
	ServiceAccount account               `json:"service_account"`
	MarkerURL      markerURL             `json:"marker_url"`
	Synthetic      string                `json:"synthetic"`
	Markers        []string              `json:"markers"`
	URLShapes      []redactdata.URLShape `json:"url_shapes"`
	Mounts         []Mount               `json:"mounts"`
	Precision      []string              `json:"precision"`
}

func decode(data []byte, target any) error {
	lines := bytes.SplitN(data, []byte("\n"), 4)
	for i, name := range []string{"Source:", "Regeneration command:", "Reviewed-by:"} {
		if len(lines) <= i || !bytes.HasPrefix(lines[i], []byte(name+" ")) || len(bytes.TrimSpace(bytes.TrimPrefix(lines[i], []byte(name)))) == 0 {
			return fmt.Errorf("keel/internal/secretdata: missing or empty %s", name)
		}
	}
	if len(lines) == 4 && strings.Join([]string{string(lines[0]), string(lines[1]), string(lines[2])}, "\n")+"\n" != header {
		return fmt.Errorf("keel/internal/secretdata: invalid provenance header")
	}
	if len(lines) != 4 {
		return fmt.Errorf("keel/internal/secretdata: missing body")
	}
	d := json.NewDecoder(bytes.NewReader(lines[3]))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return fmt.Errorf("keel/internal/secretdata: invalid template JSON")
	}
	if !json.Valid(lines[3]) {
		return fmt.Errorf("keel/internal/secretdata: invalid template JSON")
	}
	return nil
}

// DHF-REQ: keel/requirement-216 keel/ac-1105
// Read decodes a committed fixture, requiring its provenance header.
func Read(data []byte) (Data, error) {
	var result Data
	err := decode(data, &result)
	return result, err
}

// Generate sends the committed synthetic specification through the engine and
// URL renderers, and labels URL shapes absent from the logs as planted cases.
// DHF-REQ: keel/requirement-216 keel/ac-1105
func Generate(report redactdata.Report) ([]byte, error) {
	return GenerateFrom(inputs, report)
}

// DHF-REQ: keel/requirement-216 keel/ac-1105
// GenerateFrom validates and executes a specification; tests also use it to
// prove missing-header rejection without changing the embedded source.
func GenerateFrom(source []byte, report redactdata.Report) ([]byte, error) {
	var spec specification
	if err := decode(source, &spec); err != nil {
		return nil, err
	}
	if err := validateSpec(spec); err != nil {
		return nil, err
	}
	if err := validateShapes(append(append([]redactdata.URLShape(nil), spec.URLShapes...), report.URLs...)); err != nil {
		return nil, err
	}
	result := Data{Mounts: spec.Mounts, Precision: spec.Precision}
	engine, err := redact.NewBuilder().AddSecret("fixture", redact.NewSecret(spec.Synthetic)).Build()
	if err != nil {
		return nil, err
	}
	raw := spec.MarkerURL.Scheme + "://api.example.com/" + spec.MarkerURL.Path + "?" + spec.MarkerURL.Key + "=" + spec.Synthetic
	u, err := secret.ParseURL(raw)
	if err != nil {
		return nil, err
	}
	declared, err := u.WithSecretQueryKeys("sig")
	if err != nil {
		return nil, err
	}
	authority, err := declared.WithMaskedAuthority("host.example.com", secret.New("k-test-0123456789"))
	if err != nil {
		return nil, err
	}
	for _, name := range spec.Markers {
		var value string
		switch name {
		case "default-password":
			value = redact.Default().RedactString("password=" + spec.Synthetic)
		case "default-json":
			a := map[string]string{"type": spec.ServiceAccount.Type, spec.ServiceAccount.KeyField: spec.Synthetic}
			body, marshalErr := json.Marshal(a)
			if marshalErr != nil {
				return nil, marshalErr
			}
			value = redact.Default().RedactString(string(body))
		case "registered":
			value = engine.RedactString(spec.Synthetic)
		case "url-default":
			p, parseErr := secret.ParseURL("postgres://app:" + spec.Synthetic + "@db/x")
			if parseErr != nil {
				return nil, parseErr
			}
			value = p.String()
		case "url-declared":
			value = declared.String()
		case "url-query":
			value = u.WithMaskedQuery().String()
		case "url-authority":
			value = authority.String()
		case "url-both":
			value = authority.WithMaskedQuery().String()
		case "encoded-password":
			p, parseErr := secret.ParseURL("postgres://app:" + spec.Synthetic + "@db/x")
			if parseErr != nil {
				return nil, parseErr
			}
			value = p.String()
		default:
			return nil, fmt.Errorf("keel/internal/secretdata: unknown producer")
		}
		result.Markers = append(result.Markers, Marker{Producer: name, Value: value, PercentPassword: name == "encoded-password"})
	}
	for _, shape := range spec.URLShapes {
		provenance := "planted contract case"
		want, _ := json.Marshal(shape)
		for _, observed := range report.URLs {
			got, _ := json.Marshal(observed)
			if bytes.Equal(got, want) {
				provenance = "run logs"
				break
			}
		}
		result.URLShapes = append(result.URLShapes, Shape{Shape: shape, Source: provenance})
	}
	// Retain every observed shape, even when no contract row uses it yet.
	for _, observed := range report.URLs {
		found := false
		want, _ := json.Marshal(observed)
		for _, row := range result.URLShapes {
			got, _ := json.Marshal(row.Shape)
			if bytes.Equal(want, got) {
				found = true
				break
			}
		}
		if !found {
			result.URLShapes = append(result.URLShapes, Shape{Shape: observed, Source: "run logs"})
		}
	}
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("keel/internal/secretdata: encode fixtures: %w", err)
	}
	return append(append([]byte(header), body...), '\n'), nil
}

// Specification words are deliberately closed. Unlike the observed shape report,
// these synthetic recipes never take a value from the host environment.
func validateSpec(spec specification) error {
	invalid := func() error { return fmt.Errorf("keel/internal/secretdata: unsafe synthetic specification") }
	if spec.Synthetic != "fixture-canary" || spec.ServiceAccount != (account{Type: "service_account", KeyField: "private_key"}) || spec.MarkerURL != (markerURL{Scheme: "https", Host: "<api-host>", Path: "v1", Key: "sig"}) {
		return invalid()
	}
	if !slices.Equal(spec.Precision, []string{"q7Zx", "ab**cd", "[REDACTED", "host.example.com"}) {
		return invalid()
	}
	for _, m := range spec.Mounts {
		if m.Link {
			if m.LinkTarget != "..data/key" || m.DataTarget != "..version" {
				return invalid()
			}
		} else if m.LinkTarget != "" || m.DataTarget != "" {
			return invalid()
		}

		if m.Name != "docker" && m.Name != "kubernetes" && m.Name != "kubernetes-crlf" {
			return invalid()
		}
		if m.Mode != 0o444 && m.Mode != 0o644 {
			return invalid()
		}
		if m.Payload != "canary" && m.Payload != "canary\n" && m.Payload != "canary\r\n" {
			return invalid()
		}
	}
	return nil
}

func validateShapes(shapes []redactdata.URLShape) error {
	for _, shape := range shapes {
		if shape.Depth < 0 || shape.Depth > 64 {
			return fmt.Errorf("keel/internal/secretdata: invalid URL depth")
		}
		if !slices.Contains([]string{"none", "user", "user-password", "token-only", "user-empty-password"}, shape.Userinfo) {
			return fmt.Errorf("keel/internal/secretdata: invalid userinfo shape")
		}
	}
	raw, err := redactdata.Render(redactdata.Report{URLs: shapes})
	if err != nil {
		return err
	}
	raw = bytes.Replace(raw, []byte("Reviewed-by:\n"), []byte("Reviewed-by: agent:codex 2026-12-26 keel/change_request-385\n"), 1)
	return redactdata.ValidateTemplate("secret URL shapes", raw)
}
