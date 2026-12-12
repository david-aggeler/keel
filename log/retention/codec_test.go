package retention

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type headerCodec struct{ suffix string }

func (c headerCodec) Suffix() string { return c.suffix }
func (c headerCodec) NewWriter(w io.Writer) (io.WriteCloser, error) {
	return nopWriteCloser{Writer: io.MultiWriter(w)}, nil
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

type failingCodec struct{}

func (failingCodec) Suffix() string { return ".bad" }
func (failingCodec) NewWriter(io.Writer) (io.WriteCloser, error) {
	return nil, io.ErrClosedPipe
}

// DHF-TEST: keel/requirement-198
func TestApplyCompression(t *testing.T) {
	t.Run("gzip round trip and plain window", func(t *testing.T) {
		dir := t.TempDir()
		original := []byte("retention payload")
		if err := os.WriteFile(filepath.Join(dir, "log-2d"), original, 0o600); err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, "log-0d", 10)
		r := Apply(context.Background(), Policy{CompressAfter: 24 * time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-2d") || !exists(t, dir, "log-2d.gz") || !exists(t, dir, "log-0d") || r.Sets[0].Compressed != 1 {
			t.Fatalf("compression: %+v", r)
		}
		f, err := os.Open(filepath.Join(dir, "log-2d.gz"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		zr, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		_ = zr.Close()
		if !bytes.Equal(got, original) {
			t.Fatalf("got %q want %q", got, original)
		}
	})

	t.Run("stale temp and injected suffixes", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-4d.gz", 20)
		writeFile(t, dir, "log-3d.zst", 20)
		writeFile(t, dir, "log-2d.zst.tmp", 5)
		writeFile(t, dir, "log-2d", 20)
		codecs := []Codec{headerCodec{suffix: ".zst"}, Gzip()}
		r := Apply(context.Background(), Policy{CompressAfter: 24 * time.Hour, MaxBytes: 30, Codecs: codecs, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-2d.zst.tmp") || exists(t, dir, "log-2d") || !exists(t, dir, "log-2d.zst") {
			t.Fatalf("codec/temp result: %+v", r)
		}
		if exists(t, dir, "log-4d.gz") || exists(t, dir, "log-3d.zst") {
			t.Fatalf("old compressed files survived: %+v", r)
		}
		if r.Sets[0].Totals.CompressedFiles != 1 {
			t.Fatalf("totals: %+v", r.Sets[0])
		}
	})

	t.Run("codec failure preserves plain file", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{failingCodec{}}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d") || exists(t, dir, "log-2d.bad.tmp") || exists(t, dir, "log-2d.bad") || r.Sets[0].Failed != 1 {
			t.Fatalf("failed codec: %+v", r)
		}
	})
}

// DHF-TEST: keel/requirement-198
func TestDependencyBoundary(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./log/retention", "./log")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if !strings.HasPrefix(pkg, "github.com/david-aggeler/keel") {
			t.Fatalf("external dependency %q", pkg)
		}
	}
}
