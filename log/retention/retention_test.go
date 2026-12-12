package retention

import (
	"context"
	"errors"
	"fmt"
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
		return testNow.Add(-time.Duration(days) * 24 * time.Hour), true
	}}
}

func writeFile(t *testing.T, dir, name string, size int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("x", size)), 0o600); err != nil {
		t.Fatal(err)
	}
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
	t.Run("age", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-10d", 10)
		writeFile(t, dir, "log-2d", 20)
		r := Apply(context.Background(), Policy{MaxAge: 7 * 24 * time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-10d") || !exists(t, dir, "log-2d") || r.Sets[0].Deleted != 1 || r.Sets[0].DeletedBytes != 10 {
			t.Fatalf("age result: %+v", r)
		}
	})

	t.Run("shared size and foreign", func(t *testing.T) {
		a, b := t.TempDir(), t.TempDir()
		writeFile(t, a, "log-4d", 100)
		writeFile(t, b, "log-3d", 100)
		writeFile(t, a, "log-2d", 100)
		writeFile(t, b, "log-1d", 100)
		writeFile(t, a, "foreign", 500)
		r := Apply(context.Background(), Policy{MaxBytes: 200, Now: func() time.Time { return testNow }}, []FileSet{datedSet("a", a), datedSet("b", b)})
		if exists(t, a, "log-4d") || exists(t, b, "log-3d") || !exists(t, a, "log-2d") || !exists(t, b, "log-1d") || !exists(t, a, "foreign") {
			t.Fatalf("unexpected files after shared bound: %+v", r)
		}
		if r.Sets[0].Deleted != 1 || r.Sets[1].Deleted != 1 {
			t.Fatalf("deletions: %+v", r.Sets)
		}
	})

	t.Run("zero and totals", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 100)
		r := Apply(context.Background(), Policy{Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d") || r.Changed() || r.Sets[0].Totals.PlainFiles != 1 || r.Sets[0].Totals.PlainBytes != 100 || !r.Sets[0].Totals.Oldest.Equal(testNow.Add(-48*time.Hour)) {
			t.Fatalf("zero/totals: %+v", r)
		}
	})

	t.Run("keep newest", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-6d", 10)
		writeFile(t, dir, "log-5d", 10)
		r := Apply(context.Background(), Policy{MaxAge: 24 * time.Hour, MaxBytes: 1, KeepNewest: 1, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-6d") || !exists(t, dir, "log-5d") || !r.Sets[0].OverBudget {
			t.Fatalf("keep newest: %+v", r)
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
}
