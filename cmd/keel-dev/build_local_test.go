package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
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
	run("git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
	home := filepath.Join(dir, "home")
	target := filepath.Join(home, ".local", "bin", "keel-dev")
	recipe := func() ([]byte, error) {
		c := exec.Command("just", "build-local")
		c.Dir = dir
		c.Env = append(os.Environ(), "HOME="+home)
		// Keep Go caches outside the temporary HOME, without network downloads.
		c.Env = append(c.Env, "GOCACHE="+filepath.Join(os.TempDir(), "keel-build-local-cache"), "GOPROXY=off")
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

	// Hold help output in an unread pipe so the real installed executable
	// remains running throughout replacement.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	process := exec.Command(target, "--help-json")
	process.Stdout = writer
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	defer func() { _ = process.Process.Kill(); _ = process.Wait() }()
	install()
	if err := process.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("running executable lost: %v", err)
	}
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
