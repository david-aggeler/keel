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
	if _, err := io.WriteString(w, "TEST-CODEC:"); err != nil {
		return nil, err
	}
	return nopWriteCloser{Writer: w}, nil
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

type partialFailCodec struct{}

func (partialFailCodec) Suffix() string { return ".bad" }
func (partialFailCodec) NewWriter(w io.Writer) (io.WriteCloser, error) {
	if _, err := io.WriteString(w, "partial"); err != nil {
		return nil, err
	}
	return partialFailWriter{}, nil
}

type partialFailWriter struct{}

func (partialFailWriter) Write([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (partialFailWriter) Close() error              { return nil }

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
		compressedInfo, err := os.Stat(filepath.Join(dir, "log-2d.gz"))
		if err != nil {
			t.Fatal(err)
		}
		if exists(t, dir, "log-2d") || !exists(t, dir, "log-2d.gz") || exists(t, dir, "log-2d.gz.tmp") || !exists(t, dir, "log-0d") || exists(t, dir, "log-0d.gz") || r.Sets[0].Compressed != 1 || r.Sets[0].BytesBefore != int64(len(original)+10) || r.Sets[0].BytesAfter != 10+compressedInfo.Size() {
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

	t.Run("destination is atomically replaced", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "log-2d"), []byte("plain"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "log-2d.gz"), []byte("old compressed bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		f, err := os.Open(filepath.Join(dir, "log-2d.gz"))
		if err != nil {
			t.Fatal(err)
		}
		zr, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(zr)
		_ = zr.Close()
		_ = f.Close()
		if err != nil || !bytes.Equal(got, []byte("plain")) || exists(t, dir, "log-2d") || exists(t, dir, "log-2d.gz.tmp") || r.Sets[0].Failed != 0 || r.Sets[0].Compressed != 1 {
			t.Fatalf("atomic publication: got=%q err=%v report=%+v", got, err, r)
		}
	})

	t.Run("destination created after probe is not overwritten", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		finalPath := filepath.Join(dir, "log-2d.gz")
		oldHook := beforeCompressedPublish
		beforeCompressedPublish = func(path string) {
			if path != finalPath {
				return
			}
			if err := os.WriteFile(path, []byte("new destination"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { beforeCompressedPublish = oldHook })
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !bytes.Equal(readFile(t, dir, "log-2d.gz"), []byte("new destination")) || !exists(t, dir, "log-2d") || exists(t, dir, "log-2d.gz.tmp") || r.Sets[0].Failed == 0 {
			t.Fatalf("late destination: %+v", r)
		}
	})

	t.Run("destination created after revalidation is not overwritten", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		finalPath := filepath.Join(dir, "log-2d.gz")
		oldHook := beforeCompressedCommit
		beforeCompressedCommit = func(path string) {
			if path == finalPath {
				if err := os.WriteFile(path, []byte("late destination"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		t.Cleanup(func() { beforeCompressedCommit = oldHook })
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !bytes.Equal(readFile(t, dir, "log-2d.gz"), []byte("late destination")) || !exists(t, dir, "log-2d") || exists(t, dir, "log-2d.gz.tmp") || r.Sets[0].Failed == 0 {
			t.Fatalf("destination publication race: %+v", r)
		}
	})

	t.Run("replacement source pathname is never removed", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "log-2d"), []byte("plain"), 0o600); err != nil {
			t.Fatal(err)
		}
		oldHook := beforePathRemoval
		replaced := false
		var replacement *os.File
		beforePathRemoval = func(path string) {
			if replaced {
				return
			}
			replaced = true
			if err := os.Rename(path, path+".rotated"); err != nil {
				t.Fatal(err)
			}
			var err error
			replacement, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := replacement.WriteString("replacement"); err != nil {
				t.Fatal(err)
			}
			if err := LockWriter(replacement); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			beforePathRemoval = oldHook
			if replacement != nil {
				_ = replacement.Close()
			}
		})
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !bytes.Equal(readFile(t, dir, "log-2d"), []byte("replacement")) || !bytes.Equal(readFile(t, dir, "log-2d.rotated"), []byte("plain")) || r.Sets[0].Failed == 0 || r.Sets[0].Compressed != 1 || !r.Changed() {
			t.Fatalf("source replacement: %+v", r)
		}
	})

	t.Run("source disappearing after publication is handled", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		oldHook := beforePathRemoval
		beforePathRemoval = func(path string) { _ = os.Remove(path) }
		t.Cleanup(func() { beforePathRemoval = oldHook })
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-2d") || !exists(t, dir, "log-2d.gz") || r.Sets[0].Failed != 0 || r.Sets[0].Compressed != 1 {
			t.Fatalf("source disappeared after publication: %+v", r)
		}
	})

	t.Run("unverifiable publication preserves the source", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		finalPath := filepath.Join(dir, "log-2d.gz")
		oldStat := statFile
		statFile = func(path string) (os.FileInfo, error) {
			if path == finalPath {
				return nil, io.ErrUnexpectedEOF
			}
			return os.Stat(path)
		}
		t.Cleanup(func() { statFile = oldStat })
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d") || !exists(t, dir, "log-2d.gz") || r.Sets[0].Compressed != 0 || r.Sets[0].Failed == 0 {
			t.Fatalf("unverifiable publication: %+v", r)
		}
	})

	t.Run("codec suffix cannot occupy another codec temporary namespace", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d.gz.tmp", 10)
		codecs := []Codec{Gzip(), headerCodec{suffix: ".gz.tmp"}}
		r := Apply(context.Background(), Policy{Codecs: codecs, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d.gz.tmp") || r.Sets[0].Failed != 1 || !strings.Contains(strings.Join(r.Sets[0].Errors, "\n"), "temporary namespace") {
			t.Fatalf("overlapping codec namespace: %+v", r)
		}
	})

	t.Run("codec suffix is confined to the file-set directory", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(filepath.Dir(dir), "outside.gz")
		writeFile(t, dir, "log-2d", 10)
		codec := headerCodec{suffix: string(os.PathSeparator) + ".." + string(os.PathSeparator) + filepath.Base(outside)}
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{codec}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d") || exists(t, filepath.Dir(outside), filepath.Base(outside)) || r.Sets[0].Failed != 1 || !strings.Contains(strings.Join(r.Sets[0].Errors, "\n"), "invalid policy") {
			t.Fatalf("unsafe codec suffix: %+v", r)
		}
	})

	t.Run("overlapping codec namespace without sets is reported", func(t *testing.T) {
		r := Apply(context.Background(), Policy{Codecs: []Codec{Gzip(), headerCodec{suffix: ".gz.tmp"}}}, nil)
		if len(r.Sets) != 1 || r.Sets[0].Failed != 1 {
			t.Fatalf("empty-set codec policy: %+v", r)
		}
	})

	t.Run("twelve-hour file remains plain", func(t *testing.T) {
		dir := t.TempDir()
		original := []byte("young payload")
		if err := os.WriteFile(filepath.Join(dir, "young.log"), original, 0o600); err != nil {
			t.Fatal(err)
		}
		set := FileSet{Name: "daily", Dir: dir, Match: func(name string) (time.Time, bool) {
			return testNow.Add(-12 * time.Hour), name == "young.log"
		}}
		r := Apply(context.Background(), Policy{CompressAfter: 24 * time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{set})
		if !bytes.Equal(readFile(t, dir, "young.log"), original) || exists(t, dir, "young.log.gz") || r.Sets[0].Compressed != 0 {
			t.Fatalf("plain window: %+v", r)
		}
	})

	t.Run("stale gzip temp recovers exact bytes", func(t *testing.T) {
		dir := t.TempDir()
		original := []byte("recover me")
		if err := os.WriteFile(filepath.Join(dir, "log-2d"), original, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "log-2d.gz.tmp"), []byte("truncated"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		f, err := os.Open(filepath.Join(dir, "log-2d.gz"))
		if err != nil {
			t.Fatal(err)
		}
		zr, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		if err := zr.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, original) || exists(t, dir, "log-2d") || exists(t, dir, "log-2d.gz.tmp") || r.Sets[0].Compressed != 1 {
			t.Fatalf("stale gzip recovery: %+v", r)
		}
	})

	t.Run("stale temp and injected suffixes", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-4d.gz", 20)
		writeFile(t, dir, "log-3d.zst", 20)
		writeFile(t, dir, "log-2d.zst.tmp", 5)
		writeFile(t, dir, "log-2d", 20)
		codecs := []Codec{headerCodec{suffix: ".zst"}, Gzip()}
		r := Apply(context.Background(), Policy{CompressAfter: 24 * time.Hour, MaxBytes: 31, Codecs: codecs, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-2d.zst.tmp") || exists(t, dir, "log-2d") || !exists(t, dir, "log-2d.zst") {
			t.Fatalf("codec/temp result: %+v", r)
		}
		if exists(t, dir, "log-4d.gz") || exists(t, dir, "log-3d.zst") {
			t.Fatalf("old compressed files survived: %+v", r)
		}
		if r.Sets[0].Totals.CompressedFiles != 1 {
			t.Fatalf("totals: %+v", r.Sets[0])
		}
		if got := readFile(t, dir, "log-2d.zst"); !bytes.HasPrefix(got, []byte("TEST-CODEC:")) {
			t.Fatalf("injected codec output %q lacks header", got)
		}
	})

	t.Run("codec failure preserves plain file", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, MaxAge: time.Hour, MaxBytes: 1, Codecs: []Codec{partialFailCodec{}}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d") || exists(t, dir, "log-2d.bad.tmp") || exists(t, dir, "log-2d.bad") || r.Sets[0].Failed != 1 {
			t.Fatalf("failed codec: %+v", r)
		}
	})

	t.Run("failed partial cleanup is reported", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		oldRemove := removeFile
		removeFile = func(path string) error {
			if strings.HasSuffix(path, ".tmp") {
				return io.ErrClosedPipe
			}
			return os.Remove(path)
		}
		t.Cleanup(func() { removeFile = oldRemove })
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{partialFailCodec{}}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d") || !exists(t, dir, "log-2d.bad.tmp") || r.Sets[0].Failed != 2 || !strings.Contains(strings.Join(r.Sets[0].Errors, "\n"), "remove temporary") {
			t.Fatalf("cleanup failure: %+v", r)
		}
	})

	t.Run("published output remains accounted when plain removal fails", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		oldRemove := removeFile
		removeFile = func(path string) error {
			if strings.Contains(filepath.Base(path), ".retention-delete-") {
				return io.ErrClosedPipe
			}
			return os.Remove(path)
		}
		t.Cleanup(func() { removeFile = oldRemove })
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		compressedInfo, err := os.Stat(filepath.Join(dir, "log-2d.gz"))
		if err != nil {
			t.Fatal(err)
		}
		if !exists(t, dir, "log-2d") || r.Sets[0].Failed != 1 || r.Sets[0].Compressed != 1 || !r.Changed() || r.Sets[0].Totals.PlainFiles != 1 || r.Sets[0].Totals.CompressedFiles != 1 || r.Sets[0].BytesAfter != 20+compressedInfo.Size() {
			t.Fatalf("post-publication accounting: %+v", r)
		}
	})

	t.Run("stale temp directory is not removed", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "log-2d.gz.tmp"), 0o700); err != nil {
			t.Fatal(err)
		}
		r := Apply(context.Background(), Policy{Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		info, err := os.Stat(filepath.Join(dir, "log-2d.gz.tmp"))
		if err != nil || !info.IsDir() || r.Sets[0].Failed != 0 {
			t.Fatalf("temporary directory changed: info=%v err=%v report=%+v", info, err, r)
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
