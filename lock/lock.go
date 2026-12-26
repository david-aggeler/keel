// Package lock provides named advisory file locks that coordinate processes
// on one host.
//
// A lock is a name inside Options.Dir. Acquire takes one lock in ModeExclusive
// or ModeShared; AcquireSet takes an ordered set and releases what it already
// holds when one member fails. The lock is an flock(2) lock on
// "<Dir>/<name>.lock", so the kernel releases it when the holding process
// exits, also after a crash. Beside it, Acquire writes "<name>.holder.json"
// with the Options.Holder identity, which a waiter reports while it waits and
// in a *WaitTimeoutError.
//
// Waiting is bounded by the context and Options.MaxWait. A held lock gives a
// *WaitTimeoutError after MaxWait, or the context error when the context ends
// first. Token re-entry lets a child process run under a lock its parent
// holds: the parent passes FormatToken(handles...) in the environment variable
// that Options.TokenEnv names, and the child's Acquire with the same name and
// Holder.RunID returns a non-owning Handle without waiting.
//
// Acquire, AcquireSet, FormatToken and Handle.Release are safe for concurrent
// use. The package works on Linux only: on other platforms Acquire returns an
// "unsupported platform" error. Every error the package creates has the
// "keel/lock:" prefix.
package lock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// DHF-REQ: keel/requirement-180

// Mode controls whether an acquisition excludes every other holder or may
// coexist with other shared holders.
// DHF-REQ: keel/requirement-180
type Mode uint8

// ModeExclusive and ModeShared are the valid lock modes for Acquire and AcquireSet.
// DHF-REQ: keel/requirement-180
const (
	// ModeExclusive requests an exclusive lock that blocks all other holders.
	ModeExclusive Mode = iota + 1
	// ModeShared requests a shared lock that coexists with other shared holders
	// and blocks exclusive holders.
	ModeShared
)

// Holder is diagnostic information published beside a held lock.
// DHF-REQ: keel/requirement-180
type Holder struct {
	// PID is the operating system process ID of the lock holder.
	// Zero omits the field from the holder JSON file and indicates no process ID was recorded.
	PID int `json:"pid,omitempty"`
	// Label is a human-readable description of the lock holder for diagnostics.
	// An empty string omits the field from the holder JSON file.
	Label string `json:"label,omitempty"`
	// RunID identifies the execution that holds the lock.
	// Acquire matches RunID against inherited entries in Options.TokenEnv for token re-entry.
	// An empty string omits the field from the holder JSON file, disables token re-entry, and causes FormatToken to omit the handle.
	RunID string `json:"run_id,omitempty"`
}

// Options configures lock storage, waiting, diagnostics, and token re-entry.
// DHF-REQ: keel/requirement-180
type Options struct {
	// Dir is the directory where Acquire stores lock files and holder JSON files.
	// Acquire creates Dir if it does not exist.
	// An empty string is invalid and causes Acquire and AcquireSet to return an error with the "keel/lock:" prefix.
	Dir string
	// MaxWait bounds how long Acquire, and AcquireSet per request, waits for
	// a held lock. Token re-entry through a matching TokenEnv entry returns a
	// Handle with no attempt. Otherwise Acquire opens the lock file and,
	// unless its context is already done, makes at least one non-blocking
	// attempt; a done context returns its error without an attempt. Zero
	// means exactly one such attempt: the call returns a Handle when the lock
	// is free, and a *WaitTimeoutError naming the holder at once when the
	// lock is held. Negative is invalid.
	MaxWait time.Duration
	// ReportInterval sets how often Acquire logs the current holder to Logger while waiting for a held lock, as a time.Duration.
	// Zero disables periodic wait reports.
	// A negative duration is invalid and causes Acquire and AcquireSet to return an error with the "keel/lock:" prefix.
	ReportInterval time.Duration
	// TokenEnv is the name of the environment variable that carries a token from FormatToken.
	// When the variable contains an entry matching the lock name and Holder.RunID, Acquire returns a non-owning Handle without waiting.
	// An empty string disables token re-entry.
	TokenEnv string
	// Holder is the diagnostic identity written to the lock's holder JSON file after acquisition.
	// Acquire also uses Holder.RunID for token re-entry and FormatToken output.
	// A zero Holder writes an empty JSON object, disables token re-entry, and causes FormatToken to omit the handle.
	Holder Holder
	// Logger receives asynchronous diagnostic logs for wait reports and holder file write failures.
	// Diagnostic writes run on a bounded background worker per logger, so a slow handler does not block Acquire or extend MaxWait.
	// The worker queue holds one pending diagnostic; a diagnostic that arrives while the queue is full is dropped without notice.
	// A nil Logger disables all diagnostic logging.
	Logger *slog.Logger
}

// Request is one member of an ordered lock set.
// DHF-REQ: keel/requirement-180
type Request struct {
	// Name is the lock name to acquire within Options.Dir.
	// It must be a single file name without path separators, must not be "." or "..", and must be unique within a set.
	// An empty string is invalid and causes AcquireSet to return an error with the "keel/lock:" prefix.
	Name string
	// Mode selects whether AcquireSet acquires Name as ModeExclusive or ModeShared.
	// The zero value is invalid and causes AcquireSet to return an error with the "keel/lock:" prefix.
	Mode Mode
}

// WaitTimeoutError reports that Lock remained unavailable for the configured
// maximum wait. Holder is best-effort diagnostic data and may be empty.
// DHF-REQ: keel/requirement-180
type WaitTimeoutError struct {
	// Name is the name of the lock that remained unavailable.
	// Acquire and AcquireSet always set Name to the requested lock name; an empty string appears only on a zero value.
	Name string
	// Holder is the best-effort identity read from the lock's holder JSON file when the wait timed out.
	// A zero Holder indicates the holder file was missing, unreadable, invalid, or empty.
	Holder Holder
	// Waited is the elapsed time spent waiting for the lock before timing out, as a time.Duration.
	// Acquire and AcquireSet always set it; with MaxWait zero it is the duration of the single attempt.
	Waited time.Duration
}

// Error implements the error interface.
// It returns a message with the "keel/lock:" prefix that includes Waited and Name.
func (e *WaitTimeoutError) Error() string {
	return fmt.Sprintf("keel/lock: timed out waiting %s for lock %q", e.Waited, e.Name)
}

// Handle represents an acquired lock. Release closes an owning handle's file
// descriptor. A token-reentered handle is non-owning, so Release is a no-op.
// DHF-REQ: keel/requirement-180
type Handle struct {
	name     string
	runID    string
	file     *os.File
	once     sync.Once
	released bool
	relErr   error
}

var handleStateMu sync.Mutex

// Release releases an owning handle. It is safe to call more than once.
func (h *Handle) Release() error {
	if h == nil {
		return nil
	}
	h.once.Do(func() {
		handleStateMu.Lock()
		defer handleStateMu.Unlock()
		h.released = true
		if h.file != nil {
			h.relErr = h.file.Close()
		}
	})
	return h.relErr
}

// Acquire obtains name in mode, bounded by the context and Options.MaxWait.
func Acquire(ctx context.Context, options Options, name string, mode Mode) (*Handle, error) {
	if err := validate(options, name, mode); err != nil {
		return nil, err
	}
	if err := checkPlatform(); err != nil {
		return nil, err
	}
	if tokenMatches(os.Getenv(options.TokenEnv), name, options.Holder.RunID) {
		return &Handle{name: name, runID: options.Holder.RunID}, nil
	}
	return acquirePlatform(ctx, options, name, mode)
}

// AcquireSet obtains requests in caller order. If any acquisition fails, every
// handle already acquired by this call is released before the error returns.
// DHF-REQ: keel/requirement-180
func AcquireSet(ctx context.Context, options Options, requests []Request) ([]*Handle, error) {
	names := make(map[string]struct{}, len(requests))
	for _, request := range requests {
		if err := validate(options, request.Name, request.Mode); err != nil {
			return nil, err
		}
		if _, duplicate := names[request.Name]; duplicate {
			return nil, fmt.Errorf("keel/lock: duplicate lock name %q in set", request.Name)
		}
		names[request.Name] = struct{}{}
	}

	handles := make([]*Handle, 0, len(requests))
	for _, request := range requests {
		handle, err := Acquire(ctx, options, request.Name, request.Mode)
		if err != nil {
			errs := []error{err}
			for i := len(handles) - 1; i >= 0; i-- {
				if releaseErr := handles[i].Release(); releaseErr != nil {
					errs = append(errs, fmt.Errorf("keel/lock: release %q after set acquisition failed: %w", handles[i].name, releaseErr))
				}
			}
			return nil, errors.Join(errs...)
		}
		handles = append(handles, handle)
	}
	return handles, nil
}

// FormatToken renders owning handles for use as the value of Options.TokenEnv
// in a child process. Handles without a run ID are omitted.
// DHF-REQ: keel/requirement-180
func FormatToken(handles ...*Handle) string {
	handleStateMu.Lock()
	defer handleStateMu.Unlock()
	entries := make([]tokenEntry, 0, len(handles))
	for _, handle := range handles {
		if handle != nil && handle.file != nil && !handle.released && handle.name != "" && handle.runID != "" {
			entries = append(entries, tokenEntry{Name: handle.name, RunID: handle.runID})
		}
	}
	if len(entries) == 0 {
		return ""
	}
	token, err := json.Marshal(entries)
	if err != nil {
		return ""
	}
	return string(token)
}

type tokenEntry struct {
	Name  string `json:"name"`
	RunID string `json:"run_id"`
}

func validate(options Options, name string, mode Mode) error {
	if options.Dir == "" {
		return errors.New("keel/lock: lock directory is empty")
	}
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
		return fmt.Errorf("keel/lock: invalid lock name %q", name)
	}
	if mode != ModeExclusive && mode != ModeShared {
		return fmt.Errorf("keel/lock: invalid lock mode %d", mode)
	}
	if options.MaxWait < 0 {
		return errors.New("keel/lock: max wait must not be negative")
	}
	if options.ReportInterval < 0 {
		return errors.New("keel/lock: report interval must not be negative")
	}
	return nil
}

func tokenMatches(token, name, runID string) bool {
	if token == "" || runID == "" {
		return false
	}
	var entries []tokenEntry
	if json.Unmarshal([]byte(token), &entries) != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Name == name && entry.RunID == runID {
			return true
		}
	}
	return false
}

func holderPath(options Options, name string) string {
	return filepath.Join(options.Dir, name+".holder.json")
}

func writeHolder(options Options, name string) error {
	if err := os.MkdirAll(options.Dir, 0o755); err != nil {
		return fmt.Errorf("keel/lock: create lock directory: %w", err)
	}
	temp, err := os.CreateTemp(options.Dir, "."+name+".holder-*")
	if err != nil {
		return fmt.Errorf("keel/lock: create holder temporary file: %w", err)
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("keel/lock: protect holder temporary file: %w", err)
	}
	if err := json.NewEncoder(temp).Encode(options.Holder); err != nil {
		_ = temp.Close()
		return fmt.Errorf("keel/lock: encode holder: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("keel/lock: sync holder: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("keel/lock: close holder: %w", err)
	}
	if err := os.Rename(tempName, holderPath(options, name)); err != nil {
		return fmt.Errorf("keel/lock: replace holder: %w", err)
	}
	return nil
}

func readHolder(options Options, name string) Holder {
	data, err := os.ReadFile(holderPath(options, name))
	if err != nil {
		return Holder{}
	}
	var holder Holder
	if json.Unmarshal(data, &holder) != nil {
		return Holder{}
	}
	return holder
}

func reportWait(options Options, name string) {
	if options.Logger == nil {
		return
	}
	holder := readHolder(options, name)
	options.Logger.Info("waiting for lock",
		"lock", name,
		"holder_pid", holder.PID,
		"holder_label", holder.Label,
		"holder_run_id", holder.RunID,
	)
}

func reportHolderWriteFailure(options Options, name string, err error) {
	if options.Logger == nil {
		return
	}
	dispatchDiagnostic(options.Logger, func() {
		options.Logger.Warn("failed to write lock holder", "lock", name, "error", err)
	})
}

type waitReporter struct {
	options Options
	name    string
	done    chan struct{}
	once    sync.Once
}

const (
	diagnosticQueueSize   = 1
	diagnosticIdleTimeout = 100 * time.Millisecond
)

type diagnosticDispatcher struct {
	logger  *slog.Logger
	queue   chan func()
	mu      sync.Mutex
	stopped bool
}

var diagnosticDispatchers sync.Map

func dispatchDiagnostic(logger *slog.Logger, diagnostic func()) {
	for {
		dispatcher := &diagnosticDispatcher{
			logger: logger,
			queue:  make(chan func(), diagnosticQueueSize),
		}
		actual, loaded := diagnosticDispatchers.LoadOrStore(logger, dispatcher)
		if !loaded {
			go dispatcher.run()
		}
		dispatcher = actual.(*diagnosticDispatcher)
		dispatcher.mu.Lock()
		if dispatcher.stopped {
			dispatcher.mu.Unlock()
			diagnosticDispatchers.CompareAndDelete(logger, dispatcher)
			continue
		}
		select {
		case dispatcher.queue <- diagnostic:
		default:
		}
		dispatcher.mu.Unlock()
		return
	}
}

func (d *diagnosticDispatcher) run() {
	idle := time.NewTimer(diagnosticIdleTimeout)
	defer idle.Stop()
	for {
		select {
		case diagnostic := <-d.queue:
			diagnostic()
			resetTimer(idle, diagnosticIdleTimeout)
		case <-idle.C:
			d.mu.Lock()
			if len(d.queue) == 0 {
				d.stopped = true
				diagnosticDispatchers.CompareAndDelete(d.logger, d)
				d.mu.Unlock()
				return
			}
			d.mu.Unlock()
			idle.Reset(diagnosticIdleTimeout)
		}
	}
}

func resetTimer(timer *time.Timer, duration time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(duration)
}

func newWaitReporter(options Options, name string) *waitReporter {
	if options.Logger == nil {
		return nil
	}
	reporter := &waitReporter{
		options: options,
		name:    name,
		done:    make(chan struct{}),
	}
	return reporter
}

func (r *waitReporter) report() {
	if r == nil {
		return
	}
	dispatchDiagnostic(r.options.Logger, func() {
		select {
		case <-r.done:
			return
		default:
			reportWait(r.options, r.name)
		}
	})
}

func (r *waitReporter) stop() {
	if r != nil {
		r.once.Do(func() { close(r.done) })
	}
}
