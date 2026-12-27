package redactdata

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand"
	"net/url"
	"strings"
	"time"
)

//go:embed testdata/templates.txt
var committedTemplates []byte

// Span describes the raw bytes planted in a child stream. Marker is the
// expected replacement of those bytes, independent of the redaction engine.
type Span struct {
	Start, End int
	Value      string
	Marker     string
}

type ChildLine struct {
	Name, Rule, Encoding, Kind, Stream string
	Writes                             [][]byte
	Spans                              []Span
	// Attribute carries the actual Go value for attribute-kind cases. The
	// span refers to the text in Writes, before sink-specific serialization.
	Attribute    any
	Destinations []string
}

type Record struct {
	Service, Message string
	Kind             string
	Expected         any
	Attributes       []slog.Attr
	Spans            []Span // message positions
	ControlValues    []string
	Destinations     []string
}

type RegisteredValue struct{ Label, Value string }

type Dataset struct {
	Registered []RegisteredValue
	Records    []Record
	ChildLines []ChildLine
}

// Generate needs only the committed templates and the seed. Each distinct
// source shape produces one record; source occurrence counts remain metadata,
// so generation stays bounded even for a large source corpus.
//
// DHF-REQ: keel/requirement-216 (keel/ac-1004)
func Generate(seed int64) (Dataset, error) {
	if err := ValidateTemplate("testdata/templates.txt", committedTemplates); err != nil {
		return Dataset{}, err
	}
	var report Report
	if err := json.Unmarshal(bytes.SplitN(committedTemplates, []byte{'\n'}, 4)[3], &report); err != nil {
		return Dataset{}, fmt.Errorf("keel/internal/redactdata: invalid committed template body")
	}
	if len(report.Shapes) == 0 {
		return Dataset{}, fmt.Errorf("keel/internal/redactdata: committed templates have no shapes")
	}
	rng := rand.New(rand.NewSource(seed))
	random := func(n int) string {
		const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return string(b)
	}
	secret := "canary" + random(24)
	var data Dataset
	data.Registered = append(data.Registered, RegisteredValue{"fixture", secret})
	for _, shape := range report.Shapes {
		message := strings.ReplaceAll(shape.Message, "<string>", "synthetic") + " " + secret
		record := Record{Service: shape.Service, Message: message,
			Spans: []Span{{Start: len(message) - len(secret), End: len(message), Value: secret, Marker: "[REDACTED:fixture]"}}}
		for i, attr := range shape.Attributes {
			key := attr.Key
			if key == "<key>" {
				key = fmt.Sprintf("field_%d", i)
			}
			var value any
			switch attr.Kind {
			case "<string>":
				value = "synthetic"
			case "<number>":
				value = int64(rng.Intn(100))
			case "<bool>":
				value = true
			case "<object>":
				value = map[string]any{"field": "synthetic"}
			case "<array>":
				value = []any{"synthetic"}
			case "<null>":
				value = nil
			default:
				return Dataset{}, fmt.Errorf("keel/internal/redactdata: unknown template attribute kind")
			}
			record.Attributes = append(record.Attributes, slog.Any(key, value))
		}
		data.Records = append(data.Records, record)
	}
	prefix := data.Records[0].Message[:data.Records[0].Spans[0].Start]
	add := func(name, before, value, after, marker string) *ChildLine {
		start := len(before)
		data.ChildLines = append(data.ChildLines, ChildLine{Name: name, Stream: "stdout", Writes: [][]byte{[]byte(before + value + after)},
			Spans: []Span{{Start: start, End: start + len(value), Value: value, Marker: marker}}})
		return &data.ChildLines[len(data.ChildLines)-1]
	}
	// The fixture owns this format table; there is intentionally no engine
	// import or reflection. A later unit compares the live table to these cases.
	token := func(prefix string, n int) string { return prefix + random(n) }
	rules := []struct{ id, before, value, after, marker string }{
		{"url_password", "https://user:", secret, "@example.test\n", "***"},
		{"url_token_user", "https://", token("ghp_", 36), ":pass@example.test\n", "***"},
		{"url_token", "https://", secret, "@example.test\n", "***"},
		{"password_param", "password=", secret, "\n", "***"},
		{"token_param", "?token=", secret, "\n", "***"},
		{"bearer", "Bearer ", secret, "\n", "[REDACTED]"},
		{"github_token", "", token("ghp_", 36), "\n", ""},
		{"github_pat", "", token("github_pat_", 20), "\n", ""},
		{"gitlab_token", "", token("glpat-", 20), "\n", ""},
		{"anthropic_key", "", token("sk-ant-", 20), "\n", ""},
		{"openai_key", "", token("sk-proj-", 20), "\n", ""},
		{"aws_access_key_id", "", "AKIA" + strings.ToUpper(random(16)), "\n", ""},
		{"google_api_key", "", token("AIza", 35), "\n", ""},
		{"slack_token", "", token("xoxb-", 10), "\n", ""},
		{"stripe_key", "", token("sk_test_", 24), "\n", ""},
		{"npm_token", "", token("npm_", 36), "\n", ""},
		{"pypi_token", "", token("pypi-AgEIcHlwaS5vcmc", 50), "\n", ""},
		{"huggingface_token", "", token("hf_", 34), "\n", ""},
		{"jwt", "", token("eyJ", 8) + "." + token("eyJ", 8) + "." + random(16), "\n", ""},
		{"bcrypt", "", "$2b$12$" + random(53), "\n", ""},
		{"authorization", "Authorization: ", "Basic " + secret, "\n", ""},
		{"cookie", "Cookie: ", "session=" + secret, "\n", ""},
		{"json_member", `{"password":"`, secret, "\"}\n", ""},
		{"private_key", "", "-----BEGIN PRIVATE KEY-----\n" + random(64) + "\n-----END PRIVATE KEY-----", "\n", ""},
		{"api_key_param", "?api_key=", secret, "\n", ""},
		{"email", "", random(12) + "@" + "example.test", "\n", ""},
	}
	password := random(24)
	var private string
	for _, rule := range rules {
		if rule.id == "url_token_user" {
			rule.after = ":" + password + "@example.test\n"
		}
		marker := rule.marker
		if marker == "" {
			marker = "[REDACTED:" + rule.id + "]"
		}
		if rule.id == "private_key" {
			private = rule.value
			marker = strings.Repeat("[REDACTED:private_key]\n", 2) + "[REDACTED:private_key]"
		}
		before := prefix + rule.before
		if rule.id == "private_key" {
			before = ""
		}
		line := add("rule/"+rule.id, before, rule.value, rule.after, marker)
		line.Rule = rule.id
		if rule.id == "url_token_user" {
			start := line.Spans[0].End + 1
			line.Spans = append(line.Spans, Span{Start: start, End: start + len(password), Value: password, Marker: "***"})
		}
	}
	// Encodings have one synthetic registered value, including characters
	// which distinguish URL and JSON encodings. Base64 keeps only characters
	// independent of bytes preceding or following the value.
	encodedSecret := "p&s/\"<w> " + random(24)
	data.Registered = append(data.Registered, RegisteredValue{"fixture", encodedSecret})
	jsonBytes, _ := json.Marshal(encodedSecret)
	var plainJSON bytes.Buffer
	enc := json.NewEncoder(&plainJSON)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(encodedSecret)
	plain := strings.TrimSuffix(plainJSON.String(), "\n")
	encodings := []struct{ name, value string }{
		{"exact", encodedSecret}, {"query", url.QueryEscape(encodedSecret)}, {"path", url.PathEscape(encodedSecret)},
		{"json_html", string(jsonBytes[1 : len(jsonBytes)-1])}, {"json", plain[1 : len(plain)-1]},
	}

	for _, encoding := range encodings {
		line := add("encoding/"+encoding.name, prefix, encoding.value, "\n", "[REDACTED:fixture]")
		line.Encoding = encoding.name
	}
	for offset := range 3 {
		input := strings.Repeat("x", offset) + encodedSecret + "suffix"
		encoded := base64.StdEncoding.EncodeToString([]byte(input))
		start, end := offset*8/6, ((offset+len(encodedSecret))*8+5)/6
		line := add(fmt.Sprintf("encoding/base64_%d", offset), encoded[:start], encoded[start:end], encoded[end:]+"\n", "[REDACTED:fixture]")
		line.Encoding = fmt.Sprintf("base64_%d", offset)
	}
	value := fixtureValue{Value: secret}
	object := fixtureStruct{Value: secret}
	attributes := []struct {
		kind  string
		value any
	}{
		{"credential", secret}, {"string", secret}, {"message", secret},
		{"number", int64(42)}, {"bool", true}, {"time", time.Unix(0, 0).UTC()}, {"duration", time.Second},
		{"group", slog.GroupValue(slog.String("value", secret))}, {"logvaluer", value},
		{"error", fixtureError(secret)}, {"bytes", []byte(secret)}, {"struct", object},
		{"map", map[string]string{"value": secret}}, {"pointer", &object}, {"render_error", panicValue{}},
	}
	for _, attr := range attributes {
		marker := "[REDACTED:fixture]"

		line := add("kind/"+attr.kind, prefix, secret, "\n", marker)
		line.Kind, line.Attribute = attr.kind, attr.value
		key := "value"
		expected := any("[REDACTED:fixture]")
		switch attr.kind {
		case "credential":
			key = "password"
			expected = "[REDACTED]"
		case "number", "bool", "time", "duration":
			expected = attr.value
		case "group":
			expected = map[string]any{"value": "[REDACTED:fixture]"}
		case "struct", "map", "pointer":
			expected = `{"Value":"[REDACTED:fixture]"}`
			if attr.kind == "map" {
				expected = `{"value":"[REDACTED:fixture]"}`
			}
		case "render_error":
			expected = "[REDACTED:render_error]"
		}
		data.Records = append(data.Records, Record{Service: "keel-dev", Message: "synthetic", Kind: attr.kind, Attributes: []slog.Attr{slog.Any(key, attr.value)}, Expected: expected})
		if attr.kind == "number" || attr.kind == "bool" || attr.kind == "time" || attr.kind == "duration" {
			data.Records = append(data.Records, Record{Service: "keel-dev", Message: "synthetic", Kind: attr.kind + "/credential", Attributes: []slog.Attr{slog.Any("password", attr.value)}, Expected: expected})
		}
	}
	for _, split := range []struct {
		name  string
		count int
	}{{"split_two", 2}, {"split_three", 3}} {
		line := add("boundary/"+split.name, prefix, secret, "\n", "[REDACTED:fixture]")
		all := line.Writes[0]
		line.Writes = nil
		previous := 0
		for i := 1; i < split.count; i++ {
			boundary := len(prefix) + len(secret)*i/split.count
			line.Writes = append(line.Writes, all[previous:boundary])
			previous = boundary
		}
		line.Writes = append(line.Writes, all[previous:])
	}
	for _, length := range []int{65535, 65536, 65537} {
		add(fmt.Sprintf("boundary/line_%d", length), strings.Repeat("x", length-len(secret)-1)+" ", secret, "\n", "[REDACTED:fixture]")
	}
	add("boundary/across_65536", strings.Repeat("x", 65530)+" ", secret, "\n", "[REDACTED:fixture]")
	add("boundary/private_multiline", "", private, "\n", strings.Repeat("[REDACTED:private_key]\n", 2)+"[REDACTED:private_key]")
	add("boundary/no_final_newline", prefix, secret, "", "[REDACTED:fixture]")
	add("boundary/crlf", prefix, secret, "\r\n", "[REDACTED:fixture]")
	add("boundary/invalid_utf8", "\xff", secret, "\xfe\n", "[REDACTED:fixture]")
	for _, stream := range []string{"stdout", "stderr"} {
		line := add("boundary/"+stream, prefix, "canary"+random(24), "\n", "[REDACTED:fixture]")
		line.Stream = stream // Consumers schedule these two cases concurrently.
		data.Registered = append(data.Registered, RegisteredValue{"fixture", line.Spans[0].Value})
	}
	add("boundary/existing_markers", "*** [REDACTED] [REDACTED:db] ", secret, "\n", "[REDACTED:fixture]")
	// DHF-REQ: keel/requirement-216 keel/ac-1008
	// Destination declarations describe unredacted serialization, independently
	// of engine behavior. Raw always retains child bytes, including long lines.
	for i := range data.ChildLines {
		line := &data.ChildLines[i]
		line.Destinations = []string{"raw", "console", "text", "json"}
		for _, part := range bytes.Split(bytes.Join(line.Writes, nil), []byte{'\n'}) {
			if len(part) > 65536 {
				line.Destinations = []string{"raw"}
			}
		}
	}
	for i := range data.Records {
		record := &data.Records[i]
		record.Destinations = []string{"console", "text", "json"}
		for _, span := range record.Spans {
			record.ControlValues = append(record.ControlValues, span.Value)
		}
		switch record.Kind {
		case "credential", "string", "message", "group", "logvaluer", "error", "struct", "map", "pointer":
			record.ControlValues = append(record.ControlValues, secret)
		case "bytes":
			record.ControlValues = append(record.ControlValues, secret)
			record.Destinations = []string{"console", "json"}
		}
	}
	return data, nil
}

type fixtureError string

func (e fixtureError) Error() string { return string(e) }

type fixtureValue struct{ Value string }

type fixtureStruct struct{ Value string }

func (v fixtureValue) LogValue() slog.Value { return slog.StringValue(v.Value) }

type panicValue struct{}

func (panicValue) String() string { panic("fixture render failure") }

func (panicValue) MarshalJSON() ([]byte, error) { panic("fixture render failure") }
