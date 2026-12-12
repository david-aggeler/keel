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

// Codec creates compressed files with a stable name suffix.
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
type Totals struct {
	// PlainFiles is the number of matched plain files after the pass.
	PlainFiles int
	// PlainBytes is their combined on-disk size.
	PlainBytes int64
	// CompressedFiles is the number of matched codec-suffixed files after the
	// pass.
	CompressedFiles int
	// CompressedBytes is their combined on-disk size.
	CompressedBytes int64
	// Oldest is the oldest logical timestamp after the pass, or zero when the
	// set is empty.
	Oldest time.Time
}

// SetReport describes one file set's pass and resulting state.
type SetReport struct {
	// Name identifies the source file set.
	Name string
	// Dir is the source directory.
	Dir string
	// Deleted counts files deleted by age or size bounds.
	Deleted int
	// Compressed counts plain files replaced with compressed files.
	Compressed int
	// DeletedBytes is the combined pre-deletion on-disk size.
	DeletedBytes int64
	// BytesBefore is the combined matched on-disk size before the pass.
	BytesBefore int64
	// BytesAfter is the combined matched on-disk size after the pass.
	BytesAfter int64
	// Skipped counts files protected by a held writer lock.
	Skipped int
	// Failed counts file or directory operations that failed.
	Failed int
	// Errors contains the corresponding operation failure messages.
	Errors []string
	// DirSkipped reports that another process held the directory pass lock.
	DirSkipped bool
	// OverBudget reports that protected or failed files left the shared size
	// bound unmet.
	OverBudget bool
	// Totals describes the set after the pass.
	Totals Totals
}

// Report describes a complete retention pass.
type Report struct {
	// Sets contains one report for each input FileSet, in input order.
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
		if set.Deleted > 0 || set.Compressed > 0 {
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
		a.Deleted += set.Deleted
		a.DeletedBytes = addBytes(a.DeletedBytes, set.DeletedBytes)
		a.Compressed += set.Compressed
		a.BytesBefore = addBytes(a.BytesBefore, set.BytesBefore)
		a.BytesAfter = addBytes(a.BytesAfter, set.BytesAfter)
		a.Skipped += set.Skipped
		a.Failed += set.Failed
		a.Errors = append(a.Errors, set.Errors...)
		a.DirSkipped = a.DirSkipped || set.DirSkipped
		a.OverBudget = a.OverBudget || set.OverBudget
		a.Totals.PlainFiles += set.Totals.PlainFiles
		a.Totals.PlainBytes = addBytes(a.Totals.PlainBytes, set.Totals.PlainBytes)
		a.Totals.CompressedFiles += set.Totals.CompressedFiles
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
	info       os.FileInfo
	mtimeStamp bool
	compressed bool
	protected  bool
	removed    bool
}

var removeFile = os.Remove
var renameFile = os.Rename
var statFile = os.Stat
var readDirectory = os.ReadDir
var beforeFileOperation = func(string) {}
var beforePathRemoval = func(string) {}
var beforeCompressedPublish = func(string) {}
var beforeCompressedCommit = func(string) {}
var acquireDirectoryPassLock = acquirePassLock

// Apply applies p to sets.
// DHF-REQ: keel/requirement-197
func Apply(ctx context.Context, p Policy, sets []FileSet) (r Report) {
	for _, set := range sets {
		if set.Dir == "" {
			r.Sets = make([]SetReport, len(sets))
			for i, candidate := range sets {
				r.Sets[i] = SetReport{Name: candidate.Name, Dir: candidate.Dir}
			}
			fail(&r.Sets[0], "invalid file set: directory must not be empty")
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
	skipped, handles := acquireDirectoryLocks(ctx, &r, sets)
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
		finishTotals(&r, entries)
		return r
	}
	protectNewest(entries, len(sets), p.KeepNewest)
	removeStaleTemps(ctx, &r, sets, p, skipped, entries)
	if p.CompressAfter > 0 && len(p.Codecs) > 0 && !r.Incomplete {
		for _, e := range ordered(entries) {
			if e.protected || e.compressed || e.removed || now.Sub(e.stamp) <= p.CompressAfter {
				continue
			}
			if !beforeOperation(ctx, &r) {
				break
			}
			if compressed := compress(&r.Sets[e.set], e, p.Codecs[0]); compressed != nil {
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
			remove(&r.Sets[e.set], e)
		}
	}
	if p.MaxBytes > 0 && !r.Incomplete {
		locked := make(map[*entry]*os.File)
		for _, e := range entries {
			if e.protected || e.removed {
				continue
			}
			if !beforeOperation(ctx, &r) {
				break
			}
			if f, ok := operationFile(&r.Sets[e.set], e); ok {
				locked[e] = f
			}
		}
		defer func() {
			for e, f := range locked {
				if err := f.Close(); err != nil {
					fail(&r.Sets[e.set], fmt.Sprintf("release writer lock for %s: %v", e.name, err))
				}
			}
		}()
		if r.Incomplete {
			finishTotals(&r, entries)
			return r
		}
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
			removed := false
			if f := locked[e]; f != nil {
				removed = removeOpened(&r.Sets[e.set], e, f)
				if removed {
					r.Sets[e.set].Deleted++
					r.Sets[e.set].DeletedBytes = addBytes(r.Sets[e.set].DeletedBytes, e.size)
				}
			} else if e.removed {
				removed = true
			}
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
	finishTotals(&r, entries)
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
			if !info.Mode().IsRegular() {
				continue
			}
			path := filepath.Join(set.Dir, de.Name())
			identity := canonicalPath(path)
			if _, duplicate := seen[identity]; duplicate {
				continue
			}
			seen[identity] = struct{}{}
			mtimeStamp := stamp.IsZero()
			if mtimeStamp {
				stamp = info.ModTime()
			}
			e := &entry{set: i, path: path, name: de.Name(), stamp: stamp, size: info.Size(), info: info, mtimeStamp: mtimeStamp, compressed: compressed, protected: skipped[i]}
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

func removeStaleTemps(ctx context.Context, r *Report, sets []FileSet, p Policy, skipped []bool, entries []*entry) {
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
				temporary := &entry{set: i, path: path, name: de.Name(), size: info.Size(), info: info}
				opened, ok := operationFile(&r.Sets[i], temporary)
				if ok {
					removed := removeOpened(&r.Sets[i], temporary, opened)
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
func compress(report *SetReport, e *entry, codec Codec) *entry {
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
	destination, held, missing, err := acquireWriterFile(finalPath)
	if err != nil {
		fail(report, fmt.Sprintf("probe destination writer lock for %s: %v", e.name, err))
		e.protected = true
		return nil
	}
	if held {
		report.Skipped++
		e.protected = true
		return nil
	}
	if !missing {
		destinationInfo, statErr := destination.Stat()
		if statErr != nil {
			fail(report, fmt.Sprintf("stat compressed destination for %s: %v", e.name, statErr))
			_ = destination.Close()
			e.protected = true
			return nil
		}
		if !destinationInfo.Mode().IsRegular() {
			fail(report, fmt.Sprintf("compressed destination is not a regular file: %s", e.name))
			_ = destination.Close()
			e.protected = true
			return nil
		}
		defer func() {
			if err := destination.Close(); err != nil {
				fail(report, fmt.Sprintf("release destination writer lock for %s: %v", e.name, err))
			}
		}()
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
	info, err := os.Stat(tempPath)
	if err != nil {
		fail(report, fmt.Sprintf("stat temporary for %s: %v", e.name, err))
		cleanup()
		e.protected = true
		return nil
	}
	beforeCompressedPublish(finalPath)
	if missing {
		late, lateHeld, lateMissing, lateErr := acquireWriterFile(finalPath)
		if lateErr != nil {
			fail(report, fmt.Sprintf("revalidate destination writer lock for %s: %v", e.name, lateErr))
			cleanup()
			e.protected = true
			return nil
		}
		if !lateMissing {
			if late != nil {
				_ = late.Close()
			}
			if lateHeld {
				report.Skipped++
			} else {
				fail(report, fmt.Sprintf("compressed destination appeared before publication: %s", e.name))
			}
			cleanup()
			e.protected = true
			return nil
		}
	} else if !sameOpenFile(destination, finalPath) {
		fail(report, fmt.Sprintf("compressed destination changed before publication: %s", e.name))
		cleanup()
		e.protected = true
		return nil
	}
	beforeCompressedCommit(finalPath)
	var publishErr error
	if missing {
		publishErr = os.Link(tempPath, finalPath)
		if publishErr == nil {
			publishErr = removeFile(tempPath)
		}
	} else {
		publishErr = renameFile(tempPath, finalPath)
	}
	if publishErr != nil {
		fail(report, fmt.Sprintf("publish compressed %s atomically: %v", e.name, publishErr))
		cleanup()
		e.protected = true
		return nil
	}
	publishedInfo, statErr := statFile(finalPath)
	if statErr != nil {
		fail(report, fmt.Sprintf("stat published compressed %s: %v", e.name, statErr))
		e.protected = true
		return nil
	}
	published := &entry{set: e.set, path: finalPath, name: e.name + codec.Suffix(), stamp: e.stamp, size: info.Size(), info: publishedInfo, compressed: true}
	report.Compressed++
	removeOpened(report, e, source)
	return published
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
	f, ok := operationFile(report, e)
	if !ok {
		return false
	}
	defer func() {
		if err := f.Close(); err != nil {
			fail(report, fmt.Sprintf("release writer lock for %s: %v", e.name, err))
		}
	}()
	if !removeOpened(report, e, f) {
		return false
	}
	report.Deleted++
	report.DeletedBytes = addBytes(report.DeletedBytes, e.size)
	return true
}

func removeOpened(report *SetReport, e *entry, opened *os.File) bool {
	beforePathRemoval(e.path)
	openedInfo, err := opened.Stat()
	if err != nil {
		fail(report, fmt.Sprintf("stat open source %s: %v", e.name, err))
		e.protected = true
		return false
	}
	tomb, err := os.CreateTemp(filepath.Dir(e.path), "."+filepath.Base(e.path)+".retention-delete-")
	if err != nil {
		fail(report, fmt.Sprintf("reserve removal path for %s: %v", e.name, err))
		e.protected = true
		return false
	}
	tombPath := tomb.Name()
	if err := tomb.Close(); err != nil {
		_ = os.Remove(tombPath)
		fail(report, fmt.Sprintf("close removal path for %s: %v", e.name, err))
		e.protected = true
		return false
	}
	if err := renameFile(e.path, tombPath); err != nil {
		_ = os.Remove(tombPath)
		if os.IsNotExist(err) {
			e.removed = true
			return false
		}
		fail(report, fmt.Sprintf("isolate %s for removal: %v", e.name, err))
		e.protected = true
		return false
	}
	tombInfo, err := statFile(tombPath)
	if os.IsNotExist(err) {
		e.removed = true
		return false
	}
	if err != nil {
		fail(report, fmt.Sprintf("stat isolated source %s: %v", e.name, err))
		restoreIsolated(report, e, tombPath)
		e.protected = true
		return false
	}
	if !os.SameFile(openedInfo, tombInfo) {
		restoreIsolated(report, e, tombPath)
		fail(report, fmt.Sprintf("source pathname changed before removal: %s", e.name))
		e.protected = true
		return false
	}
	if err := removeFile(tombPath); err != nil {
		if os.IsNotExist(err) {
			e.removed = true
			return false
		}
		restoreIsolated(report, e, tombPath)
		fail(report, fmt.Sprintf("remove %s: %v", e.name, err))
		e.protected = true
		return false
	}
	e.removed = true
	return true
}

func restoreIsolated(report *SetReport, e *entry, tombPath string) {
	if err := os.Link(tombPath, e.path); err != nil {
		fail(report, fmt.Sprintf("restore %s: %v", e.name, err))
		// The isolated inode may be a writer-locked pathname replacement. Keep
		// it under the isolation name when its original pathname was recreated;
		// deleting it here would destroy a file retention never locked.
		return
	}
	if err := os.Remove(tombPath); err != nil {
		fail(report, fmt.Sprintf("remove restored isolation path for %s: %v", e.name, err))
	}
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
	info, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		if os.IsNotExist(statErr) {
			e.removed = true
			return nil, false
		}
		fail(report, fmt.Sprintf("stat locked source %s: %v", e.name, statErr))
		e.protected = true
		return nil, false
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		e.removed = true
		return nil, false
	}
	if e.info != nil {
		if !os.SameFile(e.info, info) {
			_ = f.Close()
			e.info = info
			e.size = info.Size()
			if e.mtimeStamp {
				e.stamp = info.ModTime()
			}
			e.protected = true
			return nil, false
		}
		e.info = info
		e.size = info.Size()
		if e.mtimeStamp {
			e.stamp = info.ModTime()
		}
	}
	return f, true
}

func sameOpenFile(opened *os.File, path string) bool {
	if opened == nil {
		return false
	}
	openedInfo, err := opened.Stat()
	if err != nil {
		return false
	}
	pathInfo, err := os.Stat(path)
	return err == nil && os.SameFile(openedInfo, pathInfo)
}

// DHF-REQ: keel/requirement-199
type heldDirectoryLock struct {
	handle passHandle
	sets   []int
}

func acquireDirectoryLocks(ctx context.Context, r *Report, sets []FileSet) ([]bool, []heldDirectoryLock) {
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
		handle, err := acquireDirectoryPassLock(ctx, dir)
		if err == nil {
			handles = append(handles, heldDirectoryLock{handle: handle, sets: append([]int(nil), indices[dir]...)})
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

func finishTotals(r *Report, entries []*entry) {
	for i := range r.Sets {
		r.Sets[i].Totals = Totals{}
	}
	seen := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		identity := canonicalPath(e.path)
		if _, duplicate := seen[identity]; duplicate {
			continue
		}
		seen[identity] = struct{}{}
		info, err := statFile(e.path)
		if err != nil {
			if !os.IsNotExist(err) {
				fail(&r.Sets[e.set], fmt.Sprintf("stat final total %s: %v", e.name, err))
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		e.removed = false
		e.size = info.Size()
		if e.mtimeStamp {
			e.stamp = info.ModTime()
		}
		t := &r.Sets[e.set].Totals
		if e.compressed {
			t.CompressedFiles++
			t.CompressedBytes = addBytes(t.CompressedBytes, info.Size())
		} else {
			t.PlainFiles++
			t.PlainBytes = addBytes(t.PlainBytes, info.Size())
		}
		if t.Oldest.IsZero() || e.stamp.Before(t.Oldest) {
			t.Oldest = e.stamp
		}
	}
	for i := range r.Sets {
		r.Sets[i].BytesAfter = addBytes(r.Sets[i].Totals.PlainBytes, r.Sets[i].Totals.CompressedBytes)
	}
}
