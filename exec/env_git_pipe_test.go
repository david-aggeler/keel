//go:build unix

package exec_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/redact"
)

const pipeSecret = "pipe-canary-quokka"

func gitPipeEnv(t *testing.T) *procexec.Env {
	t.Helper()
	home := t.TempDir()
	return procexec.NewEnv().Inherit("PATH").Set("HOME", home).Set("GIT_CONFIG_NOSYSTEM", "1").SetGitCredential("https://a.example", "ua", redact.NewSecret(pipeSecret))
}

func runPipe(t *testing.T, req procexec.Request) string {
	t.Helper()
	out := procexec.NewCapture(1 << 16)
	req.Stdout = out
	p, err := procexec.ProcessStart(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Wait(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

const fillInput = "protocol=https\nhost=a.example\n\n"

// DHF-TEST: keel/requirement-211, keel/ac-1072
func TestGitCredentialIsNotInTheChildEnvironment(t *testing.T) {
	env := gitPipeEnv(t).Set("PLANTED", "planted-control-value")
	// The child prints its own environment block, which is what
	// /proc/<pid>/environ shows. Where /proc exists the test reads it there.
	script := "env"
	if _, err := os.Stat("/proc/self/environ"); err == nil {
		script = "tr '\\000' '\\n' < /proc/$$/environ"
	}
	got := runPipe(t, procexec.Request{Program: "/bin/sh", Args: []string{"-c", script}, Env: env})
	if !strings.Contains(got, "planted-control-value") {
		t.Fatalf("positive control: planted value not found in %q", got)
	}
	if strings.Contains(got, pipeSecret) {
		t.Fatal("the git credential is in the child environment")
	}
	if strings.Contains(got, "KEEL_GIT_") {
		t.Fatal("a KEEL_GIT_ variable is in the child environment")
	}
	// One pipe per start: the same *Env serves two starts, and the parent
	// keeps no pipe end open after them.
	before := lowestFreeFD(t)
	for i := 0; i < 2; i++ {
		out := runPipe(t, procexec.Request{Program: "git", Args: []string{"credential", "fill"}, Env: env, Stdin: strings.NewReader(fillInput)})
		if !strings.Contains(out, "username=ua\npassword="+pipeSecret+"\n") {
			t.Fatalf("start %d: wrong credential", i+1)
		}
	}
	if after := lowestFreeFD(t); after > before {
		t.Fatalf("parent descriptors grew from %d to %d", before, after)
	}
}

// lowestFreeFD is the descriptor a new pipe gets: the lowest free one. If a
// run leaks a pipe end, it grows.
func lowestFreeFD(t *testing.T) int {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fd := int(r.Fd())
	_ = r.Close()
	_ = w.Close()
	return fd
}

// DHF-TEST: keel/requirement-211, keel/ac-1072
func TestGitCredentialPipeFollowsConfigureExtraFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "callback")
	if err := os.WriteFile(path, []byte("callback-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	script := "cat <&3; printf 'protocol=https\\nhost=a.example\\n\\n' | git credential fill"
	out := runPipe(t, procexec.Request{Program: "/bin/sh", Args: []string{"-c", script}, Env: gitPipeEnv(t),
		Configure: func(c *exec.Cmd) { c.ExtraFiles = []*os.File{f} }})
	if !strings.HasPrefix(out, "callback-file\n") {
		t.Fatalf("descriptor 3 is not the callback's file: %q", out)
	}
	if !strings.Contains(out, "username=ua\npassword="+pipeSecret+"\n") {
		t.Fatal("git did not get the credential")
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-1072
func TestGitCredentialSecondReadFailsClosed(t *testing.T) {
	fill := "printf 'protocol=https\\nhost=a.example\\n\\n' | git credential fill"
	script := fill + "; " + fill + "; echo rc=$?"
	out := runPipe(t, procexec.Request{Program: "/bin/sh", Args: []string{"-c", script}, Env: gitPipeEnv(t)})
	if n := strings.Count(out, "password="+pipeSecret); n != 1 {
		t.Fatalf("credential given %d times, want 1: %q", n, out)
	}
	if strings.Contains(out, "rc=0") || !strings.Contains(out, "rc=") {
		t.Fatalf("second fill did not fail: %q", out)
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-998, keel/ac-1072
func TestGitCredentialPipeLimits(t *testing.T) {
	long := redact.NewSecret(strings.Repeat("s", 4096))
	_, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "/bin/true", Env: procexec.NewEnv().SetGitCredential("https://h", "u", long)})
	if err == nil || err.Error() != "keel/exec: invalid git credential for https://h" {
		t.Fatalf("over-long credential: %v", err)
	}
	if strings.Contains(err.Error(), "ssss") {
		t.Fatal("error holds the secret")
	}
	files := make([]*os.File, 7)
	for i := range files {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		files[i] = f
	}
	_, err = procexec.ProcessStart(context.Background(), procexec.Request{Program: "/bin/true", Env: gitPipeEnv(t),
		Configure: func(c *exec.Cmd) { c.ExtraFiles = files }})
	if err == nil || !strings.HasPrefix(err.Error(), "keel/exec: SetGitCredential needs a free file descriptor up to 9") {
		t.Fatalf("too many ExtraFiles: %v", err)
	}
}
