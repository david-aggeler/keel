package retention

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type planFileState struct {
	Size     int64
	Mode     os.FileMode
	Modified time.Time
	Data     string
}

func planSnapshot(t *testing.T, dir string) map[string]planFileState {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	result := make(map[string]planFileState)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		result[e.Name()] = planFileState{info.Size(), info.Mode(), info.ModTime(), string(data)}
	}
	return result
}

// planPolicy's byte budget sits 12 bytes above what planLayout's two sets hold
// after the age pass: per set one 100-byte plain file plus two archives of a
// 100-byte fixture. The archive size is measured, not assumed, because the
// stdlib gzip encoder's output differs across Go releases (27 bytes on go1.26,
// 44 on go1.27), and a constant budget would turn into a size-pass deletion.
func planPolicy() Policy {
	archive := gzipFixtureSize(100)
	return Policy{MaxAge: 7 * 24 * time.Hour, CompressAfter: 36 * time.Hour, KeepNewest: 1, MaxBytes: 2*(100+2*archive) + 12, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}
}

func gzipFixtureSize(size int) int64 {
	var out bytes.Buffer
	w, err := Gzip().NewWriter(&out)
	if err != nil {
		panic(err)
	}
	if _, err := w.Write([]byte(strings.Repeat("x", size))); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return int64(out.Len())
}
func planLayout(t *testing.T) []FileSet {
	t.Helper()
	sets := []FileSet{datedSet("a", t.TempDir()), datedSet("b", t.TempDir())}
	for _, set := range sets {
		for _, name := range []string{"log-10d.gz", "log-4d", "log-3d", "log-1d"} {
			writeFile(t, set.Dir, name, 100)
		}
		writeFile(t, set.Dir, "log-8d.gz.tmp", 20)
		writeFile(t, set.Dir, "foreign", 9)
	}
	return sets
}

// DHF-TEST: keel/requirement-201 keel/ac-918 keel/ac-919 keel/ac-920 keel/ac-923 keel/ac-924
func TestPlanMatchesApplyWithoutMutation(t *testing.T) {
	for _, existingLock := range []bool{false, true} {
		t.Run(map[bool]string{false: "no pass lock", true: "existing pass lock"}[existingLock], func(t *testing.T) {
			a, b := planLayout(t), planLayout(t)
			if existingLock {
				for _, set := range a {
					writeFile(t, set.Dir, "retention.lock", 0)
				}
			}
			before := []map[string]planFileState{planSnapshot(t, a[0].Dir), planSnapshot(t, a[1].Dir)}
			original := []map[string]planFileState{planSnapshot(t, b[0].Dir), planSnapshot(t, b[1].Dir)}
			planned := Plan(context.Background(), planPolicy(), a)
			for i, set := range a {
				if after := planSnapshot(t, set.Dir); !reflect.DeepEqual(before[i], after) {
					t.Fatalf("Plan mutated directory: before=%v after=%v", before[i], after)
				}
			}
			applied := Apply(context.Background(), planPolicy(), b)
			if !planned.Changed() || planned.Changed() != applied.Changed() {
				t.Fatalf("Changed mismatch: %v %v", planned, applied)
			}
			for i := range a {
				p, r := planned.Sets[i], applied.Sets[i]
				p.Dir = r.Dir
				if !reflect.DeepEqual(p, r) || p.Failed != 0 || p.Deleted == 0 || p.Compressed == 0 {
					t.Fatalf("reports: plan=%+v apply=%+v", p, r)
				}
				after := planSnapshot(t, b[i].Dir)
				var deleted []string
				for name := range original[i] {
					if name == "foreign" || strings.HasSuffix(name, ".tmp") {
						continue
					}
					if _, ok := after[name]; ok {
						continue
					}
					if _, compressed := after[name+".gz"]; !compressed {
						deleted = append(deleted, name)
					}
				}

				for _, name := range r.CompressedFiles {
					if _, present := after[name]; present {
						t.Fatalf("compressed source still exists: %s", name)
					}
					if _, present := after[name+".gz"]; !present {
						t.Fatalf("archive absent: %s", name)
					}
				}
				slices.Sort(deleted)
				actual := slices.Clone(p.DeletedFiles)
				slices.Sort(actual)
				if !reflect.DeepEqual(deleted, actual) {
					t.Fatalf("deleted names: got %v want %v", actual, deleted)
				}
			}
			post := Apply(context.Background(), planPolicy(), a)
			for _, r := range post.Sets {
				if r.DirSkipped || r.Skipped != 0 || r.Failed != 0 {
					t.Fatalf("lock survived Plan: %+v", r)
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-201 keel/ac-925
func TestPlanSymlinkCompressionMatchesApply(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, dir := range []string{a, b} {
		writeFile(t, dir, "target", 100)
		if err := os.Symlink("target", filepath.Join(dir, "log-2d")); err != nil {
			t.Fatal(err)
		}
	}
	p := Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}
	before := planSnapshot(t, a)
	planned := Plan(context.Background(), p, []FileSet{datedSet("a", a)})
	if !reflect.DeepEqual(before, planSnapshot(t, a)) {
		t.Fatal("Plan mutated the symlink layout")
	}
	applied := Apply(context.Background(), p, []FileSet{datedSet("a", b)})
	pr, ar := planned.Sets[0], applied.Sets[0]
	pr.Dir = ar.Dir
	if !reflect.DeepEqual(pr, ar) {
		t.Fatalf("symlink reports: plan=%+v apply=%+v", pr, ar)
	}
	if pr.Compressed != 0 || len(pr.CompressedFiles) != 0 || pr.Failed != 1 || pr.BytesAfter != pr.BytesBefore {
		t.Fatalf("expected protected source after failed compression: %+v", pr)
	}
}

// DHF-TEST: keel/requirement-201 keel/ac-921
func TestPlanEncodedSizeBoundary(t *testing.T) {
	var encoded bytes.Buffer
	w, err := Gzip().NewWriter(&encoded)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write([]byte(strings.Repeat("x", 1000))); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int64{int64(2 * encoded.Len()), int64(2*encoded.Len() - 1)} {
		a, b := t.TempDir(), t.TempDir()
		for _, dir := range []string{a, b} {
			writeFile(t, dir, "log-3d", 1000)
			writeFile(t, dir, "log-2d", 1000)
		}
		p := Policy{CompressAfter: time.Hour, MaxBytes: limit, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}
		planned := Plan(context.Background(), p, []FileSet{datedSet("a", a)})
		applied := Apply(context.Background(), p, []FileSet{datedSet("a", b)})
		pr, ar := planned.Sets[0], applied.Sets[0]
		pr.Dir = ar.Dir
		if !reflect.DeepEqual(pr, ar) || pr.Failed != 0 {
			t.Fatalf("boundary reports: %+v %+v", pr, ar)
		}
		if limit == int64(2*encoded.Len()) {
			if pr.Deleted != 0 || pr.BytesAfter != limit {
				t.Fatalf("at boundary: %+v", pr)
			}
		} else if len(pr.DeletedFiles) == 0 {
			t.Fatalf("below boundary: %+v", pr)
		}
	}
}

// DHF-TEST: keel/requirement-201
func TestPlanByDirFileListsAndStaleTemporary(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "log-4d", 100)
	writeFile(t, dir, "log-3d", 100)
	sets := []FileSet{datedSet("a", dir), {Name: "b", Dir: dir, Match: func(name string) (time.Time, bool) { return testNow.Add(-4 * 24 * time.Hour), name == "other" }}}
	writeFile(t, dir, "other", 100)
	compression := Policy{CompressAfter: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}
	for _, run := range []func(context.Context, Policy, []FileSet) Report{Plan, Apply} {
		r := run(context.Background(), compression, sets)
		if got := r.ByDir()[dir]; len(got.CompressedFiles) != 3 || got.Compressed != 3 {
			t.Fatalf("ByDir compression: %+v", got)
		}
	}
	p := Policy{MaxAge: time.Hour, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}
	for _, run := range []func(context.Context, Policy, []FileSet) Report{Plan, Apply} {
		r := run(context.Background(), p, sets)
		if got := r.ByDir()[dir]; len(got.DeletedFiles) != 3 || got.Deleted != 3 {
			t.Fatalf("ByDir: %+v", got)
		}
	}
	dir = t.TempDir()
	writeFile(t, dir, "log-8d.gz.tmp", 10)
	before := planSnapshot(t, dir)
	r := Plan(context.Background(), p, []FileSet{datedSet("a", dir)})
	if !r.Changed() || r.Sets[0].Deleted != 0 || !reflect.DeepEqual(before, planSnapshot(t, dir)) {
		t.Fatalf("stale-only plan: %+v", r)
	}
}

// DHF-TEST: keel/requirement-201
func TestPlanFailureAndValidationParity(t *testing.T) {
	for _, codec := range []Codec{partialFailCodec{}, headerCodec{suffix: ".archive"}} {
		a, b := t.TempDir(), t.TempDir()
		for _, dir := range []string{a, b} {
			writeFile(t, dir, "log-2d", 100)
			writeFile(t, dir, "log-2d"+codec.Suffix(), 20)
		}
		p := Policy{CompressAfter: time.Hour, MaxAge: time.Hour, Codecs: []Codec{codec}, Now: func() time.Time { return testNow }}
		before := planSnapshot(t, a)
		planned := Plan(context.Background(), p, []FileSet{datedSet("a", a)})
		applied := Apply(context.Background(), p, []FileSet{datedSet("a", b)})
		pr, ar := planned.Sets[0], applied.Sets[0]
		pr.Dir = ar.Dir
		if !reflect.DeepEqual(pr, ar) || !reflect.DeepEqual(before, planSnapshot(t, a)) {
			t.Fatalf("codec parity: %+v %+v", pr, ar)
		}
	}
	for _, p := range []Policy{{MaxAge: -1}, {Codecs: []Codec{nil}}, {Codecs: []Codec{headerCodec{suffix: "../bad"}}}} {
		dir := t.TempDir()
		sets := []FileSet{datedSet("a", dir)}
		planned := Plan(context.Background(), p, sets)
		applied := Apply(context.Background(), p, sets)
		if !reflect.DeepEqual(planned, applied) || planned.Sets[0].Failed == 0 {
			t.Fatalf("validation: %+v %+v", planned, applied)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := Plan(ctx, Policy{}, []FileSet{datedSet("a", t.TempDir())})
	if !r.Incomplete || r.Changed() {
		t.Fatalf("cancellation: %+v", r)
	}
}
