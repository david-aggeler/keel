//go:build linux

package retention

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/david-aggeler/keel/lock"
)

func TestLockHelper(t *testing.T) {
	path := os.Getenv("KEEL_RETENTION_TEST_LOCK_PATH")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := LockWriter(f); err != nil {
		t.Fatal(err)
	}
	ready, done := os.Getenv("KEEL_RETENTION_TEST_READY"), os.Getenv("KEEL_RETENTION_TEST_DONE")
	if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(done); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// DHF-TEST: keel/requirement-199
func TestHeldWriterAndPassLocksAreSkipped(t *testing.T) {
	t.Run("writer", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		ready, done := filepath.Join(dir, "ready"), filepath.Join(dir, "done")
		cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelper$")
		cmd.Env = append(os.Environ(), "KEEL_RETENTION_TEST_LOCK_PATH="+filepath.Join(dir, "log-2d"), "KEEL_RETENTION_TEST_READY="+ready, "KEEL_RETENTION_TEST_DONE="+done)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for !exists(t, dir, "ready") && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !exists(t, dir, "ready") {
			t.Fatal("helper did not acquire writer lock")
		}
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, CompressAfter: time.Hour, MaxBytes: 1, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !exists(t, dir, "log-2d") || exists(t, dir, "log-2d.gz") || r.Sets[0].Skipped != 1 {
			t.Fatalf("writer lock result: %+v", r)
		}
		if err := os.WriteFile(done, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("pass", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		h, err := lock.Acquire(context.Background(), lock.Options{Dir: dir, MaxWait: 0}, "retention", lock.Exclusive)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Release(); err != nil {
				t.Errorf("release pass lock: %v", err)
			}
		})
		started := time.Now()
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if time.Since(started) > time.Second || !exists(t, dir, "log-2d") || !r.Sets[0].DirSkipped {
			t.Fatalf("pass lock result: %+v", r)
		}
	})
}

// DHF-TEST: keel/requirement-199
func TestConcurrentPassesReachSinglePassState(t *testing.T) {
	concurrent, single := t.TempDir(), t.TempDir()
	for _, dir := range []string{concurrent, single} {
		writeFile(t, dir, "log-3d", 100)
		writeFile(t, dir, "log-2d", 100)
		writeFile(t, dir, "log-1d", 100)
	}
	p := Policy{CompressAfter: 12 * time.Hour, MaxBytes: 100, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}
	start := make(chan struct{})
	reports := make(chan Report, 2)
	for range 2 {
		go func() { <-start; reports <- Apply(context.Background(), p, []FileSet{datedSet("daily", concurrent)}) }()
	}
	close(start)
	for range 2 {
		if r := <-reports; r.Sets[0].Failed != 0 {
			t.Fatalf("concurrent pass failed: %+v", r)
		}
	}
	if r := Apply(context.Background(), p, []FileSet{datedSet("daily", single)}); r.Sets[0].Failed != 0 {
		t.Fatalf("single pass failed: %+v", r)
	}
	for _, name := range []string{"log-3d", "log-3d.gz", "log-2d", "log-2d.gz", "log-1d", "log-1d.gz"} {
		concurrentData, concurrentErr := os.ReadFile(filepath.Join(concurrent, name))
		singleData, singleErr := os.ReadFile(filepath.Join(single, name))
		if os.IsNotExist(concurrentErr) && os.IsNotExist(singleErr) {
			continue
		}
		if concurrentErr != nil || singleErr != nil || !bytes.Equal(concurrentData, singleData) {
			t.Fatalf("%s differs: concurrent=%v single=%v", name, concurrentErr, singleErr)
		}
	}
}
