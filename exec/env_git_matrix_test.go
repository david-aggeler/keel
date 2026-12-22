package exec_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-211, keel/ac-997
func TestGitCredentialHostMatrix(t *testing.T) {
	home := t.TempDir()
	cfg := "[credential]\n helper = \"!f() { echo username=global; echo password=global; }; f\"\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	env := procexec.NewEnv().Inherit("PATH").Set("HOME", home).Set("GIT_CONFIG_NOSYSTEM", "1").SetGitCredential("https://a.example", "ua", redact.NewSecret("host-a-canary")).SetGitCredential("http://b.example:8443", "ub", redact.NewSecret("host-b-canary"))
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
	for _, op := range []string{"approve", "reject"} {
		run(op, "protocol=https\nhost=a.example\nusername=ua\npassword=host-a-canary\n\n")
	}
	if out := run("fill", "protocol=https\nhost=a.example\n\n"); !strings.Contains(out, "password=host-a-canary\n") {
		t.Fatal("credential changed after approve/reject")
	}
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
			t.Errorf("credential persisted in %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
