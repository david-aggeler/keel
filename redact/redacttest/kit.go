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
type Variant struct {
	Encoding string
	Bytes    []byte
}

// Hit locates a value in a file, counting decompressed bytes for gzip files.
type Hit struct {
	Path       string
	Offset     int64
	ValueIndex int
	Encoding   string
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
