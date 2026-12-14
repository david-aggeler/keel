//go:build linux

package retention

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// DHF-TEST: keel/requirement-201 keel/ac-922
func TestPlanHeldLocksMatchApply(t *testing.T) {
	for _, kind := range []string{"writer", "pass", "stale temporary"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "log-2d", 100)
			writeFile(t, dir, "log-4d.gz.tmp", 10)
			control := t.TempDir()
			ready, done := filepath.Join(control, "ready"), filepath.Join(control, "done")
			cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelper$")
			cmd.Env = append(os.Environ(), "KEEL_RETENTION_TEST_READY="+ready, "KEEL_RETENTION_TEST_DONE="+done)
			if kind == "pass" {
				cmd.Env = append(cmd.Env, "KEEL_RETENTION_TEST_PASS_DIR="+dir)
			} else {
				name := "log-2d"
				if kind == "stale temporary" {
					name = "log-4d.gz.tmp"
				}
				cmd.Env = append(cmd.Env, "KEEL_RETENTION_TEST_LOCK_PATH="+filepath.Join(dir, name))
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			deadline := time.Now().Add(2 * time.Second)
			for !exists(t, control, "ready") && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if !exists(t, control, "ready") {
				t.Fatal("helper did not acquire lock")
			}
			before := planSnapshot(t, dir)
			p := Policy{MaxAge: time.Hour, CompressAfter: time.Hour, MaxBytes: 1, Codecs: []Codec{Gzip()}, Now: func() time.Time { return testNow }}
			planned := Plan(context.Background(), p, []FileSet{datedSet("a", dir)})
			if !reflect.DeepEqual(before, planSnapshot(t, dir)) {
				t.Fatal("locked plan mutated files")
			}
			applied := Apply(context.Background(), p, []FileSet{datedSet("a", dir)})
			if !reflect.DeepEqual(planned.Sets, applied.Sets) || planned.Changed() != applied.Changed() {
				t.Fatalf("locked reports: %+v %+v", planned, applied)
			}
			r := planned.Sets[0]
			if kind == "pass" {
				if !r.DirSkipped || r.Failed != 0 {
					t.Fatalf("pass lock: %+v", r)
				}
			} else if r.Skipped != 1 {
				t.Fatalf("writer lock: %+v", r)
			}
			if kind == "writer" && (len(r.DeletedFiles) != 0 || len(r.CompressedFiles) != 0) {
				t.Fatalf("locked file selected: %+v", r)
			}
			if err := os.WriteFile(done, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
