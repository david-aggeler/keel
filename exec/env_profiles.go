package exec

import (
	"errors"
	"strings"
)

// Profile names a documented group of safe inherited variables.
type Profile string

const (
	ProfileBase   Profile = "base"
	ProfileGo     Profile = "go"
	ProfileGit    Profile = "git"
	ProfileDocker Profile = "docker"
	ProfilePNPM   Profile = "pnpm"
)

// InheritFor includes the base profile and the named profiles.
// DHF-REQ: keel/requirement-211
var profileNames = map[Profile]string{
	ProfileBase:   "PATH HOME USER LOGNAME SHELL TERM LANG LC_ALL LC_CTYPE LC_MESSAGES TZ TMPDIR TMP TEMP XDG_CONFIG_HOME XDG_CACHE_HOME XDG_DATA_HOME XDG_STATE_HOME XDG_RUNTIME_DIR SSL_CERT_FILE SSL_CERT_DIR HTTP_PROXY HTTPS_PROXY NO_PROXY ALL_PROXY http_proxy https_proxy no_proxy all_proxy",
	ProfileGo:     "GOROOT GOPATH GOBIN GOCACHE GOMODCACHE GOTMPDIR GOENV GOOS GOARCH GOAMD64 GOARM64 GOPROXY GOPRIVATE GONOPROXY GONOSUMDB GOSUMDB GOINSECURE GOVCS GOTOOLCHAIN GOWORK GO111MODULE GOEXPERIMENT GOFIPS140 GODEBUG CGO_ENABLED GOMAXPROCS GOMEMLIMIT GOGC GOTRACEBACK",
	ProfileGit:    "GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM GIT_CONFIG_NOSYSTEM GIT_SSL_CAINFO",
	ProfileDocker: "DOCKER_HOST DOCKER_CONTEXT DOCKER_CONFIG DOCKER_CERT_PATH DOCKER_TLS_VERIFY DOCKER_BUILDKIT DOCKER_DEFAULT_PLATFORM",
	ProfilePNPM:   "PNPM_HOME COREPACK_HOME NODE_EXTRA_CA_CERTS",
}

func (e *Env) InheritFor(profiles ...Profile) *Env {
	for _, p := range append([]Profile{ProfileBase}, profiles...) {
		if _, ok := profileNames[p]; !ok {
			e.data().err = errors.New("keel/exec: unknown environment profile")
		} else {
			e.data().profiles = append(e.data().profiles, p)
		}
	}
	return e
}
func profileVariables(p Profile) []string { return strings.Fields(profileNames[p]) }
