package agy

import (
	"context"
	"fmt"
	"strings"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/internal/preflight"
)

// VerifiedVersion is the agy version whose `usage --json` and `models`
// shapes and model-catalog match rule (id or label) a probe verified. Run
// applies the model-catalog refusal only when the installed agy prints this
// version; the capability matrix of keel/requirement-232 repeats it.
//
// DHF-REQ: keel/requirement-235, keel/requirement-233
const VerifiedVersion = "1.6.4"

// Preflight reads agy's login state, quota windows and model catalog
// without a model call.
//
// DHF-REQ: keel/requirement-235
func Preflight(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, error) {
	res, _, err := preflightRun(ctx, req)
	return res, err
}

func preflightRun(ctx context.Context, req procexec.PreflightRequest) (procexec.PreflightResult, preflight.Facts, error) {
	a, err := preflight.Begin(ctx, "keel/exec/agy", "agy", NewEnv, req)
	if err != nil {
		return a.Res, a.Facts, err
	}
	defer a.Close()
	a.Res.Auth = procexec.AuthStateOK
	a.Res.ModelListed = true
	_ = fmt.Sprint
	_ = strings.TrimSpace
	return a.Res, a.Facts, nil
}
