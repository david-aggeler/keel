package exec

import (
	"context"
	"github.com/david-aggeler/keel/redact"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-211, keel/ac-997, keel/ac-998
func TestGitEnvironmentCredential(t *testing.T) {
	home := t.TempDir()
	env := NewEnv().Inherit("PATH").Set("HOME", home).Set("GIT_CONFIG_NOSYSTEM", "1").SetGitCredential("https://a.example", "ua", redact.NewSecret("canary-7f3a9c"))
	out := NewCapture(4096)
	p, err := ProcessStart(context.Background(), Request{Program: "git", Args: []string{"credential", "fill"}, Env: env, Stdin: strings.NewReader("protocol=https\nhost=a.example\n\n"), Stdout: out})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Wait(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "username=ua\npassword=canary-7f3a9c\n") {
		t.Fatal("wrong credential")
	}
	for _, url := range []string{"https://h/p", "https://u@h", "https://h?q", "https://h#f", "https://", "ssh://h"} {
		_, err := ProcessStart(context.Background(), Request{Program: "git", Env: NewEnv().SetGitCredential(url, "u", redact.NewSecret("canary-7f3a9c"))})
		if err == nil || !strings.HasPrefix(err.Error(), "keel/exec: invalid git credential URL") {
			t.Fatalf("bad URL accepted: %v", err)
		}
	}
}
