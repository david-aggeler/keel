// Package redactdata derives safe shapes from local logs and generates seeded
// redaction fixtures. It does not import the logger, process runner or engine.
package redactdata

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Vocabulary is deliberately small and independent of the input. Unknown
// message words AND attribute names collapse to placeholders. Growing it is
// a source change requiring review, never part of regeneration.
//
//go:embed testdata/allowlist.txt
var vocabulary string

type Attribute struct {
	Key  string `json:"key"`
	Kind string `json:"kind"`
}

type Shape struct {
	Service    string      `json:"service"`
	Message    string      `json:"message"`
	Attributes []Attribute `json:"attributes"`
	Count      int         `json:"count"`
}

type Lengths struct {
	Count     int `json:"count"`
	Median    int `json:"median"`
	P95       int `json:"p95"`
	P99       int `json:"p99"`
	Maximum   int `json:"maximum"`
	Over64KiB int `json:"over_64_kib"`
}

type Report struct {
	Files   int        `json:"files"`
	Records int        `json:"records"`
	Foreign int        `json:"foreign"`
	Lengths Lengths    `json:"lengths"`
	Shapes  []Shape    `json:"shapes"`
	URLs    []URLShape `json:"url_shapes,omitempty"`
	// Malformed is operational metadata, not part of the template format.
	Malformed int `json:"-"`
}

func allowedWords() map[string]bool {
	m := make(map[string]bool)
	for _, word := range strings.Fields(vocabulary) {
		m[word] = true
	}
	return m
}

// DHF-REQ: keel/requirement-216 (keel/ac-1004)
func Collect(ctx context.Context, dir string) (Report, error) {
	return CollectWithWarnings(ctx, dir, nil)
}

// CollectWithWarnings reports malformed-line locations without retaining source
// bytes or depending on a logger. A nil warning callback discards diagnostics.
// DHF-REQ: keel/requirement-216 (keel/ac-1004)
func CollectWithWarnings(ctx context.Context, dir string, warn func(path string, line int)) (Report, error) {
	var report Report
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return report, fmt.Errorf("keel/internal/redactdata: list logs: %w", err)
	}
	if len(files) == 0 {
		return report, fmt.Errorf("keel/internal/redactdata: no JSONL files in %s", dir)
	}
	words := allowedWords()
	shapes := make(map[string]Shape)
	var lengths []int
	for _, path := range files {
		if err := collectFile(ctx, path, &report, &lengths, shapes, words, warn); err != nil {
			return Report{}, err
		}
		report.Files++
	}
	if len(lengths) == 0 {
		return Report{}, fmt.Errorf("keel/internal/redactdata: no keel service records in %s", dir)
	}
	sort.Ints(lengths)
	percentile := func(p int) int { return lengths[(len(lengths)*p+99)/100-1] }
	report.Lengths = Lengths{Count: len(lengths), Median: percentile(50), P95: percentile(95), P99: percentile(99), Maximum: lengths[len(lengths)-1]}
	for _, length := range lengths {
		if length > 65536 {
			report.Lengths.Over64KiB++
		}
	}
	keys := make([]string, 0, len(shapes))
	for key := range shapes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		report.Shapes = append(report.Shapes, shapes[key])
	}
	report.URLs = distinctURLs(report.URLs)
	return report, nil
}

func collectFile(ctx context.Context, path string, report *Report, lengths *[]int, shapes map[string]Shape, words map[string]bool, warn func(string, int)) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("keel/internal/redactdata: open logs: %w", err)
	}
	defer func() { _ = f.Close() }()
	reader := bufio.NewReader(f)
	for line := 1; ; line++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, readErr := reader.ReadBytes('\n') // No Scanner's 64 KiB ceiling.
		if len(raw) > 0 {
			// Records counts every input line, including malformed ones.
			report.Records++
			var record map[string]json.RawMessage
			if err := json.Unmarshal(raw, &record); err != nil || record == nil {
				// Never include the parser error: it can quote source bytes.
				report.Malformed++
				if warn != nil {
					warn(path, line)
				}
			} else if err := collectRecord(raw, record, path, line, report, lengths, shapes, words); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("keel/internal/redactdata: read %s: %w", path, readErr)
		}
	}
}

func collectRecord(raw []byte, record map[string]json.RawMessage, path string, line int, report *Report, lengths *[]int, shapes map[string]Shape, words map[string]bool) error {
	var service string
	_ = json.Unmarshal(record["service"], &service)
	if service != "keel-dev" && service != "keel-demo" && service != "keel-demo-dev" {
		report.Foreign++
	} else {
		var message *string
		if err := json.Unmarshal(record["msg"], &message); err != nil || message == nil {
			return fmt.Errorf("keel/internal/redactdata: %s:%d: missing string msg", path, line)
		}
		*lengths = append(*lengths, len(bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\r'})))
		for _, raw := range record {
			var value any
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			if decoder.Decode(&value) == nil {
				report.URLs = append(report.URLs, shapesIn(value, words)...)
			}
		}
		shape := shapeOf(record, service, *message, words)
		key, _ := json.Marshal(shape)
		prior := shapes[string(key)]
		shape.Count = prior.Count + 1
		shapes[string(key)] = shape
	}
	return nil
}

func shapeOf(record map[string]json.RawMessage, service, message string, words map[string]bool) Shape {
	parts := strings.Fields(message)
	for i, word := range parts {
		if !words[word] {
			parts[i] = "<string>"
		}
	}
	shape := Shape{Service: service, Message: strings.Join(parts, " "), Attributes: []Attribute{}}
	for key, raw := range record {
		if key == "msg" || key == "service" || key == "ts" || key == "level" {
			continue
		}
		if !words[key] {
			key = "<key>"
		}
		kind := "<number>"
		switch raw[0] {
		case '"':
			kind = "<string>"
		case '{':
			kind = "<object>"
		case '[':
			kind = "<array>"
		case 't', 'f':
			kind = "<bool>"
		case 'n':
			kind = "<null>"
		}
		shape.Attributes = append(shape.Attributes, Attribute{Key: key, Kind: kind})
	}
	sort.Slice(shape.Attributes, func(i, j int) bool {
		a, b := shape.Attributes[i], shape.Attributes[j]
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Kind < b.Kind
	})
	return shape
}

const headers = "Source: .logs/*.jsonl\nRegeneration command: keel-dev testdata redact-generate\nReviewed-by:\n"

func Render(report Report) ([]byte, error) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return nil, fmt.Errorf("keel/internal/redactdata: render: %w", err)
	}
	return append([]byte(headers), body.Bytes()...), nil
}
