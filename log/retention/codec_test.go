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

type appendingCodec struct{ appendSource func() }

func (appendingCodec) Suffix() string { return ".gz" }
func (c appendingCodec) NewWriter(w io.Writer) (io.WriteCloser, error) {
	return &appendingWriter{Writer: w, appendSource: c.appendSource}, nil
}

type appendingWriter struct {
	io.Writer
	appendSource func()
}

func (w *appendingWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if w.appendSource != nil {
		w.appendSource()
		w.appendSource = nil
	}
	return n, err
}

func (*appendingWriter) Close() error { return nil }

// DHF-TEST: keel/requirement-199 keel/ac-916
func TestApplyCompressionChangedSource(t *testing.T) {
	for _, phase := range []string{"during encoding", "after publication"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "a.log")
			if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			appendSource := func() {
				f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, writeErr := f.WriteString(" appended")
				closeErr := f.Close()
				if writeErr != nil || closeErr != nil {
					t.Fatalf("append: write=%v close=%v", writeErr, closeErr)
				}
			}
			var codec Codec = appendingCodec{appendSource: appendSource}
			if phase == "after publication" {
				codec = Gzip()
				oldRename := renameFile
				renameFile = func(from, to string) error {
					if err := os.Rename(from, to); err != nil {
						return err
					}
					appendSource()
					return nil
				}
				t.Cleanup(func() { renameFile = oldRename })
			}
			set := FileSet{Name: "daily", Dir: dir, Match: func(name string) (time.Time, bool) {
				return testNow.Add(-48 * time.Hour), name == "a.log"
			}}
			policy := Policy{CompressAfter: time.Hour, MaxBytes: 1, Codecs: []Codec{codec}, Now: func() time.Time { return testNow }}
			r := Apply(context.Background(), policy, []FileSet{set})
			if !exists(t, dir, "a.log") || exists(t, dir, "a.log.gz") || exists(t, dir, "a.log.gz.tmp") || r.Sets[0].Failed != 1 || len(r.Sets[0].CompressedFiles) != 0 || !strings.Contains(strings.Join(r.Sets[0].Errors, "\n"), "a.log") {
				t.Fatalf("changed source: %+v", r)
			}
			if got := string(readFile(t, dir, "a.log")); got != "original appended" {
				t.Fatalf("source content = %q", got)
			}
			// Restore publication before retrying with an ordinary codec.
			renameFile = os.Rename
			policy.Codecs = []Codec{Gzip()}
			policy.MaxBytes = 0
			r = Apply(context.Background(), policy, []FileSet{set})
			if exists(t, dir, "a.log") || exists(t, dir, "a.log.gz.tmp") || r.Sets[0].Failed != 0 || len(r.Sets[0].CompressedFiles) != 1 {
				t.Fatalf("retry: %+v", r)
			}
			zr, err := gzip.NewReader(bytes.NewReader(readFile(t, dir, "a.log.gz")))
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(zr)
			closeErr := zr.Close()
			if err != nil || closeErr != nil || string(got) != "original appended" {
				t.Fatalf("retry content=%q read=%v close=%v", got, err, closeErr)
			}
		})
	}
}

// DHF-TEST: keel/requirement-199
// DHF-TEST: keel/ac-917
func TestApplyCompressionSourceDisappearsBeforeUnlinkCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	original := []byte("original payload")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	oldRename := renameFile
	renameFile = func(from, to string) error {
		if err := os.Rename(from, to); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	t.Cleanup(func() { renameFile = oldRename })
	set := FileSet{Name: "daily", Dir: dir, Match: func(name string) (time.Time, bool) {
		return testNow.Add(-48 * time.Hour), name == "a.log"
	}}
	r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{set})
	if exists(t, dir, "a.log") || !exists(t, dir, "a.log.gz") || exists(t, dir, "a.log.gz.tmp") || len(r.Sets[0].CompressedFiles) != 1 || r.Sets[0].Failed != 0 {
		t.Fatalf("source disappeared before unlink check: %+v", r)
	}
	zr, err := gzip.NewReader(bytes.NewReader(readFile(t, dir, "a.log.gz")))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(zr)
	closeErr := zr.Close()
	if err != nil || closeErr != nil || !bytes.Equal(got, original) {
		t.Fatalf("archive content=%q read=%v close=%v", got, err, closeErr)
	}
}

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
	t.Run("zero-stamp files keep their age across passes", func(t *testing.T) {
		dir := t.TempDir()
		oldTime := testNow.Add(-48 * time.Hour).Truncate(time.Second)
		newTime := testNow.Add(-2 * time.Hour).Truncate(time.Second)
		for name, stamp := range map[string]time.Time{"a.log": oldTime, "b.log": newTime} {
			writeFile(t, dir, name, 10)
			if err := os.Chtimes(filepath.Join(dir, name), stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
		set := FileSet{Name: "zero-stamp", Dir: dir, Match: func(name string) (time.Time, bool) {
			return time.Time{}, name == "a.log" || name == "b.log"
		}}

		first := Apply(context.Background(), Policy{CompressAfter: 24 * time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{set})
		archiveInfo, err := os.Stat(filepath.Join(dir, "a.log.gz"))
		if err != nil {
			t.Fatal(err)
		}
		if !archiveInfo.ModTime().Truncate(time.Second).Equal(oldTime) || exists(t, dir, "a.log") || len(first.Sets[0].CompressedFiles) != 1 {
			t.Fatalf("first pass: archive mtime=%s want=%s report=%+v", archiveInfo.ModTime(), oldTime, first)
		}

		second := Apply(context.Background(), Policy{KeepNewest: 1, CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{set})
		if !exists(t, dir, "b.log") || exists(t, dir, "b.log.gz") || len(second.Sets[0].CompressedFiles) != 0 {
			t.Fatalf("second pass did not protect newest plain file: %+v", second)
		}

		third := Apply(context.Background(), Policy{MaxAge: 24 * time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{set})
		if exists(t, dir, "a.log.gz") || !exists(t, dir, "b.log") || len(third.Sets[0].DeletedFiles) != 1 {
			t.Fatalf("age pass did not delete old archive only: %+v", third)
		}
	})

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
		if exists(t, dir, "log-2d") || !exists(t, dir, "log-2d.gz") || exists(t, dir, "log-2d.gz.tmp") || !exists(t, dir, "log-0d") || exists(t, dir, "log-0d.gz") || len(r.Sets[0].CompressedFiles) != 1 || r.Sets[0].BytesBefore != int64(len(original)+10) || r.Sets[0].BytesAfter != 10+compressedInfo.Size() {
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
		if err != nil || !bytes.Equal(got, []byte("plain")) || exists(t, dir, "log-2d") || exists(t, dir, "log-2d.gz.tmp") || r.Sets[0].Failed != 0 || len(r.Sets[0].CompressedFiles) != 1 {
			t.Fatalf("atomic publication: got=%q err=%v report=%+v", got, err, r)
		}
	})

	t.Run("missing destination is published by atomic rename", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		oldRename := renameFile
		renames := 0
		renameFile = func(oldPath, newPath string) error {
			if newPath == filepath.Join(dir, "log-2d.gz") {
				renames++
			}
			return os.Rename(oldPath, newPath)
		}
		t.Cleanup(func() { renameFile = oldRename })
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if renames != 1 || len(r.Sets[0].CompressedFiles) != 1 || r.Sets[0].Failed != 0 {
			t.Fatalf("atomic rename count=%d report=%+v", renames, r)
		}
	})

	t.Run("source disappearing after publication is handled", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		oldRemove := removeFile
		removeFile = func(path string) error {
			if filepath.Base(path) == "log-2d" {
				_ = os.Remove(path)
				return os.ErrNotExist
			}
			return os.Remove(path)
		}
		t.Cleanup(func() { removeFile = oldRemove })
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-2d") || !exists(t, dir, "log-2d.gz") || r.Sets[0].Failed != 0 || len(r.Sets[0].CompressedFiles) != 1 {
			t.Fatalf("source disappeared after publication: %+v", r)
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
		if !bytes.Equal(readFile(t, dir, "young.log"), original) || exists(t, dir, "young.log.gz") || len(r.Sets[0].CompressedFiles) != 0 {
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
		if !bytes.Equal(got, original) || exists(t, dir, "log-2d") || exists(t, dir, "log-2d.gz.tmp") || len(r.Sets[0].CompressedFiles) != 1 {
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
		if r.Sets[0].Totals.CompressedCount != 1 {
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

	t.Run("modification-time failure preserves plain file", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		oldChtimes := chtimesFile
		chtimesFile = func(string, time.Time, time.Time) error { return io.ErrClosedPipe }
		t.Cleanup(func() { chtimesFile = oldChtimes })
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d") || exists(t, dir, "log-2d.gz.tmp") || exists(t, dir, "log-2d.gz") || r.Sets[0].Failed != 1 || !strings.Contains(strings.Join(r.Sets[0].Errors, "\n"), "preserve modification time") {
			t.Fatalf("failed modification-time preservation: %+v", r)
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
			if filepath.Base(path) == "log-2d" {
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
		if !exists(t, dir, "log-2d") || r.Sets[0].Failed != 1 || len(r.Sets[0].CompressedFiles) != 1 || !r.Changed() || r.Sets[0].Totals.PlainCount != 1 || r.Sets[0].Totals.CompressedCount != 1 || r.Sets[0].BytesAfter != 20+compressedInfo.Size() {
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
		if !isKeelPackage(pkg) {
			t.Fatalf("external dependency %q", pkg)
		}
	}
	if isKeelPackage("github.com/david-aggeler/keel-extra/log") {
		t.Fatal("lookalike module prefix accepted")
	}
}

func isKeelPackage(pkg string) bool {
	const module = "github.com/david-aggeler/keel"
	return pkg == module || strings.HasPrefix(pkg, module+"/")
}
