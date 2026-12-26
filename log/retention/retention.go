package retention

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Codec encodes compressed data for retention passes and declares the filename
// suffix used to name and recognize its archives. Suffix must return a
// non-empty suffix without path separators. NewWriter wraps the given
// io.Writer to write compressed bytes until closed.
// DHF-REQ: keel/requirement-198
type Codec interface {
	Suffix() string
	NewWriter(io.Writer) (io.WriteCloser, error)
}

// FileSet identifies files managed together in one directory.
type FileSet struct {
	// Name identifies the set in reports.
	Name string
	// Dir is the directory containing the set's files.
	Dir string
	// Match accepts a plain file name and returns its logical timestamp. A
	// zero timestamp makes Apply use the file's modification time.
	Match func(name string) (stamp time.Time, ok bool)
}

// Policy controls one retention pass. Zero values disable their bound.
// DHF-REQ: keel/requirement-197
type Policy struct {
	// MaxAge deletes files older than this duration. Zero disables the bound.
	MaxAge time.Duration
	// MaxBytes bounds the total matched on-disk bytes across all sets. Zero
	// disables the bound.
	MaxBytes int64
	// CompressAfter compresses plain files older than this duration. Zero
	// disables compression.
	CompressAfter time.Duration
	// KeepNewest protects this many newest files in each set from compression
	// and deletion. Zero disables protection.
	KeepNewest int
	// Codecs lists recognized compressed suffixes. The first codec writes new
	// compressed files.
	Codecs []Codec
	// Now supplies the pass clock. Nil uses time.Now.
	Now func() time.Time
}

// Totals describes matched files after a pass.
// DHF-REQ: keel/requirement-197
type Totals struct {
	// PlainCount is the number of matched plain files after the pass.
	PlainCount int
	// PlainBytes is their combined on-disk size.
	PlainBytes int64
	// CompressedCount is the number of matched codec-suffixed files after the
	// pass.
	CompressedCount int
	// CompressedBytes is their combined on-disk size.
	CompressedBytes int64
	// Oldest is the oldest logical timestamp after the pass, or zero when the
	// set is empty.
	Oldest time.Time
}

// SetReport describes one file set's pass and resulting state.
// DHF-REQ: keel/requirement-197, keel/requirement-201
type SetReport struct {
	// Name identifies the source file set.
	Name string
	// Dir is the source directory.
	Dir string
	// DeletedFiles lists deleted file names, relative to Dir.
	DeletedFiles []string
	// CompressedFiles lists plain source file names replaced by archives.
	CompressedFiles []string
	// DeletedBytes is the combined pre-deletion on-disk size.
	DeletedBytes int64
	// BytesBefore is the combined matched on-disk size before the pass.
	BytesBefore int64
	// BytesAfter is the combined matched on-disk size after the pass.
	BytesAfter int64
	// Skipped counts files protected by a held writer lock.
	Skipped int
	// Failed counts validation, lock, codec, and file or directory failures
	// recorded for the set. Zero means no failures occurred.
	Failed int
	// Errors lists one message for each failure counted in Failed, in the order
	// they occurred. Nil or empty means no failures occurred.
	Errors []string
	// DirSkipped reports that the pass could not acquire the directory pass
	// lock and left files in Dir unchanged. This occurs when another pass holds
	// the lock or when lock acquisition fails. False means the directory was
	// not skipped for a pass lock.
	DirSkipped bool
	// OverBudget reports that protected or failed files left the shared size
	// bound unmet.
	OverBudget bool
	// Totals describes the set after the pass.
	Totals Totals
}

// Report describes a complete retention pass. Plan predicts actions and counts;
// Apply reports completed actions and counts.
// DHF-REQ: keel/requirement-197, keel/requirement-201
type Report struct {
	// Sets contains one report for each input FileSet, in input order. When
	// the input slice is empty and Policy validation fails, Sets contains one
	// unnamed SetReport holding the validation error. When the input slice is
	// empty and Policy is valid, Sets is empty.
	Sets []SetReport
	// Incomplete reports that context cancellation stopped the pass before its
	// next file operation.
	Incomplete bool
	changed    bool
}

// Changed reports whether any managed file was deleted, compressed, or cleaned up.
func (r Report) Changed() bool {
	if r.changed {
		return true
	}
	for _, set := range r.Sets {
		if len(set.DeletedFiles) > 0 || len(set.CompressedFiles) > 0 {
			return true
		}
	}
	return false
}

// ByDir aggregates set reports by directory.
func (r Report) ByDir() map[string]SetReport {
	byDir := make(map[string]SetReport)
	for _, set := range r.Sets {
		a := byDir[set.Dir]
		a.Dir = set.Dir
		a.DeletedBytes = addBytes(a.DeletedBytes, set.DeletedBytes)
		a.DeletedFiles = append(a.DeletedFiles, set.DeletedFiles...)
		a.CompressedFiles = append(a.CompressedFiles, set.CompressedFiles...)
		a.BytesBefore = addBytes(a.BytesBefore, set.BytesBefore)
		a.BytesAfter = addBytes(a.BytesAfter, set.BytesAfter)
		a.Skipped += set.Skipped
		a.Failed += set.Failed
		a.Errors = append(a.Errors, set.Errors...)
		a.DirSkipped = a.DirSkipped || set.DirSkipped
		a.OverBudget = a.OverBudget || set.OverBudget
		a.Totals.PlainCount += set.Totals.PlainCount
		a.Totals.PlainBytes = addBytes(a.Totals.PlainBytes, set.Totals.PlainBytes)
		a.Totals.CompressedCount += set.Totals.CompressedCount
		a.Totals.CompressedBytes = addBytes(a.Totals.CompressedBytes, set.Totals.CompressedBytes)
		if a.Totals.Oldest.IsZero() || (!set.Totals.Oldest.IsZero() && set.Totals.Oldest.Before(a.Totals.Oldest)) {
			a.Totals.Oldest = set.Totals.Oldest
		}
		byDir[set.Dir] = a
	}
	return byDir
}

type entry struct {
	set        int
	path, name string
	stamp      time.Time
	size       int64
	compressed bool
	protected  bool
	removed    bool
	virtual    bool // An archive evaluated by Plan, absent from the filesystem.
}

var removeFile = os.Remove
var renameFile = os.Rename
var chtimesFile = os.Chtimes
var readDirectory = os.ReadDir
var beforeFileOperation = func(string) {}
var acquireDirectoryPassLock = acquirePassLock

// Apply enforces p on sets and returns a report of completed actions and
// resulting totals. It validates sets and p first. Validation errors stop the
// pass before touching files and appear in Report.Sets.
//
// On Linux, Apply acquires an exclusive pass lock for each unique canonical
// directory without waiting and releases all locks before returning. When
// another pass holds a directory lock, Apply leaves files in that directory
// unchanged and sets DirSkipped. Concurrent calls on the same directory are
// safe on Linux because contending passes skip the locked directory.
//
// In each unlocked directory, Apply removes stale temporary archives for codecs
// in p.Codecs. It compresses eligible plain files older than CompressAfter with
// the first codec in p.Codecs. It then deletes eligible files older than MaxAge
// and deletes the oldest eligible files across all sets until total matched
// bytes do not exceed MaxBytes. It protects the KeepNewest newest files in each
// set and skips files held by a writer lock on Linux. Apply records individual
// lock, codec, and file or directory errors in SetReport.Failed and
// SetReport.Errors and continues remaining work.
//
// Apply checks ctx before directory locks, directory reads, and each file
// operation. When ctx is canceled or its deadline expires, Apply stops before
// the next operation, sets Report.Incomplete, and returns partial results.
// DHF-REQ: keel/requirement-197
func Apply(ctx context.Context, p Policy, sets []FileSet) Report {
	return run(ctx, p, sets, mutateExecutor{})
}

// DHF-REQ: keel/requirement-201
func run(ctx context.Context, p Policy, sets []FileSet, executor passExecutor) (r Report) {
	r.Sets = make([]SetReport, len(sets))
	for i, set := range sets {
		r.Sets[i] = SetReport{Name: set.Name, Dir: set.Dir}
		if set.Dir == "" {
			fail(&r.Sets[i], "invalid file set: directory must not be empty")
			return r
		}
	}
	sets = canonicalFileSets(sets)
	r = Report{Sets: make([]SetReport, len(sets))}
	for i, set := range sets {
		r.Sets[i] = SetReport{Name: set.Name, Dir: set.Dir}
	}
	if p.MaxAge < 0 || p.MaxBytes < 0 || p.CompressAfter < 0 || p.KeepNewest < 0 {
		if len(r.Sets) == 0 {
			r.Sets = append(r.Sets, SetReport{})
		}
		fail(&r.Sets[0], "invalid policy: values must not be negative")
		return r
	}
	for _, codec := range p.Codecs {
		if codec == nil || codec.Suffix() == "" || strings.ContainsAny(codec.Suffix(), `/\\`) {
			if len(r.Sets) == 0 {
				r.Sets = append(r.Sets, SetReport{})
			}
			fail(&r.Sets[0], "invalid policy: codecs must be non-nil and have a filename suffix without path separators")
			return r
		}
	}
	for i, codec := range p.Codecs {
		for j, other := range p.Codecs {
			if i != j && codec.Suffix()+".tmp" == other.Suffix() {
				if len(r.Sets) == 0 {
					r.Sets = append(r.Sets, SetReport{})
				}
				fail(&r.Sets[0], fmt.Sprintf("invalid policy: codec suffix %q occupies the temporary namespace of %q", other.Suffix(), codec.Suffix()))
				return r
			}
		}
	}
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	skipped, handles := acquireDirectoryLocks(ctx, &r, sets, executor)
	defer func() {
		for i := len(handles) - 1; i >= 0; i-- {
			if err := handles[i].handle.Release(); err != nil {
				for _, set := range handles[i].sets {
					fail(&r.Sets[set], fmt.Sprintf("release directory lock: %v", err))
				}
			}
		}
	}()
	entries := scan(ctx, &r, sets, p, skipped)
	if r.Incomplete {
		finishTotals(ctx, &r, entries)
		return r
	}
	protectNewest(entries, len(sets), p.KeepNewest)
	removeStaleTemps(ctx, &r, sets, p, skipped, entries, executor)
	if p.CompressAfter > 0 && len(p.Codecs) > 0 && !r.Incomplete {
		for _, e := range ordered(entries) {
			if e.protected || e.compressed || e.removed || now.Sub(e.stamp) <= p.CompressAfter {
				continue
			}
			if !beforeOperation(ctx, &r) {
				break
			}
			if compressed := executor.compress(&r.Sets[e.set], e, p.Codecs[0]); compressed != nil {
				r.Sets[e.set].CompressedFiles = append(r.Sets[e.set].CompressedFiles, e.name)
				for _, existing := range entries {
					if existing != e && canonicalPath(existing.path) == canonicalPath(compressed.path) {
						existing.removed = true
					}
				}
				entries = append(entries, compressed)
			}
		}
	}

	if p.MaxAge > 0 && !r.Incomplete {
		for _, e := range ordered(entries) {
			if e.protected || e.removed || now.Sub(e.stamp) <= p.MaxAge {
				continue
			}
			if !beforeOperation(ctx, &r) {
				break
			}
			removeWith(&r.Sets[e.set], e, executor)
		}
	}
	if p.MaxBytes > 0 && !r.Incomplete {
		total := sumEntryBytes(entries)
		for _, e := range ordered(entries) {
			if !total.above(p.MaxBytes) {
				break
			}
			if e.protected || e.removed {
				continue
			}
			if !beforeOperation(ctx, &r) {
				break
			}
			removed := removeWith(&r.Sets[e.set], e, executor)
			if removed || e.removed {
				total.sub(e.size)
			}
		}
		if total.above(p.MaxBytes) {
			for i := range r.Sets {
				r.Sets[i].OverBudget = true
			}
		}
	}
	finishTotals(ctx, &r, entries)
	return r
}

func scan(ctx context.Context, r *Report, sets []FileSet, p Policy, skipped []bool) []*entry {
	var result []*entry
	seen := make(map[string]struct{})
	for i, set := range sets {
		if !beforeOperation(ctx, r) {
			break
		}
		dirEntries, err := readDirectory(set.Dir)
		if err != nil {
			fail(&r.Sets[i], fmt.Sprintf("read directory: %v", err))
			continue
		}
		for _, de := range dirEntries {
			if de.IsDir() || set.Match == nil {
				continue
			}
			stamp, compressed, ok := matchName(set, p.Codecs, de.Name())
			if !ok {
				continue
			}
			if !beforeOperation(ctx, r) {
				return result
			}
			info, err := de.Info()
			if err != nil {
				if !os.IsNotExist(err) {
					fail(&r.Sets[i], fmt.Sprintf("stat %s: %v", de.Name(), err))
				}
				continue
			}
			path := filepath.Join(set.Dir, de.Name())
			identity := canonicalPath(path)
			if _, duplicate := seen[identity]; duplicate {
				continue
			}
			seen[identity] = struct{}{}
			if stamp.IsZero() {
				stamp = info.ModTime()
			}
			e := &entry{set: i, path: path, name: de.Name(), stamp: stamp, size: info.Size(), compressed: compressed, protected: skipped[i]}
			result = append(result, e)
			r.Sets[i].BytesBefore = addBytes(r.Sets[i].BytesBefore, info.Size())
		}
	}
	return result
}

func matchName(set FileSet, codecs []Codec, name string) (stamp time.Time, compressed, ok bool) {
	if set.Match == nil {
		return time.Time{}, false, false
	}
	if stamp, ok := set.Match(name); ok {
		return stamp, false, true
	}
	for _, codec := range codecs {
		if codec == nil || codec.Suffix() == "" || !strings.HasSuffix(name, codec.Suffix()) {
			continue
		}
		base := strings.TrimSuffix(name, codec.Suffix())
		if stamp, ok := set.Match(base); ok {
			return stamp, true, true
		}
	}
	return time.Time{}, false, false
}

func removeStaleTemps(ctx context.Context, r *Report, sets []FileSet, p Policy, skipped []bool, entries []*entry, executor passExecutor) {
	byPath := make(map[string]*entry, len(entries))
	for _, e := range entries {
		byPath[canonicalPath(e.path)] = e
	}
	for i, set := range sets {
		if skipped[i] {
			continue
		}
		if !beforeOperation(ctx, r) {
			return
		}
		dirEntries, err := readDirectory(set.Dir)
		if err != nil {
			fail(&r.Sets[i], fmt.Sprintf("read directory again for stale temporaries: %v", err))
			continue
		}
		for _, de := range dirEntries {
			if de.IsDir() {
				continue
			}
			for _, codec := range p.Codecs {
				if codec == nil || codec.Suffix() == "" {
					continue
				}
				suffix := codec.Suffix() + ".tmp"
				if !strings.HasSuffix(de.Name(), suffix) || set.Match == nil {
					continue
				}
				base := strings.TrimSuffix(de.Name(), suffix)
				if _, ok := set.Match(base); !ok {
					continue
				}
				if !beforeOperation(ctx, r) {
					return
				}
				info, err := de.Info()
				if err != nil {
					if !os.IsNotExist(err) {
						fail(&r.Sets[i], fmt.Sprintf("stat stale temporary %s: %v", de.Name(), err))
					}
					break
				}
				if !info.Mode().IsRegular() {
					break
				}
				path := filepath.Join(set.Dir, de.Name())
				temporary := &entry{set: i, path: path, name: de.Name(), size: info.Size()}
				opened, ok := operationFile(&r.Sets[i], temporary)
				if ok {
					removed := executor.removeOpened(&r.Sets[i], temporary)
					if closeErr := opened.Close(); closeErr != nil {
						fail(&r.Sets[i], fmt.Sprintf("release writer lock for stale temporary %s: %v", de.Name(), closeErr))
					}
					if !removed {
						break
					}
					r.changed = true
					if e := byPath[canonicalPath(path)]; e != nil {
						e.removed = true
					}
				}
				break
			}
		}
	}
}

// DHF-REQ: keel/requirement-198
// DHF-REQ: keel/requirement-199 keel/ac-916
func (mutateExecutor) compress(report *SetReport, e *entry, codec Codec) *entry {
	tempPath := e.path + codec.Suffix() + ".tmp"
	finalPath := e.path + codec.Suffix()
	source, ok := operationFile(report, e)
	if !ok {
		return nil
	}
	defer func() {
		if err := source.Close(); err != nil {
			fail(report, fmt.Sprintf("release writer lock for %s: %v", e.name, err))
		}
	}()
	sourceInfo, err := source.Stat()
	if err != nil {
		fail(report, fmt.Sprintf("stat source for %s: %v", e.name, err))
		e.protected = true
		return nil
	}
	temp, err := os.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		fail(report, fmt.Sprintf("create temporary for %s: %v", e.name, err))
		e.protected = true
		return nil
	}
	closed := false
	cleanup := func() {
		if !closed {
			if err := temp.Close(); err != nil {
				fail(report, fmt.Sprintf("close temporary for %s: %v", e.name, err))
			}
			closed = true
		}
		if err := removeFile(tempPath); err != nil && !os.IsNotExist(err) {
			fail(report, fmt.Sprintf("remove temporary for %s: %v", e.name, err))
		}
	}
	w, err := codec.NewWriter(temp)
	if err == nil && w == nil {
		err = errors.New("codec returned a nil writer")
	}
	if err == nil {
		_, err = io.Copy(w, source)
	}
	if closeErr := closeIfNotNil(w); err == nil {
		err = closeErr
	}
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	closed = true
	if err != nil {
		fail(report, fmt.Sprintf("compress %s: %v", e.name, err))
		cleanup()
		e.protected = true
		return nil
	}
	afterCopy, err := source.Stat()
	if err != nil || !sameSource(sourceInfo, afterCopy) {
		fail(report, fmt.Sprintf("source changed during compression of %s (stat error: %v)", e.name, err))
		cleanup()
		e.protected = true
		return nil
	}
	mtime := sourceInfo.ModTime()
	if err := chtimesFile(tempPath, mtime, mtime); err != nil {
		fail(report, fmt.Sprintf("preserve modification time for %s: %v", e.name, err))
		cleanup()
		e.protected = true
		return nil
	}
	info, err := os.Stat(tempPath)
	if err != nil {
		fail(report, fmt.Sprintf("stat temporary for %s: %v", e.name, err))
		cleanup()
		e.protected = true
		return nil
	}
	if err := renameFile(tempPath, finalPath); err != nil {
		fail(report, fmt.Sprintf("publish compressed %s atomically: %v", e.name, err))
		cleanup()
		e.protected = true
		return nil
	}
	published := &entry{set: e.set, path: finalPath, name: e.name + codec.Suffix(), stamp: e.stamp, size: info.Size(), compressed: true}
	beforeUnlink, err := os.Lstat(e.path)
	// DHF-REQ: keel/requirement-199
	// DHF-REQ: keel/ac-917
	if os.IsNotExist(err) {
		e.removed = true
		return published
	}
	if err != nil || !sameSource(sourceInfo, beforeUnlink) {
		fail(report, fmt.Sprintf("source changed before unlink of %s (stat error: %v)", e.name, err))
		if err := removeFile(finalPath); err != nil && !os.IsNotExist(err) {
			fail(report, fmt.Sprintf("remove compressed archive for %s: %v", e.name, err))
		}
		e.protected = true
		return nil
	}
	removeOpened(report, e)
	return published
}

// DHF-REQ: keel/requirement-199 keel/ac-916
func sameSource(before, after os.FileInfo) bool {
	return os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

func closeIfNotNil(w io.WriteCloser) error {
	if w == nil {
		return nil
	}
	return w.Close()
}

func protectNewest(entries []*entry, setCount, keep int) {
	if keep == 0 {
		return
	}
	for set := 0; set < setCount; set++ {
		var own []*entry
		for _, e := range entries {
			if e.set == set {
				own = append(own, e)
			}
		}
		sort.SliceStable(own, func(i, j int) bool { return own[i].stamp.After(own[j].stamp) })
		for i := 0; i < keep && i < len(own); i++ {
			own[i].protected = true
		}
	}
}

func ordered(entries []*entry) []*entry {
	result := append([]*entry(nil), entries...)
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].stamp.Equal(result[j].stamp) {
			return result[i].path < result[j].path
		}
		return result[i].stamp.Before(result[j].stamp)
	})
	return result
}

func remove(report *SetReport, e *entry) bool {
	return removeWith(report, e, mutateExecutor{})
}

func removeWith(report *SetReport, e *entry, executor passExecutor) bool {
	if e.virtual {
		return recordRemoval(report, e, executor)
	}
	f, ok := operationFile(report, e)
	if !ok {
		return false
	}
	defer func() {
		if err := f.Close(); err != nil {
			fail(report, fmt.Sprintf("release writer lock for %s: %v", e.name, err))
		}
	}()
	return recordRemoval(report, e, executor)
}

func recordRemoval(report *SetReport, e *entry, executor passExecutor) bool {
	if !executor.removeOpened(report, e) {
		return false
	}
	report.DeletedFiles = append(report.DeletedFiles, e.name)
	report.DeletedBytes = addBytes(report.DeletedBytes, e.size)
	return true
}

func removeOpened(report *SetReport, e *entry) bool {
	if err := removeFile(e.path); err != nil {
		if os.IsNotExist(err) {
			e.removed = true
			return false
		}
		fail(report, fmt.Sprintf("remove %s: %v", e.name, err))
		e.protected = true
		return false
	}
	e.removed = true
	return true
}
func operationFile(report *SetReport, e *entry) (*os.File, bool) {
	if e.protected || e.removed {
		return nil, false
	}
	beforeFileOperation(e.path)
	f, held, missing, err := acquireWriterFile(e.path)
	if missing {
		e.removed = true
		return nil, false
	}
	if err != nil {
		fail(report, fmt.Sprintf("probe writer lock for %s: %v", e.name, err))
		e.protected = true
		return nil, false
	}
	if held {
		report.Skipped++
		e.protected = true
		return nil, false
	}
	return f, true
}

// DHF-REQ: keel/requirement-199
type heldDirectoryLock struct {
	handle passHandle
	sets   []int
}

func acquireDirectoryLocks(ctx context.Context, r *Report, sets []FileSet, executor passExecutor) ([]bool, []heldDirectoryLock) {
	skipped := make([]bool, len(sets))
	indices := make(map[string][]int)
	for i, set := range sets {
		dir := canonicalDirectory(set.Dir)
		indices[dir] = append(indices[dir], i)
	}
	dirs := make([]string, 0, len(indices))
	for dir := range indices {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	var handles []heldDirectoryLock
	for _, dir := range dirs {
		if !beforeOperation(ctx, r) {
			for _, i := range indices[dir] {
				skipped[i] = true
			}
			continue
		}
		handle, err := executor.acquirePassLock(ctx, dir)
		if err == nil {
			if handle != nil {
				handles = append(handles, heldDirectoryLock{handle: handle, sets: append([]int(nil), indices[dir]...)})
			}
			continue
		}
		for _, i := range indices[dir] {
			skipped[i] = true
			r.Sets[i].DirSkipped = true
			if !passLockHeld(err) {
				fail(&r.Sets[i], fmt.Sprintf("acquire directory lock: %v", err))
			}
		}
	}
	return skipped, handles
}

func canonicalDirectory(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return resolved
	}
	return filepath.Clean(abs)
}

func canonicalFileSets(sets []FileSet) []FileSet {
	canonical := append([]FileSet(nil), sets...)
	for i := range canonical {
		canonical[i].Dir = canonicalDirectory(canonical[i].Dir)
	}
	return canonical
}

func canonicalPath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved
	}
	abs, err := filepath.Abs(path)
	if err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(path)
}

type byteTotal struct{ value big.Int }

func sumEntryBytes(entries []*entry) byteTotal {
	var total byteTotal
	for _, e := range entries {
		if !e.removed {
			total.value.Add(&total.value, big.NewInt(e.size))
		}
	}
	return total
}

func (t *byteTotal) sub(size int64) { t.value.Sub(&t.value, big.NewInt(size)) }

func (t *byteTotal) above(limit int64) bool {
	var bound big.Int
	bound.SetInt64(limit)
	return t.value.Cmp(&bound) > 0
}

func addBytes(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func beforeOperation(ctx context.Context, r *Report) bool {
	if ctx.Err() == nil {
		return true
	}
	r.Incomplete = true
	return false
}

func fail(report *SetReport, message string) {
	report.Failed++
	report.Errors = append(report.Errors, message)
}

func finishTotals(ctx context.Context, r *Report, entries []*entry) {
	for i := range r.Sets {
		r.Sets[i].Totals = Totals{}
	}
	seen := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if !beforeOperation(ctx, r) {
			break
		}
		if e.removed {
			continue
		}
		identity := canonicalPath(e.path)
		if _, duplicate := seen[identity]; duplicate {
			continue
		}
		seen[identity] = struct{}{}
		t := &r.Sets[e.set].Totals
		if e.compressed {
			t.CompressedCount++
			t.CompressedBytes = addBytes(t.CompressedBytes, e.size)
		} else {
			t.PlainCount++
			t.PlainBytes = addBytes(t.PlainBytes, e.size)
		}
		if t.Oldest.IsZero() || e.stamp.Before(t.Oldest) {
			t.Oldest = e.stamp
		}
	}
	for i := range r.Sets {
		r.Sets[i].BytesAfter = addBytes(r.Sets[i].Totals.PlainBytes, r.Sets[i].Totals.CompressedBytes)
	}
}
