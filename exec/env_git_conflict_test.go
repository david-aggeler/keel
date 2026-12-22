package exec_test

import (
	"context"
	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/redact"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-211, keel/ac-998
func TestGitInheritedConflicts(t *testing.T) {
	name := os.Getenv("KEEL_CONFLICT_NAME")
	if name == "" {
		for _, n := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "KEEL_GIT_0_PASSWORD"} {
			cmd := exec.Command(os.Args[0], "-test.run=^TestGitInheritedConflicts$")
			cmd.Env = []string{"KEEL_CONFLICT_NAME=" + n, n + "=canary-7f3a9c"}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
		return
	}
	env := procexec.NewEnv().InheritAll().SetGitCredential("https://h", "u", redact.NewSecret("credential-secret"))
	p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "/bin/true", Env: env})
	if p != nil {
		_, _ = p.Wait()
		t.Fatal("started child")
	}
	want := "keel/exec: SetGitCredential conflicts with environment variable " + name
	if err == nil || err.Error() != want || strings.Contains(err.Error(), "canary") {
		t.Fatalf("error: %v", err)
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-998
func TestGitDistinctSchemeAndPort(t *testing.T) {
	env := procexec.NewEnv()
	for _, url := range []string{"https://h", "https://h:8443", "http://h"} {
		env.SetGitCredential(url, "u", redact.NewSecret("credential-secret"))
	}
	p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "/bin/true", Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Wait(); err != nil {
		t.Fatal(err)
	}
}
