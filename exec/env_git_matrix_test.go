package exec_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-211, keel/ac-997
func TestGitCredentialHostMatrix(t *testing.T) {
	home := t.TempDir()
	version, err := exec.Command("git", "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	var major, minor int
	if _, err = fmt.Sscanf(string(version), "git version %d.%d", &major, &minor); err != nil || major < 2 || major == 2 && minor < 31 {
		t.Fatalf("git >=2.31 required: %s", version)
	}
	trace := filepath.Join(home, "argv")
	calls := filepath.Join(home, "global-calls")
	cfg := "[credential]\n helper = \"!f() { echo called >> '" + calls + "'; echo username=global; echo password=global; }; f\"\n"

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	env := procexec.NewEnv().Inherit("PATH").Set("HOME", home).Set("GIT_CONFIG_NOSYSTEM", "1").Set("GIT_TRACE", trace).SetGitCredential("https://a.example", "ua", redact.NewSecret("host-a-canary")).SetGitCredential("http://b.example:8443", "ub", redact.NewSecret("host-b-canary"))
	run := func(op, input string) string {
		out := procexec.NewCapture(4096)
		p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "git", Args: []string{"credential", op}, Env: env, Stdin: strings.NewReader(input), Stdout: out, Dir: home})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Wait(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	for _, tc := range []struct{ scheme, host, user, password string }{
		{"https", "a.example", "ua", "host-a-canary"}, {"http", "b.example:8443", "ub", "host-b-canary"}, {"https", "b.example", "global", "global"}, {"http", "b.example:9000", "global", "global"}, {"https", "c.example", "global", "global"},
	} {
		input := "protocol=" + tc.scheme + "\nhost=" + tc.host + "\n\n"
		out := run("fill", input)
		if !strings.Contains(out, "username="+tc.user+"\npassword="+tc.password+"\n") {
			t.Fatalf("wrong credential for %s %s", tc.scheme, tc.host)
		}
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"fill", "approve", "reject"} {
		run(op, "protocol=https\nhost=a.example\nusername=ua\npassword=host-a-canary\n\n")
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("global helper called: %v", err)
	}
	if out := run("fill", "protocol=https\nhost=a.example\n\n"); !strings.Contains(out, "password=host-a-canary\n") {
		t.Fatal("credential changed after approve/reject")
	}
	scanDisk := func() []string {
		var found []string
		if err := filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), "host-a-canary") || strings.Contains(string(b), "host-b-canary") {
				found = append(found, path)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if found := scanDisk(); len(found) != 0 {
		t.Fatalf("credentials on disk: %v", found)
	}

	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "credential fill") || !strings.Contains(string(data), "run_command:") {
		t.Fatal("argv observer missed git or helper")
	}
	planted := "host-a-canary"
	hasSecret := func(text string) bool {
		return strings.Contains(text, planted) || strings.Contains(text, "host-b-canary")
	}
	if hasSecret(string(data)) {
		t.Fatal("secret in argv")
	}
	control := filepath.Join(home, "positive-control")
	if err := os.WriteFile(control, []byte(planted), 0600); err != nil {
		t.Fatal(err)
	}
	if found := scanDisk(); len(found) != 1 || found[0] != control {
		t.Fatal("disk positive control failed")
	}
	controlCmd := exec.Command("git", "-c", "alias.observe=!/bin/true", "observe", planted)
	controlCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_TRACE=" + trace}
	if out, err := controlCmd.CombinedOutput(); err != nil {
		t.Fatalf("argument control: %v: %s", err, out)
	}
	data, err = os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !hasSecret(string(data)) {
		t.Fatal("argv positive control failed")
	}
	for _, value := range []string{"0", "1"} {
		e := procexec.NewEnv().SetGitCredential("https://h", "u", redact.NewSecret(planted))
		if value == "1" {
			e.Set("GIT_TERMINAL_PROMPT", value)
		}
		out := procexec.NewCapture(8192)
		p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "/usr/bin/env", Env: e, Stdout: out})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Wait(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "GIT_TERMINAL_PROMPT="+value+"\n") {
			t.Fatal("prompt default/override")
		}
	}

}
