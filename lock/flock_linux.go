//go:build linux

package lock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const retryInterval = 10 * time.Millisecond

// DHF-REQ: keel/requirement-180
var retryWait = time.After

func checkPlatform() error {
	return nil
}

func acquirePlatform(ctx context.Context, options Options, name string, mode Mode) (*Handle, error) {
	if err := os.MkdirAll(options.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("keel/lock: create lock directory: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(options.Dir, name+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("keel/lock: open lock %q: %w", name, err)
	}
	operation := syscall.LOCK_EX | syscall.LOCK_NB
	if mode == ModeShared {
		operation = syscall.LOCK_SH | syscall.LOCK_NB
	}
	started := time.Now()
	// A zero MaxWait is one non-blocking attempt: no deadline timer runs.
	var deadlineC <-chan time.Time
	if options.MaxWait > 0 {
		deadline := time.NewTimer(options.MaxWait)
		defer deadline.Stop()
		deadlineC = deadline.C
	}
	var reports <-chan time.Time
	var reportTicker *time.Ticker
	if options.ReportInterval > 0 {
		reportTicker = time.NewTicker(options.ReportInterval)
		defer reportTicker.Stop()
		reports = reportTicker.C
	}
	reporter := newWaitReporter(options, name)
	defer reporter.stop()
	for {
		if err := ctx.Err(); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("keel/lock: wait for lock %q: %w", name, err)
		}
		// The attempt precedes the deadline check, so every call tries the
		// lock at least once (keel/issue-285).
		err = syscall.Flock(int(file.Fd()), operation)
		if err == nil {
			if err := writeHolder(options, name); err != nil {
				reportHolderWriteFailure(options, name, err)
			}
			return &Handle{name: name, runID: options.Holder.RunID, file: file}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			return nil, fmt.Errorf("keel/lock: acquire lock %q: %w", name, err)
		}
		if time.Since(started) >= options.MaxWait {
			_ = file.Close()
			return nil, &WaitTimeoutError{Name: name, Holder: readHolder(options, name), Waited: time.Since(started)}
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, fmt.Errorf("keel/lock: wait for lock %q: %w", name, ctx.Err())
		case <-deadlineC:
			_ = file.Close()
			return nil, &WaitTimeoutError{Name: name, Holder: readHolder(options, name), Waited: time.Since(started)}
		case <-reports:
			reporter.report()
		case <-retryWait(retryInterval):
		}
	}
}
