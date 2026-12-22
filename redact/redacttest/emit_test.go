package redacttest_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/redact/redacttest"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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
	if err := redacttest.Emit(r, values); err != nil {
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
	if err := redacttest.Emit(failedWriter{}, values); !errors.Is(err, errWrite) {
		t.Fatalf("writer error: %v", err)
	}
}

// DHF-TEST: keel/requirement-216 keel/ac-983
func TestGeneratedVariantsMasked(t *testing.T) {
	rng := rand.New(rand.NewSource(356))
	alphabet := []rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789&/\"<> é日本")
	for i := 0; i < 100; i++ {
		n := 8 + rng.Intn(57)
		var value strings.Builder
		for value.Len() < n {
			r := alphabet[rng.Intn(len(alphabet))]
			if value.Len()+len(string(r)) <= n {
				value.WriteRune(r)
			}
		}
		v := value.String()
		b := redact.NewBuilder().AddSecret("test", redact.NewSecret(v))
		e, err := b.Build()
		if err != nil {
			t.Fatal(err)
		}
		for _, variant := range redacttest.Variants(v) {
			dir := t.TempDir()
			raw := filepath.Join(dir, "raw")
			masked := filepath.Join(dir, "masked")
			data := append(bytes.Clone(variant.Bytes), '\n')
			offset := int64(0)
			if strings.HasPrefix(variant.Encoding, "base64_") {
				var k int
				_, _ = fmt.Sscanf(variant.Encoding, "base64_%d", &k)
				data = []byte(base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", k)+v+"suffix")) + "\n")
				offset = int64((8*k + 5) / 6)
			}
			if err := os.WriteFile(raw, data, 0600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(masked)
			if err != nil {
				t.Fatal(err)
			}
			w := e.NewWriter(f)
			_, err = w.Write(data)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			hits, err := redacttest.Sweep([]string{raw}, []string{v})
			if err != nil || len(hits) != 1 || hits[0].Offset != offset || hits[0].Encoding != variant.Encoding {
				t.Fatalf("control %s: %+v %v", variant.Encoding, hits, err)
			}
			hits, err = redacttest.Sweep([]string{masked}, []string{v})
			if err != nil || len(hits) != 0 {
				t.Fatalf("masked %s: %+v %v", variant.Encoding, hits, err)
			}
		}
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
