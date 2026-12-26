// Package m holds the nine cleartext uses of keel/ac-1020 and its non-uses.
package m

import (
	"net/http"

	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

var s = secret.New("fixture")
var u, _ = secret.ParseURL("https://user:pw@example.test/")
var initial = s.Use(none)

type embedded struct{ secret.Value }

type decoy struct{}

func (decoy) Use(func([]byte) error) error { return nil }
func (decoy) Cleartext() string            { return "" }

type setter struct{}

func (setter) Set(string, string) {}

func none([]byte) error { return nil }

// Uses holds eight of the nine uses; initial holds the ninth.
func Uses() {
	_ = s.Use(none)
	_ = u.Use(none)
	func() { _ = s.Cleartext() }()
	_ = u.Cleartext()
	_ = s.Use
	_ = secret.Value.Use
	_ = embedded{s}.Use(none)
	_ = s.ApplyBearer(setter{})
}

// NonUses holds methods that only share a name, a net/http.Header setter and
// keel functions that receive a carrier.
func NonUses(req *http.Request, env *procexec.Env, logger *logging.Logger) {
	_ = decoy{}.Use(none)
	_ = decoy{}.Cleartext()
	_ = s.ApplyBearer(req.Header)
	env.SetSecretURL("URL", secret.URL{})
	_ = logger.RegisterSecretURL("url", secret.URL{})
	_ = redact.NewBuilder().AddSecretURL("url", secret.URL{})
}
