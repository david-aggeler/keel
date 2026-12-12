//go:build linux

package retention

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/david-aggeler/keel/lock"
)

type blockingGzipCodec struct {
	ready   string
	release string
}

func (c blockingGzipCodec) Suffix() string { return ".gz" }

func (c blockingGzipCodec) NewWriter(w io.Writer) (io.WriteCloser, error) {
	owner, err := os.OpenFile(c.ready, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		_ = owner.Close()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(c.release); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	return gzip.NewWriter(w), nil
}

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
	codec := Codec(Gzip())
	if blockReady := os.Getenv("KEEL_RETENTION_TEST_BLOCK_READY"); blockReady != "" {
		codec = blockingGzipCodec{ready: blockReady, release: os.Getenv("KEEL_RETENTION_TEST_BLOCK_RELEASE")}
	}
	p := Policy{CompressAfter: 12 * time.Hour, MaxBytes: 100, Codecs: []Codec{codec}, Now: func() time.Time { return testNow }}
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

	t.Run("compression destination writer", func(t *testing.T) {
		dir := t.TempDir()
		plain := []byte("plain source")
		destination := []byte("active compressed destination")
		if err := os.WriteFile(filepath.Join(dir, "log-2d"), plain, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "log-2d.gz"), destination, 0o600); err != nil {
			t.Fatal(err)
		}
		ready, done := filepath.Join(dir, "ready-destination"), filepath.Join(dir, "done-destination")
		cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelper$")
		cmd.Env = append(os.Environ(), "KEEL_RETENTION_TEST_LOCK_PATH="+filepath.Join(dir, "log-2d.gz"), "KEEL_RETENTION_TEST_READY="+ready, "KEEL_RETENTION_TEST_DONE="+done)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		deadline := time.Now().Add(2 * time.Second)
		for !exists(t, dir, filepath.Base(ready)) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !exists(t, dir, filepath.Base(ready)) {
			t.Fatal("helper did not acquire destination writer lock")
		}
		r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !bytes.Equal(readFile(t, dir, "log-2d"), plain) || !bytes.Equal(readFile(t, dir, "log-2d.gz"), destination) || exists(t, dir, "log-2d.gz.tmp") || r.Sets[0].Skipped != 1 {
			t.Fatalf("destination writer lock result: %+v", r)
		}
		if err := os.WriteFile(done, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("stale temporary writer", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "log-2d.gz.tmp")
		if err := os.WriteFile(path, []byte("active temporary"), 0o600); err != nil {
			t.Fatal(err)
		}
		ready, done := filepath.Join(dir, "ready-temp"), filepath.Join(dir, "done-temp")
		cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelper$")
		cmd.Env = append(os.Environ(), "KEEL_RETENTION_TEST_LOCK_PATH="+path, "KEEL_RETENTION_TEST_READY="+ready, "KEEL_RETENTION_TEST_DONE="+done)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		deadline := time.Now().Add(2 * time.Second)
		for !exists(t, dir, filepath.Base(ready)) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !exists(t, dir, filepath.Base(ready)) {
			t.Fatal("helper did not acquire stale temporary writer lock")
		}
		r := Apply(context.Background(), Policy{Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
		if !bytes.Equal(readFile(t, dir, "log-2d.gz.tmp"), []byte("active temporary")) || r.Sets[0].Skipped != 1 || r.Changed() {
			t.Fatalf("stale temporary writer lock: %+v", r)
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
		unlocked := t.TempDir()
		writeFile(t, dir, "log-2d", 20)
		writeFile(t, unlocked, "log-1d", 20)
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
		r := Apply(context.Background(), Policy{MaxBytes: 20, Now: func() time.Time { return testNow }}, []FileSet{datedSet("locked", dir), datedSet("unlocked", unlocked)})
		if time.Since(started) > time.Second || !bytes.Equal(readFile(t, dir, "log-2d"), []byte(strings.Repeat("x", 20))) || exists(t, unlocked, "log-1d") || !r.Sets[0].DirSkipped || r.Sets[0].BytesBefore != 20 || r.Sets[0].OverBudget || r.Sets[1].OverBudget {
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

func TestDirectorySymlinkSwitchCannotEscapeAcquiredLock(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	if err := os.Mkdir(a, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(b, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, a, "log-2d", 10)
	writeFile(t, b, "log-2d", 10)
	alias := filepath.Join(root, "current")
	if err := os.Symlink(a, alias); err != nil {
		t.Fatal(err)
	}
	oldAcquire := acquireDirectoryPassLock
	acquireDirectoryPassLock = func(ctx context.Context, dir string) (passHandle, error) {
		h, err := acquirePassLock(ctx, dir)
		if err != nil {
			return nil, err
		}
		if err := os.Remove(alias); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(b, alias); err != nil {
			t.Fatal(err)
		}
		return h, nil
	}
	t.Cleanup(func() { acquireDirectoryPassLock = oldAcquire })
	r := Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", alias)})
	if exists(t, a, "log-2d") || !exists(t, b, "log-2d") || r.Sets[0].Failed != 0 {
		t.Fatalf("switched directory symlink: %+v", r)
	}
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
	coordination := t.TempDir()
	start := filepath.Join(coordination, "start")
	blockReady := filepath.Join(coordination, "block-ready")
	blockRelease := filepath.Join(coordination, "block-release")
	var commands []*exec.Cmd
	var results []string
	for i := range 2 {
		control := t.TempDir()
		ready, result := filepath.Join(control, "ready"), filepath.Join(control, "result")
		cmd := exec.Command(os.Args[0], "-test.run=^TestApplyHelper$")
		cmd.Env = append(os.Environ(), "KEEL_RETENTION_TEST_APPLY_DIR="+concurrent, "KEEL_RETENTION_TEST_READY="+ready, "KEEL_RETENTION_TEST_START="+start, "KEEL_RETENTION_TEST_RESULT="+result, "KEEL_RETENTION_TEST_BLOCK_READY="+blockReady, "KEEL_RETENTION_TEST_BLOCK_RELEASE="+blockRelease)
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
	deadline := time.Now().Add(2 * time.Second)
	for !exists(t, coordination, "block-ready") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !exists(t, coordination, "block-ready") {
		t.Fatal("neither helper entered compression while holding the pass lock")
	}
	deadline = time.Now().Add(2 * time.Second)
	for !exists(t, filepath.Dir(results[0]), filepath.Base(results[0])) && !exists(t, filepath.Dir(results[1]), filepath.Base(results[1])) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !exists(t, filepath.Dir(results[0]), filepath.Base(results[0])) && !exists(t, filepath.Dir(results[1]), filepath.Base(results[1])) {
		t.Fatal("contending helper did not return while the owner held the pass lock")
	}
	if err := os.WriteFile(blockRelease, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	skipped := 0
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
		if r.Sets[0].DirSkipped {
			skipped++
		}
	}
	if skipped != 1 {
		t.Fatalf("concurrent passes skipped=%d, want exactly one contending pass", skipped)
	}
	if r := Apply(context.Background(), p, []FileSet{datedSet("daily", single)}); r.Sets[0].Failed != 0 {
		t.Fatalf("single pass failed: %+v", r)
	}
	concurrentState := directoryState(t, concurrent)
	singleState := directoryState(t, single)
	if !bytes.Equal(concurrentState, singleState) {
		t.Fatalf("directory states differ:\nconcurrent:\n%s\nsingle:\n%s", concurrentState, singleState)
	}
}

func directoryState(t *testing.T, dir string) []byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var state bytes.Buffer
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("unexpected subdirectory %q", entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		state.WriteString(entry.Name())
		state.WriteByte(0)
		state.Write(data)
		state.WriteByte(0)
	}
	return state.Bytes()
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

func TestCompressedDestinationFIFOIsPreserved(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "log-2d", 10)
	destination := filepath.Join(dir, "log-2d.gz")
	if err := syscall.Mkfifo(destination, 0o600); err != nil {
		t.Fatal(err)
	}
	r := Apply(context.Background(), Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
	info, err := os.Lstat(destination)
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 || !exists(t, dir, "log-2d") || r.Sets[0].Compressed != 0 || r.Sets[0].Failed == 0 {
		t.Fatalf("special compressed destination: info=%v err=%v report=%+v", info, err, r)
	}
}

func TestRegularFileReplacedByFIFOIsIgnoredWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "log-2d", 10)
	oldHook := beforeFileOperation
	replaced := false
	var hookErr error
	beforeFileOperation = func(path string) {
		if replaced || filepath.Base(path) != "log-2d" {
			return
		}
		replaced = true
		if err := os.Remove(path); err != nil {
			hookErr = err
			return
		}
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			hookErr = err
		}
	}
	t.Cleanup(func() { beforeFileOperation = oldHook })
	done := make(chan Report, 1)
	go func() {
		done <- Apply(context.Background(), Policy{MaxAge: time.Hour, Now: func() time.Time { return testNow }}, []FileSet{datedSet("daily", dir)})
	}()
	select {
	case r := <-done:
		if hookErr != nil {
			t.Fatal(hookErr)
		}
		info, err := os.Lstat(filepath.Join(dir, "log-2d"))
		if err != nil || info.Mode()&os.ModeNamedPipe == 0 || r.Sets[0].Deleted != 0 || r.Sets[0].Failed != 0 {
			t.Fatalf("FIFO replacement: info=%v err=%v report=%+v", info, err, r)
		}
	case <-time.After(time.Second):
		t.Fatal("retention blocked opening a FIFO replacement")
	}
}
