package redacttest_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/redact/redacttest"
	"github.com/david-aggeler/keel/secret"
)

type recorder struct{ writes [][]byte }

func (r *recorder) Write(p []byte) (int, error) {
	r.writes = append(r.writes, bytes.Clone(p))
	return len(p), nil
}

type failedWriter struct{}

var errWrite = errors.New("write failed")

func (failedWriter) Write([]byte) (int, error) { return 0, errWrite }

// DHF-TEST: keel/requirement-216 keel/ac-1002
func TestEmitHostileWrites(t *testing.T) {
	values := []string{"canary-value-1234", "another-value-57"}
	r := new(recorder)
	if err := redacttest.WriteVariants(r, values); err != nil {
		t.Fatal(err)
	}
	all := bytes.Join(r.writes, nil)
	for _, v := range values {
		for _, variant := range redacttest.Variants(v) {
			if !bytes.Contains(all, variant.Bytes) {
				t.Fatalf("missing %s", variant.Encoding)
			}
		}
		if !bytes.Contains(all, []byte("\x1b[31m"+v+"\x1b[0m")) {
			t.Fatal("missing ANSI form")
		}
		split := false
		offset := 0
		for _, p := range r.writes {
			offset += len(p)
			for start := 0; ; {
				i := bytes.Index(all[start:], []byte(v))
				if i < 0 {
					break
				}
				i += start
				if i < offset && offset < i+len(v) {
					split = true
				}
				start = i + 1
			}
		}
		if !split {
			t.Fatal("value was not split between writes")
		}
		long := false
		for _, line := range bytes.Split(all, []byte{'\n'}) {
			i := bytes.Index(line, []byte(v))
			if len(line) > 65536 && i < 65536 && i+len(v) > 65536 {
				long = true
			}
		}
		if !long {
			t.Fatal("missing boundary-crossing line")
		}
	}
	if err := redacttest.WriteVariants(failedWriter{}, values); !errors.Is(err, errWrite) {
		t.Fatalf("writer error: %v", err)
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-983
func TestGeneratedVariantsMasked(t *testing.T) {
	rng := rand.New(rand.NewSource(356))
	alphabet := []rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789&/\"<> é日本")
	var values []string
	builder := redact.NewBuilder()
	for i := 0; i < 100; i++ {
		n := 8 + rng.Intn(57)
		var value strings.Builder
		for value.Len() < n {
			r := alphabet[rng.Intn(len(alphabet))]
			if value.Len()+len(string(r)) <= n {
				value.WriteRune(r)
			}
		}
		values = append(values, value.String())
		builder.AddSecret("test", secret.New(value.String()))
	}
	engine, err := builder.Build()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	masked := filepath.Join(dir, "masked")
	var data bytes.Buffer
	var want []redacttest.Hit
	for index, value := range values {
		for _, variant := range redacttest.Variants(value) {
			line := string(variant.Bytes)
			offset := int64(data.Len())
			if strings.HasPrefix(variant.Encoding, "base64_") {
				var k int
				_, _ = fmt.Sscanf(variant.Encoding, "base64_%d", &k)
				line = base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", k) + value + "suffix"))
				offset += int64((8*k + 5) / 6)
			}
			want = append(want, redacttest.Hit{Path: raw, Offset: offset, ValueIndex: index, Encoding: variant.Encoding})
			data.WriteString(line + "\n")
		}
	}
	if err := os.WriteFile(raw, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(masked)
	if err != nil {
		t.Fatal(err)
	}
	writer := engine.NewWriter(file)
	if _, err := writer.Write(data.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	hits, err := redacttest.Sweep([]string{raw}, values)
	if err != nil || !reflect.DeepEqual(hits, want) {
		t.Fatalf("raw control differs: %d hits want %d: %v", len(hits), len(want), err)
	}
	hits, err = redacttest.Sweep([]string{masked}, values)
	if err != nil || len(hits) != 0 {
		t.Fatalf("masked file: %d hits: %v", len(hits), err)
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-1003
func TestCleanLines(t *testing.T) {
	a, b := redacttest.CleanLines(), redacttest.CleanLines()
	if len(a) < 10 || !reflect.DeepEqual(a, b) {
		t.Fatal("missing or unstable clean lines")
	}
	for _, line := range a {
		if got := redact.Default().RedactString(line); got != line {
			t.Fatalf("changed clean line %q", line)
		}
		if redact.Default().Find([]byte(line)) != nil {
			t.Fatal("clean line matched")
		}
		var dst bytes.Buffer
		w := redact.Default().NewWriter(&dst)
		_, _ = io.WriteString(w, line+"\n")
		_ = w.Close()
		if dst.String() != line+"\n" {
			t.Fatal("writer changed clean line")
		}
	}
	a[0] = "changed"
	if reflect.DeepEqual(a, redacttest.CleanLines()) {
		t.Fatal("shared result")
	}
}
