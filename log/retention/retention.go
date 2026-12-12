package retention

import (
	"context"
	"errors"
	"fmt"
	"io"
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
}

// Changed reports whether any file was deleted or compressed.
func (r Report) Changed() bool {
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
		a.DeletedBytes += set.DeletedBytes
		a.Compressed += set.Compressed
		a.BytesBefore += set.BytesBefore
		a.BytesAfter += set.BytesAfter
		a.Skipped += set.Skipped
		a.Failed += set.Failed
		a.Errors = append(a.Errors, set.Errors...)
		a.DirSkipped = a.DirSkipped || set.DirSkipped
		a.OverBudget = a.OverBudget || set.OverBudget
		a.Totals.PlainFiles += set.Totals.PlainFiles
		a.Totals.PlainBytes += set.Totals.PlainBytes
		a.Totals.CompressedFiles += set.Totals.CompressedFiles
		a.Totals.CompressedBytes += set.Totals.CompressedBytes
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
}

var removeFile = os.Remove
var beforeFileOperation = func(string) {}

// Apply applies p to sets.
// DHF-REQ: keel/requirement-197
func Apply(ctx context.Context, p Policy, sets []FileSet) Report {
	r := Report{Sets: make([]SetReport, len(sets))}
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
		if codec == nil || codec.Suffix() == "" {
			if len(r.Sets) == 0 {
				r.Sets = append(r.Sets, SetReport{})
			}
			fail(&r.Sets[0], "invalid policy: codecs must be non-nil and have a suffix")
			return r
		}
	}
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	skipped, handles := acquireDirectoryLocks(ctx, &r, sets)
	defer func() {
		for i := len(handles) - 1; i >= 0; i-- {
			_ = handles[i].Release()
		}
	}()
	entries := scan(ctx, &r, sets, p, skipped)
	if r.Incomplete {
		finishTotals(&r, entries)
		return r
	}
	protectNewest(entries, len(sets), p.KeepNewest)
	removeStaleTemps(ctx, &r, sets, p, skipped)
	if p.CompressAfter > 0 && len(p.Codecs) > 0 && !r.Incomplete {
		for _, e := range ordered(entries) {
			if e.protected || e.compressed || e.removed || now.Sub(e.stamp) <= p.CompressAfter {
				continue
			}
			if !beforeOperation(ctx, &r) {
				break
			}
			if compressed := compress(&r.Sets[e.set], e, p.Codecs[0]); compressed != nil {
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
		var total int64
		for _, e := range entries {
			if !e.removed {
				total += e.size
			}
		}
		for _, e := range ordered(entries) {
			if total <= p.MaxBytes {
				break
			}
			if e.protected || e.removed {
				continue
			}
			if !beforeOperation(ctx, &r) {
				break
			}
			if remove(&r.Sets[e.set], e) {
				total -= e.size
			}
		}
		if total > p.MaxBytes {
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
		if skipped[i] {
			continue
		}
		if !beforeOperation(ctx, r) {
			break
		}
		dirEntries, err := os.ReadDir(set.Dir)
		if err != nil {
			fail(&r.Sets[i], fmt.Sprintf("read directory: %v", err))
			continue
		}
		for _, de := range dirEntries {
			if de.IsDir() || set.Match == nil {
				continue
			}
			base, compressed, ok := matchName(set, p.Codecs, de.Name())
			if !ok {
				continue
			}
			if !beforeOperation(ctx, r) {
				return result
			}
			stamp, _ := set.Match(base)
			info, err := de.Info()
			if err != nil {
				fail(&r.Sets[i], fmt.Sprintf("stat %s: %v", de.Name(), err))
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			path := filepath.Join(set.Dir, de.Name())
			identity, absErr := filepath.Abs(path)
			if absErr != nil {
				identity = filepath.Clean(path)
			}
			if _, duplicate := seen[identity]; duplicate {
				continue
			}
			seen[identity] = struct{}{}
			if stamp.IsZero() {
				stamp = info.ModTime()
			}
			e := &entry{set: i, path: path, name: de.Name(), stamp: stamp, size: info.Size(), compressed: compressed}
			result = append(result, e)
			r.Sets[i].BytesBefore += info.Size()
		}
	}
	return result
}

func matchName(set FileSet, codecs []Codec, name string) (base string, compressed, ok bool) {
	if set.Match == nil {
		return "", false, false
	}
	if _, ok := set.Match(name); ok {
		return name, false, true
	}
	for _, codec := range codecs {
		if codec == nil || codec.Suffix() == "" || !strings.HasSuffix(name, codec.Suffix()) {
			continue
		}
		base = strings.TrimSuffix(name, codec.Suffix())
		if _, ok := set.Match(base); ok {
			return base, true, true
		}
	}
	return "", false, false
}

func removeStaleTemps(ctx context.Context, r *Report, sets []FileSet, p Policy, skipped []bool) {
	for i, set := range sets {
		if skipped[i] {
			continue
		}
		dirEntries, err := os.ReadDir(set.Dir)
		if err != nil {
			continue // scan already reported this directory failure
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
				if err := removeFile(filepath.Join(set.Dir, de.Name())); err != nil && !os.IsNotExist(err) {
					fail(&r.Sets[i], fmt.Sprintf("remove stale temporary %s: %v", de.Name(), err))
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
	if _, err := os.Lstat(finalPath); err == nil {
		fail(report, fmt.Sprintf("compress %s: destination %s already exists", e.name, filepath.Base(finalPath)))
		return nil
	} else if !os.IsNotExist(err) {
		fail(report, fmt.Sprintf("inspect compressed destination for %s: %v", e.name, err))
		return nil
	}
	source, ok := operationFile(report, e)
	if !ok {
		return nil
	}
	defer func() {
		if err := source.Close(); err != nil {
			fail(report, fmt.Sprintf("release writer lock for %s: %v", e.name, err))
		}
	}()
	temp, err := os.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		fail(report, fmt.Sprintf("create temporary for %s: %v", e.name, err))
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
		return nil
	}
	info, err := os.Stat(tempPath)
	if err != nil {
		fail(report, fmt.Sprintf("stat temporary for %s: %v", e.name, err))
		cleanup()
		return nil
	}
	if err := os.Rename(tempPath, finalPath); err != nil {
		fail(report, fmt.Sprintf("rename compressed %s: %v", e.name, err))
		cleanup()
		return nil
	}
	published := &entry{set: e.set, path: finalPath, name: e.name + codec.Suffix(), stamp: e.stamp, size: info.Size(), compressed: true}
	if err := removeFile(e.path); err != nil {
		if os.IsNotExist(err) {
			report.Compressed++
			e.removed = true
			return published
		}
		fail(report, fmt.Sprintf("remove plain %s after compression: %v", e.name, err))
		return published
	}
	report.Compressed++
	e.removed = true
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
	err := removeFile(e.path)
	if os.IsNotExist(err) {
		e.removed = true
		return false
	}
	if err != nil {
		fail(report, fmt.Sprintf("remove %s: %v", e.name, err))
		return false
	}
	e.removed = true
	report.Deleted++
	report.DeletedBytes += e.size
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
func acquireDirectoryLocks(ctx context.Context, r *Report, sets []FileSet) ([]bool, []passHandle) {
	skipped := make([]bool, len(sets))
	indices := make(map[string][]int)
	for i, set := range sets {
		indices[set.Dir] = append(indices[set.Dir], i)
	}
	dirs := make([]string, 0, len(indices))
	for dir := range indices {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	var handles []passHandle
	for _, dir := range dirs {
		if !beforeOperation(ctx, r) {
			for _, i := range indices[dir] {
				skipped[i] = true
			}
			continue
		}
		handle, err := acquirePassLock(ctx, dir)
		if err == nil {
			handles = append(handles, handle)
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
	for _, e := range entries {
		if e.removed {
			continue
		}
		t := &r.Sets[e.set].Totals
		if e.compressed {
			t.CompressedFiles++
			t.CompressedBytes += e.size
		} else {
			t.PlainFiles++
			t.PlainBytes += e.size
		}
		if t.Oldest.IsZero() || e.stamp.Before(t.Oldest) {
			t.Oldest = e.stamp
		}
	}
	for i := range r.Sets {
		r.Sets[i].BytesAfter = r.Sets[i].Totals.PlainBytes + r.Sets[i].Totals.CompressedBytes
	}
}
