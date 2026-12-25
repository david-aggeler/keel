package exec

import (
	"context"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-211, keel/ac-968, keel/ac-998
func TestEnvironmentInvalidEntries(t *testing.T) {
	secret := redact.NewSecret("canary-7f3a9c")
	cases := []struct {
		env  *Env
		want string
	}{}
	for _, name := range []string{"", "TOKEN=canary-7f3a9c", "A\x00", "A\n", "A\t", "A\x7f"} {
		for _, env := range []*Env{NewEnv().Inherit(name), NewEnv().Set(name, "canary-7f3a9c"), NewEnv().SetSecret(name, secret)} {
			cases = append(cases, struct {
				env  *Env
				want string
			}{env, "keel/exec: invalid environment variable name"})
		}
	}
	cases = append(cases, struct {
		env  *Env
		want string
	}{NewEnv().SetEntries("TOKEN"), "keel/exec: invalid environment variable name"}, struct {
		env  *Env
		want string
	}{NewEnv().InheritProfiles(EnvProfile("unknown")), "keel/exec: unknown environment profile"}, struct {
		env  *Env
		want string
	}{NewEnv().Set("A", "canary\x00"), "keel/exec: invalid value for environment variable A"}, struct {
		env  *Env
		want string
	}{NewEnv().SetSecret("A", redact.Secret{}), "keel/exec: secret for environment variable A is not set"})
	for _, url := range []string{"https://h/p", "https://u@h", "https://h?q", "https://h#f", "https://", "ssh://h", "https://*.example.com", "https://a*.example.com", "http://*.example.com:8443"} {
		cases = append(cases, struct {
			env  *Env
			want string
		}{NewEnv().SetGitCredential(url, "u", secret), "keel/exec: invalid git credential URL"})
	}
	for _, url := range []string{"https://h", "https://H", "https://h:443"} {
		cases = append(cases, struct {
			env  *Env
			want string
		}{NewEnv().SetGitCredential("https://h", "u", secret).SetGitCredential(url, "u", secret), "keel/exec: git credential for https://h is set twice"})
	}
	for _, bad := range []string{"\r", "\n", "\x00"} {
		for _, env := range []*Env{NewEnv().SetGitCredential("https://h", "u"+bad, secret), NewEnv().SetGitCredential("https://h", "u", redact.NewSecret("canary-7f3a9c"+bad))} {
			cases = append(cases, struct {
				env  *Env
				want string
			}{env, "keel/exec: invalid git credential for https://h"})
		}
	}
	cases = append(cases, struct {
		env  *Env
		want string
	}{NewEnv().SetGitCredential("https://h", "u", redact.Secret{}), "keel/exec: git credential for https://h is not set"})
	for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "KEEL_GIT_0_PASSWORD"} {
		cases = append(cases, struct {
			env  *Env
			want string
		}{NewEnv().SetGitCredential("https://h", "u", secret).Set(name, "1"), "keel/exec: SetGitCredential conflicts with environment variable " + name})
	}
	for i, tc := range cases {
		p, err := Start(context.Background(), Request{Program: "/bin/true", Env: tc.env})
		if p != nil {
			_, _ = p.Wait()
			t.Fatalf("case %d started child", i)
		}
		if err == nil || !strings.HasPrefix(err.Error(), tc.want) || strings.Contains(err.Error(), "canary") {
			t.Fatalf("case %d: %v; want %s", i, err, tc.want)
		}
	}
}
