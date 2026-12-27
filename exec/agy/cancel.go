package agy

import (
	"syscall"

	procexec "github.com/david-aggeler/keel/exec"
)

// cancelGrace is the package-internal grace hook: tests shorten it.
//
// DHF-REQ: keel/requirement-237
var cancelGrace = procexec.DefaultCancelGrace

// cancelPolicy is the graceful cancel this adapter passes as
// procexec.Request.Cancel: SIGTERM first, on which agy writes its terminal
// result event (status ERROR, finished_reason interrupted) and exits.
//
// DHF-REQ: keel/requirement-237
func cancelPolicy() *procexec.CancelPolicy {
	return &procexec.CancelPolicy{Signal: syscall.SIGTERM, Grace: cancelGrace}
}
