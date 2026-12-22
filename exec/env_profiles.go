package exec

import (
	"errors"
	"github.com/david-aggeler/keel/exec/internal/envprofile"
	"strings"
)

// Profile names a documented group of safe inherited variables.
type Profile string

const (
	// ProfileBase inherits common process settings.
	ProfileBase Profile = "base"
	// ProfileGo inherits Go toolchain and runtime settings.
	ProfileGo Profile = "go"
	// ProfileGit inherits Git identity and configuration settings.
	ProfileGit Profile = "git"
	// ProfileDocker inherits Docker client settings.
	ProfileDocker Profile = "docker"
	// ProfilePNPM inherits pnpm client settings.
	ProfilePNPM Profile = "pnpm"
)

// InheritFor includes the base profile and the named profiles.
// DHF-REQ: keel/requirement-211
var profileNames = map[Profile]string{
	ProfileBase:   envprofile.Base,
	ProfileGo:     "GOROOT GOPATH GOBIN GOCACHE GOMODCACHE GOTMPDIR GOENV GOOS GOARCH GOAMD64 GOARM64 GOPROXY GOPRIVATE GONOPROXY GONOSUMDB GOSUMDB GOINSECURE GOVCS GOTOOLCHAIN GOWORK GO111MODULE GOEXPERIMENT GOFIPS140 GODEBUG CGO_ENABLED GOMAXPROCS GOMEMLIMIT GOGC GOTRACEBACK",
	ProfileGit:    "GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM GIT_CONFIG_NOSYSTEM GIT_SSL_CAINFO",
	ProfileDocker: "DOCKER_HOST DOCKER_CONTEXT DOCKER_CONFIG DOCKER_CERT_PATH DOCKER_TLS_VERIFY DOCKER_BUILDKIT DOCKER_DEFAULT_PLATFORM",
	ProfilePNPM:   "PNPM_HOME COREPACK_HOME NODE_EXTRA_CA_CERTS",
}

// InheritFor includes the base profile and the named profiles.
// DHF-REQ: keel/requirement-211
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
