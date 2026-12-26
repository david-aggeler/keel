// Package redacttest supplies independent redaction test data and file searches.
package redacttest

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
)

// Variant is one distinct encoding of a test value.
// DHF-REQ: keel/requirement-216
type Variant struct {
	// Encoding names the encoding form of Bytes.
	// Callers read Encoding to identify which encoded form a variant represents.
	// Variants sets Encoding to "exact", "query", "path", "json_html", "json", "base64_0", "base64_1", or "base64_2".
	// Variants never sets Encoding to the empty string.
	// The empty string indicates an unset encoding.
	Encoding string

	// Bytes holds the encoded sequence of bytes for Encoding.
	// Callers search output or compare test data against Bytes.
	// Variants never returns a nil or empty Bytes slice.
	// A nil or empty slice represents no encoded bytes.
	Bytes []byte
}

// Hit locates a value in a file, counting decompressed bytes for gzip files.
// DHF-REQ: keel/requirement-216
type Hit struct {
	// Path is the file path where Sweep found the match.
	// Sweep copies Path unchanged from its paths argument.
	// Callers use Path to identify which searched file contains the match.
	// Sweep never returns an empty Path.
	// The empty string indicates an unset path.
	Path string

	// Offset is the zero-based position of the match in bytes from the start of the file content.
	// For paths ending in ".gz", Offset counts bytes in the decompressed content.
	// Callers use Offset to locate the matched bytes inside the file.
	// Zero is a valid offset that locates a match at the first byte.
	Offset int64

	// ValueIndex is the zero-based index into the values slice passed to Sweep.
	// Callers use ValueIndex to identify which input value matched.
	// Zero is a valid index that refers to the first element of values.
	ValueIndex int

	// Encoding names the matched form of the value.
	// Sweep copies Encoding from the matched Variant.Encoding.
	// Callers use Encoding to see which encoded representation appeared in the file.
	// Sweep never returns an empty Encoding.
	// The empty string indicates an unset encoding.
	Encoding string
}

// Variants returns distinct encodings in matching precedence order.
// DHF-REQ: keel/requirement-216
func Variants(value string) []Variant {
	var result []Variant
	add := func(name, text string) {
		if text == "" {
			return
		}
		for _, v := range result {
			if string(v.Bytes) == text {
				return
			}
		}
		result = append(result, Variant{name, []byte(text)})
	}
	add("exact", value)
	add("query", url.QueryEscape(value))
	add("path", url.PathEscape(value))
	html, _ := json.Marshal(value)
	add("json_html", string(html[1:len(html)-1]))
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
	s := plain.String()
	add("json", s[1:len(s)-2])
	for i := 0; i < 3; i++ {
		input := strings.Repeat("x", i) + value
		full := base64.StdEncoding.EncodeToString([]byte(input))
		start, end := (i*8+5)/6, len(input)*8/6
		if start < end {
			add(fmt.Sprintf("base64_%d", i), full[start:end])
		}
	}
	return result
}

// Sweep searches independently of the engine, with decompressed gzip offsets.
// DHF-REQ: keel/requirement-216
func Sweep(paths, values []string) ([]Hit, error) {
	var hits []Hit
	for _, path := range paths {
		data, err := read(path)
		if err != nil {
			return nil, fmt.Errorf("keel/redact/redacttest: %s: cannot read file", path)
		}
		for index, value := range values {
			type interval struct{ start, end int }
			var used []interval
			for _, v := range Variants(value) {
				for from := 0; from <= len(data)-len(v.Bytes); {
					rel := bytes.Index(data[from:], v.Bytes)
					if rel < 0 {
						break
					}
					start := from + rel
					end := start + len(v.Bytes)
					overlap := false
					for _, u := range used {
						if start < u.end && end > u.start {
							overlap = true
							break
						}
					}
					if !overlap {
						hits = append(hits, Hit{path, int64(start), index, v.Encoding})
						used = append(used, interval{start, end})
					}
					from = start + 1
				}
			}
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Path != hits[j].Path {
			return hits[i].Path < hits[j].Path
		}
		return hits[i].Offset < hits[j].Offset
	})
	return hits, nil
}
func read(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if !strings.HasSuffix(path, ".gz") {
		return io.ReadAll(f)
	}
	r, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// WriteVariants writes hostile forms of every value.
// DHF-REQ: keel/requirement-216
func WriteVariants(w io.Writer, values []string) error {
	write := func(s string) error {
		n, err := io.WriteString(w, s)
		if err == nil && n != len(s) {
			err = io.ErrShortWrite
		}
		return err
	}
	for _, value := range values {
		for _, v := range Variants(value) {
			line := string(v.Bytes)
			if strings.HasPrefix(v.Encoding, "base64_") {
				var k int
				_, _ = fmt.Sscanf(v.Encoding, "base64_%d", &k)
				line = base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", k) + value + "suffix"))
			}
			if err := write(line + "\n"); err != nil {
				return err
			}
		}
		for _, s := range []string{value[:len(value)/2], value[len(value)/2:] + "\n", "\x1b[31m" + value + "\x1b[0m\n", strings.Repeat("x", max(0, 65536-len(value)/2)) + value + "x\n"} {
			if err := write(s); err != nil {
				return err
			}
		}
	}
	return nil
}

// CleanLines returns independent copies of precision cases.
// DHF-REQ: keel/requirement-216
func CleanLines() []string {
	lines := []string{
		"0123456789abcdef0123456789abcdef01234567", "2ba6463c-02bd-4be9-a895-8d65310033c4",
		"sk-learn", "sk-ant-short", "the eyJ prefix", "my_ghp_" + strings.Repeat("a", 36),
		"password_policy=strict", "cookie_count=3", "authorization_mode=x",
		`"input_tokens":12`, `"token_count":"3"`, `"key":"x"`,
		"-----BEGIN CERTIFICATE-----", strings.Repeat("A", 16), "npm_config_registry", "xoxo-ok", "sk_test_short", "pypi-publish",
	}
	for _, tc := range []struct {
		prefix, char string
		n            int
	}{
		{"ghp_", "a", 36}, {"github_pat_", "a", 20}, {"glpat-", "a", 20}, {"sk-ant-", "a", 20}, {"sk-proj-", "a", 20},
		{"AKIA", "A", 16}, {"AIza", "a", 35}, {"xoxb-", "a", 10}, {"sk_live_", "a", 24}, {"npm_", "a", 36},
		{"pypi-AgEIcHlwaS5vcmc", "a", 50}, {"hf_", "a", 34}, {"$2b$12$", "a", 53},
	} {
		lines = append(lines, tc.prefix+strings.Repeat(tc.char, tc.n-1))
	}
	for _, tc := range []struct {
		prefix, char string
		n            int
	}{{"AKIA", "A", 16}, {"AIza", "a", 35}, {"npm_", "a", 36}, {"hf_", "a", 34}} {
		lines = append(lines, tc.prefix+strings.Repeat(tc.char, tc.n+1))
	}
	return append(lines, "eyJaaaaaaaa.eyJaaaaaaaa.aaaaaaaaaaaaaaa")
}
