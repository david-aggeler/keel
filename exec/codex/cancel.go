package codex

import (
	"syscall"

	procexec "github.com/david-aggeler/keel/exec"
)

// cancelGrace is the package-internal grace hook: tests shorten it.
// DHF-REQ: keel/requirement-237
var cancelGrace = procexec.DefaultCancelGrace

// cancelPolicy is the graceful cancel this adapter passes as
// procexec.Request.Cancel: SIGTERM first, because codex exits on SIGTERM and reaps its child.
//
// DHF-REQ: keel/requirement-237
func cancelPolicy() *procexec.CancelPolicy {
	return &procexec.CancelPolicy{Signal: syscall.SIGTERM, Grace: cancelGrace}
}
