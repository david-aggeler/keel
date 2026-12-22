package redacttest_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"github.com/david-aggeler/keel/redact/redacttest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-216 keel/ac-982
func TestSweepEncodings(t *testing.T) {
	value := "p&s/\"<w> 9Zq"
	html, _ := json.Marshal(value)
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
	rows := []struct {
		name, text string
		offset     int
	}{
		{"exact", value, 0}, {"query", url.QueryEscape(value), 0}, {"path", url.PathEscape(value), 0},
		{"json_html", string(html[1 : len(html)-1]), 0}, {"json", plain.String()[1 : plain.Len()-2], 0},
	}
	for i := 0; i < 3; i++ {
		full := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", i) + value + "yz"))
		rows = append(rows, struct {
			name, text string
			offset     int
		}{[]string{"base64_0", "base64_1", "base64_2"}[i], full, (i*8 + 5) / 6})
	}
	var content strings.Builder
	var want []redacttest.Hit
	for _, r := range rows {
		want = append(want, redacttest.Hit{Offset: int64(content.Len() + r.offset), Encoding: r.name})
		content.WriteString(r.text + "\n")
	}
	for _, compressed := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "output")
		data := []byte(content.String())
		if compressed {
			path += ".gz"
			var b bytes.Buffer
			w := gzip.NewWriter(&b)
			_, _ = w.Write(data)
			_ = w.Close()
			data = b.Bytes()
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		for i := range want {
			want[i].Path = path
		}
		got, err := redacttest.Sweep([]string{path}, []string{value})
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("hits=%+v want=%+v error=%v", got, want, err)
		}
		got, err = redacttest.Sweep([]string{path}, []string{"absent-value"})
		if err != nil || len(got) != 0 {
			t.Fatalf("clean: %v %v", got, err)
		}
	}
	for _, name := range []string{"missing", "invalid.gz"} {
		path := filepath.Join(t.TempDir(), name)
		if strings.HasSuffix(name, ".gz") {
			_ = os.WriteFile(path, []byte("invalid"), 0600)
		}
		_, err := redacttest.Sweep([]string{path}, []string{value})
		if err == nil || !strings.HasPrefix(err.Error(), "keel/redact/redacttest: ") || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), value) {
			t.Fatalf("unsafe error: %v", err)
		}
	}
	variants := redacttest.Variants("abcdefgh")
	var names []string
	for _, v := range variants {
		names = append(names, v.Encoding)
	}
	if !reflect.DeepEqual(names, []string{"exact", "base64_0", "base64_1", "base64_2"}) {
		t.Fatal(names)
	}
}
