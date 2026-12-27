package claude

import (
	"syscall"

	procexec "github.com/david-aggeler/keel/exec"
)

// cancelGrace is the package-internal grace hook: tests shorten it.
// DHF-REQ: keel/requirement-237
var cancelGrace = procexec.DefaultCancelGrace

// cancelPolicy is the graceful cancel this adapter passes as
// procexec.Request.Cancel: SIGINT first, because claude reaps its Bash tool child, which runs in its own session, only on SIGINT (keel/issue-328).
//
// DHF-REQ: keel/requirement-237
func cancelPolicy() *procexec.CancelPolicy {
	return &procexec.CancelPolicy{Signal: syscall.SIGINT, Grace: cancelGrace}
}
