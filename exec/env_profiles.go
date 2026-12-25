package exec

import (
	"errors"
	"github.com/david-aggeler/keel/exec/internal/envprofile"
	"strings"
)

// EnvProfile names a documented group of safe inherited variables.
// DHF-REQ: keel/requirement-211
type EnvProfile string

// DHF-REQ: keel/requirement-211
const (
	// EnvProfileBase inherits common process settings.
	EnvProfileBase EnvProfile = "base"
	// EnvProfileGo inherits Go toolchain and runtime settings.
	EnvProfileGo EnvProfile = "go"
	// EnvProfileGit inherits Git identity and configuration settings.
	EnvProfileGit EnvProfile = "git"
	// EnvProfileDocker inherits Docker client settings.
	EnvProfileDocker EnvProfile = "docker"
	// EnvProfilePNPM inherits pnpm client settings.
	EnvProfilePNPM EnvProfile = "pnpm"
)

// InheritProfiles includes the base profile and the named profiles.
// DHF-REQ: keel/requirement-211
var profileNames = map[EnvProfile]string{
	EnvProfileBase:   envprofile.Base,
	EnvProfileGo:     "GOROOT GOPATH GOBIN GOCACHE GOMODCACHE GOTMPDIR GOENV GOOS GOARCH GOAMD64 GOARM64 GOPROXY GOPRIVATE GONOPROXY GONOSUMDB GOSUMDB GOINSECURE GOVCS GOTOOLCHAIN GOWORK GO111MODULE GOEXPERIMENT GOFIPS140 GODEBUG CGO_ENABLED GOMAXPROCS GOMEMLIMIT GOGC GOTRACEBACK",
	EnvProfileGit:    "GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM GIT_CONFIG_NOSYSTEM GIT_SSL_CAINFO",
	EnvProfileDocker: "DOCKER_HOST DOCKER_CONTEXT DOCKER_CONFIG DOCKER_CERT_PATH DOCKER_TLS_VERIFY DOCKER_BUILDKIT DOCKER_DEFAULT_PLATFORM",
	EnvProfilePNPM:   "PNPM_HOME COREPACK_HOME NODE_EXTRA_CA_CERTS",
}

// InheritProfiles includes the base profile and the named profiles.
// DHF-REQ: keel/requirement-211
func (e *Env) InheritProfiles(profiles ...EnvProfile) *Env {
	for _, p := range append([]EnvProfile{EnvProfileBase}, profiles...) {
		if _, ok := profileNames[p]; !ok {
			e.data().err = errors.New("keel/exec: unknown environment profile")
		} else {
			e.data().profiles = append(e.data().profiles, p)
		}
	}
	return e
}
func profileVariables(p EnvProfile) []string { return strings.Fields(profileNames[p]) }
