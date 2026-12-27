package agentrecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/david-aggeler/keel/redact"
)

// allowLists name, per CLI, the key paths whose string values the recorder
// keeps: the keys of the event and response shapes the adapters decode. Every
// other string value becomes a typed placeholder. An entry matches a key path
// that equals it or ends with "." plus it; "[]" marks an array element.
//
// DHF-REQ: keel/requirement-238
var allowLists = map[string][]string{
	"claude": {
		"type", "subtype", "model", "role", "stop_reason", "terminal_reason", "result", "text",
		"errors[]", "is_error", "status", "rateLimitType", "overageStatus", "overageDisabledReason",
		"permissionMode", "apiKeySource", "claude_code_version", "output_style", "service_tier",
		"content[].name", "tool_name", "permission_denials[].tool_name", "api_error_status",
		"response.request_id", "response.subtype", "response.error", "subscription_type",
		"models[].value", "models[].displayName", "models[].resolvedModel", "fast_mode_state", "resets_at",
	},
	"codex": {
		"type", "text", "phase", "status", "message", "command", "aggregated_output",
		"error.message", "error.codexErrorInfo", "planType", "plan_type", "limitId", "limit_id", "limitName",
		"data[].id", "data[].model", "data[].displayName", "data[].defaultReasoningEffort",
		"data[].supportedReasoningEfforts[].reasoningEffort", "authMode",
	},
	"agy": {
		"event", "status", "response", "error", "finished_reason", "state", "step_type", "text_delta",
		"model", "permission_mode", "tool_name", "tool_info.name", "denied_actions[].action",
		"denied_actions[].display_name", "command.name", "groups[].name", "groups[].description", "buckets[].id",
		"buckets[].name", "buckets[].window", "buckets[].reset_time",
	},
}

// placeholders the recorder writes in place of a value.
const (
	phString = "<string>"
	phPath   = "<path>"
	phID     = "<id>"
)

var uuidPattern = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)

// Literal is one host-identity value and its fixed placeholder.
type Literal struct {
	Value       string
	Placeholder string
	// Word matches Value only as a whole token: the bytes beside it are not
	// letters, digits, '_' or '-'. A user or host name is a word; a path is
	// not.
	Word bool
}

// wordByte reports whether b continues a token.
func wordByte(b byte) bool {
	return b == '_' || b == '-' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// literalSpans returns the [start, end) offsets of each match of l in data.
func literalSpans(data []byte, l Literal) [][2]int {
	var spans [][2]int
	v := []byte(l.Value)
	for off := 0; off+len(v) <= len(data); {
		i := bytes.Index(data[off:], v)
		if i < 0 {
			break
		}
		start, end := off+i, off+i+len(v)
		if !l.Word || ((start == 0 || !wordByte(data[start-1])) && (end == len(data) || !wordByte(data[end]))) {
			spans = append(spans, [2]int{start, end})
			off = end
			continue
		}
		off = start + 1
	}
	return spans
}

// replaceLiteral replaces each match of l in t by its placeholder.
func replaceLiteral(t string, l Literal) string {
	if !l.Word {
		return strings.ReplaceAll(t, l.Value, l.Placeholder)
	}
	spans := literalSpans([]byte(t), l)
	if len(spans) == 0 {
		return t
	}
	var b strings.Builder
	prev := 0
	for _, sp := range spans {
		b.WriteString(t[prev:sp[0]])
		b.WriteString(l.Placeholder)
		prev = sp[1]
	}
	b.WriteString(t[prev:])
	return b.String()
}

// Sanitizer holds the allow-list of one CLI and the host-identity literals of
// one recording.
type Sanitizer struct {
	allow    []string
	literals []Literal
}

// NewSanitizer builds the sanitizer for cli. Empty literals are dropped; the
// longest literal is replaced first so a path never loses only its prefix.
func NewSanitizer(cli string, literals []Literal) *Sanitizer {
	var kept []Literal
	for _, l := range literals {
		if strings.TrimSpace(l.Value) != "" {
			kept = append(kept, l)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return len(kept[i].Value) > len(kept[j].Value) })
	return &Sanitizer{allow: allowLists[cli], literals: kept}
}

// Sanitize rewrites one recorded file. Each line that is a JSON value goes
// through the allow-list walk; then every line goes through the host-identity
// rules, the UUID rule and the keel/redact default rules.
func (s *Sanitizer) Sanitize(data []byte) []byte {
	var out bytes.Buffer
	lines := bytes.SplitAfter(data, []byte("\n"))
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		body := bytes.TrimRight(line, "\r\n")
		end := line[len(body):]
		if walked, ok := s.walkJSON(body); ok {
			body = walked
		}
		out.WriteString(s.Text(string(body)))
		out.Write(end)
	}
	return out.Bytes()
}

// Text applies the host-identity rules, the UUID rule and the keel/redact
// default rules to free text.
func (s *Sanitizer) Text(t string) string {
	for _, l := range s.literals {
		t = replaceLiteral(t, l)
	}
	t = uuidPattern.ReplaceAllString(t, phID)
	t = oauthParameterPattern.ReplaceAllString(t, "${1}"+phString)
	return redact.Default().RedactString(t)
}

// oauthParameterPattern matches the value of a per-login OAuth parameter in a
// URL query: the client, the PKCE challenge or verifier, the state, the nonce
// and an authorization code. A signed-out CLI prints such a URL as its login
// prompt (agy 1.6.4). The parameter name is kept; a value that is already the
// placeholder does not match.
//
// DHF-REQ: keel/requirement-238
var oauthParameterPattern = regexp.MustCompile(`([?&](?:client_id|code_challenge|code_verifier|state|nonce|code)=)([^&\s"'<]+)`)

// walkJSON re-encodes one JSON value with key order and number text kept,
// replacing every string value outside the allow-list.
func (s *Sanitizer) walkJSON(line []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var out bytes.Buffer
	_, err := rewriteValue(dec, &out, "", "", func(path, key string, v any) (string, bool) {
		if str, ok := v.(string); ok {
			return quote(s.stringValue(path, key, str)), true
		}
		return "", false
	})
	if err != nil {
		return nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return out.Bytes(), true
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// stringValue keeps v when path is allow-listed, else returns its placeholder.
func (s *Sanitizer) stringValue(path, key, v string) string {
	for _, entry := range s.allow {
		if path == entry || strings.HasSuffix(path, "."+entry) {
			return v
		}
	}
	switch {
	case idKey(key):
		return phID
	case strings.HasPrefix(v, "/") || strings.HasPrefix(v, "~/"):
		return phPath
	default:
		return phString
	}
}

func idKey(k string) bool {
	return k == "id" || k == "uuid" || strings.HasSuffix(k, "_id") || strings.HasSuffix(k, "Id") || strings.HasSuffix(k, "_uuid")
}

func writeString(out *bytes.Buffer, s string) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	out.Write(bytes.TrimRight(b.Bytes(), "\n"))
}

// hostIdentityKind is the finding kind for a host-identity literal.
const hostIdentityKind = "host_identity"

// oauthParameterKind is the finding kind for a per-login OAuth URL parameter
// value, such as the state and code challenge a signed-out CLI prints in its
// login URL.
const oauthParameterKind = "oauth_parameter"

// recorderPlaceholders are the placeholder texts the recorder writes. They
// are its own text, never host identity.
var recorderPlaceholders = []string{
	phString, phPath, phID, "<workdir>", "<config_home>", "<home>", "<host>", "<user>", "<tmp>",
}

// Findings is the second pass: the keel/redact default rule ids, and
// host_identity for each literal found in data or for a home path of any box
// (homePathPattern). A literal inside a placeholder the recorder writes is
// not a finding. It never returns a value.
func Findings(data []byte, literals []Literal) []string {
	kinds := map[string]bool{}
	for _, f := range redact.Default().Find(data) {
		kinds[f.Rule] = true
	}
	masked := maskPlaceholders(data, literals)
	for _, l := range literals {
		if strings.TrimSpace(l.Value) != "" && len(literalSpans(masked, l)) > 0 {
			kinds[hostIdentityKind] = true
		}
	}
	if homePathPattern.Match(masked) {
		kinds[hostIdentityKind] = true
	}
	if oauthParameterPattern.Match(data) {
		kinds[oauthParameterKind] = true
	}
	out := make([]string, 0, len(kinds))
	for k := range kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// maskPlaceholders replaces each placeholder text in data with a NUL byte, so
// a literal that is a substring of a placeholder (a user named "tmp") does not
// match inside it.
func maskPlaceholders(data []byte, literals []Literal) []byte {
	out := data
	for _, ph := range recorderPlaceholders {
		out = bytes.ReplaceAll(out, []byte(ph), []byte{0})
	}
	for _, l := range literals {
		if l.Placeholder != "" {
			out = bytes.ReplaceAll(out, []byte(l.Placeholder), []byte{0})
		}
	}
	return out
}
