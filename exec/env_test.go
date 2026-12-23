package exec

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-211, keel/ac-967, keel/ac-968
func TestEnvExplicitChild(t *testing.T) {
	if os.Getenv("KEEL_ENV_TEST_CHILD") == "1" {
		fmt.Print(strings.Join(os.Environ(), "\n"))
		os.Exit(0)
	}
	cases := []struct {
		env  *Env
		want []string
	}{
		{NewEnv(), []string{}},
		{&Env{}, []string{}},
		{NewEnv().SetEntries("A=1", "B=x=y", "A=2"), []string{"A=2", "B=x=y"}},
		{NewEnv().SetSecret("TOKEN", redact.NewSecret("canary-7f3a9c")), []string{"TOKEN=canary-7f3a9c"}},
	}
	for _, tc := range cases {
		entries, err := tc.env.resolve(3)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(entries, tc.want) {
			t.Fatalf("environment mismatch")
		}
		cmd := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestEnvExplicitChild$")
		cmd.Env = append(entries, "KEEL_ENV_TEST_CHILD=1")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		want := append(append([]string{}, tc.want...), "KEEL_ENV_TEST_CHILD=1")
		if string(out) != strings.Join(want, "\n") {
			t.Fatal("child environment mismatch")
		}
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			if strings.Contains(fmt.Sprintf(verb, tc.env), "canary") {
				t.Fatal("opaque value leaked")
			}
		}
	}
	for _, env := range []*Env{NewEnv().Set("TOKEN=canary", "bad"), NewEnv().Inherit("a\n"), NewEnv().SetEntries("TOKEN")} {
		if _, err := env.resolve(3); err == nil || err.Error() != "keel/exec: invalid environment variable name" {
			t.Fatalf("invalid entry: %v", err)
		}
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-967, keel/ac-968
func TestRequestEnvironment(t *testing.T) {
	for _, tc := range []struct {
		env  *Env
		want string
	}{{NewEnv().Set("A", "1"), "A=1\n"}, {NewEnv(), ""}} {
		out := NewCapture(1024)
		p, err := ProcessStart(context.Background(), Request{Program: "/usr/bin/env", Env: tc.env, Stdout: out})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Wait(); err != nil {
			t.Fatal(err)
		}
		if out.String() != tc.want {
			t.Fatalf("got %q want %q", out.String(), tc.want)
		}
	}
	started := false
	_, err := ProcessStart(context.Background(), Request{Program: "/usr/bin/env", Env: NewEnv(), Configure: func(c *exec.Cmd) { c.Env = []string{"A=1"}; started = true }})
	if !started || err == nil || err.Error() != "keel/exec: Configure set cmd.Env while Request.Env is set" {
		t.Fatalf("Configure conflict: %v", err)
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-992, keel/ac-993
func TestEnvProfiles(t *testing.T) {
	if os.Getenv("KEEL_ENV_PROFILE_CHILD") == "1" {
		env := NewEnv().InheritFor(ProfileGo)
		_, err := ProcessStart(context.Background(), Request{Program: "/usr/bin/env", Env: env})
		want := "keel/exec: environment variable HTTPS_PROXY holds a credential; pass it with SetSecretURL or SetSecret"
		if err == nil || err.Error() != want {
			t.Fatalf("got %v want %s", err, want)
		}
		out := NewCapture(65536)
		p, err := ProcessStart(context.Background(), Request{Program: "/usr/bin/env", Env: env.Set("HTTPS_PROXY", "http://proxy:3128"), Stdout: out})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Wait(); err != nil {
			t.Fatal(err)
		}
		if out.String() != "GOCACHE=/cache\nHOME=/h\nHTTPS_PROXY=http://proxy:3128\nPATH=/bin\n" {
			t.Fatalf("unexpected environment: %s", out.String())
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestEnvProfiles$")
	cmd.Env = []string{"KEEL_ENV_PROFILE_CHILD=1", "HOME=/h", "PATH=/bin", "GOCACHE=/cache", "GOFLAGS=-evil", "CANARY=hidden", "HTTPS_PROXY=http://u:canary-7f3a9c@proxy:3128"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-995, keel/ac-996
func TestRunSecretMasking(t *testing.T) {
	var records strings.Builder
	logger := slog.New(slog.NewTextHandler(&records, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p, err := ProcessStart(context.Background(), Request{Program: "/bin/sh", Args: []string{"-c", "printf '%s\\n' \"$DB_PW\"; exit 3"}, Env: NewEnv().SetSecret("DB_PW", redact.NewSecret("canary-7f3a9c")), Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Wait()
	if err == nil {
		t.Fatal("expected exit 3")
	}
	if strings.Contains(records.String(), "canary-7f3a9c") || !strings.Contains(records.String(), "[REDACTED:DB_PW]") {
		t.Fatal("run secret was not masked")
	}
	if !strings.Contains(records.String(), "process environment") {
		t.Fatal("missing environment names")
	}
}

// DHF-TEST: keel/requirement-211, keel/ac-995
func TestEnvironmentLabelBoundary(t *testing.T) {
	for _, name := range []string{strings.Repeat("A", 65), "0TOKEN", ".TOKEN", "-TOKEN", strings.Repeat("A", 64)} {
		t.Run(name, func(t *testing.T) {
			var records strings.Builder
			logger := slog.New(slog.NewTextHandler(&records, &slog.HandlerOptions{Level: slog.LevelDebug}))
			env := NewEnv().SetSecret(name, redact.NewSecret("boundary-canary-123")).SetSecret("OTHER", redact.NewSecret("second-canary-456"))
			p, err := ProcessStart(context.Background(), Request{Program: "/usr/bin/env", Env: env, Logger: logger})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.Wait(); err != nil {
				t.Fatal(err)
			}
			label := name
			if len(name) > 64 {
				label = "env"
			}
			text := records.String()
			if strings.Contains(text, "boundary-canary-123") || strings.Contains(text, "second-canary-456") || !strings.Contains(text, "[REDACTED:"+label+"]") || !strings.Contains(text, "[REDACTED:OTHER]") {
				t.Fatal("run secrets or labels not protected")
			}
		})
	}
}
