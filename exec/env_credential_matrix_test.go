package exec_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-211, keel/ac-993
func TestEnvironmentCredentialMatrix(t *testing.T) {
	if name := os.Getenv("KEEL_CREDENTIAL_MATRIX"); name != "" {
		profile := procexec.ProfileBase
		if name == "GOPROXY" {
			profile = procexec.ProfileGo
		}
		run := func(env *procexec.Env) (string, error) {
			out := procexec.NewCapture(65536)
			p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "/usr/bin/env", Env: env, Stdout: out})
			if err != nil {
				return "", err
			}
			_, err = p.Wait()
			return out.String(), err
		}
		_, err := run(procexec.NewEnv().InheritFor(profile))
		want := "keel/exec: environment variable " + name + " holds a credential; pass it with SetSecretURL or SetSecret"
		if err == nil || err.Error() != want {
			t.Fatalf("got %v want %s", err, want)
		}
		for _, before := range []bool{true, false} {
			for _, secret := range []bool{true, false} {
				env := procexec.NewEnv()
				set := func() {
					if secret {
						env.SetSecret(name, redact.NewSecret("http://u:other-1b2c3d@proxy:3128"))
					} else {
						env.Set(name, "http://proxy:3128")
					}
				}
				if before {
					set()
				}
				env.InheritFor(profile)
				if !before {
					set()
				}
				out, err := run(env)
				if err != nil {
					t.Fatal(err)
				}
				value := "http://proxy:3128"
				if secret {
					value = "http://u:other-1b2c3d@proxy:3128"
				}
				if out != name+"="+value+"\n" {
					t.Fatalf("override got %q", out)
				}
			}
		}
		out, err := run(procexec.NewEnv().Inherit(name))
		if err != nil {
			t.Fatal(err)
		}
		if out != name+"="+os.Getenv(name)+"\n" {
			t.Fatal("explicit inheritance changed value")
		}
		return
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "GOPROXY"} {
		value := "http://u:canary-7f3a9c@proxy:3128"
		if name == "GOPROXY" {
			value = "https://public.example," + value
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestEnvironmentCredentialMatrix$")
		cmd.Env = []string{"KEEL_CREDENTIAL_MATRIX=" + name, name + "=" + value}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, strings.TrimSpace(string(out)))
		}
	}
}
