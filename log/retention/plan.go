package retention

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
)

// Plan evaluates the same pass as Apply without creating or modifying files.
// It reads and encodes compression candidates into a counting discard writer.
// The report is exact for deterministic codecs, including Gzip. For other
// codecs it is an estimate wherever the size bound depends on archive size.
// Equality assumes identical directory state, a fixed Policy.Now, and no
// mutation-only failures. An existing pass lock is held until Plan returns;
// when no lock file exists, Plan reads without one and a concurrent Apply can
// make the plan stale. Writer locks are probed and released during evaluation.
// DHF-REQ: keel/requirement-201
func Plan(ctx context.Context, p Policy, sets []FileSet) Report {
	return run(ctx, p, sets, evaluateExecutor{})
}

type passExecutor interface {
	acquirePassLock(context.Context, string) (passHandle, error)
	compress(*SetReport, *entry, Codec) *entry
	removeOpened(*SetReport, *entry) bool
}

type mutateExecutor struct{}

func (mutateExecutor) acquirePassLock(ctx context.Context, dir string) (passHandle, error) {
	return acquireDirectoryPassLock(ctx, dir)
}
func (mutateExecutor) removeOpened(r *SetReport, e *entry) bool { return removeOpened(r, e) }

type evaluateExecutor struct{}

func (evaluateExecutor) acquirePassLock(ctx context.Context, dir string) (passHandle, error) {
	return acquireExistingPassLock(ctx, dir)
}
func (evaluateExecutor) removeOpened(_ *SetReport, e *entry) bool { e.removed = true; return true }

type countingDiscard struct{ bytes int64 }

func (w *countingDiscard) Write(p []byte) (int, error) {
	n, err := io.Discard.Write(p)
	w.bytes = addBytes(w.bytes, int64(n))
	return n, err
}

func (evaluateExecutor) compress(report *SetReport, e *entry, codec Codec) *entry {
	source, ok := operationFile(report, e)
	if !ok {
		return nil
	}
	defer func() {
		if err := source.Close(); err != nil {
			fail(report, fmt.Sprintf("release writer lock for %s: %v", e.name, err))
		}
	}()
	if err := releaseWriterProbe(source); err != nil {
		fail(report, fmt.Sprintf("release writer probe for %s: %v", e.name, err))
		e.protected = true
		return nil
	}
	before, err := source.Stat()
	if err != nil {
		fail(report, fmt.Sprintf("stat source for %s: %v", e.name, err))
		e.protected = true
		return nil
	}
	var dst countingDiscard
	w, err := codec.NewWriter(&dst)
	if err == nil && w == nil {
		err = errors.New("codec returned a nil writer")
	}
	if err == nil {
		_, err = io.Copy(w, source)
	}
	if closeErr := closeIfNotNil(w); err == nil {
		err = closeErr
	}
	if err != nil {
		fail(report, fmt.Sprintf("compress %s: %v", e.name, err))
		e.protected = true
		return nil
	}
	after, err := source.Stat()
	if err != nil || !sameSource(before, after) {
		fail(report, fmt.Sprintf("source changed during compression of %s (stat error: %v)", e.name, err))
		e.protected = true
		return nil
	}
	// Evaluate Apply's pathname identity check without publishing an archive.
	// DHF-REQ: keel/requirement-201 keel/ac-925
	beforeUnlink, err := os.Lstat(e.path)
	if !os.IsNotExist(err) && (err != nil || !sameSource(before, beforeUnlink)) {
		fail(report, fmt.Sprintf("source changed before unlink of %s (stat error: %v)", e.name, err))
		e.protected = true
		return nil
	}
	e.removed = true
	return &entry{set: e.set, path: e.path + codec.Suffix(), name: e.name + codec.Suffix(), stamp: e.stamp, size: dst.bytes, compressed: true, virtual: true}
}
