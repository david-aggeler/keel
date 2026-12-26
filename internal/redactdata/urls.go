package redactdata

import (
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// URLShape retains structure only, never source authority or value bytes.
// DHF-REQ: keel/requirement-216 keel/ac-1107
type URLShape struct {
	Scheme   string   `json:"scheme"`
	Userinfo string   `json:"userinfo"`
	Port     bool     `json:"port"`
	Depth    int      `json:"depth"`
	Keys     []string `json:"keys"`
	Fragment bool     `json:"fragment"`
}

var urlCandidate = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s<>"\x60]+`)

func shapesIn(value any, words map[string]bool) []URLShape {
	var shapes []URLShape
	switch v := value.(type) {
	case map[string]any:
		for _, child := range v {
			shapes = append(shapes, shapesIn(child, words)...)
		}
	case []any:
		for _, child := range v {
			shapes = append(shapes, shapesIn(child, words)...)
		}
	case string:
		for _, span := range urlCandidate.FindAllStringIndex(v, -1) {
			candidate := v[span[0]:span[1]]
			if end := strings.IndexFunc(candidate, unicode.IsSpace); end >= 0 {
				candidate = candidate[:end]
			}
			// Only a matching prose wrapper supplies a delimiter. A URL-valued
			// string retains all suffix bytes, including IPv6 brackets.
			if span[0] > 0 {
				pairs := map[byte]byte{'(': ')', '[': ']', '{': '}', '\'': '\''}
				if close, ok := pairs[v[span[0]-1]]; ok {
					// Punctuation after an explicit closing wrapper belongs to prose.
					wrapped := strings.TrimRight(candidate, ".,;!?:")
					if strings.HasSuffix(wrapped, string(close)) {
						candidate = strings.TrimSuffix(wrapped, string(close))
					}
				}
			}
			u, err := url.Parse(candidate)
			if err != nil || u.Opaque != "" {
				continue
			}
			shape := URLShape{Scheme: strings.ToLower(u.Scheme), Userinfo: "none", Port: u.Port() != "", Keys: []string{}, Fragment: strings.Contains(candidate, "#")}
			if !words[shape.Scheme] {
				shape.Scheme = "<scheme>"
			}
			if u.User != nil {
				password, present := u.User.Password()
				switch {
				case present && u.User.Username() == "" && password != "":
					shape.Userinfo = "token-only"
				case present && password == "":
					shape.Userinfo = "user-empty-password"
				case present:
					shape.Userinfo = "user-password"
				default:
					shape.Userinfo = "user"
				}
			}
			for _, part := range strings.Split(u.EscapedPath(), "/") {
				if part != "" {
					shape.Depth++
				}
			}
			for _, pair := range strings.Split(u.RawQuery, "&") {
				if pair == "" {
					continue
				}
				key, _, _ := strings.Cut(pair, "=")
				decoded, err := url.QueryUnescape(key)
				if err != nil || !words[decoded] {
					decoded = "<key>"
				}
				shape.Keys = append(shape.Keys, decoded)
			}
			sort.Strings(shape.Keys)
			shapes = append(shapes, shape)
		}
	}
	return shapes
}

func distinctURLs(shapes []URLShape) []URLShape {
	byKey := map[string]URLShape{}
	for _, shape := range shapes {
		key, _ := json.Marshal(shape)
		byKey[string(key)] = shape
	}
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var result []URLShape
	for _, key := range keys {
		result = append(result, byKey[key])
	}
	return result
}
