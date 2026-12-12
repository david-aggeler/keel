package retention

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func datedSet(name, dir string) FileSet {
	return FileSet{Name: name, Dir: dir, Match: func(name string) (time.Time, bool) {
		var days int
		if _, err := fmt.Sscanf(name, "log-%dd", &days); err != nil {
			return time.Time{}, false
		}
		if name != fmt.Sprintf("log-%dd", days) {
			return time.Time{}, false
		}
		return testNow.Add(-time.Duration(days) * 24 * time.Hour), true
	}}
}

func writeFile(t *testing.T, dir, name string, size int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("x", size)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func exists(t *testing.T, dir, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

// DHF-TEST: keel/requirement-197
func TestApplyAgeSizeForeignZeroKeepNewestAndTotals(t *testing.T) {
	t.Run("empty directory is rejected without touching cwd", func(t *testing.T) {
		name := "log-99d"
		writeFile(t, ".", name, 10)
		t.Cleanup(func() { _ = os.Remove(name) })
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", "")})
		if !exists(t, ".", name) || r.Sets[0].Failed != 1 || !strings.Contains(strings.Join(r.Sets[0].Errors, "\n"), "directory must not be empty") {
			t.Fatalf("empty directory: %+v", r)
		}
	})

	t.Run("age", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-10d", 10)
		want := []byte("retained content")
		if err := os.WriteFile(filepath.Join(dir, "log-2d"), want, 0o600); err != nil {
			t.Fatal(err)
		}
		r := Apply(context.Background(), Policy{MaxAge: 7 * 24 * time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-10d") || !bytes.Equal(readFile(t, dir, "log-2d"), want) || r.Sets[0].Deleted != 1 || r.Sets[0].DeletedBytes != 10 {
			t.Fatalf("age result: %+v", r)
		}
	})

	t.Run("shared size and foreign", func(t *testing.T) {
		a, b := t.TempDir(), t.TempDir()
		writeFile(t, a, "log-4d", 100)
		writeFile(t, b, "log-3d", 100)
		writeFile(t, a, "log-2d", 100)
		writeFile(t, b, "log-1d", 100)
		foreign := []byte(strings.Repeat("foreign", 80))
		if err := os.WriteFile(filepath.Join(a, "foreign"), foreign, 0o600); err != nil {
			t.Fatal(err)
		}
		r := Apply(context.Background(), Policy{MaxBytes: 200, Now: func() time.Time { return testNow }}, []FileSet{datedSet("a", a), datedSet("b", b)})
		if exists(t, a, "log-4d") || exists(t, b, "log-3d") || !exists(t, a, "log-2d") || !exists(t, b, "log-1d") || !exists(t, a, "foreign") {
			t.Fatalf("unexpected files after shared bound: %+v", r)
		}
		if r.Sets[0].Deleted != 1 || r.Sets[1].Deleted != 1 {
			t.Fatalf("deletions: %+v", r.Sets)
		}
		if got := readFile(t, a, "foreign"); !bytes.Equal(got, foreign) {
			t.Fatalf("foreign file changed: got %q", got)
		}
	})

	t.Run("foreign survives every pressure unchanged", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "svc-3d", 100)
		writeFile(t, dir, "svc-2d", 100)
		foreign := []byte(strings.Repeat("foreign", 100))
		if err := os.WriteFile(filepath.Join(dir, "svc2-30d"), foreign, 0o600); err != nil {
			t.Fatal(err)
		}
		set := FileSet{Name: "svc", Dir: dir, Match: func(name string) (time.Time, bool) {
			var days int
			if _, err := fmt.Sscanf(name, "svc-%dd", &days); err != nil || name != fmt.Sprintf("svc-%dd", days) {
				return time.Time{}, false
			}
			return testNow.Add(-time.Duration(days) * 24 * time.Hour), true
		}}
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, MaxBytes: 1, CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{set})
		if !bytes.Equal(readFile(t, dir, "svc2-30d"), foreign) || r.Sets[0].BytesBefore != 200 || r.Sets[0].Totals.PlainBytes+r.Sets[0].Totals.CompressedBytes != 0 {
			t.Fatalf("foreign pressure result: %+v", r)
		}
	})

	t.Run("zero and totals", func(t *testing.T) {
		dir := t.TempDir()
		want := []byte(strings.Repeat("unchanged", 20))
		if err := os.WriteFile(filepath.Join(dir, "log-2d"), want, 0o600); err != nil {
			t.Fatal(err)
		}
		r := Apply(context.Background(), Policy{Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !bytes.Equal(readFile(t, dir, "log-2d"), want) || r.Changed() || r.Sets[0].Deleted != 0 || r.Sets[0].Compressed != 0 || r.Sets[0].Totals.PlainFiles != 1 || r.Sets[0].Totals.PlainBytes != int64(len(want)) || !r.Sets[0].Totals.Oldest.Equal(testNow.Add(-48*time.Hour)) {
			t.Fatalf("zero/totals: %+v", r)
		}
	})

	t.Run("keep newest", func(t *testing.T) {
		a, b := t.TempDir(), t.TempDir()
		for _, dir := range []string{a, b} {
			writeFile(t, dir, "log-6d", 10)
			if err := os.WriteFile(filepath.Join(dir, "log-5d"), []byte("newest"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		r := Apply(context.Background(), Policy{MaxAge: 24 * time.Hour, MaxBytes: 1, CompressAfter: time.Hour, KeepNewest: 1, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("a", a), datedSet("b", b)})
		if exists(t, a, "log-6d") || exists(t, b, "log-6d") || !bytes.Equal(readFile(t, a, "log-5d"), []byte("newest")) || !bytes.Equal(readFile(t, b, "log-5d"), []byte("newest")) || exists(t, a, "log-5d.gz") || exists(t, b, "log-5d.gz") || !r.Sets[0].OverBudget || !r.Sets[1].OverBudget {
			t.Fatalf("keep newest: %+v", r)
		}
	})

	t.Run("no-op totals distinguish plain and compressed", func(t *testing.T) {
		dir := t.TempDir()
		for name, size := range map[string]int{"log-41d": 100, "log-40d": 50, "log-39d.gz": 10, "log-38d.gz": 20, "log-37d.gz": 30} {
			writeFile(t, dir, name, size)
		}
		r := Apply(context.Background(), Policy{Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		totals := r.Sets[0].Totals
		if r.Changed() || totals.PlainFiles != 2 || totals.PlainBytes != 150 || totals.CompressedFiles != 3 || totals.CompressedBytes != 60 || !totals.Oldest.Equal(testNow.Add(-41*24*time.Hour)) {
			t.Fatalf("totals: %+v", r)
		}
	})

	t.Run("failure continues", func(t *testing.T) {
		a, b := t.TempDir(), t.TempDir()
		writeFile(t, a, "log-2d", 10)
		writeFile(t, b, "log-2d", 10)
		oldRemove := removeFile
		removeFile = func(path string) error {
			if strings.HasPrefix(path, a) {
				return errors.New("read-only test directory")
			}
			return os.Remove(path)
		}
		t.Cleanup(func() { removeFile = oldRemove })
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("a", a), datedSet("b", b)})
		if !exists(t, a, "log-2d") || exists(t, b, "log-2d") || r.Sets[0].Failed != 1 || len(r.Sets[0].Errors) != 1 || r.Sets[1].Deleted != 1 {
			t.Fatalf("failure continuation: %+v", r)
		}
	})

	t.Run("disappeared file is handled", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-3d", 10)
		writeFile(t, dir, "log-2d", 10)
		oldHook := beforeFileOperation
		removed := false
		beforeFileOperation = func(path string) {
			if !removed && strings.HasSuffix(path, "log-3d") {
				removed = true
				_ = os.Remove(path)
			}
		}
		t.Cleanup(func() { beforeFileOperation = oldHook })
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if r.Sets[0].Failed != 0 || r.Sets[0].Deleted != 1 || exists(t, dir, "log-2d") {
			t.Fatalf("disappeared file: %+v", r)
		}
	})

	t.Run("disappeared while directory entry is inspected is handled", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		oldReadDir := readDirectory
		readDirectory = func(path string) ([]os.DirEntry, error) {
			entries, err := os.ReadDir(path)
			if err == nil {
				_ = os.Remove(filepath.Join(path, "log-2d"))
			}
			return entries, err
		}
		t.Cleanup(func() { readDirectory = oldReadDir })
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if r.Sets[0].Failed != 0 || r.Sets[0].Deleted != 0 {
			t.Fatalf("directory-entry disappearance: %+v", r)
		}
	})

	t.Run("replacement after scan is preserved and recounted", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		oldHook := beforeFileOperation
		replaced := false
		beforeFileOperation = func(path string) {
			if replaced || filepath.Base(path) != "log-2d" {
				return
			}
			replaced = true
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Repeat("n", 30)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { beforeFileOperation = oldHook })
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !bytes.Equal(readFile(t, dir, "log-2d"), []byte(strings.Repeat("n", 30))) || r.Sets[0].Deleted != 0 || r.Sets[0].Failed != 0 || r.Sets[0].BytesAfter != 30 {
			t.Fatalf("replacement after scan: %+v", r)
		}
	})

	t.Run("disappeared oldest file does not evict a newer file for size", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-3d", 10)
		writeFile(t, dir, "log-2d", 10)
		oldHook := beforeFileOperation
		removed := false
		beforeFileOperation = func(path string) {
			if !removed && strings.HasSuffix(path, "log-3d") {
				removed = true
				_ = os.Remove(path)
			}
		}
		t.Cleanup(func() { beforeFileOperation = oldHook })
		r := Apply(context.Background(), Policy{MaxBytes: 10, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d") || r.Sets[0].Deleted != 0 || r.Sets[0].Failed != 0 || r.Sets[0].OverBudget {
			t.Fatalf("disappeared size candidate: %+v", r)
		}
	})

	t.Run("size enforcement uses current locked sizes", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-3d", 10)
		writeFile(t, dir, "log-2d", 10)
		oldHook := beforeFileOperation
		grown := false
		beforeFileOperation = func(path string) {
			if grown || filepath.Base(path) != "log-3d" {
				return
			}
			grown = true
			if err := os.WriteFile(path, []byte(strings.Repeat("g", 30)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { beforeFileOperation = oldHook })
		r := Apply(context.Background(), Policy{MaxBytes: 10, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-3d") || !exists(t, dir, "log-2d") || r.Sets[0].Deleted != 1 || r.Sets[0].BytesAfter != 10 || r.Sets[0].OverBudget {
			t.Fatalf("current size enforcement: %+v", r)
		}
	})

	t.Run("isolated file is restored when validation fails", func(t *testing.T) {
		dir := t.TempDir()
		want := []byte("restore me")
		if err := os.WriteFile(filepath.Join(dir, "log-2d"), want, 0o600); err != nil {
			t.Fatal(err)
		}
		oldStat := statFile
		failed := false
		statFile = func(path string) (os.FileInfo, error) {
			if !failed && strings.Contains(filepath.Base(path), ".retention-delete-") {
				failed = true
				return nil, errors.New("injected tomb stat failure")
			}
			return os.Stat(path)
		}
		t.Cleanup(func() { statFile = oldStat })
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !bytes.Equal(readFile(t, dir, "log-2d"), want) || r.Sets[0].Failed == 0 {
			t.Fatalf("failed validation restoration: %+v", r)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.Contains(entry.Name(), ".retention-delete-") {
				t.Fatalf("stranded removal artifact: %v", entries)
			}
		}
	})

	t.Run("failed removal never restores over a recreated pathname", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		oldRemove := removeFile
		injected := false
		removeFile = func(path string) error {
			if !injected && strings.Contains(filepath.Base(path), ".retention-delete-") {
				injected = true
				if err := os.WriteFile(filepath.Join(dir, "log-2d"), []byte("new writer"), 0o600); err != nil {
					t.Fatal(err)
				}
				return errors.New("injected removal failure")
			}
			return os.Remove(path)
		}
		t.Cleanup(func() { removeFile = oldRemove })
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !bytes.Equal(readFile(t, dir, "log-2d"), []byte("new writer")) || r.Sets[0].Failed == 0 || r.Sets[0].BytesAfter != int64(len("new writer")) {
			t.Fatalf("recreated pathname restoration: %+v", r)
		}
	})

	t.Run("second stale temporary directory read failure is reported", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d.gz.tmp", 10)
		oldReadDir := readDirectory
		reads := 0
		readDirectory = func(path string) ([]os.DirEntry, error) {
			reads++
			if reads == 2 {
				return nil, errors.New("injected second read failure")
			}
			return os.ReadDir(path)
		}
		t.Cleanup(func() { readDirectory = oldReadDir })
		r := Apply(context.Background(), Policy{Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if r.Sets[0].Failed != 1 || !strings.Contains(strings.Join(r.Sets[0].Errors, "\n"), "read directory again") {
			t.Fatalf("second stale temporary directory read: %+v", r)
		}
	})

	t.Run("canceled context stops before operation", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := Apply(ctx, Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !r.Incomplete || !exists(t, dir, "log-2d") {
			t.Fatalf("canceled pass: %+v", r)
		}
	})

	t.Run("cancellation stops directory scan before the next file operation", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		writeFile(t, dir, "log-3d", 10)
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		set := FileSet{Name: "daily", Dir: dir, Match: func(name string) (time.Time, bool) {
			calls++
			cancel()
			return testNow.Add(-48 * time.Hour), true
		}}
		r := Apply(ctx, Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{set})
		if !r.Incomplete || calls != 1 || !exists(t, dir, "log-2d") || !exists(t, dir, "log-3d") {
			t.Fatalf("canceled scan: calls=%d report=%+v", calls, r)
		}
	})

	t.Run("cancellation after scan prevents another stale temporary scan", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d.gz.tmp", 10)
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		set := FileSet{Name: "daily", Dir: dir, Match: func(string) (time.Time, bool) {
			calls++
			if calls == 2 {
				cancel()
			}
			return testNow.Add(-48 * time.Hour), true
		}}
		oldReadDir := readDirectory
		reads := 0
		readDirectory = func(name string) ([]os.DirEntry, error) {
			reads++
			return os.ReadDir(name)
		}
		t.Cleanup(func() { readDirectory = oldReadDir })
		r := Apply(ctx, Policy{Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{set})
		if !r.Incomplete || reads != 1 || !exists(t, dir, "log-2d.gz.tmp") {
			t.Fatalf("post-scan cancellation: reads=%d report=%+v", reads, r)
		}
	})

	t.Run("overlapping sets count and mutate a path once", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("first", dir), datedSet("second", dir)})
		if exists(t, dir, "log-2d") || r.Sets[0].BytesBefore+r.Sets[1].BytesBefore != 10 || r.Sets[0].Deleted+r.Sets[1].Deleted != 1 || r.Sets[0].Failed+r.Sets[1].Failed != 0 {
			t.Fatalf("overlap result: %+v", r)
		}
	})

	t.Run("directory aliases share one pass lock", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		alias := dir + string(os.PathSeparator) + "."
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("first", dir), datedSet("second", alias)})
		if exists(t, dir, "log-2d") || r.Sets[0].DirSkipped || r.Sets[1].DirSkipped || r.Sets[0].Failed+r.Sets[1].Failed != 0 {
			t.Fatalf("directory aliases: %+v", r)
		}
	})

	t.Run("byte budget cannot wrap", func(t *testing.T) {
		total := sumEntryBytes([]*entry{{size: math.MaxInt64}, {size: 1}, {size: math.MaxInt64, removed: true}})
		if !total.above(math.MaxInt64) {
			t.Fatal("MaxInt64 + 1 did not exceed MaxInt64")
		}
		total.sub(1)
		if total.above(math.MaxInt64) {
			t.Fatal("MaxInt64 + 1 - 1 still exceeded MaxInt64")
		}
		if got := addBytes(math.MaxInt64, 1); got != math.MaxInt64 {
			t.Fatalf("saturated report bytes = %d", got)
		}
		if got := addBytes(20, 22); got != 42 {
			t.Fatalf("ordinary report bytes = %d", got)
		}
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 1)
		report := SetReport{DeletedBytes: 1}
		if !remove(&report, &entry{path: filepath.Join(dir, "log-2d"), name: "log-2d", size: math.MaxInt64}) || report.DeletedBytes != math.MaxInt64 {
			t.Fatalf("deleted bytes did not saturate: %+v", report)
		}
		byDir := (Report{Sets: []SetReport{{Dir: "logs", DeletedBytes: math.MaxInt64, BytesBefore: math.MaxInt64, BytesAfter: math.MaxInt64, Totals: Totals{PlainBytes: math.MaxInt64, CompressedBytes: math.MaxInt64}}, {Dir: "logs", DeletedBytes: 1, BytesBefore: 1, BytesAfter: 1, Totals: Totals{PlainBytes: 1, CompressedBytes: 1}}}}).ByDir()["logs"]
		if byDir.DeletedBytes != math.MaxInt64 || byDir.BytesBefore != math.MaxInt64 || byDir.BytesAfter != math.MaxInt64 || byDir.Totals.PlainBytes != math.MaxInt64 || byDir.Totals.CompressedBytes != math.MaxInt64 {
			t.Fatalf("ByDir byte counters wrapped: %+v", byDir)
		}
	})

	t.Run("removed stale temporary is absent from totals", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d.gz.tmp", 10)
		set := FileSet{Name: "daily", Dir: dir, Match: func(name string) (time.Time, bool) {
			return testNow.Add(-48 * time.Hour), strings.HasPrefix(name, "log-2d")
		}}
		r := Apply(context.Background(), Policy{Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{set})
		if exists(t, dir, "log-2d.gz.tmp") || !r.Changed() || r.Sets[0].BytesBefore != 10 || r.Sets[0].BytesAfter != 0 || r.Sets[0].Totals.PlainFiles+r.Sets[0].Totals.CompressedFiles != 0 {
			t.Fatalf("stale temporary totals: %+v", r)
		}
	})

	t.Run("matcher is evaluated once per directory entry", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 10)
		calls := 0
		set := FileSet{Name: "daily", Dir: dir, Match: func(name string) (time.Time, bool) {
			if name == "log-2d" {
				calls++
			}
			return testNow.Add(-48 * time.Hour), name == "log-2d"
		}}
		r := Apply(context.Background(), Policy{}, []FileSet{set})
		if calls != 1 || r.Sets[0].Totals.PlainFiles != 1 {
			t.Fatalf("matcher calls=%d report=%+v", calls, r)
		}
	})

	t.Run("pass lock release failure is reported", func(t *testing.T) {
		dir := t.TempDir()
		oldAcquire := acquireDirectoryPassLock
		acquireDirectoryPassLock = func(context.Context, string) (passHandle, error) {
			return failingPassHandle{}, nil
		}
		t.Cleanup(func() { acquireDirectoryPassLock = oldAcquire })
		r := Apply(context.Background(), Policy{}, []FileSet{datedSet("daily", dir)})
		if r.Sets[0].Failed != 1 || !strings.Contains(strings.Join(r.Sets[0].Errors, "\n"), "release directory lock") {
			t.Fatalf("release failure: %+v", r)
		}
	})
}

type failingPassHandle struct{}

func (failingPassHandle) Release() error { return errors.New("release failed") }
