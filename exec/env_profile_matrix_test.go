package exec_test

import (
	"context"
	"os"
	"os/exec"
	"sort"
	"strings"
	"testing"

	procexec "github.com/david-aggeler/keel/exec"
)

// DHF-TEST: keel/requirement-211, keel/ac-992
func TestEnvironmentProfileMatrix(t *testing.T) {
	// Lists are the normative requirement's oracle, independent of production tables.
	base := "PATH HOME USER LOGNAME SHELL TERM LANG LC_ALL LC_CTYPE LC_MESSAGES TZ TMPDIR TMP TEMP XDG_CONFIG_HOME XDG_CACHE_HOME XDG_DATA_HOME XDG_STATE_HOME XDG_RUNTIME_DIR SSL_CERT_FILE SSL_CERT_DIR HTTP_PROXY HTTPS_PROXY NO_PROXY ALL_PROXY http_proxy https_proxy no_proxy all_proxy"
	profiles := []struct {
		p     procexec.EnvProfile
		names string
	}{
		{procexec.EnvProfileBase, ""},
		{procexec.EnvProfileGo, "GOROOT GOPATH GOBIN GOCACHE GOMODCACHE GOTMPDIR GOENV GOOS GOARCH GOAMD64 GOARM64 GOPROXY GOPRIVATE GONOPROXY GONOSUMDB GOSUMDB GOINSECURE GOVCS GOTOOLCHAIN GOWORK GO111MODULE GOEXPERIMENT GOFIPS140 GODEBUG CGO_ENABLED GOMAXPROCS GOMEMLIMIT GOGC GOTRACEBACK"},
		{procexec.EnvProfileGit, "GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM GIT_CONFIG_NOSYSTEM GIT_SSL_CAINFO"},
		{procexec.EnvProfileDocker, "DOCKER_HOST DOCKER_CONTEXT DOCKER_CONFIG DOCKER_CERT_PATH DOCKER_TLS_VERIFY DOCKER_BUILDKIT DOCKER_DEFAULT_PLATFORM"},
		{procexec.EnvProfilePNPM, "PNPM_HOME COREPACK_HOME NODE_EXTRA_CA_CERTS"},
	}
	values := map[string]string{"TMPDIR": "/tmp", "TMP": "/tmp", "TEMP": "/tmp", "GOMEMLIMIT": "1GiB", "GOGC": "100", "GOMAXPROCS": "2", "GOTRACEBACK": "single"}
	value := func(name string) string {
		if v, ok := values[name]; ok {
			return v
		}
		return "harmless"
	}
	if os.Getenv("KEEL_PROFILE_MATRIX") == "1" {
		for _, tc := range profiles {
			env := procexec.NewEnv().InheritProfiles(tc.p)
			if tc.p == procexec.EnvProfileBase {
				env = procexec.NewEnv().InheritProfiles()
			}
			out := procexec.NewCapture(65536)
			p, err := procexec.Start(context.Background(), procexec.Request{Program: "/usr/bin/env", Env: env, Stdout: out})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.Wait(); err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, name := range strings.Fields(base + " " + tc.names) {
				want = append(want, name+"="+value(name))
			}
			sort.Strings(want)
			if out.String() != strings.Join(want, "\n")+"\n" {
				t.Fatalf("profile %s environment mismatch: %q", tc.p, out.String())
			}
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestEnvironmentProfileMatrix$")
	cmd.Env = []string{"KEEL_PROFILE_MATRIX=1"}
	all := base + " GOFLAGS NODE_OPTIONS CC CXX AR FC GCCGO PKG_CONFIG CGO_CFLAGS CGO_CPPFLAGS CGO_CXXFLAGS CGO_FFLAGS CGO_LDFLAGS GOCACHEPROG GOAUTH GOPACKAGESDRIVER SSH_AUTH_SOCK GIT_SSH_COMMAND GIT_ASKPASS NETRC NPM_TOKEN GH_TOKEN ANTHROPIC_API_KEY OPENAI_API_KEY"
	for _, tc := range profiles {
		all += " " + tc.names
	}
	for _, name := range strings.Fields(all) {
		cmd.Env = append(cmd.Env, name+"="+value(name))
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
