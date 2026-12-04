//go:build linux

package lock_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	lock "github.com/david-aggeler/keel/lock"
)

// DHF-TEST: keel/requirement-180 (keel/ac-774)
func TestKilledHolderReleasesKernelLock(t *testing.T) {
	dir := t.TempDir()
	cmd := helperCommand(t, dir, "a", lock.Exclusive, lock.Holder{PID: os.Getpid(), Label: "killed", RunID: "killed-run"})
	ready, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(ready).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("helper readiness = %q, %v", line, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	started := time.Now()
	h, err := lock.Acquire(context.Background(), testOptions(dir, time.Second), "a", lock.Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Release() })
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("acquire after SIGKILL took %s", elapsed)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-774)
func TestExportedAPIOmitsAdministrativeReleaseOperations(t *testing.T) {
	command := exec.Command("go", "doc", "github.com/david-aggeler/keel/lock")
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"func Unlock", "func Force", "func Steal"} {
		if strings.Contains(string(output), forbidden) {
			t.Fatalf("public API contains forbidden operation %q:\n%s", forbidden, output)
		}
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-775, keel/ac-776)
func TestBoundedWaitReportsHolderAndReturnsTypedError(t *testing.T) {
	dir := t.TempDir()
	holder := lock.Holder{PID: 4242, Label: "builder", RunID: "run-1"}
	held, err := lock.Acquire(context.Background(), optionsWithHolder(dir, time.Second, holder), "a", lock.Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Release() })

	capture := &captureHandler{}
	opts := testOptions(dir, time.Second)
	opts.ReportInterval = 200 * time.Millisecond
	opts.Logger = slog.New(capture)
	started := time.Now()
	_, err = lock.Acquire(context.Background(), opts, "a", lock.Exclusive)
	elapsed := time.Since(started)
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("error = %T %v, want *WaitTimeoutError", err, err)
	}
	if elapsed < time.Second || elapsed >= 1500*time.Millisecond {
		t.Fatalf("waited %s, want [1s, 1.5s)", elapsed)
	}
	if timeout.Lock != "a" || timeout.Holder.PID != holder.PID || timeout.Holder.Label != holder.Label {
		t.Fatalf("timeout = %+v", timeout)
	}
	if got := capture.countWithPID(holder.PID); got < 4 || got > 6 {
		t.Fatalf("holder reports = %d, want 4..6", got)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-777)
func TestSharedHoldersBlockExclusiveUntilBothRelease(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(dir, 2*time.Second)
	first, err := lock.Acquire(context.Background(), opts, "a", lock.Shared)
	if err != nil {
		t.Fatal(err)
	}
	second, err := lock.Acquire(context.Background(), opts, "a", lock.Shared)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var exclusive *lock.Handle
	go func() {
		exclusive, err = lock.Acquire(context.Background(), opts, "a", lock.Exclusive)
		done <- err
	}()
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("exclusive acquired after only one release: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := second.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = exclusive.Release() })
	case <-time.After(time.Second):
		t.Fatal("exclusive did not acquire after both shared holders released")
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-778)
func TestAcquireSetReleasesEarlierLocksOnFailure(t *testing.T) {
	dir := t.TempDir()
	held, err := lock.Acquire(context.Background(), testOptions(dir, time.Second), "b", lock.Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Release() })
	_, err = lock.AcquireSet(context.Background(), testOptions(dir, 250*time.Millisecond), []lock.Request{
		{Name: "a", Mode: lock.Exclusive},
		{Name: "b", Mode: lock.Exclusive},
	})
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) || timeout.Lock != "b" {
		t.Fatalf("error = %T %+v, want timeout naming b", err, err)
	}
	probe, err := lock.Acquire(context.Background(), testOptions(dir, time.Second), "a", lock.Exclusive)
	if err != nil {
		t.Fatalf("first set lock remained held: %v", err)
	}
	_ = probe.Release()
}

// DHF-TEST: keel/requirement-180 (keel/ac-779)
func TestMatchingInheritedTokenReturnsNonOwningHandle(t *testing.T) {
	dir := t.TempDir()
	opts := optionsWithHolder(dir, 200*time.Millisecond, lock.Holder{PID: os.Getpid(), Label: "parent", RunID: "parent-run"})
	opts.TokenEnv = "KEEL_LOCK_TEST_TOKEN"
	parent, err := lock.Acquire(context.Background(), opts, "a", lock.Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Release() })
	t.Setenv(opts.TokenEnv, lock.RenderToken(parent))
	started := time.Now()
	nested, err := lock.Acquire(context.Background(), opts, "a", lock.Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(started) >= 100*time.Millisecond {
		t.Fatal("matching token did not re-enter promptly")
	}
	if err := nested.Release(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(opts.TokenEnv, "a:different-run")
	_, err = lock.Acquire(context.Background(), opts, "a", lock.Exclusive)
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("mismatched token error = %v", err)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-780)
func TestHolderSidecarIsDiagnosticAndAtomicallyReplaced(t *testing.T) {
	dir := t.TempDir()
	holder := lock.Holder{PID: 99, Label: "writer", RunID: "writer-run"}
	held, err := lock.Acquire(context.Background(), optionsWithHolder(dir, time.Second, holder), "a", lock.Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Release() })
	if err := os.Remove(filepath.Join(dir, "a.holder.json")); err != nil {
		t.Fatal(err)
	}
	_, err = lock.Acquire(context.Background(), testOptions(dir, 200*time.Millisecond), "a", lock.Exclusive)
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("error = %v", err)
	}
	if timeout.Holder != (lock.Holder{}) {
		t.Fatalf("holder = %+v, want empty", timeout.Holder)
	}

	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	readErr := make(chan error, 1)
	go pollJSON(filepath.Join(dir, "a.holder.json"), stop, readErr)
	for i := 0; i < 30; i++ {
		h, err := lock.Acquire(context.Background(), optionsWithHolder(dir, time.Second, holder), "a", lock.Exclusive)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Release(); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if err := <-readErr; err != nil {
		t.Fatalf("reader observed partial holder file: %v", err)
	}
}

func TestLockHelperProcess(t *testing.T) {
	if os.Getenv("KEEL_LOCK_HELPER") != "1" {
		return
	}
	dir := os.Getenv("KEEL_LOCK_DIR")
	h, err := lock.Acquire(context.Background(), optionsWithHolder(dir, time.Hour, lock.Holder{PID: os.Getpid(), Label: "helper", RunID: "helper-run"}), os.Getenv("KEEL_LOCK_NAME"), lock.Exclusive)
	if err != nil {
		os.Exit(2)
	}
	_ = h // The helper intentionally holds the descriptor until it is killed.
	_, _ = io.WriteString(os.Stdout, "ready\n")
	select {}
}

func testOptions(dir string, maxWait time.Duration) lock.Options {
	return optionsWithHolder(dir, maxWait, lock.Holder{PID: os.Getpid(), Label: "test", RunID: "test-run"})
}

func optionsWithHolder(dir string, maxWait time.Duration, holder lock.Holder) lock.Options {
	return lock.Options{Dir: dir, MaxWait: maxWait, Holder: holder}
}

func helperCommand(t *testing.T, dir, name string, _ lock.Mode, _ lock.Holder) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(), "KEEL_LOCK_HELPER=1", "KEEL_LOCK_DIR="+dir, "KEEL_LOCK_NAME="+name)
	return cmd
}

type captureHandler struct {
	mu      sync.Mutex
	records []map[string]any
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *captureHandler) WithGroup(string) slog.Handler            { return h }
func (h *captureHandler) Handle(_ context.Context, record slog.Record) error {
	fields := map[string]any{}
	record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.Any(); return true })
	h.mu.Lock()
	h.records = append(h.records, fields)
	h.mu.Unlock()
	return nil
}
func (h *captureHandler) countWithPID(pid int) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	count := 0
	for _, record := range h.records {
		if got, ok := record["holder_pid"].(int64); ok && int(got) == pid {
			count++
		}
	}
	return count
}

func pollJSON(path string, stop <-chan struct{}, result chan<- error) {
	for {
		select {
		case <-stop:
			result <- nil
			return
		default:
		}
		data, err := os.ReadFile(path)
		if err == nil {
			var holder lock.Holder
			if err := json.Unmarshal(data, &holder); err != nil {
				result <- err
				return
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			result <- err
			return
		}
	}
}
