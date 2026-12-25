//go:build linux

package lock_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	lock "github.com/david-aggeler/keel/lock"
)

// DHF-TEST: keel/requirement-180 (keel/ac-774)
func TestKilledHolderReleasesKernelLock(t *testing.T) {
	dir := t.TempDir()
	cmd := helperCommand(t, dir, "a", lock.ModeExclusive, lock.Holder{PID: os.Getpid(), Label: "killed", RunID: "killed-run"})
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
	started := time.Now()
	_ = cmd.Wait()

	h, err := lock.Acquire(context.Background(), testOptions(dir, time.Second), "a", lock.ModeExclusive)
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

// DHF-TEST: keel/requirement-180 (keel/ac-775)
func TestBoundedWaitReturnsTypedErrorWithHolder(t *testing.T) {
	dir := t.TempDir()
	holderProcess := startHolderHelper(t, dir, "a", lock.ModeExclusive)
	holder := lock.Holder{PID: holderProcess.Process.Pid, Label: "helper"}

	started := time.Now()
	_, err := lock.Acquire(context.Background(), testOptions(dir, 2*time.Second), "a", lock.ModeExclusive)
	elapsed := time.Since(started)
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("error = %T %v, want *WaitTimeoutError", err, err)
	}
	if elapsed < 2*time.Second || elapsed >= 3*time.Second {
		t.Fatalf("waited %s, want [2s, 3s)", elapsed)
	}
	if timeout.Name != "a" || timeout.Holder.PID != holder.PID || timeout.Holder.Label != holder.Label {
		t.Fatalf("timeout = %+v", timeout)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-776)
func TestWaitReportsHolderAtConfiguredInterval(t *testing.T) {
	dir := t.TempDir()
	holderProcess := startHolderHelper(t, dir, "a", lock.ModeExclusive)
	holderPID := holderProcess.Process.Pid

	capture := &captureHandler{}
	opts := testOptions(dir, time.Second)
	opts.ReportInterval = 200 * time.Millisecond
	opts.Logger = slog.New(capture)
	_, err := lock.Acquire(context.Background(), opts, "a", lock.ModeExclusive)
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("error = %T %v, want *WaitTimeoutError", err, err)
	}
	if got := capture.countWithPID(holderPID); got < 4 || got > 6 {
		t.Fatalf("holder reports = %d, want 4..6", got)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-776)
func TestBlockingReportHandlerDoesNotExtendMaxWait(t *testing.T) {
	dir := t.TempDir()
	startHolderHelper(t, dir, "a", lock.ModeExclusive)

	handler := &blockingHandler{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	opts := testOptions(dir, 100*time.Millisecond)
	opts.ReportInterval = 20 * time.Millisecond
	opts.Logger = slog.New(handler)
	result := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := lock.Acquire(context.Background(), opts, "a", lock.ModeExclusive)
		result <- err
	}()

	select {
	case <-handler.started:
	case <-time.After(time.Second):
		close(handler.release)
		t.Fatal("report handler was not called")
	}
	select {
	case err := <-result:
		close(handler.release)
		var timeout *lock.WaitTimeoutError
		if !errors.As(err, &timeout) {
			t.Fatalf("error = %T %v, want *WaitTimeoutError", err, err)
		}
		if elapsed := time.Since(started); elapsed >= 500*time.Millisecond {
			t.Fatalf("blocking report handler extended max wait to %s", elapsed)
		}
	case <-time.After(500 * time.Millisecond):
		close(handler.release)
		lateErr := <-result
		t.Fatalf("blocking report handler prevented max-wait return (late result: %v)", lateErr)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-776)
func TestBlockingReportHandlerDoesNotSuppressAnotherWaiter(t *testing.T) {
	dir := t.TempDir()
	startHolderHelper(t, dir, "a", lock.ModeExclusive)
	holderB := startHolderHelper(t, dir, "b", lock.ModeExclusive)

	blocked := &blockingHandler{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	blockedOptions := testOptions(dir, 300*time.Millisecond)
	blockedOptions.ReportInterval = 10 * time.Millisecond
	blockedOptions.Logger = slog.New(blocked)
	blockedResult := make(chan error, 1)
	go func() {
		_, err := lock.Acquire(context.Background(), blockedOptions, "a", lock.ModeExclusive)
		blockedResult <- err
	}()

	select {
	case <-blocked.started:
	case <-time.After(time.Second):
		close(blocked.release)
		t.Fatal("first wait report handler was not called")
	}

	capture := &captureHandler{}
	otherOptions := testOptions(dir, 150*time.Millisecond)
	otherOptions.ReportInterval = 25 * time.Millisecond
	otherOptions.Logger = slog.New(capture)
	_, err := lock.Acquire(context.Background(), otherOptions, "b", lock.ModeExclusive)
	close(blocked.release)
	if blockedErr := <-blockedResult; blockedErr == nil {
		t.Fatal("blocked waiter acquired a lock held by another process")
	}

	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("second waiter error = %T %v, want *WaitTimeoutError", err, err)
	}
	if got := capture.countWithPID(holderB.Process.Pid); got < 4 || got > 7 {
		t.Fatalf("second waiter holder reports = %d, want 4..7", got)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-776)
func TestQueuedWaitReportIsDiscardedAfterAcquisition(t *testing.T) {
	dir := t.TempDir()
	holder := startHolderHelper(t, dir, "a", lock.ModeExclusive)
	handler := &countingBlockingHandler{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	opts := optionsWithHolder(dir, time.Second, lock.Holder{PID: os.Getpid(), RunID: "waiter-run"})
	opts.ReportInterval = 10 * time.Millisecond
	opts.Logger = slog.New(handler)
	result := make(chan helperResult, 1)
	go func() {
		handle, err := lock.Acquire(context.Background(), opts, "a", lock.ModeExclusive)
		result <- helperResult{handle: handle, err: err}
	}()

	select {
	case <-handler.started:
	case <-time.After(time.Second):
		t.Fatal("wait report handler was not called")
	}
	time.Sleep(30 * time.Millisecond)
	if err := holder.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait()
	acquired := <-result
	if acquired.err != nil {
		t.Fatal(acquired.err)
	}
	t.Cleanup(func() { _ = acquired.handle.Release() })
	close(handler.release)
	time.Sleep(50 * time.Millisecond)
	if got := handler.calls.Load(); got != 1 {
		t.Fatalf("wait reports after acquisition = %d, want only the in-flight report", got)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-777)
func TestSharedHoldersBlockExclusiveUntilBothRelease(t *testing.T) {
	dir := t.TempDir()
	first := startHolderHelper(t, dir, "a", lock.ModeShared)
	second := startHolderHelper(t, dir, "a", lock.ModeShared)
	exclusive := helperCommand(t, dir, "a", lock.ModeExclusive, lock.Holder{RunID: "exclusive-run"})
	exclusive.Env = append(exclusive.Env, "KEEL_LOCK_ACTION=acquire", "KEEL_LOCK_MAX_WAIT=2s", "KEEL_LOCK_ANNOUNCE_WAIT=1")
	var stdout bytes.Buffer
	exclusive.Stdout = &stdout
	waiting, err := exclusive.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := exclusive.Start(); err != nil {
		t.Fatal(err)
	}
	// The result goroutine below is the only caller of exclusive.Wait; the
	// cleanup only kills, so it never races on the process state.
	t.Cleanup(func() { _ = exclusive.Process.Kill() })
	// Readiness barrier: the helper writes "waiting" from its first wait
	// report, which fires only while its exclusive acquire is blocked. Both
	// shared holders still hold the lock at this point.
	if line, err := bufio.NewReader(waiting).ReadString('\n'); err != nil || line != "waiting\n" {
		t.Fatalf("exclusive helper wait readiness = %q, %v", line, err)
	}
	done := make(chan helperResult, 1)
	go func() {
		_, _ = io.Copy(io.Discard, waiting)
		err := exclusive.Wait()
		done <- helperResult{output: stdout.Bytes(), err: err}
	}()
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	select {
	case result := <-done:
		t.Fatalf("exclusive finished after only one release: %v, %q", result.err, result.output)
	case <-time.After(150 * time.Millisecond):
	}
	if err := second.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	released := time.Now()
	_ = second.Wait()
	select {
	case result := <-done:
		if result.err != nil || !strings.HasPrefix(string(result.output), "slow\n") {
			t.Fatalf("exclusive result = %v, %q", result.err, result.output)
		}
		if elapsed := time.Since(released); elapsed >= time.Second {
			t.Fatalf("exclusive acquired %s after second release", elapsed)
		}
	case <-time.After(time.Second):
		t.Fatal("exclusive did not acquire after both shared holders released")
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-778)
func TestAcquireSetReleasesEarlierLocksOnFailure(t *testing.T) {
	dir := t.TempDir()
	startHolderHelper(t, dir, "b", lock.ModeExclusive)
	_, err := lock.AcquireSet(context.Background(), testOptions(dir, time.Second), []lock.Request{
		{Name: "a", Mode: lock.ModeExclusive},
		{Name: "b", Mode: lock.ModeExclusive},
	})
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) || timeout.Name != "b" {
		t.Fatalf("error = %T %+v, want timeout naming b", err, err)
	}
	probe, err := lock.Acquire(context.Background(), testOptions(dir, time.Second), "a", lock.ModeExclusive)
	if err != nil {
		t.Fatalf("first set lock remained held: %v", err)
	}
	_ = probe.Release()
}

// DHF-TEST: keel/requirement-180 (keel/ac-778)
func TestAcquireSetRejectsDuplicateNamesWithoutRetainingLock(t *testing.T) {
	dir := t.TempDir()
	started := time.Now()
	handles, err := lock.AcquireSet(context.Background(), testOptions(dir, 200*time.Millisecond), []lock.Request{
		{Name: "a", Mode: lock.ModeExclusive},
		{Name: "a", Mode: lock.ModeExclusive},
	})
	if err == nil {
		for _, handle := range handles {
			_ = handle.Release()
		}
		t.Fatal("duplicate set acquisition succeeded")
	}
	if elapsed := time.Since(started); elapsed >= 100*time.Millisecond {
		t.Fatalf("duplicate set rejection took %s, want less than 100ms", elapsed)
	}
	probe, err := lock.Acquire(context.Background(), testOptions(dir, time.Second), "a", lock.ModeExclusive)
	if err != nil {
		t.Fatalf("duplicate set retained lock a: %v", err)
	}
	_ = probe.Release()
}

// DHF-TEST: keel/requirement-180 (keel/ac-779)
func TestMatchingInheritedTokenReturnsNonOwningHandle(t *testing.T) {
	dir := t.TempDir()
	opts := optionsWithHolder(dir, 200*time.Millisecond, lock.Holder{PID: os.Getpid(), Label: "parent", RunID: "parent-run"})
	opts.TokenEnv = "KEEL_LOCK_TEST_TOKEN"
	parent, err := lock.Acquire(context.Background(), opts, "a", lock.ModeExclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Release() })
	token := lock.FormatToken(parent)
	output, err := runAcquireHelper(t, dir, "a", "parent-run", token, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("matching child acquire: %v: %s", err, output)
	}
	if !strings.HasPrefix(string(output), "acquired\n") {
		t.Fatalf("matching child output = %q", output)
	}
	otherDir := t.TempDir()
	other, err := lock.Acquire(context.Background(), optionsWithHolder(otherDir, time.Second, lock.Holder{RunID: "different-run"}), "a", lock.ModeExclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Release() })
	output, err = runAcquireHelper(t, dir, "a", "parent-run", lock.FormatToken(other), 200*time.Millisecond)
	if err != nil || !strings.HasPrefix(string(output), "timeout\n") {
		t.Fatalf("mismatched child result = %v, %q", err, output)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-779)
func TestRenderedTokenDoesNotAuthorizeAnotherValidLockName(t *testing.T) {
	dir := t.TempDir()
	opts := optionsWithHolder(dir, time.Second, lock.Holder{PID: os.Getpid(), RunID: "parent-run"})
	parent, err := lock.Acquire(context.Background(), opts, "a,b", lock.ModeExclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Release() })
	heldB, err := lock.Acquire(context.Background(), opts, "b", lock.ModeExclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = heldB.Release() })

	output, err := runAcquireHelper(t, dir, "b", "parent-run", lock.FormatToken(parent), 200*time.Millisecond)
	if err != nil || !strings.HasPrefix(string(output), "timeout\n") {
		t.Fatalf("delimiter-containing token result = %v, %q", err, output)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-779)
func TestReleasedHandleDoesNotRenderChildAuthorization(t *testing.T) {
	dir := t.TempDir()
	parentOptions := optionsWithHolder(dir, time.Second, lock.Holder{PID: os.Getpid(), RunID: "parent-run"})
	parent, err := lock.Acquire(context.Background(), parentOptions, "a", lock.ModeExclusive)
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Release(); err != nil {
		t.Fatal(err)
	}
	token := lock.FormatToken(parent)

	blockerOptions := optionsWithHolder(dir, time.Second, lock.Holder{PID: os.Getpid(), RunID: "blocker-run"})
	blocker, err := lock.Acquire(context.Background(), blockerOptions, "a", lock.ModeExclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blocker.Release() })

	output, err := runAcquireHelper(t, dir, "a", "parent-run", token, 200*time.Millisecond)
	if err != nil || !strings.HasPrefix(string(output), "timeout\n") {
		t.Fatalf("released-handle child result = %v, %q; token = %q", err, output, token)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-779)
func TestConcurrentReleaseAndRenderTokenAreRaceFree(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 100; i++ {
		handle, err := lock.Acquire(context.Background(), optionsWithHolder(dir, time.Second, lock.Holder{RunID: "parent-run"}), "a", lock.ModeExclusive)
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		released := make(chan struct{})
		go func() {
			<-start
			_ = handle.Release()
			close(released)
		}()
		close(start)
		_ = lock.FormatToken(handle)
		<-released
		if token := lock.FormatToken(handle); token != "" {
			t.Fatalf("iteration %d: released handle rendered token %q", i, token)
		}
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-780)
func TestHolderSidecarIsDiagnosticAndAtomicallyReplaced(t *testing.T) {
	dir := t.TempDir()
	holder := lock.Holder{PID: 99, Label: "writer", RunID: "writer-run"}
	held, err := lock.Acquire(context.Background(), optionsWithHolder(dir, time.Second, holder), "a", lock.ModeExclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Release() })
	if err := os.Remove(filepath.Join(dir, "a.holder.json")); err != nil {
		t.Fatal(err)
	}
	_, err = lock.Acquire(context.Background(), testOptions(dir, time.Second), "a", lock.ModeExclusive)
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
		h, err := lock.Acquire(context.Background(), optionsWithHolder(dir, time.Second, holder), "a", lock.ModeExclusive)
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

// DHF-TEST: keel/requirement-180
func TestAcquireHonorsCanceledContextBeforeFlock(t *testing.T) {
	dir := t.TempDir()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if handle, err := lock.Acquire(canceled, testOptions(dir, time.Second), "context", lock.ModeExclusive); !errors.Is(err, context.Canceled) {
		if handle != nil {
			_ = handle.Release()
		}
		t.Fatalf("canceled acquire error = %v, want context.Canceled", err)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-890)
func TestZeroMaxWaitAcquiresFreeLock(t *testing.T) {
	dir := t.TempDir()
	for _, mode := range []lock.Mode{lock.ModeExclusive, lock.ModeShared} {
		handle, err := lock.Acquire(context.Background(), testOptions(dir, 0), "free", mode)
		if err != nil {
			t.Fatalf("mode %d: zero max-wait on a free lock: %v", mode, err)
		}
		if err := handle.Release(); err != nil {
			t.Fatal(err)
		}
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-890, keel/ac-1041)
func TestZeroMaxWaitOnHeldLockTimesOutWithHolderWithoutSleeping(t *testing.T) {
	dir := t.TempDir()
	holderProcess := startHolderHelper(t, dir, "held", lock.ModeExclusive)

	retryWaits := lock.CountRetryWaits(t)
	handle, err := lock.Acquire(context.Background(), testOptions(dir, 0), "held", lock.ModeExclusive)
	if handle != nil {
		_ = handle.Release()
	}
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("error = %T %v, want *WaitTimeoutError", err, err)
	}
	if timeout.Name != "held" || timeout.Holder.PID != holderProcess.Process.Pid {
		t.Fatalf("timeout = %+v, want lock held naming PID %d", timeout, holderProcess.Process.Pid)
	}
	if calls := retryWaits(); calls != 0 {
		t.Fatalf("retry waits = %d, want 0", calls)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-890, keel/ac-1041)
func TestAcquireSetZeroMaxWait(t *testing.T) {
	dir := t.TempDir()
	handles, err := lock.AcquireSet(context.Background(), testOptions(dir, 0), []lock.Request{
		{Name: "a", Mode: lock.ModeExclusive},
		{Name: "b", Mode: lock.ModeShared},
	})
	if err != nil {
		t.Fatalf("zero max-wait set on free locks: %v", err)
	}
	for _, handle := range handles {
		_ = handle.Release()
	}

	startHolderHelper(t, dir, "b", lock.ModeExclusive)
	retryWaits := lock.CountRetryWaits(t)
	_, err = lock.AcquireSet(context.Background(), testOptions(dir, 0), []lock.Request{
		{Name: "a", Mode: lock.ModeExclusive},
		{Name: "b", Mode: lock.ModeExclusive},
	})
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) || timeout.Name != "b" {
		t.Fatalf("error = %T %v, want timeout naming b", err, err)
	}
	if calls := retryWaits(); calls != 0 {
		t.Fatalf("retry waits = %d, want 0", calls)
	}
	probe, err := lock.Acquire(context.Background(), testOptions(dir, 0), "a", lock.ModeExclusive)
	if err != nil {
		t.Fatalf("first set lock remained held: %v", err)
	}
	_ = probe.Release()
}

// DHF-TEST: keel/requirement-180 (keel/ac-780)
func TestHolderSidecarWriteFailureDoesNotDenyAcquisition(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "a.holder.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	handle, err := lock.Acquire(context.Background(), testOptions(dir, time.Second), "a", lock.ModeExclusive)
	if err != nil {
		t.Fatalf("diagnostic sidecar failure denied lock: %v", err)
	}
	if err := handle.Release(); err != nil {
		t.Fatal(err)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-780)
func TestBlockingSidecarFailureHandlerDoesNotRetainAcquiredLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "a.holder.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	handler := &blockingHandler{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	opts := testOptions(dir, time.Second)
	opts.Logger = slog.New(handler)
	result := make(chan helperResult, 1)
	go func() {
		handle, err := lock.Acquire(context.Background(), opts, "a", lock.ModeExclusive)
		result <- helperResult{handle: handle, err: err}
	}()

	select {
	case <-handler.started:
	case <-time.After(time.Second):
		close(handler.release)
		t.Fatal("sidecar failure handler was not called")
	}
	select {
	case acquired := <-result:
		if acquired.err != nil {
			close(handler.release)
			t.Fatalf("diagnostic sidecar failure denied lock: %v", acquired.err)
		}
		if err := acquired.handle.Release(); err != nil {
			close(handler.release)
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		close(handler.release)
		acquired := <-result
		if acquired.handle != nil {
			_ = acquired.handle.Release()
		}
		t.Fatal("blocking sidecar failure handler prevented Acquire from returning")
	}

	probe, err := lock.Acquire(context.Background(), testOptions(dir, time.Second), "a", lock.ModeExclusive)
	close(handler.release)
	if err != nil {
		t.Fatalf("blocking sidecar failure handler retained lock: %v", err)
	}
	if err := probe.Release(); err != nil {
		t.Fatal(err)
	}
}

// DHF-TEST: keel/requirement-180 (keel/ac-780)
func TestBlockedDiagnosticHandlerHasBoundedWorkers(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "a.holder.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	handler := &countingBlockingHandler{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	opts := testOptions(dir, time.Second)
	opts.Logger = slog.New(handler)
	for i := 0; i < 20; i++ {
		handle, err := lock.Acquire(context.Background(), opts, "a", lock.ModeExclusive)
		if err != nil {
			t.Fatal(err)
		}
		if err := handle.Release(); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-handler.started:
	case <-time.After(time.Second):
		t.Fatal("diagnostic handler was not called")
	}
	time.Sleep(50 * time.Millisecond)
	if got := handler.calls.Load(); got != 1 {
		t.Fatalf("concurrent blocked diagnostic workers = %d, want 1", got)
	}
	close(handler.release)
}

// DHF-TEST: keel/requirement-180 (keel/ac-776)
func TestDiagnosticWorkersRetireAfterLoggerChurn(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "a.holder.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	baseline := runtime.NumGoroutine()
	const loggerCount = 50
	for i := 0; i < loggerCount; i++ {
		opts := testOptions(dir, time.Second)
		opts.Logger = slog.New(&captureHandler{})
		handle, err := lock.Acquire(context.Background(), opts, "a", lock.ModeExclusive)
		if err != nil {
			t.Fatal(err)
		}
		if err := handle.Release(); err != nil {
			t.Fatal(err)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > baseline+5 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > baseline+5 {
		t.Fatalf("goroutines after %d transient loggers = %d, baseline = %d", loggerCount, got, baseline)
	}
}

func TestLockHelperProcess(t *testing.T) {
	if os.Getenv("KEEL_LOCK_HELPER") != "1" {
		return
	}
	dir := os.Getenv("KEEL_LOCK_DIR")
	mode := lock.ModeExclusive
	if os.Getenv("KEEL_LOCK_MODE") == "shared" {
		mode = lock.ModeShared
	}
	maxWait := time.Hour
	if os.Getenv("KEEL_LOCK_ACTION") == "acquire" {
		maxWait = 200 * time.Millisecond
		if configured := os.Getenv("KEEL_LOCK_MAX_WAIT"); configured != "" {
			parsed, err := time.ParseDuration(configured)
			if err != nil {
				os.Exit(2)
			}
			maxWait = parsed
		}
	}
	opts := optionsWithHolder(dir, maxWait, lock.Holder{PID: os.Getpid(), Label: "helper", RunID: os.Getenv("KEEL_LOCK_RUN_ID")})
	opts.TokenEnv = "KEEL_LOCK_TOKEN"
	if os.Getenv("KEEL_LOCK_ANNOUNCE_WAIT") == "1" {
		opts.ReportInterval = 20 * time.Millisecond
		opts.Logger = slog.New(&announceWaitHandler{})
	}
	started := time.Now()
	h, err := lock.Acquire(context.Background(), opts, os.Getenv("KEEL_LOCK_NAME"), mode)
	if err != nil {
		var timeout *lock.WaitTimeoutError
		if errors.As(err, &timeout) && os.Getenv("KEEL_LOCK_ACTION") == "acquire" {
			_, _ = io.WriteString(os.Stdout, "timeout\n")
			return
		}
		os.Exit(2)
	}
	if os.Getenv("KEEL_LOCK_ACTION") == "acquire" {
		_ = h.Release()
		if time.Since(started) >= 100*time.Millisecond {
			_, _ = io.WriteString(os.Stdout, "slow\n")
			return
		}
		_, _ = io.WriteString(os.Stdout, "acquired\n")
		return
	}
	_, _ = io.WriteString(os.Stdout, "ready\n")
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	_ = h.Release()
}

func testOptions(dir string, maxWait time.Duration) lock.Options {
	return optionsWithHolder(dir, maxWait, lock.Holder{PID: os.Getpid(), Label: "test", RunID: "test-run"})
}

func optionsWithHolder(dir string, maxWait time.Duration, holder lock.Holder) lock.Options {
	return lock.Options{Dir: dir, MaxWait: maxWait, Holder: holder}
}

func helperCommand(t *testing.T, dir, name string, mode lock.Mode, holder lock.Holder) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	modeValue := "exclusive"
	if mode == lock.ModeShared {
		modeValue = "shared"
	}
	// GORACE: a -race helper otherwise sleeps 1 s at exit, which the
	// acquisition-latency bounds would measure as lock latency.
	cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0", "KEEL_LOCK_HELPER=1", "KEEL_LOCK_DIR="+dir, "KEEL_LOCK_NAME="+name, "KEEL_LOCK_MODE="+modeValue, "KEEL_LOCK_RUN_ID="+holder.RunID)
	return cmd
}

func startHolderHelper(t *testing.T, dir, name string, mode lock.Mode) *exec.Cmd {
	t.Helper()
	cmd := helperCommand(t, dir, name, mode, lock.Holder{RunID: "holder-run"})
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
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd
}

type helperResult struct {
	output []byte
	handle *lock.Handle
	err    error
}

func runAcquireHelper(t *testing.T, dir, name, runID, token string, maxWait time.Duration) ([]byte, error) {
	t.Helper()
	cmd := helperCommand(t, dir, name, lock.ModeExclusive, lock.Holder{RunID: runID})
	cmd.Env = append(cmd.Env, "KEEL_LOCK_ACTION=acquire", "KEEL_LOCK_TOKEN="+token, "KEEL_LOCK_MAX_WAIT="+maxWait.String())
	return cmd.Output()
}

type captureHandler struct {
	mu      sync.Mutex
	records []map[string]any
}

type blockingHandler struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

type countingBlockingHandler struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	calls   atomic.Int32
}

func (h *blockingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *blockingHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *blockingHandler) WithGroup(string) slog.Handler            { return h }
func (h *blockingHandler) Handle(context.Context, slog.Record) error {
	h.once.Do(func() { close(h.started) })
	<-h.release
	return nil
}

func (h *countingBlockingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countingBlockingHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *countingBlockingHandler) WithGroup(string) slog.Handler            { return h }
func (h *countingBlockingHandler) Handle(context.Context, slog.Record) error {
	h.calls.Add(1)
	h.once.Do(func() { close(h.started) })
	<-h.release
	return nil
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

// announceWaitHandler writes "waiting" to stderr once, on the first wait
// "waiting for lock" report. The lock emits that report only while an
// acquire is blocked.
type announceWaitHandler struct {
	once sync.Once
}

func (h *announceWaitHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *announceWaitHandler) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "waiting for lock" {
		return nil
	}
	h.once.Do(func() { _, _ = io.WriteString(os.Stderr, "waiting\n") })
	return nil
}

func (h *announceWaitHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *announceWaitHandler) WithGroup(string) slog.Handler { return h }

// DHF-TEST: keel/requirement-180 (keel/ac-1044)
func TestPositiveMaxWaitEntersRetryWait(t *testing.T) {
	dir := t.TempDir()
	startHolderHelper(t, dir, "b", lock.ModeExclusive)
	retryWaits := lock.CountRetryWaits(t)
	handle, err := lock.Acquire(context.Background(), testOptions(dir, time.Second), "b", lock.ModeExclusive)
	if handle != nil {
		_ = handle.Release()
	}
	var timeout *lock.WaitTimeoutError
	if !errors.As(err, &timeout) || timeout.Name != "b" {
		t.Fatalf("error = %T %v, want timeout naming b", err, err)
	}
	if calls := retryWaits(); calls < 1 {
		t.Fatalf("retry waits = %d, want at least 1", calls)
	}
}
