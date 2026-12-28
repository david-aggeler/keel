// Package adapterenv builds the common CLI adapter environment.
package adapterenv

import (
	"strings"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/envprofile"
)

// New returns an adapter profile, optionally omitting proxies for local queries.
// DHF-REQ: keel/requirement-156
func New(configuration string, proxies bool) *procexec.Env {
	env := procexec.NewEnv().Inherit(configuration)
	if proxies {
		return env.InheritProfiles()
	}
	for _, name := range strings.Fields(envprofile.Base) {
		if !strings.HasSuffix(strings.ToLower(name), "_proxy") {
			env.Inherit(name)
		}
	}
	return env
}
