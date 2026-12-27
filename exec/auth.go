package exec

import "errors"

// ErrAuthFailed attributes a failed CLI-adapter run to the wrapped executor's
// own login: the CLI is signed out, or its stored credential can no longer be
// refreshed. An adapter wraps it into the failure error when the CLI's own
// failure text names such a state, so a caller identifies the cause with
// errors.Is instead of matching CLI text, and knows a retry cannot succeed
// until the operator signs in again.
//
// It attributes a failure; it does not create one. The verdict itself stays
// with [DecideCLIOutcome], and a successful run never carries it.
//
// DHF-REQ: keel/requirement-7
var ErrAuthFailed = errors.New("keel/exec: executor authentication failed")
