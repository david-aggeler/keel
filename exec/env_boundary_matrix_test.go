package exec_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-211, keel/ac-967
func TestEnvironmentBoundaryMatrix(t *testing.T) {
	if os.Getenv("KEEL_BOUNDARY_MATRIX") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestEnvironmentBoundaryMatrix$")
		cmd.Env = []string{"KEEL_BOUNDARY_MATRIX=1", "PATH=/usr/bin:/bin", "HOME=/h", "CANARY=hidden"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	parent := os.Environ()
	sort.Strings(parent)
	cases := []struct {
		env  *procexec.Env
		want string
	}{
		{procexec.NewEnv().Inherit("PATH", "HOME", "MISSING").Set("HOME", "/x").SetSecret("TOKEN", redact.NewSecret("canary-7f3a9c")), "HOME=/x\nPATH=/usr/bin:/bin\nTOKEN=canary-7f3a9c\n"},
		{procexec.NewEnv(), ""}, {&procexec.Env{}, ""},
		{procexec.NewEnv().InheritAll(), strings.Join(parent, "\n") + "\n"}, {nil, strings.Join(parent, "\n") + "\n"},
		{procexec.NewEnv().SetEntries("A=1", "B=x=y", "A=2"), "A=2\nB=x=y\n"},
	}
	for _, tc := range cases {
		check := func() {
			out := procexec.NewCapture(65536)
			p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "/usr/bin/env", Env: tc.env, Stdout: out})
			if err != nil {
				t.Error(err)
				return
			}
			if _, err = p.Wait(); err != nil {
				t.Error(err)
				return
			}
			got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			sort.Strings(got)
			if strings.Join(got, "\n") != strings.TrimSuffix(tc.want, "\n") {
				t.Errorf("environment got %q want %q", out.String(), tc.want)
			}
		}
		opaque := func() {
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X"} {
				if strings.Contains(fmt.Sprintf(verb, tc.env), "canary-7f3a9c") {
					t.Error("environment exposed secret")
				}
			}
		}
		opaque()
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); check() }()
		}
		wg.Wait()
		opaque()
	}
}
