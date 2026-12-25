package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// DHF-TEST: keel/requirement-231 (keel/ac-1113, keel/ac-1114)
func TestBuildLocalRecipe(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := func(name string, args ...string) []byte {
		t.Helper()
		c := exec.Command(name, args...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return out
	}
	// Copy tracked checkout content, including uncommitted recipe edits, into an
	// isolated repository. No developer binaries or HOME files are mutated.
	c := exec.Command("git", "-C", root, "ls-files", "-z")
	files, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range strings.Split(string(files), "\x00") {
		if name == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, data, info.Mode()); err != nil {
			t.Fatal(err)
		}
	}
	run("git", "init", "-q")
	run("git", "add", ".")
	run("git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--no-gpg-sign", "-qm", "fixture")
	// Exercise Go's default module-cache resolution with a warmed cache and
	// neither GOPATH nor GOMODCACHE configured, independently of the host setup.
	cache := strings.TrimSpace(string(run("go", "env", "GOMODCACHE")))
	developerHome := filepath.Join(dir, "developer-home")
	cacheParent := filepath.Join(developerHome, "go", "pkg")
	if err := os.MkdirAll(cacheParent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cache, filepath.Join(cacheParent, "mod")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", developerHome)
	t.Setenv("GOPATH", "")
	t.Setenv("GOMODCACHE", "")
	moduleCache := strings.TrimSpace(string(run("go", "env", "GOMODCACHE")))
	home := filepath.Join(dir, "home")
	target := filepath.Join(home, ".local", "bin", "keel-dev")
	recipe := func() ([]byte, error) {
		c := exec.Command("just", "build-local")
		c.Dir = dir
		c.Env = append(os.Environ(), "HOME="+home)
		// Keep Go caches outside the temporary HOME, without network downloads.
		c.Env = append(c.Env, "GOMODCACHE="+moduleCache, "GOCACHE="+filepath.Join(os.TempDir(), "keel-build-local-cache"), "GOPROXY=off")
		return c.CombinedOutput()
	}
	install := func() {
		t.Helper()
		out, err := recipe()
		if err != nil {
			t.Fatalf("build-local: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "Installed "+target) {
			t.Fatalf("missing installed path: %s", out)
		}
	}
	install()
	built, err := os.ReadFile(filepath.Join(dir, "bin", "keel-dev"))
	if err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(built, installed) {
		t.Fatal("installed bytes differ")
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if before.Mode().Perm() != 0755 {
		t.Fatalf("mode %v", before.Mode())
	}
	version, err := os.ReadFile(filepath.Join(dir, "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(string(version)) + "." + strings.TrimSpace(string(run("git", "rev-list", "--count", "HEAD")))
	out := run(target, "--version")
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("version %q, want %q", out, want)
	}

	// Fill stdout before starting the executable: even a host with a large
	// pipe capacity must block its first output until we drain the pipe.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	fd := int(writer.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	padding := make([]byte, 4096)
	for {
		_, err := syscall.Write(fd, padding)
		if errors.Is(err, syscall.EAGAIN) {
			if len(padding) > 1 {
				padding = padding[:1]
				continue
			}
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
	process := exec.Command(target, "--help-json")
	process.Stdout = writer
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	done := make(chan error, 1)
	go func() {
		done <- process.Wait()
		close(done)
	}()
	defer func() {
		_ = process.Process.Kill()
		for range done {
		}
	}()
	assertRunning := func() {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("executable completed before stdout was drained: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	assertRunning()
	install()
	assertRunning()
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("install retained old inode")
	}
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "keel-dev" {
		t.Fatalf("install leftovers: %v", entries)
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("original executable failed after replacement: %v", err)
	}

	for _, symlink := range []bool{false, true} {
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		directory := target
		if symlink {
			directory = filepath.Join(home, "directory")
		}
		if err := os.Mkdir(directory, 0755); err != nil {
			t.Fatal(err)
		}
		if symlink {
			if err := os.Symlink(directory, target); err != nil {
				t.Fatal(err)
			}
		}
		out, err := recipe()
		if err == nil {
			t.Fatalf("directory target reported success: %s", out)
		}
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("directory target mutated: %v", entries)
		}
		if !symlink {
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, installed, 0755); err != nil {
				t.Fatal(err)
			}
		}
	}
}
