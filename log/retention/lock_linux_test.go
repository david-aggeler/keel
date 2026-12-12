//go:build linux

package retention

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/david-aggeler/keel/lock"
)

func TestLockHelper(t *testing.T) {
	path := os.Getenv("KEEL_RETENTION_TEST_LOCK_PATH")
	passDir := os.Getenv("KEEL_RETENTION_TEST_PASS_DIR")
	if path == "" && passDir == "" {
		return
	}
	if path != "" {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := LockWriter(f); err != nil {
			t.Fatal(err)
		}
	} else {
		h, err := lock.Acquire(context.Background(), lock.Options{Dir: passDir, MaxWait: 0}, "retention", lock.Exclusive)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := h.Release(); err != nil {
				t.Errorf("release helper pass lock: %v", err)
			}
		}()
	}
	ready, done := os.Getenv("KEEL_RETENTION_TEST_READY"), os.Getenv("KEEL_RETENTION_TEST_DONE")
	if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(done); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("parent did not release helper")
}

func TestApplyHelper(t *testing.T) {
	dir := os.Getenv("KEEL_RETENTION_TEST_APPLY_DIR")
	if dir == "" {
		return
	}
	ready := os.Getenv("KEEL_RETENTION_TEST_READY")
	start := os.Getenv("KEEL_RETENTION_TEST_START")
	result := os.Getenv("KEEL_RETENTION_TEST_RESULT")
	if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !exists(t, filepath.Dir(start), filepath.Base(start)) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !exists(t, filepath.Dir(start), filepath.Base(start)) {
		t.Fatal("parent did not start helper")
	}
	p := Policy{CompressAfter: 12 * time.Hour, MaxBytes: 100, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}
	r := Apply(context.Background(), p, []FileSet{datedSet("daily", dir)})
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(result, b, 0o600); err != nil {
		t.Fatal(err)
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
		if !bytes.Equal(readFile(t, dir, "log-2d"), []byte(strings.Repeat("x", 20))) || exists(t, dir, "log-2d.gz") || r.Sets[0].Skipped != 1 {
			t.Fatalf("writer lock result: %+v", r)
		}
		if err := os.WriteFile(done, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		r = Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if exists(t, dir, "log-2d") || r.Sets[0].Deleted != 1 {
			t.Fatalf("post-lock pass: %+v", r)
		}
	})

	t.Run("pass", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		ready, done := filepath.Join(dir, "ready"), filepath.Join(dir, "done")
		cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelper$")
		cmd.Env = append(os.Environ(), "KEEL_RETENTION_TEST_PASS_DIR="+dir, "KEEL_RETENTION_TEST_READY="+ready, "KEEL_RETENTION_TEST_DONE="+done)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		deadline := time.Now().Add(2 * time.Second)
		for !exists(t, dir, "ready") && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !exists(t, dir, "ready") {
			t.Fatal("helper did not acquire pass lock")
		}
		started := time.Now()
		r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if time.Since(started) > time.Second || !bytes.Equal(readFile(t, dir, "log-2d"), []byte(strings.Repeat("x", 20))) || !r.Sets[0].DirSkipped {
			t.Fatalf("pass lock result: %+v", r)
		}
		if err := os.WriteFile(done, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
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
	start := filepath.Join(t.TempDir(), "start")
	var commands []*exec.Cmd
	var results []string
	for i := range 2 {
		control := t.TempDir()
		ready, result := filepath.Join(control, "ready"), filepath.Join(control, "result")
		cmd := exec.Command(os.Args[0], "-test.run=^TestApplyHelper$")
		cmd.Env = append(os.Environ(), "KEEL_RETENTION_TEST_APPLY_DIR="+concurrent, "KEEL_RETENTION_TEST_READY="+ready, "KEEL_RETENTION_TEST_START="+start, "KEEL_RETENTION_TEST_RESULT="+result)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		commands = append(commands, cmd)
		results = append(results, result)
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		deadline := time.Now().Add(2 * time.Second)
		for !exists(t, control, "ready") && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !exists(t, control, "ready") {
			t.Fatalf("helper %d did not become ready", i)
		}
	}
	if err := os.WriteFile(start, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for i, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper %d: %v", i, err)
		}
		var r Report
		b, err := os.ReadFile(results[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		if r.Sets[0].Failed != 0 {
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

func TestSpecialMatchedFileIsIgnored(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "log-2d"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
	info, err := os.Lstat(filepath.Join(dir, "log-2d"))
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 || r.Sets[0].BytesBefore != 0 || r.Changed() {
		t.Fatalf("special file changed: info=%v err=%v report=%+v", info, err, r)
	}
}
